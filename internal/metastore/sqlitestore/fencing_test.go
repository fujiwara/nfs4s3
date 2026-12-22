package sqlitestore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
)

const testPrefix = "fs/meta"

// fastCompaction makes Litestream compact and expire files within seconds.
var fastCompaction = Compaction{
	Intervals:                []time.Duration{time.Second},
	L0Retention:              time.Second,
	L0RetentionCheckInterval: 200 * time.Millisecond,
}

func openStore(t *testing.T, store objstore.Store, modify ...func(*Options)) *Store {
	t.Helper()
	opts := Options{ObjectStore: store, Prefix: testPrefix, Dir: t.TempDir(), FenceCheckInterval: -1}
	for _, fn := range modify {
		fn(&opts)
	}
	s, err := Open(t.Context(), opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s
}

func withFastCompaction(o *Options) { o.Compaction = fastCompaction }

func commitKey(t *testing.T, s *Store, key string) error {
	t.Helper()
	var b metastore.Batch
	b.Put([]byte(key), []byte("v"))
	return s.Commit(t.Context(), &b)
}

func mustCommit(t *testing.T, s *Store, key string) {
	t.Helper()
	if err := commitKey(t, s, key); err != nil {
		t.Fatalf("Commit(%q): %v", key, err)
	}
}

func countObjects(t *testing.T, store objstore.Store, prefix string) int {
	t.Helper()
	n := 0
	for _, err := range store.List(t.Context(), prefix) {
		if err != nil {
			t.Fatal(err)
		}
		n++
	}
	return n
}

func waitFor(t *testing.T, what string, cond func() bool, state ...func() string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			for _, fn := range state {
				t.Log(fn())
			}
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// waitForCompaction waits until the level 0 files of a writer have been
// merged into level 1 and removed. Litestream always keeps the newest one.
func waitForCompaction(t *testing.T, store objstore.Store, s *Store) {
	t.Helper()
	waitFor(t, "compaction to remove the level 0 files", func() bool {
		return countObjects(t, store, s.root+"/ltx/1/") > 0 && countObjects(t, store, s.root+"/ltx/0/") <= 1
	})
}

// TestReopenAfterCompaction checks that a database is restored correctly
// from a replica whose level 0 files have been compacted away.
func TestReopenAfterCompaction(t *testing.T) {
	mem := objstore.NewMemory()
	s := openStore(t, mem, withFastCompaction)
	for i := range 50 {
		mustCommit(t, s, fmt.Sprintf("a/%02d", i))
	}
	waitForCompaction(t, mem, s)
	// These stay in level 0, on top of the compacted files.
	for i := range 5 {
		mustCommit(t, s, fmt.Sprintf("b/%02d", i))
	}
	// A writer that goes on removes level 0 files while the next one
	// reads them.
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	next := openStore(t, mem, withFastCompaction)
	for prefix, want := range map[string]int{"a/": 50, "b/": 5} {
		kvs, err := next.Scan(t.Context(), []byte(prefix), nil, 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(kvs) != want {
			t.Errorf("%d keys under %s, want %d", len(kvs), prefix, want)
		}
	}
}

// TestStaleWriterAfterCompaction is the case that conditional writes on the
// LTX files alone cannot catch: by the time the stale writer commits, the
// files of its successor have been compacted and removed, so no key collides.
func TestStaleWriterAfterCompaction(t *testing.T) {
	ctx := t.Context()
	mem := objstore.NewMemory()
	stale := openStore(t, mem, withFastCompaction)
	mustCommit(t, stale, "before")

	cur := openStore(t, mem, withFastCompaction)
	for i := range 10 {
		mustCommit(t, cur, fmt.Sprintf("cur/%02d", i))
	}
	waitForCompaction(t, mem, cur)

	if err := commitKey(t, stale, "stale"); !errors.Is(err, metastore.ErrFenced) {
		t.Fatalf("Commit on the stale writer: got %v, want ErrFenced", err)
	}
	if _, err := stale.Get(ctx, []byte("before")); !errors.Is(err, metastore.ErrFenced) {
		t.Errorf("Get on the stale writer: got %v, want ErrFenced", err)
	}
	mustCommit(t, cur, "after")

	next := openStore(t, mem)
	if v, err := next.Get(ctx, []byte("stale")); err != nil || v != nil {
		t.Errorf("the stale commit survived: %q, %v", v, err)
	}
	for _, key := range []string{"before", "cur/09", "after"} {
		if v, err := next.Get(ctx, []byte(key)); err != nil || v == nil {
			t.Errorf("Get(%q) = %v, %v", key, v, err)
		}
	}
}

// TestIdleWriterNoticesFencing checks that a writer which commits nothing
// still stops serving reads after it has been fenced.
func TestIdleWriterNoticesFencing(t *testing.T) {
	mem := objstore.NewMemory()
	var calls atomic.Int32
	idle := openStore(t, mem, func(o *Options) {
		o.FenceCheckInterval = 20 * time.Millisecond
		o.OnFenced = func() { calls.Add(1) }
	})
	mustCommit(t, idle, "k")
	openStore(t, mem)
	waitFor(t, "the idle writer to notice", func() bool {
		_, err := idle.Get(t.Context(), []byte("k"))
		return errors.Is(err, metastore.ErrFenced)
	})
	// The owner of the store is told, once, however often the store
	// runs into it afterwards.
	waitFor(t, "the callback", func() bool { return calls.Load() == 1 })
	if err := idle.Commit(t.Context(), new(metastore.Batch)); err != nil && !errors.Is(err, metastore.ErrFenced) {
		t.Errorf("Commit: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Errorf("the callback ran %d times", n)
	}
}

// TestOldGenerationsAreRemoved checks that a new writer removes the replica
// of its predecessor once it has its own, and leaves the seal.
func TestOldGenerationsAreRemoved(t *testing.T) {
	mem := objstore.NewMemory()
	first := openStore(t, mem)
	mustCommit(t, first, "k")
	if countObjects(t, mem, first.root+"/") == 0 {
		t.Fatal("the first writer has no replica")
	}
	second := openStore(t, mem)
	waitFor(t, "the old generation to be removed", func() bool {
		return countObjects(t, mem, first.root+"/") == 1
	})
	for obj, err := range mem.List(t.Context(), first.root+"/") {
		if err != nil || !isSeal(obj) {
			t.Errorf("left of the old generation: %s (%d bytes), %v", obj.Key, obj.Size, err)
		}
	}
	// The writer that was replaced fails at the seal also now that
	// nothing else is left of its directory.
	if err := commitKey(t, first, "late"); !errors.Is(err, metastore.ErrFenced) {
		t.Errorf("Commit on the replaced writer: got %v, want ErrFenced", err)
	}
	if countObjects(t, mem, second.root+"/") == 0 {
		t.Error("the replica of the current writer is gone")
	}
	if v, err := second.Get(t.Context(), []byte("k")); err != nil || v == nil {
		t.Errorf("Get = %v, %v", v, err)
	}
}

// hookStore runs a function once, right before the first upload below a key
// prefix.
type hookStore struct {
	objstore.Store
	match string
	once  sync.Once
	hook  func()
}

func (h *hookStore) Put(ctx context.Context, key string, body io.Reader, opts objstore.PutOptions) (string, error) {
	if strings.Contains(key, h.match) {
		h.once.Do(h.hook)
	}
	return h.Store.Put(ctx, key, body, opts)
}

// readHook is a store that calls a hook before the first read of an object
// whose key contains match.
type readHook struct {
	objstore.Store
	match string
	once  sync.Once
	hook  func()
}

func (h *readHook) Get(ctx context.Context, key string) (io.ReadCloser, objstore.ObjectInfo, error) {
	if strings.Contains(key, h.match) {
		h.once.Do(h.hook)
	}
	return h.Store.Get(ctx, key)
}

func (h *readHook) GetRange(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	if strings.Contains(key, h.match) {
		h.once.Do(h.hook)
	}
	return h.Store.GetRange(ctx, key, offset, length)
}

// TestRestoreWhileTheReplacedWriterRemovesFiles checks that a writer takes
// over from one that still runs and, between the listing of its directory
// and the reading of it, removes the level 0 files that it has compacted.
func TestRestoreWhileTheReplacedWriterRemovesFiles(t *testing.T) {
	mem := objstore.NewMemory()
	old := openStore(t, mem, withFastCompaction)
	for i := range 20 {
		mustCommit(t, old, fmt.Sprintf("k/%02d", i))
	}
	// The next writer has listed the directory when it reads the first
	// file. It goes on when the level 0 files are gone.
	hooked := &readHook{Store: mem, match: old.root + "/ltx/"}
	hooked.hook = func() {
		// Litestream keeps the newest one, and the seal is beside it.
		// This runs on a goroutine of the restore, which must not end
		// the test.
		for deadline := time.Now().Add(time.Minute); countObjects(t, mem, old.root+"/ltx/0/") > 2; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Error("timed out waiting for the replaced writer to remove its level 0 files")
				return
			}
		}
	}
	next := openStore(t, hooked)
	if got := len(dump(t, next.Scan)); got != 20 {
		t.Errorf("the writer that took over has %d keys, want 20", got)
	}
	mustCommit(t, next, "after")
}

// TestFencedWhileOpening lets another writer claim the store while the first
// is still copying the database into its own directory. The first must not
// become the writer.
func TestFencedWhileOpening(t *testing.T) {
	ctx := t.Context()
	mem := objstore.NewMemory()
	mustCommit(t, openStore(t, mem), "k")

	var winner *Store
	hooked := &hookStore{Store: mem, match: generationRoot(testPrefix, 2) + "/ltx/"}
	hooked.hook = func() { winner = openStore(t, mem) }
	_, err := Open(ctx, Options{ObjectStore: hooked, Prefix: testPrefix, Dir: t.TempDir()})
	if !errors.Is(err, metastore.ErrFenced) {
		t.Fatalf("Open: got %v, want ErrFenced", err)
	}

	mustCommit(t, winner, "k2")
	next := openStore(t, mem)
	for _, key := range []string{"k", "k2"} {
		if v, err := next.Get(ctx, []byte(key)); err != nil || v == nil {
			t.Errorf("Get(%q) = %v, %v", key, v, err)
		}
	}
}

// TestFencedWhileSealing lets another writer claim the store, become the
// writer and remove the old directory before the first has sealed it. The
// first finds nothing to restore, and must say that it was replaced.
func TestFencedWhileSealing(t *testing.T) {
	ctx := t.Context()
	mem := objstore.NewMemory()
	first := openStore(t, mem)
	mustCommit(t, first, "k")

	hooked := &hookStore{Store: mem, match: first.root + "/ltx/0/"}
	hooked.hook = func() {
		openStore(t, mem)
		waitFor(t, "the old generation to be removed", func() bool {
			return countObjects(t, mem, first.root+"/") == 1
		})
	}
	_, err := Open(ctx, Options{ObjectStore: hooked, Prefix: testPrefix, Dir: t.TempDir()})
	if !errors.Is(err, metastore.ErrFenced) {
		t.Fatalf("Open: got %v, want ErrFenced", err)
	}
}

// TestOpenFailsWhenReplicaIsMissing checks that a replica that has vanished
// is reported, instead of silently starting an empty database.
func TestOpenFailsWhenReplicaIsMissing(t *testing.T) {
	ctx := t.Context()
	mem := objstore.NewMemory()
	s := openStore(t, mem)
	mustCommit(t, s, "k")
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	for obj, err := range mem.List(ctx, generationsRoot(testPrefix)) {
		if err != nil {
			t.Fatal(err)
		}
		if err := mem.Delete(ctx, obj.Key); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Open(ctx, Options{ObjectStore: mem, Prefix: testPrefix, Dir: t.TempDir()}); err == nil {
		t.Fatal("Open succeeded although the replica is gone")
	}
}

// countingStore counts requests by kind.
type countingStore struct {
	objstore.Store
	mu     sync.Mutex
	counts map[string]int
}

func (c *countingStore) count(op string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counts[op]++
}

func (c *countingStore) Put(ctx context.Context, key string, body io.Reader, opts objstore.PutOptions) (string, error) {
	switch {
	case strings.Contains(key, "/ltx/0/"):
		c.count("PUT")
	case strings.Contains(key, "/ltx/"):
		// Snapshots and compactions go by the clock, not by the commit.
		c.count("PUT of a higher level")
	default:
		c.count("PUT of something else")
	}
	return c.Store.Put(ctx, key, body, opts)
}

func (c *countingStore) Head(ctx context.Context, key string) (objstore.ObjectInfo, error) {
	c.count("HEAD")
	return c.Store.Head(ctx, key)
}

// TestRequestsPerCommit pins the cost of a commit: one upload. The head is
// not looked at.
func TestRequestsPerCommit(t *testing.T) {
	counting := &countingStore{Store: objstore.NewMemory(), counts: map[string]int{}}
	s := openStore(t, counting, func(o *Options) {
		// Keep compaction out of the count.
		o.Compaction.Intervals = []time.Duration{time.Hour}
	})
	counting.mu.Lock()
	clear(counting.counts)
	counting.mu.Unlock()

	const commits = 20
	for i := range commits {
		mustCommit(t, s, fmt.Sprintf("k/%02d", i))
	}
	counting.mu.Lock()
	defer counting.mu.Unlock()
	delete(counting.counts, "PUT of a higher level")
	if counting.counts["PUT"] != commits || len(counting.counts) != 1 {
		t.Errorf("%d commits took %v, want %d PUT and no HEAD", commits, counting.counts, commits)
	}
}

// TestReplacedWriterFailsAtTheSeal checks that a writer that was replaced
// cannot commit, although it does not look at the head: the upload fails.
func TestReplacedWriterFailsAtTheSeal(t *testing.T) {
	ctx := t.Context()
	mem := objstore.NewMemory()
	counting := &countingStore{Store: mem, counts: map[string]int{}}
	stale := openStore(t, counting)
	mustCommit(t, stale, "before")
	counting.mu.Lock()
	clear(counting.counts)
	counting.mu.Unlock()

	// Another process claims the store and seals the directory, and gets
	// no further.
	if _, _, err := claimHead(ctx, mem, headKey(testPrefix)); err != nil {
		t.Fatal(err)
	}
	if err := seal(ctx, newReplicaClient(mem, stale.root, nil)); err != nil {
		t.Fatal(err)
	}
	if err := commitKey(t, stale, "stale"); !errors.Is(err, metastore.ErrFenced) {
		t.Fatalf("Commit on the replaced writer: got %v, want ErrFenced", err)
	}
	counting.mu.Lock()
	heads := counting.counts["HEAD"]
	counting.mu.Unlock()
	if heads != 0 {
		t.Errorf("the replaced writer looked at the head %d times", heads)
	}

	// The next process finds the seal in place and what was committed
	// before it.
	next := openStore(t, mem)
	if v, err := next.Get(ctx, []byte("before")); err != nil || v == nil {
		t.Errorf("Get(before) = %v, %v", v, err)
	}
	if v, err := next.Get(ctx, []byte("stale")); err != nil || v != nil {
		t.Errorf("the commit of the replaced writer survived: %q, %v", v, err)
	}
}

// TestSealAfterACommitInBetween lets the writer commit between the listing
// of its directory and the seal. The seal must go after that commit, and the
// process that takes over must have it.
func TestSealAfterACommitInBetween(t *testing.T) {
	ctx := t.Context()
	mem := objstore.NewMemory()
	first := openStore(t, mem)
	mustCommit(t, first, "before")

	hooked := &hookStore{Store: mem, match: first.root + "/ltx/0/"}
	hooked.hook = func() { mustCommit(t, first, "between") }
	second := openStore(t, hooked)
	for _, key := range []string{"before", "between"} {
		if v, err := second.Get(ctx, []byte(key)); err != nil || v == nil {
			t.Errorf("Get(%q) = %v, %v", key, v, err)
		}
	}
	if err := commitKey(t, first, "after"); !errors.Is(err, metastore.ErrFenced) {
		t.Errorf("Commit on the replaced writer: got %v, want ErrFenced", err)
	}
	mustCommit(t, second, "second")
	if v, err := openStore(t, mem).Get(ctx, []byte("after")); err != nil || v != nil {
		t.Errorf("the commit of the replaced writer survived: %q, %v", v, err)
	}
}
