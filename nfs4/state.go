package nfs4

import (
	"bytes"
	"encoding/binary"
	"slices"
	"sync"
	"time"
)

type (
	sessionID  [sessionIDLen]byte
	stateOther [stateOtherSz]byte
	verifier   [verifierSize]byte
)

// stateid is a stateid4.
type stateid struct {
	seqid uint32
	other stateOther
}

var (
	anonymousStateid = stateid{}
	bypassStateid    = stateid{seqid: 0xffffffff, other: stateOther(bytes.Repeat([]byte{0xff}, stateOtherSz))}
	// currentStateid stands for the stateid that an earlier operation
	// of the same COMPOUND returned.
	currentStateid = stateid{seqid: 1}
	// closedStateid is returned by CLOSE; it names no state.
	closedStateid = stateid{seqid: 0xffffffff}
)

func (s stateid) special() bool {
	return s == anonymousStateid || s == bypassStateid
}

// channelAttrs is a channel_attrs4.
type channelAttrs struct {
	headerPadSize         uint32
	maxRequestSize        uint32
	maxResponseSize       uint32
	maxResponseSizeCached uint32
	maxOperations         uint32
	maxRequests           uint32
	rdmaIRD               []uint32
}

// principal is who sent a request, as far as AUTH_SYS tells.
type principal struct {
	flavor uint32
	uid    uint32
	gid    uint32
}

// client is a client ID.
type client struct {
	id        uint64
	owner     string
	verifier  verifier
	principal principal
	// scope is that of the export that the client is one of: only the
	// connections of that export may use its sessions.
	scope     string
	confirmed bool
	// reclaimComplete is whether the client has sent RECLAIM_COMPLETE,
	// which it must before it opens files.
	reclaimComplete bool
	// reclaimed is whether the client has taken back an open or a lock
	// in the grace period.
	reclaimed bool

	// seq is the sequence ID of the next CREATE_SESSION, and
	// createSessionReply the reply to the previous one.
	seq                uint32
	createSessionReply []byte

	sessions map[sessionID]*session
	opens    map[stateOther]*openState
	// lastSeen is when the client last renewed its lease.
	lastSeen time.Time
}

type session struct {
	id     sessionID
	client *client
	fore   channelAttrs
	slots  []slot
}

// slot is one entry of the reply cache of a session.
type slot struct {
	seq   uint32
	busy  bool
	reply []byte // of the request with sequence ID seq
}

// openState is the state of one open-owner on one file.
type openState struct {
	id     stateid
	client *client
	owner  string
	ino    uint64
	access uint32
	deny   uint32
	// accessSeen and denySeen have bit n set if the owner has opened
	// the file with an access or deny value of n. OPEN_DOWNGRADE may
	// only go back to such values.
	accessSeen uint8
	denySeen   uint8
	// locks is the lock states that were created through the open.
	locks []*lockState
}

type openKey struct {
	client uint64
	owner  string
	ino    uint64
}

// deadSlot is a slot of a session of an earlier instance of the server.
type deadSlot struct {
	session sessionID
	slot    uint32
}

// stateTable holds the clients, sessions and opens. All of it lives in
// memory and is gone after a restart, which clients notice by their client
// ID and sessions being unknown.
type stateTable struct {
	mu sync.Mutex
	// epoch distinguishes the IDs of this instance of the server from
	// those of earlier ones.
	epoch       uint32
	counter     uint64
	clients     map[uint64]*client
	confirmed   map[string]*client // by owner
	unconfirmed map[string]*client // by owner
	sessions    map[sessionID]*session
	opens       map[stateOther]*openState
	opensByKey  map[openKey]*openState
	opensByIno  map[uint64][]*openState
	locks       map[stateOther]*lockState
	locksByKey  map[lockKey]*lockState
	locksByIno  map[uint64][]*lockState
	// released collects the files whose open state was removed. The
	// VFS is told once the lock is given up; see Server.unlockState.
	released []uint64

	// grace is whether the server is in its grace period: the time
	// after a start in which the clients of the previous instance
	// reclaim their opens and locks, and nobody gets new ones.
	grace    bool
	graceEnd time.Time
	// graceLimit is the latest time to which reclaims extend the grace
	// period.
	graceLimit time.Time
	// reclaimable is the owners of the clients that may still reclaim:
	// those recorded by the previous instance that have not said that
	// they are done.
	reclaimable map[string]bool
	// graceEnded is set when the grace period ends, for unlockState to
	// clean up.
	graceEnded bool
	// reclaimedOpens and reclaimedLocks count the reclaims of the
	// grace period.
	reclaimedOpens, reclaimedLocks int
	// dead holds the requests of the sessions of earlier instances of
	// the server that changed the file system: by session and slot,
	// the tags of their stored results. See replay.go.
	dead map[sessionID]map[uint32][]requestTag
	// deadBusy is the slots of those sessions with a request that is
	// being carried out again.
	deadBusy map[deadSlot]bool
	// deadUntil is when the clients of those sessions have had their
	// time to send a request again.
	deadUntil time.Time
	// endedSessions collects the sessions that are gone, whose stored
	// results unlockState deletes.
	endedSessions []sessionID
	// changedOwners collects the client owners whose record may have
	// to be written or deleted.
	changedOwners []string
	// forgetting holds the client owners whose state was discarded and
	// whose record may still be there. Until it is gone, in S3, nobody
	// may hear that it was given what they held: after a restart they
	// could take it back. See models/clients.qnt. The value tells one
	// discarding from the next.
	forgetting map[string]uint64
	forgets    uint64
}

