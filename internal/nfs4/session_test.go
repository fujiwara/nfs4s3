package nfs4

import (
	"bytes"
	"errors"
	"testing"

	"github.com/fujiwara/nfs4s3/internal/rpc"
	"github.com/fujiwara/nfs4s3/internal/xdr"
)

func TestNullAndUnknownProcedure(t *testing.T) {
	s := newTestServer(t)
	c := s.dial(t, alice)
	if res, err := c.rpc.Call(procNull, nil); err != nil || len(res) != 0 {
		t.Errorf("NULL = %v, %v", res, err)
	}
	var callErr *rpc.CallError
	if _, err := c.rpc.Call(2, nil); !errors.As(err, &callErr) || callErr.Stat != uint32(rpc.ProcUnavail) {
		t.Errorf("procedure 2: %v", err)
	}
	if _, err := c.rpc.Call(procCompound, []byte{0, 0}); !errors.As(err, &callErr) || callErr.Stat != uint32(rpc.GarbageArgs) {
		t.Errorf("truncated COMPOUND: %v", err)
	}
}

func TestMinorVersion(t *testing.T) {
	s := newTestServer(t)
	c := s.dial(t, alice)
	for _, minor := range []uint32{0, 3} {
		r := c.raw(minor, putrootfh())
		if r.status != ErrMinorVersMismatch || len(r.statuses) != 0 {
			t.Errorf("minor version %d: status %d with %d results", minor, r.status, len(r.statuses))
		}
	}
	// The operations of 4.2 are illegal in 4.1, and those of 4.2 that the
	// server does not have are not supported.
	c = s.connect(t, alice)
	c.fail(ErrOpIllegal, putrootfh(), op{num: opSeek})
	c.fail(ErrOpIllegal, putrootfh(), op{num: opLast42 + 1})
	c.minor = 2
	c.ok(putrootfh())
	c.fail(ErrNotsupp, putrootfh(), op{num: 61}) // COPY_NOTIFY
	c.fail(ErrOpIllegal, putrootfh(), op{num: opLast42 + 1})
}

func TestOperationsOutsideSession(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	if r := c.raw(1, putrootfh()); r.status != ErrOpNotInSession {
		t.Errorf("PUTROOTFH without SEQUENCE: %d", r.status)
	}
	if r := c.raw(1); r.status != OK || len(r.statuses) != 0 {
		t.Errorf("empty COMPOUND: %+v", r)
	}
	var id uint64
	var seq, flags uint32
	if r := c.raw(1, c.exchangeID("x", verifier{}, 0, &id, &seq, &flags), putrootfh()); r.status != ErrNotOnlyOp {
		t.Errorf("EXCHANGE_ID with another operation: %d", r.status)
	}
	c.fail(ErrSequencePos, putrootfh(), c.sequence(1, 0))
	// EXCHANGE_ID may also be sent inside a session.
	c.ok(c.exchangeID("y", verifier{}, 0, &id, &seq, &flags))
}

func TestIllegalAndUnsupportedOperations(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	for _, num := range []uint32{0, 2, 59, 10044, 99999} {
		r := c.run(putrootfh(), op{num: num})
		if r.status != ErrOpIllegal || r.ops[2] != opIllegal {
			t.Errorf("operation %d: status %d as operation %d", num, r.status, r.ops[2])
		}
	}
	// DELEGRETURN, SETCLIENTID, LAYOUTGET.
	for _, num := range []uint32{8, 35, 50} {
		r := c.run(putrootfh(), op{num: num})
		if r.status != ErrNotsupp || r.ops[2] != num {
			t.Errorf("operation %d: status %d as operation %d", num, r.status, r.ops[2])
		}
	}
	// A request that ends where an operation should start.
	e := xdr.NewEncoder(nil)
	e.String("tag")
	e.Uint32(1)
	e.Uint32(3)
	c.seq++
	e.Uint32(opSequence)
	c.sequence(c.seq, 0).args(e)
	e.Uint32(opPutrootfh)
	r := c.send(e.Bytes(), []op{c.sequence(c.seq, 0), putrootfh(), {num: opIllegal}})
	if r.status != ErrBadxdr || len(r.statuses) != 3 {
		t.Errorf("truncated request: %+v", r)
	}
	// Truncated arguments.
	c.fail(ErrBadxdr, putrootfh(), op{num: opLookup})
	c.fail(ErrBadxdr, putrootfh(), op{num: opGetattr, args: func(e *xdr.Encoder) { e.Uint32(1000) }})
}

