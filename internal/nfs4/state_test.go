package nfs4

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/objstore"
	"github.com/fujiwara/nfs4s3/internal/xdr"
)

// fakeClock is a clock that tests move by hand.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Unix(1_800_000_000, 0)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func reclaimComplete() op {
	return op{num: opReclaimComplete, args: func(e *xdr.Encoder) { e.Bool(false) }}
}

func testStateid(ids []stateid, statuses *[]uint32) op {
	return op{num: opTestStateid,
		args: func(e *xdr.Encoder) {
			e.Uint32(uint32(len(ids)))
			for _, id := range ids {
				encodeStateid(e, id)
			}
		},
		res: func(d *xdr.Decoder) {
			for range d.Count(4) {
				*statuses = append(*statuses, d.Uint32())
			}
		},
	}
}

func freeStateid(id stateid) op {
	return op{num: opFreeStateid, args: func(e *xdr.Encoder) { encodeStateid(e, id) }}
}

// verifyOp is VERIFY or NVERIFY of the size and the type of a file.
func verifyOp(num uint32, typ uint32, size uint64) op {
	return op{num: num, args: func(e *xdr.Encoder) {
		encodeBitmap(e, newBitmap(attrType, attrSize))
		v := xdr.NewEncoder(nil)
		v.Uint32(typ)
		v.Uint64(size)
		e.Opaque(v.Bytes())
	}}
}

// createFile creates a file in the root and returns its handle and the
// stateid of the open.
func (c *testClient) createFile(name string, access, deny uint32) ([]byte, stateid) {
	c.t.Helper()
	var res openResult
	var fh []byte
	c.ok(putrootfh(), open(openArgs{access: access, deny: deny, create: true, createMode: createUnchecked, name: name, attrs: modeAttr(0o666)}, &res), getfh(&fh))
	return fh, res.stateid
}

func TestShareReservations(t *testing.T) {
	s := newTestServer(t)
	c1 := s.connect(t, alice)
	c2 := s.connect(t, bob)
	fh, id1 := c1.createFile("f", shareAccessBoth, shareDenyWrite)
	data := pattern(1000, 1)
	var w writeResult
	c1.ok(putfh(fh), write(id1, 0, fileSync4, data, &w))

	// Nobody else may open the file for writing: not another client,
	// and not another owner of the same client.
	var res openResult
	forWrite := openArgs{access: shareAccessWrite, name: "f"}
	c2.fail(ErrShareDenied, putrootfh(), open(forWrite, &res))
	forWrite.owner = "another owner"
	c1.fail(ErrShareDenied, putrootfh(), open(forWrite, &res))
	// Nor deny what the open has.
	c2.fail(ErrShareDenied, putrootfh(), open(openArgs{access: shareAccessRead, deny: shareDenyRead, name: "f"}, &res))
	// A denied open that asks for truncation leaves the file alone.
	c2.fail(ErrShareDenied, putrootfh(), open(openArgs{access: shareAccessWrite, create: true, createMode: createUnchecked, name: "f", attrs: setAttrs{size: new(uint64(0))}}, &res))
	var a attrs
	c1.ok(putfh(fh), c1.getattr(&a))
	if a.size != 1000 {
		t.Errorf("size after a denied truncating open = %d", a.size)
	}

	// Reading is allowed, with an open and without.
	var res2 openResult
	c2.ok(putrootfh(), open(openArgs{access: shareAccessRead, name: "f"}, &res2))
	var got []byte
	var eof bool
	c2.ok(putfh(fh), read(res2.stateid, 0, 4096, &got, &eof))
	c2.ok(putfh(fh), read(anonymousStateid, 0, 4096, &got, &eof))
	if !bytes.Equal(got, data) {
		t.Errorf("read %d bytes", len(got))
	}
	// Writing without an open is not.
	c2.fail(ErrLocked, putfh(fh), write(anonymousStateid, 0, fileSync4, []byte("x"), &w))
	c2.fail(ErrLocked, putfh(fh), setattr(anonymousStateid, setAttrs{size: new(uint64(0))}))
	// The owner of the reservation is not bound by it, and may add to
	// its own open.
	c1.ok(putfh(fh), write(id1, 0, fileSync4, data, &w))
	c1.ok(putrootfh(), open(openArgs{access: shareAccessWrite, name: "f"}, &res))
	if res.stateid.other != id1.other || res.stateid.seqid != id1.seqid+1 {
		t.Errorf("second open by the owner: %+v after %+v", res.stateid, id1)
	}

	// The reservation of the reader binds the first client in turn.
	c2.ok(putfh(fh), closeOp(res2.stateid))
	c2.ok(putrootfh(), open(openArgs{access: shareAccessRead, deny: shareDenyNone, name: "f", owner: "o2"}, &res2))
	c1.fail(ErrShareDenied, putrootfh(), open(openArgs{access: shareAccessRead, deny: shareDenyRead, name: "f", owner: "o3"}, &res))

	// With the open closed, the file is free.
	c1.ok(putfh(fh), closeOp(res.stateid))
	c2.ok(putfh(fh), closeOp(res2.stateid))
	c2.ok(putrootfh(), open(openArgs{access: shareAccessWrite, deny: shareDenyBoth, name: "f"}, &res))
	c2.ok(putfh(fh), write(res.stateid, 0, fileSync4, []byte("x"), &w))
	c1.fail(ErrLocked, putfh(fh), read(anonymousStateid, 0, 10, &got, &eof))
}

