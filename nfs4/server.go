// Package nfs4 implements an NFS version 4.1 server (RFC 8881) on the VFS.
package nfs4

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/rpc"
	"github.com/fujiwara/nfs4s3/vfs"
	"github.com/fujiwara/nfs4s3/xdr"
)

// Config configures a Server. Zero fields take the defaults.
type Config struct {
	// noLeaseCheck is for a test that makes the leases run out itself:
	// the server does not look at them on the clock.
	noLeaseCheck bool

	// MaxRead and MaxWrite are the largest READ and WRITE, in bytes.
	// Default 1 MiB.
	MaxRead  uint32
	MaxWrite uint32
	// Slots is the number of requests a session may have in progress.
	// Default 64.
	Slots uint32
	// DrainTimeout is how long requests in progress get to finish and
	// to be answered when the server stops. See rpc.Server. 0 closes the
	// connections at once.
	DrainTimeout time.Duration
	// LoneCallTimeout is how long a request that arrived alone holds up
	// the reading of its connection at most; see rpc.Server.
	LoneCallTimeout time.Duration
	// LeaseTime is the lease time announced to clients. Default 90
	// seconds.
	LeaseTime time.Duration
	// OnFenced, if set, is called once when the metadata store reports
	// that another server has taken over the file system.
	OnFenced func(error)
	// Observe, if set, is called for every operation of every COMPOUND
	// with its name, its status and the time it took.
	// with the time it took. For WRITE, detail is how stable the client
	// asked the data to be (unstable, data_sync, file_sync): the first
	// only fills a buffer, the others wait for the object store. It is
	// empty for the other operations.
	Observe func(op, detail string, status uint32, d time.Duration)
	// Export, if set, is called once for every connection, before its
	// first request, and says what the clients of the connection get of
	// the file system. With an error the connection is closed. A nil
	// Export, and a nil result, is the whole file system for whoever the
	// client says it is.
	//
	// The connection is the one the listener of Serve accepted, so with
	// a listener of crypto/tls it is a *tls.Conn. The function may read
	// and write it, to complete a handshake and see who the peer is. It
	// has ExportTimeout for that: then its reads and writes fail. They
	// also fail when the server stops.
	Export func(conn net.Conn) (*Export, error)
	// ExportTimeout is how long Export may read from and write to a
	// connection, so that a peer that connects and says nothing does
	// not keep it. Default 10 seconds.
	ExportTimeout time.Duration
	// Logger receives errors, and at the debug level every operation.
	Logger *slog.Logger
	// Now is the clock. Default time.Now.
	Now func() time.Time
}

// Export is what the clients of a connection get of the file system.
//
// What it keeps them from: a file handle of one root is not one of another,
// so a handle cannot be guessed or brought along; the parent of the root is
// not there, nor is the parent of a directory that is no longer below the
// root; and the state of a client (its sessions, opens and locks) is that
// of a client of this export (its root, credentials and read-only),
// whatever name a client of another one gives itself.
//
// What it does not: a directory that someone who sees more of the file
// system moves out of the root stays within reach of the clients that hold
// its handle, with what is below it; and a file below the root that has
// another name outside it is the same file.
type Export struct {
	// Root is the inode of the directory that the clients see as the
	// root. 0 is the root of the file system.
	Root uint64
	// Cred, if set, is who every request acts as, whatever the client
	// sends. The file system still maps the user 0 unless it was opened
	// not to. The attributes of files name the owners that are stored.
	Cred *vfs.Cred
	// ReadOnly refuses every change with NFS4ERR_ROFS.
	ReadOnly bool
	// Async says which changes of the connection are acknowledged before
	// they are in S3, instead of what the file system was opened with
	// (vfs.Options.Async): vfs.AsyncNone makes the clients of an export
	// wait where the others do not, vfs.AsyncNamespace and vfs.AsyncAll
	// the other way round. It needs a metadata store that acknowledges
	// early (metastore.Lazy), and a time that such changes may wait there;
	// without, every change waits.
	Async vfs.Async
}