func TestExchangeID(t *testing.T) {
	s := newTestServer(t)
	c := s.dial(t, alice)
	var id1, id2 uint64
	var seq, flags uint32
	exchange := func(owner string, v verifier, reqFlags uint32, id *uint64) uint32 {
		t.Helper()
		return c.raw(1, c.exchangeID(owner, v, reqFlags, id, &seq, &flags)).status
	}
	if st := exchange("owner", verifier{1}, 0, &id1); st != OK {
		t.Fatalf("EXCHANGE_ID: %d", st)
	}
	if flags != exchgidFlagUseNonPNFS || seq != 1 || id1 == 0 {
		t.Errorf("new client: id %#x, sequence %d, flags %#x", id1, seq, flags)
	}
	// Again before confirming: the unconfirmed record is replaced.
	if st := exchange("owner", verifier{1}, 0, &id2); st != OK || id2 == id1 {
		t.Errorf("second EXCHANGE_ID: status %d, id %#x (first %#x)", st, id2, id1)
	}
	var session sessionID
	var fore channelAttrs
	if r := c.raw(1, createSession(id1, 1, defaultFore, &session, &fore)); r.status != ErrStaleClientid {
		t.Errorf("CREATE_SESSION for the replaced client ID: %d", r.status)
	}
	// An update of a client ID that is not confirmed.
	var id3 uint64
	if st := exchange("owner", verifier{1}, exchgidFlagUpdConfirmedRecA, &id3); st != ErrNoent {
		t.Errorf("update of an unconfirmed client: %d", st)
	}
	if r := c.raw(1, createSession(id2, 1, defaultFore, &session, &fore)); r.status != OK {
		t.Fatalf("CREATE_SESSION: %d", r.status)
	}
	// The limits are the smaller of what the client and the server offer.
	want := channelAttrs{maxRequestSize: 1<<20 + requestOverhead, maxResponseSize: 1<<20 + requestOverhead, maxResponseSizeCached: 1<<20 + requestOverhead, maxOperations: 16, maxRequests: 8}
	if fore.maxRequestSize != want.maxRequestSize || fore.maxResponseSize != want.maxResponseSize ||
		fore.maxResponseSizeCached != want.maxResponseSizeCached || fore.maxOperations != want.maxOperations || fore.maxRequests != want.maxRequests {
		t.Errorf("fore channel = %+v, want %+v", fore, want)
	}

	// The same owner and verifier get the confirmed client ID back.
	if st := exchange("owner", verifier{1}, 0, &id3); st != OK || id3 != id2 || flags&exchgidFlagConfirmedR == 0 {
		t.Errorf("EXCHANGE_ID of a confirmed client: status %d, id %#x, flags %#x", st, id3, flags)
	}
	if st := exchange("owner", verifier{1}, exchgidFlagUpdConfirmedRecA, &id3); st != OK || id3 != id2 {
		t.Errorf("update: status %d, id %#x", st, id3)
	}
	if st := exchange("owner", verifier{2}, exchgidFlagUpdConfirmedRecA, &id3); st != ErrNotSame {
		t.Errorf("update with another verifier: %d", st)
	}
	if st := exchange("", verifier{1}, 0, &id3); st != ErrInval {
		t.Errorf("empty owner: %d", st)
	}
	if st := exchange("owner", verifier{1}, 0x8000, &id3); st != ErrInval {
		t.Errorf("unknown flag: %d", st)
	}

	// A retry of CREATE_SESSION gets the same session; other sequence
	// IDs are refused.
	var again sessionID
	if r := c.raw(1, createSession(id2, 1, defaultFore, &again, &fore)); r.status != OK || again != session {
		t.Errorf("retry of CREATE_SESSION: status %d, session %x, want %x", r.status, again, session)
	}
	if r := c.raw(1, createSession(id2, 5, defaultFore, &again, &fore)); r.status != ErrSeqMisordered {
		t.Errorf("CREATE_SESSION with a wrong sequence ID: %d", r.status)
	}
	var second sessionID
	if r := c.raw(1, createSession(id2, 2, defaultFore, &second, &fore)); r.status != OK || second == session {
		t.Errorf("second session: status %d, %x", r.status, second)
	}
	if r := c.raw(1, createSession(id2, 3, channelAttrs{}, &again, &fore)); r.status != ErrToosmall {
		t.Errorf("CREATE_SESSION without slots: %d", r.status)
	}

	// The client restarts: a new verifier gets a new client ID, and the
	// old one lives until the new one is confirmed.
	c.session = session
	c.ok(putrootfh())
	var id4 uint64
	if st := exchange("owner", verifier{2}, 0, &id4); st != OK || id4 == id2 || flags&exchgidFlagConfirmedR != 0 {
		t.Errorf("EXCHANGE_ID after a restart: status %d, id %#x, flags %#x", st, id4, flags)
	}
	c.ok(putrootfh())
	var restarted sessionID
	if r := c.raw(1, createSession(id4, 1, defaultFore, &restarted, &fore)); r.status != OK {
		t.Fatalf("CREATE_SESSION after a restart: %d", r.status)
	}
	c.seq++
	if r := c.raw(1, c.sequence(c.seq, 0)); r.status != ErrBadsession {
		t.Errorf("session of the old client: %d", r.status)
	}
	if r := c.raw(1, createSession(id2, 4, defaultFore, &again, &fore)); r.status != ErrStaleClientid {
		t.Errorf("CREATE_SESSION for the old client: %d", r.status)
	}
}

