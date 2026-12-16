package nfs4

import (
	"bytes"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/xdr"
)

func TestLockRanges(t *testing.T) {
	const max = math.MaxUint64
	for _, c := range []struct {
		offset, length uint64
		want           lockRange
		status         uint32
	}{
		{0, 1, lockRange{0, 0, false}, OK},
		{10, 20, lockRange{10, 29, false}, OK},
		{10, max, lockRange{10, max, false}, OK},
		{max, 1, lockRange{max, max, false}, OK},
		{max - 9, 10, lockRange{max - 9, max, false}, OK},
		{5, 0, lockRange{}, ErrInval},
		{max, 2, lockRange{}, ErrInval},
		{2, max - 1, lockRange{2, max, false}, OK},
		{3, max - 1, lockRange{}, ErrInval},
	} {
		got, st := newLockRange(c.offset, c.length, false)
		if st != c.status || got != c.want {
			t.Errorf("newLockRange(%d, %d) = %+v, %d", c.offset, c.length, got, st)
		}
	}
	if n := (lockRange{10, 29, false}).length(); n != 20 {
		t.Errorf("length = %d", n)
	}
	if n := (lockRange{10, max, false}).length(); n != max {
		t.Errorf("length to the end = %d", n)
	}

	type rs = []lockRange
	r := func(first, last uint64) lockRange { return lockRange{first, last, false} }
	w := func(first, last uint64) lockRange { return lockRange{first, last, true} }
	for name, c := range map[string]struct {
		before rs
		change lockRange
		lock   bool
		want   rs
	}{
		"first":             {nil, r(10, 19), true, rs{r(10, 19)}},
		"apart":             {rs{r(10, 19)}, r(30, 39), true, rs{r(10, 19), r(30, 39)}},
		"before":            {rs{r(10, 19)}, r(0, 4), true, rs{r(0, 4), r(10, 19)}},
		"adjacent":          {rs{r(10, 19)}, r(20, 29), true, rs{r(10, 29)}},
		"adjacent before":   {rs{r(10, 19)}, r(0, 9), true, rs{r(0, 19)}},
		"adjacent other":    {rs{r(10, 19)}, w(20, 29), true, rs{r(10, 19), w(20, 29)}},
		"fills a gap":       {rs{r(0, 9), r(20, 29)}, r(10, 19), true, rs{r(0, 29)}},
		"overlap":           {rs{r(10, 19)}, r(15, 24), true, rs{r(10, 24)}},
		"covers":            {rs{r(10, 19), w(30, 39)}, r(0, 99), true, rs{r(0, 99)}},
		"upgrade":           {rs{r(10, 19)}, w(10, 19), true, rs{w(10, 19)}},
		"upgrade inside":    {rs{r(10, 19)}, w(13, 15), true, rs{r(10, 12), w(13, 15), r(16, 19)}},
		"downgrade a part":  {rs{w(10, 19)}, r(15, 30), true, rs{w(10, 14), r(15, 30)}},
		"to the end":        {rs{r(10, 19)}, r(15, max), true, rs{r(10, max)}},
		"after the end":     {rs{w(10, max)}, r(0, 9), true, rs{r(0, 9), w(10, max)}},
		"unlock all":        {rs{r(10, 19)}, r(0, max), false, rs{}},
		"unlock inside":     {rs{w(10, 19)}, r(13, 15), false, rs{w(10, 12), w(16, 19)}},
		"unlock a side":     {rs{w(10, 19), r(30, 39)}, r(15, 34), false, rs{w(10, 14), r(35, 39)}},
		"unlock nothing":    {rs{w(10, 19)}, r(20, 29), false, rs{w(10, 19)}},
		"unlock in the end": {rs{w(10, max)}, r(20, 29), false, rs{w(10, 19), w(30, max)}},
		"unlock the last":   {rs{w(10, max)}, r(max, max), false, rs{w(10, max-1)}},
	} {
		if got := setRange(c.before, c.change, c.lock); !slices.Equal(got, c.want) {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

// lockArgs describes a LOCK: by a new lock-owner on an open, or with the
// lock stateid of an owner.
type lockArgs struct {
	typ            uint32
	reclaim        bool
	offset, length uint64
	open           *stateid
	owner          string
	lock           stateid
}

func lock(a lockArgs, got *stateid) op {
	return op{num: opLock,
		args: func(e *xdr.Encoder) {
			e.Uint32(a.typ)
			e.Bool(a.reclaim)
			e.Uint64(a.offset)
			e.Uint64(a.length)
			e.Bool(a.open != nil)
			if a.open != nil {
				e.Uint32(0)
				encodeStateid(e, *a.open)
				e.Uint32(0)
				e.Uint64(0)
				e.String(a.owner)
			} else {
				encodeStateid(e, a.lock)
				e.Uint32(0)
			}
		},
		res: func(d *xdr.Decoder) { *got = decodeStateid(d) },
	}
}

func lockt(typ uint32, offset, length uint64, owner string) op {
	return op{num: opLockt, args: func(e *xdr.Encoder) {
		e.Uint32(typ)
		e.Uint64(offset)
		e.Uint64(length)
		e.Uint64(0)
		e.String(owner)
	}}
}

func locku(id stateid, offset, length uint64, got *stateid) op {
	return op{num: opLocku,
		args: func(e *xdr.Encoder) {
			e.Uint32(lockRead)
			e.Uint32(0)
			encodeStateid(e, id)
			e.Uint64(offset)
			e.Uint64(length)
		},
		res: func(d *xdr.Decoder) { *got = decodeStateid(d) },
	}
}

// denied sends operations of which the last must be a LOCK or LOCKT that
// is denied because of the given lock.
func (c *testClient) denied(holder *testClient, owner string, typ uint32, offset, length uint64, ops ...op) {
	c.t.Helper()
	r := c.run(ops...)
	e := xdr.NewEncoder(nil)
	e.Uint64(offset)
	e.Uint64(length)
	e.Uint32(typ)
	e.Uint64(holder.clientID)
	e.String(owner)
	if r.status != ErrDenied || !bytes.HasSuffix(r.raw, e.Bytes()) {
		c.t.Errorf("status %d from operation %d, want a lock denied by %q at %d+%d", r.status, len(r.statuses)-1, owner, offset, length)
	}
}

func TestLocks(t *testing.T) {
	clock := newFakeClock()
	s := startTestServer(t, newTestFS(t), Config{Now: clock.Now, LeaseTime: time.Hour})
	c1 := s.connect(t, alice)
	c2 := s.connect(t, bob)
	fh, open1 := c1.createFile("f", shareAccessBoth, shareDenyNone)
	var res openResult
	c2.ok(putrootfh(), open(openArgs{access: shareAccessBoth, name: "f"}, &res))
	open2 := res.stateid

	// A write lock, which nobody else can share.
	var l1 stateid
	c1.ok(putfh(fh), lock(lockArgs{typ: lockWrite, offset: 100, length: 100, open: &open1, owner: "a"}, &l1))
	if l1.seqid != 1 || l1.other == open1.other {
		t.Errorf("lock stateid %+v", l1)
	}
	var l2 stateid
	c2.denied(c1, "a", lockWrite, 100, 100, putfh(fh), lock(lockArgs{typ: lockRead, offset: 150, length: 100, open: &open2, owner: "b"}, &l2))
	c2.denied(c1, "a", lockWrite, 100, 100, putfh(fh), lock(lockArgs{typ: lockWriteW, offset: 0, length: math.MaxUint64, open: &open2, owner: "b"}, &l2))
	c2.denied(c1, "a", lockWrite, 100, 100, putfh(fh), lockt(lockRead, 199, 1, "b"))
	c2.ok(putfh(fh), lockt(lockWrite, 200, 1, "b"))
	// Another owner of the same client is someone else too; the owner
	// itself is not.
	c1.denied(c1, "a", lockWrite, 100, 100, putfh(fh), lockt(lockRead, 0, 1000, "another"))
	c1.ok(putfh(fh), lockt(lockWrite, 0, 1000, "a"))
	// A lock that was denied left no state.
	var statuses []uint32
	c2.ok(putfh(fh), lock(lockArgs{typ: lockRead, offset: 200, length: 50, open: &open2, owner: "b"}, &l2))
	if l2.seqid != 1 {
		t.Errorf("first lock stateid of the second client %+v", l2)
	}

	// The owner changes its lock with the lock stateid: a part becomes
	// a read lock, which the other client can share.
	c1.ok(putfh(fh), lock(lockArgs{typ: lockRead, offset: 150, length: 50, lock: l1}, &l1))
	if l1.seqid != 2 {
		t.Errorf("lock stateid after a second lock %+v", l1)
	}
	c2.ok(putfh(fh), lock(lockArgs{typ: lockRead, offset: 150, length: 50, lock: l2}, &l2))
	c2.denied(c1, "a", lockWrite, 100, 50, putfh(fh), lock(lockArgs{typ: lockRead, offset: 0, length: math.MaxUint64, lock: l2}, &l2))
	// Now neither can write-lock the shared part.
	c1.denied(c2, "b", lockRead, 150, 100, putfh(fh), lock(lockArgs{typ: lockWrite, offset: 199, length: 1, lock: l1}, &l1))
	// An old lock stateid, and saying "new" for a known owner.
	old := l1
	old.seqid = 1
	c1.fail(ErrOldStateid, putfh(fh), lock(lockArgs{typ: lockRead, offset: 0, length: 1, lock: old}, &l1))
	var again stateid
	c1.ok(putfh(fh), lock(lockArgs{typ: lockRead, offset: 0, length: 1, open: &open1, owner: "a"}, &again))
	if again.other != l1.other || again.seqid != 3 {
		t.Errorf("lock stateid of a known owner %+v after %+v", again, l1)
	}
	l1 = again

	// Locks do not stop I/O, and a lock stateid stands for its open.
	var w writeResult
	var got []byte
	var eof bool
	c2.ok(putfh(fh), write(open2, 100, fileSync4, []byte("data"), &w))
	c1.ok(putfh(fh), write(l1, 104, fileSync4, []byte("more"), &w), read(l1, 100, 8, &got, &eof))
	if string(got) != "datamore" {
		t.Errorf("read %q", got)
	}
	c2.fail(ErrBadStateid, putfh(fh), read(l1, 100, 8, &got, &eof))

	// Unlocking: a part, and what is not locked.
	c1.ok(putfh(fh), locku(l1, 0, 150, &l1))
	if l1.seqid != 4 {
		t.Errorf("lock stateid after LOCKU %+v", l1)
	}
	c2.ok(putfh(fh), lock(lockArgs{typ: lockWrite, offset: 0, length: 150, lock: l2}, &l2))
	c1.ok(putfh(fh), locku(l1, 5000, 10, &l1))
	c2.fail(ErrBadStateid, putfh(fh), locku(l1, 0, 10, &l1))

	// An open with locks cannot be closed, nor its lock stateid freed.
	c1.fail(ErrLocksHeld, putfh(fh), closeOp(open1))
	c1.fail(ErrLocksHeld, freeStateid(l1))
	c1.ok(testStateid([]stateid{l1, open1}, &statuses))
	if !slices.Equal(statuses, []uint32{OK, OK}) {
		t.Errorf("TEST_STATEID = %v", statuses)
	}
	c1.ok(putfh(fh), locku(l1, 0, math.MaxUint64, &l1))
	c1.ok(freeStateid(l1))
	c1.fail(ErrBadStateid, putfh(fh), locku(l1, 0, 10, &l1))
	c1.ok(putfh(fh), closeOp(open1))

	// What a lock needs.
	c1.ok(putrootfh(), open(openArgs{access: shareAccessRead, name: "f"}, &res))
	c1.fail(ErrOpenmode, putfh(fh), lock(lockArgs{typ: lockWrite, offset: 5000, length: 1, open: &res.stateid, owner: "a"}, &l1))
	c1.fail(ErrInval, putfh(fh), lock(lockArgs{typ: lockRead, offset: 5000, length: 0, open: &res.stateid, owner: "a"}, &l1))
	c1.fail(ErrInval, putfh(fh), lock(lockArgs{typ: 9, offset: 5000, length: 1, open: &res.stateid, owner: "a"}, &l1))
	c1.fail(ErrInval, putfh(fh), lock(lockArgs{typ: lockRead, offset: math.MaxUint64, length: 2, open: &res.stateid, owner: "a"}, &l1))
	c1.fail(ErrIsdir, putrootfh(), lockt(lockRead, 0, 1, "a"))
	c1.fail(ErrNofilehandle, lockt(lockRead, 0, 1, "a"))
	c1.fail(ErrBadStateid, putfh(fh), lock(lockArgs{typ: lockRead, offset: 5000, length: 1, open: &open1, owner: "a"}, &l1))
	// The current stateid works for all three.
	c1.ok(putfh(fh), lock(lockArgs{typ: lockRead, offset: 5000, length: 10, open: &res.stateid, owner: "a"}, &l1),
		lock(lockArgs{typ: lockRead, offset: 6000, length: 10, lock: currentStateid}, &l1), locku(currentStateid, 5000, 5, &l1))
	if l1.seqid != 3 {
		t.Errorf("lock stateid after three operations %+v", l1)
	}
	// Closing an open whose locks are all released drops its lock
	// states.
	c1.ok(putfh(fh), locku(l1, 0, math.MaxUint64, &l1), closeOp(res.stateid))
	c1.fail(ErrBadStateid, freeStateid(l1))

	// The locks of a client go with its lease.
	c1.denied(c2, "b", lockWrite, 0, 150, putfh(fh), lockt(lockRead, 0, 10, "a"))
	clock.advance(61 * time.Minute)
	c1.ok(putrootfh())
	s.srv.expireClients()
	c1.ok(putfh(fh), lockt(lockWrite, 0, math.MaxUint64, "a"))
}

// restart starts a new instance of the file system and of the server on
// the stores, as after a crash: nothing is closed or released.
func restart(t *testing.T, stores *testStores, clock *fakeClock) *testServer {
	t.Helper()
	return startTestServer(t, stores.open(t), Config{Now: clock.Now, LeaseTime: time.Hour})
}

func TestGraceAndReclaim(t *testing.T) {
	stores := newTestStores(t)
	clock := newFakeClock()
	s := restart(t, stores, clock)
	c1 := s.dial(t, alice)
	c1.newSession("client 1", verifier{1})
	fh, open1 := c1.createFile("f", shareAccessBoth, shareDenyWrite)
	var l1 stateid
	var w writeResult
	c1.ok(putfh(fh), write(open1, 0, fileSync4, pattern(1000, 1), &w),
		lock(lockArgs{typ: lockWrite, offset: 0, length: 10, open: &open1, owner: "a"}, &l1))
	gone, openGone := c1.createFile("gone", shareAccessBoth, shareDenyNone)
	c1.ok(putfh(gone), write(openGone, 0, fileSync4, pattern(500, 2), &w))
	c1.ok(putrootfh(), remove("gone", nil))
	// A client that leaves properly is not waited for.
	left := s.dial(t, bob)
	left.newSession("client that left", verifier{1})
	if r := left.raw(1, op{num: opDestroySession, args: func(e *xdr.Encoder) { e.Fixed(left.session[:]) }}); r.status != OK {
		t.Fatalf("DESTROY_SESSION: status %d", r.status)
	}
	if r := left.raw(1, op{num: opDestroyClientid, args: func(e *xdr.Encoder) { e.Uint64(left.clientID) }}); r.status != OK {
		t.Fatalf("DESTROY_CLIENTID: status %d", r.status)
	}
	if names, err := s.fs.ClientRecords(t.Context()); err != nil || len(names) != 1 || string(names[0]) != "client 1" {
		t.Fatalf("client records = %q, %v", names, err)
	}

	// The server restarts, and with it the grace period starts.
	clock.advance(time.Minute)
	s = restart(t, stores, clock)
	old := c1
	c1 = s.dial(t, alice)
	c1.session, c1.seq = old.session, old.seq
	if r := c1.raw(1, c1.sequence(c1.seq+1, 0), putrootfh()); r.status != ErrBadsession {
		t.Errorf("request with a session of before the restart: status %d", r.status)
	}
	// A new client gets nothing yet, with or without an open.
	c2 := s.connect(t, bob)
	var res openResult
	var got []byte
	var eof bool
	var a attrs
	c2.fail(ErrGrace, putrootfh(), open(openArgs{access: shareAccessRead, name: "f"}, &res))
	c2.fail(ErrGrace, putfh(fh), read(anonymousStateid, 0, 10, &got, &eof))
	c2.fail(ErrGrace, putfh(fh), lockt(lockRead, 0, 10, "b"))
	c2.fail(ErrNoGrace, putfh(fh), open(openArgs{access: shareAccessRead, claim: claimPrevious}, &res))
	c2.ok(putfh(fh), c2.getattr(&a))
	if a.size != 1000 {
		t.Errorf("size during the grace period = %d", a.size)
	}

	// The old client comes back and takes what it had.
	var seq, flags uint32
	if r := c1.raw(1, c1.exchangeID("client 1", verifier{1}, 0, &c1.clientID, &seq, &flags)); r.status != OK {
		t.Fatalf("EXCHANGE_ID: status %d", r.status)
	}
	var fore channelAttrs
	if r := c1.raw(1, createSession(c1.clientID, seq, defaultFore, &c1.session, &fore)); r.status != OK {
		t.Fatalf("CREATE_SESSION: status %d", r.status)
	}
	c1.seq = 0
	c1.fail(ErrGrace, putrootfh(), open(openArgs{access: shareAccessRead, name: "f"}, &res))
	c1.ok(putfh(fh), open(openArgs{access: shareAccessBoth, deny: shareDenyWrite, claim: claimPrevious}, &res))
	open1 = res.stateid
	c1.fail(ErrGrace, putfh(fh), lock(lockArgs{typ: lockWrite, offset: 0, length: 10, open: &open1, owner: "a"}, &l1))
	c1.ok(putfh(fh), lock(lockArgs{typ: lockWrite, reclaim: true, offset: 0, length: 10, open: &open1, owner: "a"}, &l1))
	c1.ok(putfh(gone), open(openArgs{access: shareAccessBoth, claim: claimPrevious}, &res))
	openGone = res.stateid
	c1.ok(putfh(fh), read(open1, 0, 10, &got, &eof))

	// When the last client that was expected is done, so is the grace
	// period.
	c1.ok(reclaimComplete())
	c1.fail(ErrNoGrace, putfh(fh), open(openArgs{access: shareAccessRead, claim: claimPrevious}, &res))
	c1.fail(ErrNoGrace, putfh(fh), lock(lockArgs{typ: lockWrite, reclaim: true, offset: 20, length: 10, lock: l1}, &l1))
	c2.fail(ErrShareDenied, putrootfh(), open(openArgs{access: shareAccessWrite, name: "f"}, &res))
	c2.ok(putrootfh(), open(openArgs{access: shareAccessRead, name: "f"}, &res))
	var l2 stateid
	c2.denied(c1, "a", lockWrite, 0, 10, putfh(fh), lock(lockArgs{typ: lockRead, offset: 5, length: 10, open: &res.stateid, owner: "b"}, &l2))
	c2.ok(putfh(fh), read(anonymousStateid, 0, 10, &got, &eof))
	// The file without a name was reclaimed, so it is still there, until
	// it is closed.
	c1.ok(putfh(gone), read(openGone, 0, 1000, &got, &eof))
	if !bytes.Equal(got, pattern(500, 2)) {
		t.Errorf("read %d bytes of the removed file", len(got))
	}
	c1.ok(putfh(gone), closeOp(openGone))
	c1.fail(ErrStale, putfh(gone), c1.getattr(&a))

	// Another restart, after which the first client never shows up:
	// the grace period lasts its full time, and then the client's
	// record and its removed file go.
	gone, _ = c1.createFile("gone again", shareAccessBoth, shareDenyNone)
	c1.ok(putrootfh(), remove("gone again", nil))
	clock.advance(time.Minute)
	s = restart(t, stores, clock)
	c2 = s.dial(t, bob)
	c2.newSession("client 2", verifier{2}) // as before the restart
	c2.fail(ErrGrace, putrootfh(), open(openArgs{access: shareAccessWrite, name: "f"}, &res))
	clock.advance(59 * time.Minute)
	s.srv.expireClients()
	c2.fail(ErrGrace, putrootfh(), open(openArgs{access: shareAccessWrite, name: "f"}, &res))
	c2.ok(putfh(gone), c2.getattr(&a))
	clock.advance(2 * time.Minute)
	c2.ok(putrootfh())
	s.srv.expireClients()
	c2.ok(putrootfh(), open(openArgs{access: shareAccessWrite, name: "f"}, &res))
	c2.fail(ErrStale, putfh(gone), c2.getattr(&a))
	if names, err := s.fs.ClientRecords(t.Context()); err != nil || len(names) != 1 || string(names[0]) != "client 2" {
		t.Errorf("client records after the grace period = %q, %v", names, err)
	}

	// Without records there is no grace period.
	c2.ok(putfh(fh), closeOp(res.stateid))
	clock.advance(2 * time.Hour)
	s.srv.expireClients()
	if names, err := s.fs.ClientRecords(t.Context()); err != nil || len(names) != 0 {
		t.Errorf("client records after the lease ran out = %q, %v", names, err)
	}
	s = restart(t, stores, clock)
	c3 := s.connect(t, alice)
	c3.ok(putrootfh(), open(openArgs{access: shareAccessWrite, deny: shareDenyBoth, name: "f"}, &res))
}

// Reclaims extend the grace period, up to a limit.
func TestGraceExtension(t *testing.T) {
	stores := newTestStores(t)
	clock := newFakeClock()
	start := func() *testServer {
		return startTestServer(t, stores.open(t), Config{Now: clock.Now, LeaseTime: 10 * time.Second})
	}
	s := start()
	c := s.dial(t, alice)
	c.newSession("client", verifier{1})
	fh, _ := c.createFile("f", shareAccessBoth, shareDenyNone)

	s = start()
	c = s.dial(t, alice)
	var seq, flags uint32
	if r := c.raw(1, c.exchangeID("client", verifier{1}, 0, &c.clientID, &seq, &flags)); r.status != OK {
		t.Fatalf("EXCHANGE_ID: status %d", r.status)
	}
	var fore channelAttrs
	if r := c.raw(1, createSession(c.clientID, seq, defaultFore, &c.session, &fore)); r.status != OK {
		t.Fatalf("CREATE_SESSION: status %d", r.status)
	}
	c.seq = 0
	var res openResult
	reclaim := openArgs{access: shareAccessBoth, claim: claimPrevious}
	// The period is ten seconds. A reclaim right before its end adds a
	// second, and so does each one after it, for ten seconds more.
	clock.advance(10*time.Second - time.Millisecond)
	c.ok(putfh(fh), open(reclaim, &res))
	for range 11 {
		clock.advance(900 * time.Millisecond)
		s.srv.expireClients()
		c.ok(putfh(fh), open(reclaim, &res))
	}
	clock.advance(900 * time.Millisecond)
	c.fail(ErrNoGrace, putfh(fh), open(reclaim, &res))

	// Without a reclaim, the period ends on time.
	s = start()
	c = s.connect(t, bob)
	c.fail(ErrGrace, putrootfh(), open(openArgs{access: shareAccessRead, name: "f"}, &res))
	clock.advance(10*time.Second + time.Millisecond)
	c.ok(putrootfh(), open(openArgs{access: shareAccessRead, name: "f"}, &res))
}