// forget notes that the state of a client owner was discarded.
func (t *stateTable) forget(owner string) {
	if t.forgetting == nil {
		t.forgetting = make(map[string]uint64)
	}
	t.forgets++
	t.forgetting[owner] = t.forgets
	t.changedOwners = append(t.changedOwners, owner)
}

// wantsRecord reports whether a client owner should have a record: when it
// may reclaim, and when it may hold something, which it can only after it
// has reclaimed or has said that it has nothing more to reclaim. A client
// that has only made a session has no record: one that lost its state does
// not know so yet, and a record would let it reclaim after a restart.
func (t *stateTable) wantsRecord(owner string) bool {
	if t.reclaimable[owner] {
		return true
	}
	c := t.confirmed[owner]
	return c != nil && (c.reclaimComplete || c.reclaimed)
}

// graceExtension is how long after a reclaim the grace period lasts at
// least: a client in the middle of reclaiming is not cut off.
const graceExtension = time.Second

// startGrace begins the grace period for the recorded clients. It lasts
// until end, and as long as clients keep reclaiming, but not beyond limit.
func (t *stateTable) startGrace(owners []string, end, limit time.Time) {
	t.grace, t.graceEnd, t.graceLimit = true, end, limit
	t.reclaimable = make(map[string]bool)
	for _, o := range owners {
		t.reclaimable[o] = true
	}
}

// inGrace reports whether the grace period is on, and ends it when its
// time is up.
func (t *stateTable) inGrace(now time.Time) bool {
	if t.grace && !now.Before(t.graceEnd) {
		t.endGrace()
	}
	return t.grace
}

func (t *stateTable) endGrace() {
	// The records of the clients that did not come back go.
	reclaimable := t.reclaimable
	t.grace, t.graceEnded, t.reclaimable = false, true, nil
	for o := range reclaimable {
		t.forget(o)
	}
}

// reclaimDone notes that a client has nothing more to reclaim. When that
// was the last one, the grace period ends early.
func (t *stateTable) reclaimDone(c *client) {
	c.reclaimComplete = true
	// From here on the client can hold something: it is recorded
	// before it hears so.
	t.changedOwners = append(t.changedOwners, c.owner)
	if !t.grace {
		return
	}
	delete(t.reclaimable, c.owner)
	if len(t.reclaimable) == 0 {
		t.endGrace()
	}
}

// mayAcquire checks whether a client may get an open or a lock now: a
// reclaimed one only during the grace period and before the client said it
// was done, a new one only after both.
func (t *stateTable) mayAcquire(c *client, reclaim bool, now time.Time) uint32 {
	grace := t.inGrace(now)
	if reclaim {
		if !grace || !t.reclaimable[c.owner] || c.reclaimComplete {
			return ErrNoGrace
		}
		if end := now.Add(graceExtension); end.After(t.graceEnd) {
			t.graceEnd = end
			if end.After(t.graceLimit) {
				t.graceEnd = t.graceLimit
			}
		}
		return OK
	}
	if grace || !c.reclaimComplete {
		return ErrGrace
	}
	return OK
}

func newStateTable(now time.Time) *stateTable {
	return &stateTable{
		epoch:       uint32(now.Unix()),
		clients:     make(map[uint64]*client),
		confirmed:   make(map[string]*client),
		unconfirmed: make(map[string]*client),
		sessions:    make(map[sessionID]*session),
		opens:       make(map[stateOther]*openState),
		opensByKey:  make(map[openKey]*openState),
		opensByIno:  make(map[uint64][]*openState),
		locks:       make(map[stateOther]*lockState),
		locksByKey:  make(map[lockKey]*lockState),
		locksByIno:  make(map[uint64][]*lockState),
	}
}

func (t *stateTable) next() uint64 {
	t.counter++
	return t.counter
}

func (t *stateTable) newClient(owner string, scope string, v verifier, p principal, now time.Time) *client {
	c := &client{
		id:        uint64(t.epoch)<<32 | t.next()&0xffffffff,
		owner:     owner,
		scope:     scope,
		verifier:  v,
		principal: p,
		seq:       1,
		sessions:  make(map[sessionID]*session),
		opens:     make(map[stateOther]*openState),
		lastSeen:  now,
	}
	t.clients[c.id] = c
	return c
}