func destroySession(id sessionID) op {
	return op{num: opDestroySession, args: func(e *xdr.Encoder) { e.Fixed(id[:]) }}
}

func destroyClientid(id uint64) op {
	return op{num: opDestroyClientid, args: func(e *xdr.Encoder) { e.Uint64(id) }}
}

func TestDestroy(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	if r := c.raw(1, destroyClientid(c.clientID)); r.status != ErrClientidBusy {
		t.Errorf("DESTROY_CLIENTID with a session: %d", r.status)
	}
	// As the last operation of a request of the session itself.
	c.fail(ErrNotOnlyOp, destroySession(c.session), putrootfh())
	c.ok(putrootfh(), destroySession(c.session))
	c.seq++
	if r := c.raw(1, c.sequence(c.seq, 0)); r.status != ErrBadsession {
		t.Errorf("SEQUENCE on a destroyed session: %d", r.status)
	}
	if r := c.raw(1, destroySession(c.session)); r.status != ErrBadsession {
		t.Errorf("DESTROY_SESSION twice: %d", r.status)
	}
	if r := c.raw(1, destroyClientid(c.clientID)); r.status != OK {
		t.Errorf("DESTROY_CLIENTID: %d", r.status)
	}
	if r := c.raw(1, destroyClientid(c.clientID)); r.status != ErrStaleClientid {
		t.Errorf("DESTROY_CLIENTID twice: %d", r.status)
	}
	s.srv.state.mu.Lock()
	defer s.srv.state.mu.Unlock()
	if n := len(s.srv.state.clients) + len(s.srv.state.sessions) + len(s.srv.state.confirmed); n != 0 {
		t.Errorf("%d records left after destroying everything", n)
	}
}

func TestBindConnToSession(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	bind := func(id sessionID, dir uint32, got *uint32) op {
		return op{num: opBindConnToSession,
			args: func(e *xdr.Encoder) { e.Fixed(id[:]); e.Uint32(dir); e.Bool(false) },
			res:  func(d *xdr.Decoder) { decodeSessionID(d); *got = d.Uint32(); d.Bool() },
		}
	}
	// A second connection binds itself and then uses the session.
	c2 := s.dial(t, alice)
	var dir uint32
	if r := c2.raw(1, bind(c.session, cdfc4ForeOrBoth, &dir)); r.status != OK || dir != cdfs4Both {
		t.Errorf("BIND_CONN_TO_SESSION: status %d, direction %d", r.status, dir)
	}
	if r := c2.raw(1, bind(c.session, cdfc4Fore, &dir)); r.status != OK || dir != cdfs4Fore {
		t.Errorf("BIND_CONN_TO_SESSION (fore): status %d, direction %d", r.status, dir)
	}
	if r := c2.raw(1, bind(sessionID{9}, cdfc4Fore, &dir)); r.status != ErrBadsession {
		t.Errorf("BIND_CONN_TO_SESSION to an unknown session: %d", r.status)
	}
	c2.session, c2.seq = c.session, c.seq
	c2.ok(putrootfh())
	c.seq = c2.seq
	c.fail(ErrNotOnlyOp, bind(c.session, cdfc4Fore, &dir))
}