// export is an Export as the server keeps it for a connection.
type export struct {
	root     uint64 // never 0
	cred     *vfs.Cred
	readOnly bool
	async    vfs.Async
	handles  *vfs.HandleCodec
	// scope tells the clients of the export from those of the others:
	// see scopeOf.
	scope string
}

// scopeMagic begins the name under which the state of a client is kept
// when the name the client gave is not enough to tell it from the others:
// see clientOwner.
const scopeMagic = "\x00nfs4s3-export\x00"

// scopeOf returns what tells the clients of an export from those of every
// other: its root, its credentials, whether it is read-only, and what waits
// for S3. It is empty for the whole file system as whoever the client says
// it is.
func scopeOf(root uint64, cred *vfs.Cred, readOnly bool, async vfs.Async) string {
	if root == vfs.RootIno && cred == nil && !readOnly && async == vfs.AsyncDefault {
		return ""
	}
	b := binary.BigEndian.AppendUint64(nil, root)
	var flags byte
	if readOnly {
		flags |= 1
	}
	if cred != nil {
		flags |= 2
	}
	// Two bits, above the others: an export that does not say has the
	// scope that it had before exports could say.
	flags |= byte(async) << 2
	b = append(b, flags)
	if cred != nil {
		b = binary.BigEndian.AppendUint32(b, cred.UID)
		b = binary.BigEndian.AppendUint32(b, cred.GID)
		for _, g := range cred.Groups {
			b = binary.BigEndian.AppendUint32(b, g)
		}
	}
	return string(b)
}

// clientOwner returns the name under which the state of a client owner is
// kept and recorded. The clients of the whole file system keep the name
// they gave; those of an export have its scope in front of it, so that two
// clients with one name under two exports are two clients. No name of one
// export is a name of another: the length of the scope comes first, and a
// name of the whole file system that begins like the others gets an empty
// scope in front.
//
// The scope is the whole export and not its root alone: a client that is
// told that it is the same client on two connections uses either for both
// (the client of Linux does, for two mounts from one host), and would write
// through the one that was given read-only.
func (x *export) clientOwner(owner string) string {
	if x.scope == "" && !strings.HasPrefix(owner, scopeMagic) {
		return owner
	}
	return scopeMagic + string(binary.BigEndian.AppendUint32(nil, uint32(len(x.scope)))) + x.scope + owner
}

const (
	maxOperations = 64
	// requestOverhead is the room a request or reply needs besides the
	// data of a READ or WRITE.
	requestOverhead = 64 << 10
	// replyOverhead is the size of the RPC header of a reply.
	replyOverhead = 24
	// minChannelSize is the smallest request and response size of a
	// channel that the server accepts: less cannot hold a SEQUENCE.
	minChannelSize = 128
)

// Server is an NFSv4.1 server for one file system.
type Server struct {
	fs    *vfs.FS
	cfg   Config
	log   *slog.Logger
	state *stateTable

	// view says that the file system is the view of a snapshot, which
	// refuses every change.
	view bool
	// writeVerifier changes with every start of the server, which tells
	// clients that unstable writes they did not commit may be lost.
	writeVerifier verifier
	// owner identifies the server to clients. It is the same for every
	// instance that serves the file system.
	owner string

	fenced sync.Once

	// recMu serializes the changes of the stored client records, and
	// recorded is the owners that have one.
	recMu    sync.Mutex
	recorded map[string]bool
	// recovered is closed when Serve has read what the previous
	// instance left.
	recovered chan struct{}

	// whole is the export of a connection that has no other, and
	// exports has those of the connections that have.
	whole   *export
	exports sync.Map // uint64 (rpc.Call.Conn) -> *export
}