func TestOpenDowngradeToSeenValues(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	_, id := c.createFile("f", shareAccessRead, shareDenyNone)
	var res openResult
	c.ok(putrootfh(), open(openArgs{access: shareAccessBoth, name: "f"}, &res))
	// The owner never opened the file for writing alone.
	var got stateid
	c.fail(ErrInval, putrootfh(), lookup("f"), openDowngrade(res.stateid, shareAccessWrite, &got))
	c.ok(putrootfh(), lookup("f"), openDowngrade(res.stateid, shareAccessRead, &got))
	if got.other != id.other || got.seqid != res.stateid.seqid+1 {
		t.Errorf("stateid after the downgrade: %+v", got)
	}
	// Now another client may deny writing.
	c2 := s.connect(t, bob)
	c2.ok(putrootfh(), open(openArgs{access: shareAccessRead, deny: shareDenyWrite, name: "f"}, &res))
}

func TestLeaseExpiry(t *testing.T) {
	clock := newFakeClock()
	s := startTestServer(t, newTestFS(t), Config{Now: clock.Now, LeaseTime: time.Hour})
	c1 := s.connect(t, alice)
	c2 := s.connect(t, bob)
	fh, id1 := c1.createFile("f", shareAccessBoth, shareDenyBoth)
	gone, idGone := c1.createFile("gone", shareAccessBoth, shareDenyNone)
	var w writeResult
	c1.ok(putfh(gone), write(idGone, 0, fileSync4, pattern(5000, 1), &w))
	c1.ok(putrootfh(), remove("gone", nil))
	var res openResult
	c2.fail(ErrShareDenied, putrootfh(), open(openArgs{access: shareAccessRead, name: "f"}, &res))

	// Requests keep a client alive.
	for range 3 {
		clock.advance(40 * time.Minute)
		c1.ok(putrootfh())
		c2.ok(putrootfh())
		s.srv.expireClients()
	}
	c2.fail(ErrShareDenied, putrootfh(), open(openArgs{access: shareAccessRead, name: "f"}, &res))
	var a attrs
	c1.ok(putfh(gone), c1.getattr(&a))
	if a.nlink != 0 || a.size != 5000 {
		t.Errorf("removed open file: nlink %d, size %d", a.nlink, a.size)
	}

	// A silent client loses its session, its opens, and the files that
	// only its opens kept.
	clock.advance(61 * time.Minute)
	c2.ok(putrootfh())
	s.srv.expireClients()
	c1.seq++
	if r := c1.raw(1, c1.sequence(c1.seq, 0), putrootfh()); r.status != ErrBadsession {
		t.Errorf("request of an expired client: status %d", r.status)
	}
	c2.ok(putrootfh(), open(openArgs{access: shareAccessRead, name: "f"}, &res))
	var got []byte
	var eof bool
	c2.fail(ErrBadStateid, putfh(fh), read(id1, 0, 10, &got, &eof))
	c2.fail(ErrStale, putfh(gone), c2.getattr(&a))

	// So does a client that never confirmed its client ID.
	c3 := s.dial(t, alice)
	var clientID uint64
	var seq, flags uint32
	if r := c3.raw(1, c3.exchangeID("unconfirmed", verifier{1}, 0, &clientID, &seq, &flags)); r.status != OK {
		t.Fatalf("EXCHANGE_ID: status %d", r.status)
	}
	clock.advance(61 * time.Minute)
	s.srv.expireClients()
	var sid sessionID
	var fore channelAttrs
	if r := c3.raw(1, createSession(clientID, seq, defaultFore, &sid, &fore)); r.status != ErrStaleClientid {
		t.Errorf("CREATE_SESSION for an expired client ID: status %d", r.status)
	}
}

