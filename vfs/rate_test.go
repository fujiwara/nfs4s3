package vfs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// fakeClock is the clock of a file system whose waits take no time: a
// wait moves the clock, and is counted.
type fakeClock struct {
	mu    sync.Mutex
	now   time.Time
	slept time.Duration
	waits int
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.slept += d
	c.waits++
	return nil
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// took returns how long the waits since the last call were, and how many.
func (c *fakeClock) took() (time.Duration, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d, n := c.slept, c.waits
	c.slept, c.waits = 0, 0
	return d, n
}

// newRateEnv returns a file system with a clock that waits move.
func newRateEnv(t *testing.T, modify ...func(*Options)) (*testEnv, *fakeClock) {
	t.Helper()
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	env := newEnv(t, append([]func(*Options){func(o *Options) { o.Now = clock.Now }}, modify...)...)
	env.fs.pacer.sleep = clock.sleep
	return env, clock
}

func wantWaited(t *testing.T, clock *fakeClock, what string, want time.Duration, waits int) {
	t.Helper()
	got, n := clock.took()
	// The buckets count in floating point.
	if diff := got - want; diff < -time.Microsecond || diff > time.Microsecond || n != waits {
		t.Errorf("%s: waited %v in %d waits, want %v in %d", what, got, n, want, waits)
	}
}

// TestRateOps: a user does as many operations in a second as it may, and
// the others are not held up.
func TestRateOps(t *testing.T) {
	env, clock := newRateEnv(t)
	ctx := t.Context()
	env.create(alice, RootIno, "f", 0o644)
	env.setLimits(userA, Limits{OpsRate: 10})
	lookup := func(cred Cred) {
		t.Helper()
		if _, err := env.fs.Lookup(ctx, cred, RootIno, "f"); err != nil {
			t.Fatal(err)
		}
	}
	// What a second gives is there at the start, and the operation that
	// finds the bucket empty passes too.
	for range 11 {
		lookup(alice)
	}
	wantWaited(t, clock, "the first 11 operations", 0, 0)
	for range 20 {
		lookup(alice)
	}
	wantWaited(t, clock, "20 more operations", 2*time.Second, 20)
	for range 50 {
		lookup(bob)
		lookup(root)
	}
	wantWaited(t, clock, "operations of others", 0, 0)
	if st := env.fs.Stats(); st.RateWaits != 20 || st.RateWaited < 2*time.Second-time.Microsecond || st.RateWaited > 2*time.Second+time.Microsecond {
		t.Errorf("the statistics have %d waits of %v, want 20 of 2s", st.RateWaits, st.RateWaited)
	}

	// After a pause the bucket holds a second again, and no more.
	clock.advance(time.Hour)
	for range 11 {
		lookup(alice)
	}
	wantWaited(t, clock, "11 operations after a pause", 0, 0)
	lookup(alice)
	wantWaited(t, clock, "the operation after them", 100*time.Millisecond, 1)

	// A rate that is lowered leaves what a second of it gives.
	clock.advance(time.Hour)
	lookup(alice)
	env.setLimits(userA, Limits{OpsRate: 2})
	for range 3 {
		lookup(alice)
	}
	wantWaited(t, clock, "three operations at the lower rate", 0, 0)
	lookup(alice)
	wantWaited(t, clock, "the fourth", 500*time.Millisecond, 1)

	// The limit is taken away while the server runs.
	env.setLimits(userA, Limits{})
	for range 100 {
		lookup(alice)
	}
	wantWaited(t, clock, "operations without a limit", 0, 0)
}

// TestRateBytes: what is written and read in a second.
func TestRateBytes(t *testing.T) {
	env, clock := newRateEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	env.write(alice, f.Ino, 0, pattern(3000, 1))
	env.setLimits(userA, Limits{WriteRate: 1000, ReadRate: 1000})

	env.write(alice, f.Ino, 0, pattern(500, 2))
	env.write(alice, f.Ino, 500, pattern(500, 3))
	env.write(alice, f.Ino, 1000, pattern(500, 4)) // finds the bucket empty
	wantWaited(t, clock, "three writes of 500", 0, 0)
	env.write(alice, f.Ino, 1500, pattern(500, 5))
	wantWaited(t, clock, "the fourth write", 500*time.Millisecond, 1)
	// A write of more than a second gives passes, and those after it
	// wait for it.
	clock.advance(time.Hour)
	env.write(alice, f.Ino, 0, pattern(3000, 6))
	wantWaited(t, clock, "a write of three seconds", 0, 0)
	env.write(alice, f.Ino, 0, pattern(1, 7))
	wantWaited(t, clock, "the write after it", 2*time.Second, 1)
	// The other users write as they like.
	env.write(root, f.Ino, 0, pattern(3000, 6))
	env.write(root, f.Ino, 0, pattern(3000, 6))
	wantWaited(t, clock, "writes of another user", 0, 0)

	// A read costs what it returned, which is known afterwards.
	read := func(cred Cred, off uint64, size, want int) {
		t.Helper()
		data, _, err := env.fs.Read(ctx, cred, f.Ino, off, size)
		if err != nil || len(data) != want {
			t.Fatalf("Read(%d, %d) = %d bytes, %v; want %d", off, size, len(data), err, want)
		}
	}
	read(alice, 0, 1000, 1000)
	read(alice, 1000, 1000, 1000)
	wantWaited(t, clock, "two reads of 1000", 0, 0)
	read(alice, 2000, 1<<20, 1000)
	wantWaited(t, clock, "the third read", time.Second, 1)
	// A read at the end of the file returned nothing.
	clock.advance(time.Hour)
	for range 100 {
		read(alice, 3000, 1<<20, 0)
	}
	wantWaited(t, clock, "reads at the end of the file", 0, 0)
	read(bob, 0, 3000, 3000)
	read(bob, 0, 3000, 3000)
	wantWaited(t, clock, "reads of another user", 0, 0)

	// A copy reads and writes what it copies.
	clock.advance(time.Hour)
	g := env.create(alice, RootIno, "g", 0o644)
	if n, err := env.fs.Copy(ctx, alice, f.Ino, 0, g.Ino, 0, 3000); err != nil || n != 3000 {
		t.Fatalf("Copy = %d, %v", n, err)
	}
	wantWaited(t, clock, "a copy", 0, 0)
	read(alice, 0, 1, 1)
	wantWaited(t, clock, "a read after the copy", 2*time.Second, 1)
	env.write(alice, g.Ino, 0, pattern(1, 1))
	// The two seconds have paid for what the copy wrote as well.
	wantWaited(t, clock, "a write after the copy", 0, 0)
	env.write(alice, g.Ino, 0, pattern(1, 1))
	wantWaited(t, clock, "a second write after the copy", time.Millisecond, 1)
}

// TestRateSubjects: the rates of the file system, of the group of the
// caller, and of the caller that a front end names.
func TestRateSubjects(t *testing.T) {
	env, clock := newRateEnv(t)
	ctx := t.Context()
	env.create(alice, RootIno, "f", 0o644)
	lookups := func(ctx context.Context, cred Cred, n int) {
		t.Helper()
		for range n {
			if _, err := env.fs.Lookup(ctx, cred, RootIno, "f"); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The file system: everybody together.
	env.setLimits(theFS, Limits{OpsRate: 4})
	lookups(ctx, alice, 2)
	lookups(ctx, bob, 2)
	lookups(ctx, root, 1)
	wantWaited(t, clock, "five operations of three users", 0, 0)
	lookups(ctx, bob, 1)
	wantWaited(t, clock, "the sixth", 250*time.Millisecond, 1)
	env.setLimits(theFS, Limits{})

	// The group of the credentials, not the other groups of the user.
	env.setLimits(groupA, Limits{OpsRate: 1})
	env.setLimits(Subject{SubjectGroup, 50}, Limits{OpsRate: 1})
	lookups(ctx, bob, 10)
	wantWaited(t, clock, "operations of another group", 0, 0)
	lookups(ctx, alice, 3)
	wantWaited(t, clock, "operations of the group", time.Second, 1)
	lookups(ctx, Cred{UID: 7, GID: alice.GID}, 1)
	wantWaited(t, clock, "another user of the group", time.Second, 1)
	env.setLimits(groupA, Limits{})
	env.setLimits(Subject{SubjectGroup, 50}, Limits{})

	// A front end that asks with the rights of someone else says who
	// asks.
	env.setLimits(userB, Limits{OpsRate: 1})
	asBob := WithCaller(ctx, bob.UID, bob.GID)
	lookups(asBob, root, 3)
	wantWaited(t, clock, "operations for a caller", time.Second, 1)
	lookups(WithCaller(ctx, alice.UID, alice.GID), bob, 10)
	wantWaited(t, clock, "operations of the user for another caller", 0, 0)

	// The slowest of the limits decides.
	env.setLimits(theFS, Limits{OpsRate: 100})
	clock.advance(time.Hour)
	lookups(ctx, bob, 4)
	wantWaited(t, clock, "under two limits", 2*time.Second, 2)
}

// TestRateStored: the rates that were set are there after a restart, with
// the buckets full, and limits without rates are stored as before.
func TestRateStored(t *testing.T) {
	env, clock := newRateEnv(t)
	ctx := t.Context()
	env.create(alice, RootIno, "f", 0o644)
	want := Limits{Bytes: 1 << 30, Inodes: 7, ReadRate: 1 << 20, WriteRate: 1 << 19, OpsRate: 2}
	env.setLimits(userA, want)
	env.setLimits(userB, Limits{Inodes: 9})
	if env.fs.quota.stored.rated.Load() != 1 {
		t.Errorf("%d subjects with rates, want 1", env.fs.quota.stored.rated.Load())
	}
	for range 5 {
		env.lookup(alice, RootIno, "f")
	}
	wantWaited(t, clock, "before the restart", time.Second, 2)

	env.reopen()
	env.fs.pacer.sleep = clock.sleep
	for s, w := range map[Subject]Limits{userA: want, userB: {Inodes: 9}} {
		if q, err := env.fs.QuotaOf(ctx, s); err != nil || q.Limits != w {
			t.Errorf("limits of %s after the restart: %+v, %v; want %+v", s, q.Limits, err, w)
		}
	}
	for range 3 {
		env.lookup(alice, RootIno, "f")
	}
	wantWaited(t, clock, "after the restart", 0, 0)
	env.lookup(alice, RootIno, "f")
	wantWaited(t, clock, "the fourth after the restart", 500*time.Millisecond, 1)

	// With the last rate gone, an operation asks nothing.
	env.setLimits(userA, Limits{Bytes: 1 << 30})
	if env.fs.paced() {
		t.Error("the file system paces without a rate")
	}
	if n := len(quotaKey(quotaLimits, userA)); n != 7 {
		t.Fatalf("key of %d bytes", n)
	}
	if v, err := env.meta.Get(ctx, quotaKey(quotaLimits, userA)); err != nil || len(v) != 20 {
		t.Errorf("limits without rates are stored in %d bytes, %v; want 20", len(v), err)
	}
}

// TestRateLimiter: a Limiter of the caller's gives the rates, in a file
// system that does not count what is used as well; and when it fails, so
// does the operation.
func TestRateLimiter(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	env := newPlainEnv(t)
	env.opts.Now = clock.Now
	env.opts.Limiter = limiterFunc(func(s Subject) Limits {
		if s == userA {
			return Limits{OpsRate: 5}
		}
		return Limits{}
	})
	env.reopen()
	env.fs.pacer.sleep = clock.sleep
	ctx := t.Context()
	env.create(bob, RootIno, "f", 0o644)
	for range 8 {
		env.lookup(alice, RootIno, "f")
		env.lookup(bob, RootIno, "f")
	}
	wantWaited(t, clock, "eight operations at five in a second", 400*time.Millisecond, 2)

	failing := errors.New("no answer")
	env.fs.quota.limiter = limiterErr{failing}
	if _, err := env.fs.Lookup(ctx, alice, RootIno, "f"); !errors.Is(err, ErrUnavailable) || !errors.Is(err, failing) {
		t.Errorf("Lookup with a limiter that fails: %v", err)
	}
}

// TestRateCancelled: a wait ends with the request, which then has done
// nothing.
func TestRateCancelled(t *testing.T) {
	env, _ := newRateEnv(t)
	env.fs.pacer.sleep = sleepFor
	env.setLimits(userA, Limits{OpsRate: 1})
	f := env.create(alice, RootIno, "first", 0o644)
	// A debt of an hour, which the clock of the test does not let pass:
	// a wait that did not end with its context would end the test by
	// its deadline.
	env.setLimits(userA, Limits{WriteRate: 1})
	env.write(alice, f.Ino, 0, pattern(3600, 1))
	env.setLimits(userA, Limits{OpsRate: 1, WriteRate: 1})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := env.fs.Write(ctx, alice, f.Ino, 0, pattern(1, 2), false); !errors.Is(err, context.Canceled) {
		t.Fatalf("Write that waits with a context that ended: %v", err)
	}
	// A front end gives up a request that waits.
	given := make(chan struct{})
	close(given)
	if err := env.fs.Write(WithInterrupt(t.Context(), given), alice, f.Ino, 0, pattern(1, 2), false); !errors.Is(err, context.Canceled) {
		t.Fatalf("Write that waits and is given up: %v", err)
	}
	env.setLimits(userA, Limits{OpsRate: 1})
	env.create(alice, RootIno, "second", 0o644)
	_, _, err := tCreate(env.fs, ctx, alice, RootIno, "third", 0o644, true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Create that waits with a context that ended: %v", err)
	}
	if _, err := env.fs.Lookup(context.WithoutCancel(ctx), bob, RootIno, "third"); !errors.Is(err, ErrNotExist) {
		t.Errorf("the file of the request that gave up: %v, want that it is not there", err)
	}
}

// TestRateWaitsWithoutLocks: who waits for its rate holds nothing that
// another needs, not for the same file either.
func TestRateWaitsWithoutLocks(t *testing.T) {
	env, _ := newRateEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o666)
	env.setLimits(userA, Limits{WriteRate: 10})
	waiting, release := make(chan struct{}), make(chan struct{})
	env.fs.pacer.sleep = func(context.Context, time.Duration) error {
		close(waiting)
		<-release
		return nil
	}
	env.write(alice, f.Ino, 0, pattern(100, 1)) // leaves a debt
	done := make(chan error, 1)
	go func() {
		done <- env.fs.Write(ctx, alice, f.Ino, 0, pattern(100, 2), true)
	}()
	select {
	case <-waiting:
	case err := <-done:
		t.Fatalf("the write did not wait: %v", err)
	}
	// Alice waits. Bob writes the same file, changes it and its
	// directory, and has them stored.
	env.write(bob, f.Ino, 100, pattern(100, 3))
	env.commit(f.Ino)
	env.create(bob, RootIno, "g", 0o644)
	if err := tRename(env.fs, ctx, bob, RootIno, "g", RootIno, "h"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatalf("the write that waits returned: %v", err)
	default:
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got, want := env.readAll(bob, f.Ino), append(pattern(100, 2), pattern(100, 3)...); string(got) != string(want) {
		t.Errorf("the file holds %d bytes that are not what was written", len(got))
	}
}

// TestRateConcurrent: operations that arrive together wait one after
// another, each for those before it.
func TestRateConcurrent(t *testing.T) {
	env, clock := newRateEnv(t)
	ctx := t.Context()
	env.create(alice, RootIno, "f", 0o644)
	env.setLimits(theFS, Limits{OpsRate: 100})
	// The clock stands still while they arrive: a wait is counted and
	// does not move it.
	var mu sync.Mutex
	var waits []time.Duration
	env.fs.pacer.sleep = func(_ context.Context, d time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		waits = append(waits, d)
		return nil
	}
	const n = 500
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Go(func() {
			_, err := env.fs.Lookup(ctx, Cred{UID: uint32(2000 + i%7), GID: 2000}, RootIno, "f")
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	_ = clock
	// 101 pass at once; the others wait 10 ms more each.
	if len(waits) != n-101 {
		t.Fatalf("%d operations waited, want %d", len(waits), n-101)
	}
	seen := make(map[string]bool)
	for _, d := range waits {
		seen[fmt.Sprint(d.Round(time.Millisecond))] = true
	}
	for i := 1; i <= n-101; i++ {
		if d := time.Duration(i) * 10 * time.Millisecond; !seen[fmt.Sprint(d)] {
			t.Fatalf("nobody waited %v", d)
		}
	}
}

// TestRateEveryOperation: every operation that has credentials counts as
// one, whether it succeeds or not.
func TestRateEveryOperation(t *testing.T) {
	env, _ := newRateEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	env.write(alice, f.Ino, 0, pattern(8192, 1))
	g := env.create(alice, RootIno, "g", 0o644)
	d := env.mkdir(alice, RootIno, "d", 0o755)
	env.setLimits(userA, Limits{OpsRate: 1 << 20})
	sa := SetAttr{}
	ops := []struct {
		name string
		do   func()
	}{
		{"Access", func() { _, _ = env.fs.Access(ctx, alice, f.Ino, AccessRead) }},
		{"Lookup", func() { _, _ = env.fs.Lookup(ctx, alice, RootIno, "f") }},
		{"Lookup of nothing", func() { _, _ = env.fs.Lookup(ctx, alice, RootIno, "none") }},
		{"LookupParent", func() { _, _ = env.fs.LookupParent(ctx, alice, d.Ino) }},
		{"ReadDir", func() { _, _, _ = env.fs.ReadDir(ctx, alice, RootIno, 0, 10) }},
		{"SetAttr", func() { _, _ = env.fs.SetAttr(ctx, alice, f.Ino, sa) }},
		{"Create", func() { _, _, _, _ = env.fs.Create(ctx, alice, RootIno, "c1", 0o644, true) }},
		{"CreateExclusive", func() { _, _, _ = env.fs.CreateExclusive(ctx, alice, RootIno, "c2", 0o644, [VerifierSize]byte{1}) }},
		{"Mkdir", func() { _, _, _ = env.fs.Mkdir(ctx, alice, RootIno, "c3", 0o755) }},
		{"Symlink", func() { _, _, _ = env.fs.Symlink(ctx, alice, RootIno, "c4", "f") }},
		{"Mknod", func() { _, _, _ = env.fs.Mknod(ctx, alice, RootIno, "c5", TypeFIFO, 0o644, 0) }},
		{"CreateUnnamed", func() { _, _ = env.fs.CreateUnnamed(ctx, alice, RootIno, 0o644) }},
		{"Link", func() { _, _ = env.fs.Link(ctx, alice, f.Ino, RootIno, "c6") }},
		{"Rename", func() { _, _, _ = env.fs.Rename(ctx, alice, RootIno, "c6", RootIno, "c7") }},
		{"RenameNoReplace", func() { _, _, _ = env.fs.RenameNoReplace(ctx, alice, RootIno, "c7", RootIno, "c8") }},
		{"Remove", func() { _, _ = env.fs.Remove(ctx, alice, RootIno, "c8") }},
		{"Unlink", func() { _, _ = env.fs.Unlink(ctx, alice, RootIno, "c1") }},
		{"Rmdir", func() { _, _ = env.fs.Rmdir(ctx, alice, RootIno, "c3") }},
		{"Write", func() { _ = env.fs.Write(ctx, alice, f.Ino, 0, []byte{1}, false) }},
		{"Read", func() { _, _, _ = env.fs.Read(ctx, alice, f.Ino, 0, 1) }},
		{"ReadSparse", func() { _, _, _, _ = env.fs.ReadSparse(ctx, alice, f.Ino, 0, 1) }},
		{"Seek", func() { _, _, _ = env.fs.Seek(ctx, alice, f.Ino, 0, false) }},
		{"Allocate", func() { _ = env.fs.Allocate(ctx, alice, f.Ino, 0, 10000) }},
		{"Deallocate", func() { _ = env.fs.Deallocate(ctx, alice, f.Ino, 4096, 4096) }},
		{"Copy", func() { _, _ = env.fs.Copy(ctx, alice, f.Ino, 0, g.Ino, 0, 100) }},
		{"Clone", func() { _ = env.fs.Clone(ctx, alice, f.Ino, 0, g.Ino, 0, 0) }},
		{"SetXattr", func() { _, _ = env.fs.SetXattr(ctx, alice, f.Ino, "user.a", []byte("v"), XattrEither) }},
		{"GetXattr", func() { _, _ = env.fs.GetXattr(ctx, alice, f.Ino, "user.a") }},
		{"ListXattrs", func() { _, _ = env.fs.ListXattrs(ctx, alice, f.Ino) }},
		{"RemoveXattr", func() { _, _ = env.fs.RemoveXattr(ctx, alice, f.Ino, "user.a") }},
		{"OpenAttr", func() { _, _ = env.fs.OpenAttr(ctx, alice, f.Ino, true) }},
	}
	left := func() float64 {
		env.fs.pacer.mu.Lock()
		defer env.fs.pacer.mu.Unlock()
		b := env.fs.pacer.buckets[rateKey{userA, rateOps}]
		if b == nil {
			return 1 << 20
		}
		return b.tokens
	}
	for _, op := range ops {
		before := left()
		op.do()
		if drawn := before - left(); drawn != 1 {
			t.Errorf("%s counted as %v operations, want 1", op.name, drawn)
		}
	}
}

// TestRateSparseAndAgain: a read that tells the holes costs what it
// returned, and a rate that was taken away and is set again starts full.
func TestRateSparseAndAgain(t *testing.T) {
	env, clock := newRateEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	env.write(alice, f.Ino, 0, pattern(3000, 1))
	env.setLimits(userA, Limits{ReadRate: 1000})
	read := func() {
		t.Helper()
		if data, _, _, err := env.fs.ReadSparse(ctx, alice, f.Ino, 0, 3000); err != nil || len(data) != 3000 {
			t.Fatalf("ReadSparse = %d bytes, %v", len(data), err)
		}
	}
	read()
	wantWaited(t, clock, "the first read", 0, 0)
	read()
	wantWaited(t, clock, "the second read", 2*time.Second, 1)
	// In debt by three seconds.
	env.setLimits(userA, Limits{})
	env.lookup(alice, RootIno, "f")
	env.setLimits(userA, Limits{ReadRate: 1000})
	read()
	wantWaited(t, clock, "a read at the rate that was set again", 0, 0)
}