// connect is called for every new connection.
func (s *Server) connect(conn uint64, c net.Conn) error {
	if s.cfg.Export == nil {
		return nil
	}
	// By the clock of the network, whatever clock the server was given.
	if err := c.SetDeadline(time.Now().Add(s.cfg.ExportTimeout)); err != nil {
		return err
	}
	x, err := s.cfg.Export(c)
	if err != nil {
		return err
	}
	// The requests have no deadline.
	if err := c.SetDeadline(time.Time{}); err != nil {
		return err
	}
	if x == nil {
		return nil
	}
	root := x.Root
	if root == 0 {
		root = vfs.RootIno
	}
	e := &export{root: root, readOnly: x.ReadOnly, async: x.Async, handles: s.fs.Handles().Bound(root)}
	if x.Cred != nil {
		cred := *x.Cred
		cred.Groups = slices.Clone(cred.Groups)
		e.cred = &cred
	}
	e.scope = scopeOf(e.root, e.cred, e.readOnly, e.async)
	s.exports.Store(conn, e)
	return nil
}

// exportOf returns what the connection of a call gets.
func (s *Server) exportOf(conn uint64) *export {
	if x, ok := s.exports.Load(conn); ok {
		return x.(*export)
	}
	return s.whole
}

// NewServer returns a server for a file system.
func NewServer(fs *vfs.FS, cfg Config) *Server {
	if cfg.MaxRead == 0 {
		cfg.MaxRead = 1 << 20
	}
	if cfg.MaxWrite == 0 {
		cfg.MaxWrite = 1 << 20
	}
	if cfg.Slots == 0 {
		cfg.Slots = 64
	}
	if cfg.LeaseTime == 0 {
		cfg.LeaseTime = 90 * time.Second
	}
	if cfg.ExportTimeout == 0 {
		cfg.ExportTimeout = 10 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	// The view of a snapshot changes nothing, whoever asks.
	_, view := fs.View()
	s := &Server{
		fs:        fs,
		cfg:       cfg,
		log:       cfg.Logger,
		state:     newStateTable(cfg.Now()),
		recorded:  make(map[string]bool),
		recovered: make(chan struct{}),
		owner:     fmt.Sprintf("nfs4s3-%016x", fs.ID()),
		view:      view,
		whole:     &export{root: vfs.RootIno, handles: fs.Handles()},
	}
	// crypto/rand.Read never fails.
	_, _ = rand.Read(s.writeVerifier[:])
	return s
}

// Stats is the state the server holds for its clients.
type Stats struct {
	Clients  int // with a confirmed client ID
	Sessions int
	Opens    int
	Locks    int // lock owners with locks on a file, not ranges
	// Grace is whether the server is in its grace period.
	Grace bool
}

// Stats returns the counts of the state table.
func (s *Server) Stats() Stats {
	t := s.state
	t.mu.Lock()
	defer t.mu.Unlock()
	return Stats{
		Clients:  len(t.confirmed),
		Sessions: len(t.sessions),
		Opens:    len(t.opens),
		Locks:    len(t.locks),
		Grace:    t.grace,
	}
}

// unlockState gives up the lock of the state table, and then tells the VFS
// about the files that are no longer open, which can take a commit.
// It also writes the client records that changed, before the reply to the
// request that changed them is sent, and cleans up after the grace period.
//
// And it waits for the records of the clients whose state was discarded to
// be gone, whoever discarded it: the request may have been given what such
// a client held, and must not hear so before that client can no longer
// reclaim it.
func (s *Server) unlockState() {
	t := s.state
	released, owners, graceEnded := t.released, t.changedOwners, t.graceEnded
	t.released, t.changedOwners, t.graceEnded = nil, nil, false
	for o := range t.forgetting {
		if !slices.Contains(owners, o) {
			owners = append(owners, o)
		}
	}
	ended := t.endedSessions
	t.endedSessions = nil
	opens, locks := t.reclaimedOpens, t.reclaimedLocks
	t.mu.Unlock()
	// This must happen even when the request that caused it is
	// cancelled.
	ctx := context.Background()
	for _, ino := range released {
		if err := s.fs.Release(ctx, ino); err != nil {
			s.storeFailed("failed to release a file", err)
		}
	}
	for _, owner := range owners {
		s.syncRecord(ctx, owner)
	}
	s.forgetSessions(ctx, ended)
	if graceEnded {
		s.log.Info("the grace period is over", "reclaimed_opens", opens, "reclaimed_locks", locks)
		// Nobody can reclaim an open of a file without a name now.
		if err := s.fs.ReclaimOrphans(ctx); err != nil {
			s.storeFailed("failed to delete the files that were removed while open", err)
		}
	}
}

// syncRecord makes the stored record of a client owner what it should be:
// there if the owner has a confirmed client or may still reclaim, and not
// otherwise. Deciding under recMu makes the last write the right one when
// two changes of an owner race.
func (s *Server) syncRecord(ctx context.Context, owner string) {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	s.state.mu.Lock()
	want := s.state.wantsRecord(owner)
	forget, forgetting := s.state.forgetting[owner]
	s.state.mu.Unlock()
	if want != s.recorded[owner] {
		var err error
		if want {
			err = s.fs.PutClientRecord(ctx, []byte(owner))
		} else {
			err = s.fs.DeleteClientRecord(ctx, []byte(owner))
		}
		if err != nil {
			// The owner stays among those to forget, and the next
			// request or the next look at the leases tries again.
			s.storeFailed("failed to update a client record", err)
			return
		}
		if want {
			s.recorded[owner] = true
		} else {
			delete(s.recorded, owner)
		}
	}
	if forgetting {
		// The record is what the state table said it should be when
		// this began. If the state was discarded again since, that
		// is another one to wait for.
		s.state.mu.Lock()
		if s.state.forgetting[owner] == forget {
			delete(s.state.forgetting, owner)
		}
		s.state.mu.Unlock()
	}
}

// storeFailed handles a failure to write state outside an operation.
func (s *Server) storeFailed(msg string, err error) {
	if errors.Is(err, metastore.ErrFenced) {
		s.onFenced(err)
		return
	}
	s.log.Error(msg, "error", err)
}

func (s *Server) onFenced(err error) {
	s.fenced.Do(func() {
		s.log.Error("the metadata store is fenced: another server has taken over the file system")
		if s.cfg.OnFenced != nil {
			s.cfg.OnFenced(err)
		}
	})
}

// recover reads what the previous instance of the server left: the
// clients that may reclaim their state, for whom the grace period starts.
func (s *Server) recover(ctx context.Context) error {
	names, err := s.fs.ClientRecords(ctx)
	if err != nil {
		return fmt.Errorf("reading the client records: %w", err)
	}
	if err := s.loadReplays(ctx); err != nil {
		return err
	}
	if len(names) == 0 {
		// Nobody to wait for.
		return s.fs.ReclaimOrphans(ctx)
	}
	owners := make([]string, len(names))
	s.recMu.Lock()
	for i, n := range names {
		owners[i] = string(n)
		s.recorded[owners[i]] = true
	}
	s.recMu.Unlock()
	s.state.mu.Lock()
	now := s.cfg.Now()
	s.state.startGrace(owners, now.Add(s.cfg.LeaseTime), now.Add(2*s.cfg.LeaseTime))
	s.state.mu.Unlock()
	s.log.Info("grace period started", "clients", len(owners), "duration", s.cfg.LeaseTime)
	return nil
}

// expireClients discards the clients whose lease has run out, and ends the
// grace period when its time is up.
func (s *Server) expireClients() {
	now := s.cfg.Now()
	s.state.mu.Lock()
	s.state.inGrace(now)
	n := s.state.expire(now, s.cfg.LeaseTime)
	var dead []sessionID
	if s.state.dead != nil && now.After(s.state.deadUntil) {
		for id := range s.state.dead {
			dead = append(dead, id)
		}
		s.state.dead = nil
	}
	s.unlockState()
	s.forgetSessions(context.Background(), dead)
	if n > 0 {
		s.log.Info("expired clients", "count", n)
	}
}

// Serve serves NFS on a listener until the context is done.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	err := s.recover(ctx)
	close(s.recovered)
	if err != nil {
		l.Close()
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		if s.cfg.noLeaseCheck {
			return
		}
		ticker := time.NewTicker(min(max(s.cfg.LeaseTime/10, 100*time.Millisecond), 5*time.Second))
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.expireClients()
			}
		}
	}()
	srv := &rpc.Server{
		Program:         Program,
		Version:         Version,
		Handler:         s.Handle,
		OnConnect:       s.connect,
		OnDisconnect:    func(conn uint64) { s.exports.Delete(conn) },
		MaxRecordSize:   int(s.maxRequestSize()),
		MaxConcurrent:   int(s.cfg.Slots),
		DrainTimeout:    s.cfg.DrainTimeout,
		LoneCallTimeout: s.cfg.LoneCallTimeout,
		Logger:          s.log,
	}
	return srv.Serve(ctx, l)
}

