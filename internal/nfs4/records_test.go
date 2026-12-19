package nfs4

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
	"github.com/fujiwara/nfs4s3/internal/vfs"
)

// The tests of tla/Clients.tla: the record of a client lets it reclaim
// after a restart, so it must be gone before another client hears that it
// was given what the first one held.

// sessionOnly makes a session for a client owner without saying that the client
// has nothing to reclaim.
func (c *testClient) sessionOnly(owner string, v verifier) {
	c.t.Helper()
	var seq, flags uint32
	if r := c.raw(1, c.exchangeID(owner, v, 0, &c.clientID, &seq, &flags)); r.status != OK {
		c.t.Fatalf("EXCHANGE_ID: status %d", r.status)
	}
	var fore channelAttrs
	if r := c.raw(1, createSession(c.clientID, seq, defaultFore, &c.session, &fore)); r.status != OK {
		c.t.Fatalf("CREATE_SESSION: status %d", r.status)
	}
	c.seq = 0
}

func clientRecords(t *testing.T, s *testServer) []string {
	t.Helper()
	names, err := s.fs.ClientRecords(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var owners []string
	for _, n := range names {
		owners = append(owners, string(n))
	}
	slices.Sort(owners)
	return owners
}

// heldStores is test stores whose uploads of metadata can be held back.
func heldStores(t *testing.T) (*testStores, *objstore.Inject) {
	t.Helper()
	ctx := context.Background()
	objs := objstore.NewInject(objstore.NewMemory())
	metaObjs := objstore.NewInject(objs.Store)
	meta, err := sqlitestore.Open(ctx, sqlitestore.Options{
		ObjectStore:        metaObjs,
		Prefix:             "fs-test/meta",
		Dir:                t.TempDir(),
		FenceCheckInterval: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = meta.Close(context.Background()) })
	if err := vfs.Mkfs(ctx, meta, vfs.MkfsOptions{Mode: 0o1777}); err != nil {
		t.Fatal(err)
	}
	return &testStores{objs: objs, meta: meta}, metaObjs
}

// hold holds back the uploads of commits until the function it returns is
// called, and tells on the channel when the first one waits.
func hold(objs *objstore.Inject) (waiting <-chan struct{}, release func()) {
	w, r := make(chan struct{}, 1), make(chan struct{})
	objs.SetHook(func(op objstore.Op, key string) error {
		if op == objstore.OpPut && strings.Contains(key, "/ltx/0/") {
			select {
			case w <- struct{}{}:
			default:
			}
			<-r
		}
		return nil
	})
	return w, func() { close(r); objs.SetHook(nil) }
}

// answered checks that a request is not answered before the uploads are
// released, and that it succeeds after.
func answered(t *testing.T, reply <-chan *result, release func()) {
	t.Helper()
	var r *result
	select {
	case r = <-reply:
		t.Errorf("the client was answered (status %d) while the record of the other one is in S3", r.status)
	case <-time.After(300 * time.Millisecond):
	}
	release()
	if r == nil {
		r = <-reply
	}
	if r.status != OK {
		t.Fatalf("OPEN after the record was deleted: status %d", r.status)
	}
}

// TestGrantWaitsForTheRecordOfAnExpiredClient is Clients.fails.cfg: the
// lease of a client runs out, and another client asks for what it held
// while the deletion of its record has not arrived.
func TestGrantWaitsForTheRecordOfAnExpiredClient(t *testing.T) {
	stores, metaObjs := heldStores(t)
	clock := newFakeClock()
	s := restart(t, stores, clock)
	c1 := s.dial(t, alice)
	c1.newSession("client 1", verifier{1})
	c2 := s.dial(t, bob)
	c2.newSession("client 2", verifier{1})
	c1.createFile("f", shareAccessBoth, shareDenyBoth)

	clock.advance(61 * time.Minute)
	c2.ok(putrootfh())
	waiting, release := hold(metaObjs)
	expired := make(chan struct{})
	go func() { s.srv.expireClients(); close(expired) }()
	<-waiting

	// The state of client 1 is gone, in memory. Client 2 can have the
	// file, but must not hear so yet: after a crash now, client 1 would
	// find its record and take the file back.
	var res openResult
	opened := make(chan *result, 1)
	go func() {
		opened <- c2.run(putrootfh(), open(openArgs{access: shareAccessBoth, deny: shareDenyBoth, name: "f"}, &res))
	}()
	answered(t, opened, release)
	<-expired
	if got := clientRecords(t, s); !slices.Equal(got, []string{"client 2"}) {
		t.Errorf("client records = %q", got)
	}
}

// TestGrantWaitsForTheRecordsAfterGrace is Clients.grace.fails.cfg: a
// client does not come back in the grace period.
func TestGrantWaitsForTheRecordsAfterGrace(t *testing.T) {
	stores, metaObjs := heldStores(t)
	clock := newFakeClock()
	s := restart(t, stores, clock)
	c1 := s.dial(t, alice)
	c1.newSession("client 1", verifier{1})
	c1.createFile("f", shareAccessBoth, shareDenyBoth)

	clock.advance(time.Minute)
	s = restart(t, stores, clock)
	c2 := s.dial(t, bob)
	c2.newSession("client 2", verifier{1})
	clock.advance(61 * time.Minute)
	c2.ok(putrootfh())

	// The grace period ends, and with it the time of client 1. Client 2
	// asks for the file while the record of client 1 is being deleted.
	waiting, release := hold(metaObjs)
	ended := make(chan struct{})
	go func() { s.srv.expireClients(); close(ended) }()
	<-waiting
	var res openResult
	opened := make(chan *result, 1)
	go func() {
		opened <- c2.run(putrootfh(), open(openArgs{access: shareAccessBoth, deny: shareDenyBoth, name: "f"}, &res))
	}()
	answered(t, opened, release)
	<-ended
	if got := clientRecords(t, s); !slices.Equal(got, []string{"client 2"}) {
		t.Errorf("client records = %q", got)
	}
}

// TestRecordOfAClient checks when a client has a record: when it can hold
// something, and not from its session on. Clients.session.fails.cfg is a
// client that lost its state and is recorded anew before it has learned so.
func TestRecordOfAClient(t *testing.T) {
	stores := newTestStores(t)
	clock := newFakeClock()
	s := restart(t, stores, clock)
	c1 := s.dial(t, alice)
	c1.sessionOnly("client 1", verifier{1})
	if got := clientRecords(t, s); len(got) != 0 {
		t.Errorf("client records after a session = %q", got)
	}
	c1.ok(reclaimComplete())
	if got := clientRecords(t, s); !slices.Equal(got, []string{"client 1"}) {
		t.Errorf("client records after RECLAIM_COMPLETE = %q", got)
	}
	fh, _ := c1.createFile("f", shareAccessBoth, shareDenyBoth)

	// Its lease runs out and another client gets the file.
	c2 := s.dial(t, bob)
	c2.newSession("client 2", verifier{1})
	clock.advance(61 * time.Minute)
	c2.ok(putrootfh())
	s.srv.expireClients()
	var res openResult
	c2.ok(putrootfh(), open(openArgs{access: shareAccessBoth, deny: shareDenyBoth, name: "f"}, &res))

	// Client 1 comes back and makes a session, and the server goes away
	// before the client has asked for anything.
	c1 = s.dial(t, alice)
	c1.sessionOnly("client 1", verifier{1})
	if got := clientRecords(t, s); !slices.Equal(got, []string{"client 2"}) {
		t.Errorf("client records with a session of the client that lost its state = %q", got)
	}
	clock.advance(time.Minute)
	s = restart(t, stores, clock)
	c1 = s.dial(t, alice)
	c1.sessionOnly("client 1", verifier{1})
	c1.fail(ErrNoGrace, putfh(fh), open(openArgs{access: shareAccessBoth, deny: shareDenyBoth, claim: claimPrevious}, &res))
	c2 = s.dial(t, bob)
	c2.sessionOnly("client 2", verifier{1})
	c2.ok(putfh(fh), open(openArgs{access: shareAccessBoth, deny: shareDenyBoth, claim: claimPrevious}, &res))

	// A client that has reclaimed keeps its record when the grace period
	// ends by time, before it said that it was done.
	clock.advance(61 * time.Minute)
	c2.ok(putrootfh())
	s.srv.expireClients()
	if st := s.srv.Stats(); st.Grace {
		t.Fatal("the grace period is not over")
	}
	if got := clientRecords(t, s); !slices.Equal(got, []string{"client 2"}) {
		t.Errorf("client records after the grace period = %q", got)
	}
}