// removeClient discards a client with its sessions and opens.
func (t *stateTable) removeClient(c *client) {
	for id := range c.sessions {
		delete(t.sessions, id)
		t.endedSessions = append(t.endedSessions, id)
	}
	for _, o := range c.opens {
		t.removeOpen(o)
	}
	delete(t.clients, c.id)
	if t.confirmed[c.owner] == c {
		delete(t.confirmed, c.owner)
		t.forget(c.owner)
	}
	if t.unconfirmed[c.owner] == c {
		delete(t.unconfirmed, c.owner)
	}
}

func (t *stateTable) newSession(c *client, fore channelAttrs) *session {
	s := &session{client: c, fore: fore, slots: make([]slot, fore.maxRequests)}
	binary.BigEndian.PutUint64(s.id[:], c.id)
	binary.BigEndian.PutUint64(s.id[8:], t.next())
	for t.dead[s.id] != nil {
		// An instance that started within the same second made
		// this ID.
		binary.BigEndian.PutUint64(s.id[8:], t.next())
	}
	t.sessions[s.id] = s
	c.sessions[s.id] = s
	return s
}

func (t *stateTable) removeSession(s *session) {
	delete(t.sessions, s.id)
	t.endedSessions = append(t.endedSessions, s.id)
	delete(s.client.sessions, s.id)
}

// shareConflict reports whether an open with the given access and deny
// conflicts with the share reservation of an open by someone else. mine is
// the state of the one who asks, nil if it has none.
func (t *stateTable) shareConflict(ino uint64, mine *openState, access, deny uint32) bool {
	for _, o := range t.opensByIno[ino] {
		if o != mine && (access&o.deny != 0 || deny&o.access != 0) {
			return true
		}
	}
	return false
}

// open returns the state of an open-owner on a file with the given access
// added, and whether it is new. It returns nil if the share reservation of
// another open forbids it.
func (t *stateTable) open(c *client, owner string, ino uint64, access, deny uint32) (o *openState, created bool) {
	key := openKey{c.id, owner, ino}
	o = t.opensByKey[key]
	if t.shareConflict(ino, o, access, deny) {
		return nil, false
	}
	if o == nil {
		created = true
		o = &openState{client: c, owner: owner, ino: ino}
		binary.BigEndian.PutUint32(o.id.other[:], t.epoch)
		binary.BigEndian.PutUint64(o.id.other[4:], t.next())
		t.opens[o.id.other] = o
		t.opensByKey[key] = o
		t.opensByIno[ino] = append(t.opensByIno[ino], o)
		c.opens[o.id.other] = o
	}
	o.access |= access
	o.deny |= deny
	o.accessSeen |= 1 << access
	o.denySeen |= 1 << deny
	o.id.seqid++
	return o, created
}

// removeOpen discards an open with the locks that were taken through it.
func (t *stateTable) removeOpen(o *openState) {
	for len(o.locks) > 0 {
		t.removeLock(o.locks[0])
	}
	delete(t.opens, o.id.other)
	delete(t.opensByKey, openKey{o.client.id, o.owner, o.ino})
	delete(o.client.opens, o.id.other)
	rest := slices.DeleteFunc(t.opensByIno[o.ino], func(x *openState) bool { return x == o })
	if len(rest) == 0 {
		delete(t.opensByIno, o.ino)
	} else {
		t.opensByIno[o.ino] = rest
	}
	t.released = append(t.released, o.ino)
}

// expire discards the clients whose lease has run out, and returns how
// many. A client with a request in progress is alive.
func (t *stateTable) expire(now time.Time, lease time.Duration) int {
	n := 0
	for _, c := range t.clients {
		if now.Sub(c.lastSeen) <= lease || c.busy() {
			continue
		}
		t.removeClient(c)
		n++
	}
	return n
}

func (c *client) busy() bool {
	for _, s := range c.sessions {
		for i := range s.slots {
			if s.slots[i].busy {
				return true
			}
		}
	}
	return false
}

// hasState reports whether discarding the client would lose anything.
func (c *client) hasState() bool {
	return len(c.opens) > 0 || len(c.sessions) > 0
}

// lookupOpen finds the open state a stateid names and checks that it
// belongs to the client and that its sequence ID is current.
func (t *stateTable) lookupOpen(c *client, id stateid) (*openState, uint32) {
	o := t.opens[id.other]
	if o == nil || o.client != c {
		return nil, ErrBadStateid
	}
	switch {
	case id.seqid == 0:
		// Stands for the current sequence ID.
	case id.seqid > o.id.seqid:
		return nil, ErrBadStateid
	case id.seqid < o.id.seqid:
		return nil, ErrOldStateid
	}
	return o, OK
}