func (s *Server) maxRequestSize() uint32 {
	return s.cfg.MaxWrite + requestOverhead
}

func (s *Server) maxResponseSize() uint32 {
	return s.cfg.MaxRead + requestOverhead
}

// Handle executes an RPC call of the NFS program.
func (s *Server) Handle(ctx context.Context, call *rpc.Call) ([]byte, rpc.AcceptStat) {
	switch call.Procedure {
	case procNull:
		return nil, rpc.Success
	case procCompound:
		return s.compound(ctx, call)
	}
	return nil, rpc.ProcUnavail
}

// fileHandle is a decoded file handle.
type fileHandle struct {
	ino        uint64
	generation uint32
	set        bool
}

// compound is the state of one COMPOUND request.
type compound struct {
	*Server
	ctx  context.Context
	cred vfs.Cred
	// export is what the connection of the request gets of the file
	// system.
	export *export
	d      *xdr.Decoder
	e      *xdr.Encoder

	// detail is what the current operation says about itself for
	// Config.Observe.
	detail string

	fh      fileHandle
	savedFH fileHandle
	// stateid is the current stateid: the one the last operation on
	// the current filehandle returned. It goes when the filehandle
	// changes, and is saved and restored with it.
	stateid         stateid
	hasStateid      bool
	savedStateid    stateid
	savedHasStateid bool
	principal       principal
	requestSize     int
	// denied is the result of a LOCK or LOCKT that failed with
	// NFS4ERR_DENIED.
	denied []byte

	ops     int // number of operations in the request
	index   int // of the operation being executed
	session *session
	client  *client
	slot    *slot
	// cacheReply is whether the client asked for the reply to be kept
	// for a retry.
	cacheReply bool
	// secondOp is the operation after SEQUENCE, 0 if there is none.
	secondOp uint32
	// sequenceEnd is where the result of SEQUENCE ends in the reply.
	sequenceEnd int
	// replay is the cached reply of a request that was sent again.
	replay   []byte
	replayed bool

	// args is the encoded request.
	args []byte
	// sessionID, slotID and seq are those of SEQUENCE.
	sessionID sessionID
	slotID    uint32
	seq       uint32
	// highestAt is where the highest slot the client uses is in args.
	highestAt int
	// tag names the request in the stored results of its operations.
	tag    requestTag
	hasTag bool
	// replaying says that the request is one of a session of an earlier
	// instance of the server, which carried out part of it: see
	// replay.go.
	replaying bool
}