func TestRemoveOpenFile(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	fh, id := c.createFile("f", shareAccessBoth, shareDenyNone)
	data := pattern(100_000, 1)
	var w writeResult
	c.ok(putfh(fh), write(id, 0, unstable4, data, &w))

	// A second open by another client, and the file is removed.
	c2 := s.connect(t, bob)
	var res2 openResult
	c2.ok(putrootfh(), open(openArgs{access: shareAccessRead, name: "f"}, &res2))
	c.ok(putrootfh(), remove("f", nil))
	c.fail(ErrNoent, putrootfh(), lookup("f"))

	// Both go on using it.
	var a attrs
	var got []byte
	var eof bool
	c.ok(putfh(fh), write(id, 100_000, unstable4, data[:10], &w), c.getattr(&a))
	if a.nlink != 0 || a.size != 100_010 {
		t.Errorf("removed open file: nlink %d, size %d", a.nlink, a.size)
	}
	c2.ok(putfh(fh), read(res2.stateid, 0, 1<<20, &got, &eof))
	if !bytes.Equal(got, append(data[:100_000:100_000], data[:10]...)) {
		t.Errorf("read %d bytes of the removed file", len(got))
	}
	var v verifier
	c.ok(putfh(fh), commit(&v))
	// The name can be used for a new file meanwhile.
	fhNew, idNew := c.createFile("f", shareAccessBoth, shareDenyNone)
	if bytes.Equal(fhNew, fh) {
		t.Error("the new file has the handle of the removed one")
	}
	c.ok(putfh(fhNew), closeOp(idNew))

	// It is gone when the last open is.
	c.ok(putfh(fh), closeOp(id))
	c2.ok(putfh(fh), read(res2.stateid, 0, 10, &got, &eof))
	c2.ok(putfh(fh), closeOp(res2.stateid))
	c2.fail(ErrStale, putfh(fh), c2.getattr(&a))
	c.fail(ErrStale, putfh(fh), c.getattr(&a))

	// A file replaced by a rename while open is kept as well.
	fh, id = c.createFile("target", shareAccessBoth, shareDenyNone)
	c.ok(putfh(fh), write(id, 0, fileSync4, data[:100], &w))
	c.ok(putrootfh(), open(openArgs{access: shareAccessWrite, create: true, createMode: createUnchecked, name: "source", attrs: modeAttr(0o644)}, &res2))
	c.ok(putrootfh(), savefh(), rename("source", "target"))
	c.ok(putfh(fh), read(id, 0, 1000, &got, &eof))
	if !bytes.Equal(got, data[:100]) {
		t.Errorf("read %d bytes of the replaced file", len(got))
	}
	c.ok(putfh(fh), closeOp(id))
	c.fail(ErrStale, putfh(fh), c.getattr(&a))
}