func TestSequence(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	seq := func(n, slot uint32, ops ...op) *result {
		t.Helper()
		return c.raw(1, append([]op{c.sequence(n, slot)}, ops...)...)
	}
	// newSession used sequence ID 1 on slot 0.
	if r := seq(3, 0); r.status != ErrSeqMisordered {
		t.Errorf("sequence ID 3 after 1: %d", r.status)
	}
	if r := seq(0, 0); r.status != ErrSeqMisordered {
		t.Errorf("sequence ID 0 after 1: %d", r.status)
	}
	if r := seq(1, 8); r.status != ErrBadslot {
		t.Errorf("slot 8 of 8: %d", r.status)
	}
	if r := seq(1, 7); r.status != OK {
		t.Errorf("first use of slot 7: %d", r.status)
	}
	c.session[0] ^= 1
	if r := seq(2, 0); r.status != ErrBadsession {
		t.Errorf("unknown session: %d", r.status)
	}
	c.session[0] ^= 1
	ops := make([]op, 16)
	for i := range ops {
		ops[i] = putrootfh()
	}
	if r := seq(2, 0, ops...); r.status != ErrTooManyOps {
		t.Errorf("17 operations with a limit of 16: %d", r.status)
	}
	// A request that fails in SEQUENCE does not use up the sequence ID.
	if r := seq(2, 0, ops[:15]...); r.status != OK {
		t.Errorf("16 operations: %d", r.status)
	}
}

func TestReplay(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	// A request that must not run twice: the retry gets the reply of
	// the first run, although the directory exists by then.
	c.ok(putrootfh(), mkdir("d", 0o755))
	first := c.lastRequest
	want := c.send(first, []op{c.sequence(c.seq, 0), putrootfh(), mkdir("d", 0o755)})
	if want.status != OK {
		t.Fatalf("retry of MKDIR: status %d", want.status)
	}
	again := c.send(first, []op{c.sequence(c.seq, 0), putrootfh(), mkdir("d", 0o755)})
	if !bytes.Equal(again.raw, want.raw) {
		t.Error("two retries got different replies")
	}
	c.fail(ErrExist, putrootfh(), mkdir("d", 0o755))
	// A failed request is replayed as well.
	failed := c.lastRequest
	if r := c.send(failed, []op{c.sequence(c.seq, 0), putrootfh(), mkdir("d", 0o755)}); r.status != ErrExist {
		t.Errorf("retry of a failed request: %d", r.status)
	}
	// The request before the last one is gone.
	if r := c.send(first, []op{c.sequence(c.seq-1, 0)}); r.status != ErrSeqMisordered {
		t.Errorf("retry of an older request: %d", r.status)
	}

	// A request whose reply the client did not ask to keep cannot be
	// retried, and is not run again either.
	c.cache = false
	c.ok(putrootfh(), mkdir("e", 0o755))
	r := c.send(c.lastRequest, []op{c.sequence(c.seq, 0), putrootfh()})
	if r.status != ErrRetryUncachedRep || len(r.statuses) != 2 || r.statuses[0] != OK {
		t.Errorf("retry of an uncached request: %+v", r)
	}
	// SEQUENCE alone is always replayed.
	c.ok()
	if r := c.send(c.lastRequest, []op{c.sequence(c.seq, 0)}); r.status != OK {
		t.Errorf("retry of a lone SEQUENCE: %d", r.status)
	}
	c.ok(putrootfh(), lookup("e"))
}

func TestCredentials(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	c.ok(putrootfh(), mkdir("private", 0o700))
	// Without credentials a request runs as nobody.
	none := s.connect(t, rpc.Cred{Flavor: rpc.AuthNone})
	none.fail(ErrAccess, putrootfh(), lookup("private"), lookup("x"))
	var a attrs
	none.ok(putrootfh(), mkdir("public", 0o755), none.getattr(&a))
	if a.owner != "65534" || a.group != "65534" {
		t.Errorf("created without credentials: owner %s:%s", a.owner, a.group)
	}
	// Root is squashed by default.
	root := s.connect(t, rpc.Cred{Flavor: rpc.AuthSys})
	root.fail(ErrAccess, putrootfh(), lookup("private"), lookup("x"))
}