func (s *Server) compound(ctx context.Context, call *rpc.Call) ([]byte, rpc.AcceptStat) {
	d := xdr.NewDecoder(call.Args)
	tag := d.Opaque(maxOpaque)
	minor := d.Uint32()
	ops := d.Count(4)
	if d.Err() != nil {
		return nil, rpc.GarbageArgs
	}
	c := &compound{Server: s, ctx: ctx, d: d, e: xdr.NewEncoder(make([]byte, 0, 512)), ops: ops, requestSize: len(call.Args), args: call.Args}
	c.principal = principal{flavor: call.Cred.Flavor, uid: call.Cred.UID, gid: call.Cred.GID}
	c.export = s.exportOf(call.Conn)
	switch {
	case c.export.cred != nil:
		c.cred = *c.export.cred
	case call.Cred.Flavor == rpc.AuthSys:
		c.cred = vfs.Cred{UID: call.Cred.UID, GID: call.Cred.GID, Groups: call.Cred.GIDs}
	default:
		c.cred = vfs.Cred{UID: nobody, GID: nobody}
	}
	c.cred.ReadOnly = c.export.readOnly || s.view
	if c.export.async != vfs.AsyncDefault {
		c.cred.Async = c.export.async
	}
	e := c.e
	e.Uint32(OK)
	e.Opaque(tag)
	countAt := e.Len()
	e.Uint32(0)
	// The operations a minor version has: those of 4.1, and with 4.2 the
	// ones it adds.
	last := uint32(opLast)
	switch minor {
	case 1:
	case 2:
		last = opLast42
	default:
		e.SetUint32(0, ErrMinorVersMismatch)
		return e.Bytes(), rpc.Success
	}

	status := OK
	done := 0
	var names []string
	for c.index = 0; c.index < ops && status == OK; c.index++ {
		op := d.Uint32()
		if d.Err() != nil {
			// The request ends in the middle of the operations it
			// announced.
			if done == 0 {
				return nil, rpc.GarbageArgs
			}
			status = ErrBadxdr
			e.Uint32(opIllegal)
			e.Uint32(status)
			done++
			break
		}
		handler, known := handlers[op]
		resultOp := op
		if op < opFirst || op > last {
			resultOp = opIllegal
		}
		e.Uint32(resultOp)
		statusAt := e.Len()
		e.Uint32(OK)
		started := time.Now()
		switch {
		case resultOp == opIllegal:
			status = ErrOpIllegal
		case !known:
			status = ErrNotsupp
		default:
			switch status = c.checkPosition(op); {
			case status != OK:
			case c.replaying && !replayable[op]:
				// Nothing is known of the client any more. It
				// comes again with a session of this instance.
				status = ErrDelay
			default:
				status = handler(c)
			}
		}
		if status == OK && d.Err() != nil {
			status = ErrBadxdr
		}
		if status == OK && c.session != nil {
			// The reply must fit what the session allows. This is
			// checked after the fact: the results that can be large
			// are those of operations that change nothing.
			if size := uint32(e.Len() + replyOverhead); size > c.session.fore.maxResponseSize {
				status = ErrRepTooBig
			} else if c.cacheReply && size > c.session.fore.maxResponseSizeCached {
				status = ErrRepTooBigToCache
			}
		}
		if status != OK {
			e.Truncate(statusAt + 4)
			if op == opSetattr {
				// SETATTR reports the attributes it set even when
				// it fails: none.
				e.Uint32(0)
			}
			if status == ErrDenied {
				// LOCK and LOCKT say who holds the lock.
				e.Raw(c.denied)
			}
			e.SetUint32(statusAt, status)
		}
		done++
		if s.cfg.Observe != nil {
			name := opNames[resultOp]
			if name == "" {
				name = "UNKNOWN"
			}
			s.cfg.Observe(name, c.detail, status, time.Since(started))
			c.detail = ""
		}
		if s.log.Enabled(ctx, slog.LevelDebug) {
			name := opNames[resultOp]
			if name == "" {
				name = fmt.Sprint(op)
			}
			if status != OK {
				name += fmt.Sprintf("=%d", status)
			}
			names = append(names, name)
		}
		if op == opSequence && status != OK && c.replayed {
			// The cached reply of a retried request replaces
			// everything.
			return c.replay, rpc.Success
		}
	}
	e.SetUint32(0, status)
	e.SetUint32(countAt, uint32(done))
	if names != nil {
		s.log.Debug("COMPOUND", "uid", c.cred.UID, "ops", names)
	}
	reply := e.Bytes()
	c.finishSlot(reply, countAt)
	if c.replaying {
		s.state.mu.Lock()
		delete(s.state.deadBusy, deadSlot{c.sessionID, c.slotID})
		s.state.mu.Unlock()
	}
	return reply, rpc.Success
}