func TestStateidOperations(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	fh, id := c.createFile("f", shareAccessBoth, shareDenyNone)

	old := id
	old.seqid += 5
	unknown := id
	unknown.other[11] ^= 1
	var statuses []uint32
	c.ok(testStateid([]stateid{id, old, unknown, anonymousStateid}, &statuses))
	if want := []uint32{OK, ErrBadStateid, ErrBadStateid, ErrBadStateid}; len(statuses) != 4 ||
		statuses[0] != want[0] || statuses[1] == OK || statuses[2] != want[2] || statuses[3] != want[3] {
		t.Errorf("TEST_STATEID = %v", statuses)
	}
	// Another client does not see the stateid as its own.
	c2 := s.connect(t, bob)
	statuses = nil
	c2.ok(testStateid([]stateid{id}, &statuses))
	if len(statuses) != 1 || statuses[0] != ErrBadStateid {
		t.Errorf("TEST_STATEID by another client = %v", statuses)
	}

	// The stateid of an open cannot be freed.
	c.fail(ErrLocksHeld, freeStateid(id))
	c.fail(ErrBadStateid, freeStateid(unknown))

	// The current stateid belongs to the current filehandle: it goes
	// when that changes, and comes back with RESTOREFH.
	var res openResult
	c.fail(ErrBadStateid, putrootfh(), open(openArgs{access: shareAccessRead, name: "f"}, &res), putrootfh(), lookup("f"), closeOp(currentStateid))
	c.ok(putrootfh(), open(openArgs{access: shareAccessRead, name: "f"}, &res), savefh(), putrootfh(), restorefh(), closeOp(currentStateid))
	statuses = nil
	c.ok(testStateid([]stateid{id, res.stateid}, &statuses))
	if len(statuses) != 2 || statuses[0] == OK || statuses[1] == OK {
		t.Errorf("TEST_STATEID after CLOSE = %v", statuses)
	}
	c.fail(ErrBadStateid, putfh(fh), closeOp(res.stateid))
}

func TestReclaimComplete(t *testing.T) {
	s := newTestServer(t)
	c := s.dial(t, alice)
	var seq, flags uint32
	if r := c.raw(1, c.exchangeID("client", verifier{1}, 0, &c.clientID, &seq, &flags)); r.status != OK {
		t.Fatalf("EXCHANGE_ID: status %d", r.status)
	}
	var fore channelAttrs
	if r := c.raw(1, createSession(c.clientID, seq, defaultFore, &c.session, &fore)); r.status != OK {
		t.Fatalf("CREATE_SESSION: status %d", r.status)
	}
	// Until the client says that it has nothing more to reclaim, it
	// cannot open files.
	var res openResult
	create := openArgs{access: shareAccessBoth, create: true, createMode: createUnchecked, name: "f", attrs: modeAttr(0o644)}
	c.fail(ErrGrace, putrootfh(), open(create, &res))
	c.fail(ErrNoent, putrootfh(), lookup("f"))
	c.fail(ErrNoGrace, putrootfh(), open(openArgs{access: shareAccessRead, claim: claimPrevious}, &res))
	// Saying so for one file system is not the same.
	oneFS := op{num: opReclaimComplete, args: func(e *xdr.Encoder) { e.Bool(true) }}
	c.fail(ErrNofilehandle, oneFS)
	c.ok(putrootfh(), oneFS)
	c.fail(ErrGrace, putrootfh(), open(create, &res))
	c.ok(reclaimComplete())
	c.ok(putrootfh(), open(create, &res))
	c.fail(ErrCompleteAlready, reclaimComplete())
}

