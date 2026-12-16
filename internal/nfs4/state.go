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
	confirmed bool
	// reclaimComplete is whether the client has sent RECLAIM_COMPLETE,
	// which it must before it opens files.
	reclaimComplete bool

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
}

type openKey struct {
	client uint64
	owner  string
	ino    uint64
}

// exclKey names a file that an exclusive create made.
type exclKey struct {
	dir  uint64
	name string
}

type exclCreate struct {
	verifier verifier
	ino      uint64
}

// maxExclCreates bounds the memory of exclusive creates.
const maxExclCreates = 4096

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
	exclCreates map[exclKey]exclCreate
	// released collects the files whose open state was removed. The
	// VFS is told once the lock is given up; see Server.unlockState.
	released []uint64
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
		exclCreates: make(map[exclKey]exclCreate),
	}
}

func (t *stateTable) next() uint64 {
	t.counter++
	return t.counter
}

func (t *stateTable) newClient(owner string, v verifier, p principal, now time.Time) *client {
	c := &client{
		id:        uint64(t.epoch)<<32 | t.next()&0xffffffff,
		owner:     owner,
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
	}
	for _, o := range c.opens {
		t.removeOpen(o)
	}
	delete(t.clients, c.id)
	if t.confirmed[c.owner] == c {
		delete(t.confirmed, c.owner)
	}
	if t.unconfirmed[c.owner] == c {
		delete(t.unconfirmed, c.owner)
	}
}

func (t *stateTable) newSession(c *client, fore channelAttrs) *session {
	s := &session{client: c, fore: fore, slots: make([]slot, fore.maxRequests)}
	binary.BigEndian.PutUint64(s.id[:], c.id)
	binary.BigEndian.PutUint64(s.id[8:], t.next())
	t.sessions[s.id] = s
	c.sessions[s.id] = s
	return s
}

func (t *stateTable) removeSession(s *session) {
	delete(t.sessions, s.id)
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

func (t *stateTable) removeOpen(o *openState) {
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

func (t *stateTable) rememberExclCreate(dir uint64, name string, v verifier, ino uint64) {
	if len(t.exclCreates) >= maxExclCreates {
		// Forgetting one only matters if its create is retried, and
		// then the retry fails with EXIST.
		for k := range t.exclCreates {
			delete(t.exclCreates, k)
			break
		}
	}
	t.exclCreates[exclKey{dir, name}] = exclCreate{v, ino}
}