// nobody is the user and group of requests without credentials.
const nobody = 65534

// checkPosition enforces where SEQUENCE and the operations that create and
// destroy sessions may appear in a COMPOUND.
func (c *compound) checkPosition(op uint32) uint32 {
	if c.index == 0 {
		switch op {
		case opSequence:
			return OK
		case opExchangeID, opCreateSession, opDestroySession, opBindConnToSession, opDestroyClientid:
			if c.ops > 1 {
				return ErrNotOnlyOp
			}
			return OK
		}
		return ErrOpNotInSession
	}
	switch op {
	case opSequence:
		return ErrSequencePos
	case opBindConnToSession:
		return ErrNotOnlyOp
	case opDestroySession:
		if c.index != c.ops-1 {
			return ErrNotOnlyOp
		}
	}
	if c.index == 1 {
		c.secondOp = op
	}
	return OK
}

// finishSlot records the reply in the slot of the request, for the case
// that the client sends the request again.
func (c *compound) finishSlot(reply []byte, countAt int) {
	if c.slot == nil {
		return
	}
	cached := reply
	if !c.cacheReply && c.ops > 1 {
		// The client does not need this reply again. Keep only the
		// result of SEQUENCE, followed by an error for the next
		// operation, which is what a retry gets.
		e := xdr.NewEncoder(make([]byte, 0, c.sequenceEnd+8))
		e.Raw(reply[:c.sequenceEnd])
		e.Uint32(c.secondOp)
		e.Uint32(ErrRetryUncachedRep)
		e.SetUint32(0, ErrRetryUncachedRep)
		e.SetUint32(countAt, 2)
		cached = e.Bytes()
	}
	c.state.mu.Lock()
	c.slot.reply = cached
	c.slot.busy = false
	// The lease runs from the answer: how long the server took, while S3
	// was slow, is not time in which the client kept silent.
	c.client.lastSeen = c.cfg.Now()
	c.state.mu.Unlock()
}