func TestClientPrincipal(t *testing.T) {
	s := newTestServer(t)
	c1 := s.dial(t, alice)
	c1.newSession("shared owner", verifier{1})
	c1.createFile("f", shareAccessBoth, shareDenyNone)

	// Another principal cannot take over an owner that holds state, nor
	// update its record.
	c2 := s.dial(t, bob)
	var clientID uint64
	var seq, flags uint32
	if r := c2.raw(1, c2.exchangeID("shared owner", verifier{2}, 0, &clientID, &seq, &flags)); r.status != ErrClidInuse {
		t.Errorf("EXCHANGE_ID by another principal: status %d", r.status)
	}
	if r := c2.raw(1, c2.exchangeID("shared owner", verifier{1}, exchgidFlagUpdConfirmedRecA, &clientID, &seq, &flags)); r.status != ErrPerm {
		t.Errorf("update by another principal: status %d", r.status)
	}
	c1.ok(putrootfh())

	// Nor confirm a client ID that someone else asked for.
	c3 := s.dial(t, alice)
	if r := c3.raw(1, c3.exchangeID("new owner", verifier{1}, 0, &clientID, &seq, &flags)); r.status != OK {
		t.Fatalf("EXCHANGE_ID: status %d", r.status)
	}
	var sid sessionID
	var fore channelAttrs
	if r := c2.raw(1, createSession(clientID, seq, defaultFore, &sid, &fore)); r.status != ErrClidInuse {
		t.Errorf("CREATE_SESSION by another principal: status %d", r.status)
	}
	if r := c3.raw(1, createSession(clientID, seq, defaultFore, &sid, &fore)); r.status != OK {
		t.Errorf("CREATE_SESSION: status %d", r.status)
	}

	// An owner without state goes to whoever asks.
	c4 := s.dial(t, alice)
	c4.newSession("idle owner", verifier{1})
	if r := c4.raw(1, op{num: opDestroySession, args: func(e *xdr.Encoder) { e.Fixed(c4.session[:]) }}); r.status != OK {
		t.Fatalf("DESTROY_SESSION: status %d", r.status)
	}
	old := c4.clientID
	if r := c2.raw(1, c2.exchangeID("idle owner", verifier{2}, 0, &clientID, &seq, &flags)); r.status != OK || clientID == old {
		t.Errorf("EXCHANGE_ID for an idle owner: status %d, client ID %x after %x", r.status, clientID, old)
	}
	if r := c4.raw(1, createSession(old, 2, defaultFore, &sid, &fore)); r.status != ErrStaleClientid {
		t.Errorf("CREATE_SESSION with the replaced client ID: status %d", r.status)
	}
}

func TestSessionLimits(t *testing.T) {
	s := newTestServer(t)
	c := s.dial(t, alice)
	var seq, flags uint32
	if r := c.raw(1, c.exchangeID("client", verifier{1}, 0, &c.clientID, &seq, &flags)); r.status != OK {
		t.Fatalf("EXCHANGE_ID: status %d", r.status)
	}
	var sid sessionID
	var fore channelAttrs
	tiny := channelAttrs{maxRequestSize: 20, maxResponseSize: 8192, maxResponseSizeCached: 8192, maxOperations: 8, maxRequests: 8}
	for name, try := range map[string]struct {
		flags      uint32
		fore, back channelAttrs
		want       uint32
	}{
		"unknown flags":   {0xf, defaultFore, defaultBack, ErrInval},
		"small requests":  {0, tiny, defaultBack, ErrToosmall},
		"small callbacks": {0, defaultFore, tiny, ErrToosmall},
	} {
		if r := c.raw(1, createSessionWith(c.clientID, seq, try.flags, try.fore, try.back, &sid, &fore)); r.status != try.want {
			t.Errorf("CREATE_SESSION with %s: status %d, want %d", name, r.status, try.want)
		}
	}
	// A failed CREATE_SESSION does not use up the sequence number.
	small := channelAttrs{maxRequestSize: 512, maxResponseSize: 400, maxResponseSizeCached: 150, maxOperations: 8, maxRequests: 8}
	if r := c.raw(1, createSessionWith(c.clientID, seq, 0, small, defaultBack, &c.session, &fore)); r.status != OK {
		t.Fatalf("CREATE_SESSION: status %d", r.status)
	}
	if fore.maxRequestSize != 512 || fore.maxResponseSize != 400 || fore.maxResponseSizeCached != 150 {
		t.Errorf("negotiated %+v", fore)
	}
	c.seq = 0
	c.ok(reclaimComplete())

	// A request that is too big fails in SEQUENCE, and does not use the
	// slot.
	if r := c.raw(1, c.sequence(c.seq+1, 0), putrootfh(), lookup(strings.Repeat("12345", 100))); r.status != ErrReqTooBig || len(r.statuses) != 1 {
		t.Errorf("request over the limit: %+v", r)
	}
	c.fail(ErrNoent, putrootfh(), lookup("nothing"))

	var a attrs
	c.cache = false
	c.ok(putrootfh(), c.getattr(&a))
	c.fail(ErrRepTooBig, putrootfh(), c.getattr(&a), c.getattr(&a), c.getattr(&a), c.getattr(&a))
	c.cache = true
	c.fail(ErrRepTooBigToCache, putrootfh(), c.getattr(&a))
	c.ok(putrootfh())
}