// status maps an error of the VFS to an NFS status.
func (c *compound) status(err error) uint32 {
	switch {
	case err == nil:
		return OK
	case errors.Is(err, vfs.ErrNotExist):
		return ErrNoent
	case errors.Is(err, vfs.ErrExist):
		return ErrExist
	case errors.Is(err, vfs.ErrNotDir):
		return ErrNotdir
	case errors.Is(err, vfs.ErrIsDir):
		return ErrIsdir
	case errors.Is(err, vfs.ErrNotEmpty):
		return ErrNotempty
	case errors.Is(err, vfs.ErrAccess):
		return ErrAccess
	case errors.Is(err, vfs.ErrPerm):
		return ErrPerm
	case errors.Is(err, vfs.ErrInvalid):
		return ErrInval
	case errors.Is(err, vfs.ErrNameTooLong):
		return ErrNametoolong
	case errors.Is(err, vfs.ErrTooManyLink):
		return ErrMlink
	case errors.Is(err, vfs.ErrFileTooBig):
		return ErrFbig
	case errors.Is(err, vfs.ErrNoSpace):
		return ErrNospc
	case errors.Is(err, vfs.ErrQuota):
		return ErrDquot
	case errors.Is(err, vfs.ErrCrossDevice):
		return ErrXdev
	case errors.Is(err, vfs.ErrReadOnly):
		return ErrRofs
	case errors.Is(err, vfs.ErrNoXattr):
		return ErrNoxattr
	case errors.Is(err, vfs.ErrXattrTooBig):
		return ErrXattr2big
	case errors.Is(err, vfs.ErrStale):
		return ErrStale
	case errors.Is(err, vfs.ErrBadHandle):
		return ErrBadhandle
	case errors.Is(err, vfs.ErrNotSymlink):
		return ErrWrongType
	case errors.Is(err, vfs.ErrBadCookie):
		return ErrBadCookie
	case errors.Is(err, vfs.ErrNoData):
		return ErrNxio
	case errors.Is(err, vfs.ErrBusy):
		return ErrDelay
	case errors.Is(err, vfs.ErrUnavailable):
		// The object store failed. The client waits and tries again,
		// as it would with a server that does not answer, instead of
		// passing an I/O error to its application.
		c.log.Warn("the object store failed, asking the client to retry", "error", err)
		return ErrDelay
	case errors.Is(err, metastore.ErrFenced):
		c.onFenced(err)
		return ErrServerfault
	case c.ctx.Err() != nil:
		// The server is shutting down or the client is gone.
		return ErrDelay
	}
	c.log.Error("operation failed", "error", err)
	return ErrIO
}