func TestVerify(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	fh, id := c.createFile("f", shareAccessBoth, shareDenyNone)
	var w writeResult
	c.ok(putfh(fh), write(id, 0, fileSync4, pattern(10, 1), &w))

	var a attrs
	c.ok(putfh(fh), verifyOp(opVerify, nf4Reg, 10), c.getattr(&a))
	c.fail(ErrNotSame, putfh(fh), verifyOp(opVerify, nf4Reg, 11), c.getattr(&a))
	c.fail(ErrNotSame, putfh(fh), verifyOp(opVerify, nf4Dir, 10))
	c.ok(putfh(fh), verifyOp(opNverify, nf4Reg, 11), c.getattr(&a))
	c.fail(ErrSame, putfh(fh), verifyOp(opNverify, nf4Reg, 10), c.getattr(&a))
	c.fail(ErrNofilehandle, verifyOp(opVerify, nf4Reg, 10))

	bad := func(num uint32, bits ...int) op {
		return op{num: num, args: func(e *xdr.Encoder) { encodeBitmap(e, newBitmap(bits...)); e.Opaque(nil) }}
	}
	c.fail(ErrInval, putfh(fh), bad(opVerify, attrRdattrError))
	c.fail(ErrInval, putfh(fh), bad(opNverify, attrTimeModifySet))
	c.fail(ErrAttrnotsupp, putfh(fh), bad(opVerify, 70))
	// Attributes that do not decode as sent are not the same.
	c.fail(ErrNotSame, putfh(fh), bad(opVerify, attrSize))
}

// The lease of a client runs from the answer to its last request, not
// from when the request came: a request that the object store kept
// waiting for longer than the lease must not cost the client its state.
func TestLeaseRunsFromTheAnswer(t *testing.T) {
	clock := newFakeClock()
	stores := newTestStores(t)
	s := startTestServer(t, stores.open(t), Config{Now: clock.Now, LeaseTime: time.Hour})
	c := s.connect(t, alice)
	fh, id := c.createFile("f", shareAccessBoth, shareDenyNone)

	// The upload of the write takes two hours.
	var once sync.Once
	stores.objs.SetHook(func(op objstore.Op, _ string) error {
		if op == objstore.OpPut {
			once.Do(func() { clock.advance(2 * time.Hour) })
		}
		return nil
	})
	var w writeResult
	c.ok(putfh(fh), write(id, 0, fileSync4, pattern(100_000, 1), &w))
	stores.objs.SetHook(nil)

	s.srv.expireClients()
	c.ok(putfh(fh), write(id, 0, fileSync4, pattern(10, 2), &w))

	// From then on the lease runs as usual.
	clock.advance(61 * time.Minute)
	s.srv.expireClients()
	if res := c.raw(1, c.sequence(c.seq+1, 0), putrootfh()); res.status != ErrBadsession {
		t.Errorf("a request after the lease ran out: status %d", res.status)
	}
}