// handlers are the operations the server implements.
var handlers map[uint32]func(*compound) uint32

func init() {
	handlers = map[uint32]func(*compound) uint32{
		opExchangeID:        (*compound).opExchangeID,
		opCreateSession:     (*compound).opCreateSession,
		opDestroySession:    (*compound).opDestroySession,
		opDestroyClientid:   (*compound).opDestroyClientid,
		opBindConnToSession: (*compound).opBindConnToSession,
		opSequence:          (*compound).opSequence,
		opReclaimComplete:   (*compound).opReclaimComplete,

		opPutrootfh:     (*compound).opPutrootfh,
		opPutfh:         (*compound).opPutfh,
		opGetfh:         (*compound).opGetfh,
		opSavefh:        (*compound).opSavefh,
		opRestorefh:     (*compound).opRestorefh,
		opLookup:        (*compound).opLookup,
		opLookupp:       (*compound).opLookupp,
		opGetattr:       (*compound).opGetattr,
		opAccess:        (*compound).opAccess,
		opSecinfo:       (*compound).opSecinfo,
		opSecinfoNoName: (*compound).opSecinfoNoName,
		opOpenattr:      (*compound).opOpenattr,

		opCreate:   (*compound).opCreate,
		opRemove:   (*compound).opRemove,
		opRename:   (*compound).opRename,
		opLink:     (*compound).opLink,
		opReaddir:  (*compound).opReaddir,
		opReadlink: (*compound).opReadlink,
		opSetattr:  (*compound).opSetattr,

		opOpen:          (*compound).opOpen,
		opOpenDowngrade: (*compound).opOpenDowngrade,
		opClose:         (*compound).opClose,
		opRead:          (*compound).opRead,
		opWrite:         (*compound).opWrite,
		opCommit:        (*compound).opCommit,
		opAllocate:      (*compound).opAllocate,
		opCopy:          (*compound).opCopy,
		opClone:         (*compound).opClone,
		opGetxattr:      (*compound).opGetxattr,
		opSetxattr:      (*compound).opSetxattr,
		opListxattrs:    (*compound).opListxattrs,
		opRemovexattr:   (*compound).opRemovexattr,
		opDeallocate:    (*compound).opDeallocate,
		opReadPlus:      (*compound).opReadPlus,
		opSeek:          (*compound).opSeek,

		opVerify:      (*compound).opVerify,
		opNverify:     (*compound).opNverify,
		opTestStateid: (*compound).opTestStateid,
		opFreeStateid: (*compound).opFreeStateid,

		opLock:  (*compound).opLock,
		opLockt: (*compound).opLockt,
		opLocku: (*compound).opLocku,
	}
}
