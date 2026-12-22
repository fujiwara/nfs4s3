package sqlitestore

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/superfly/ltx"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
)

// snapshotHold is a store whose snapshots of a database do not arrive while
// they are held: a writer then does not come to cut its chain.
type snapshotHold struct {
	*reads
	mu   sync.Mutex
	held chan struct{}
	// pass is a directory whose snapshots arrive all the same.
	pass string
	// refused is a prefix of keys that are not written.
	refused string
}

// refuse makes the writes under a prefix fail.
func (s *snapshotHold) refuse(prefix string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refused = prefix
}

func newSnapshotHold() *snapshotHold { return &snapshotHold{reads: newReads()} }

func (s *snapshotHold) hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held == nil {
		s.held = make(chan struct{})
	}
}

func (s *snapshotHold) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held != nil {
		close(s.held)
		s.held = nil
	}
}

// releaseOnly lets the snapshots of one directory arrive.
func (s *snapshotHold) releaseOnly(root string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pass = root
	if s.held != nil {
		close(s.held)
		s.held = make(chan struct{})
	}
}

func (s *snapshotHold) Put(ctx context.Context, key string, body io.Reader, opts objstore.PutOptions) (string, error) {
	s.mu.Lock()
	refused := s.refused != "" && strings.HasPrefix(key, s.refused)
	s.mu.Unlock()
	if refused {
		return "", fmt.Errorf("the test refuses %s", key)
	}
	for strings.Contains(key, "/ltx/9/") {
		s.mu.Lock()
		held := s.held
		if s.pass != "" && strings.HasPrefix(key, s.pass+"/") {
			held = nil
		}
		s.mu.Unlock()
		if held == nil {
			break
		}
		select {
		case <-held:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return s.reads.Put(ctx, key, body, opts)
}

func headOf(t *testing.T, store objstore.Store) head {
	t.Helper()
	h, _, found, err := readHead(t.Context(), store, headKey(testPrefix))
	if err != nil || !found {
		t.Fatalf("read the head: found=%t, %v", found, err)
	}
	return h
}

// files counts what a replica directory holds besides seals.
func files(t *testing.T, store objstore.Store, root string) int {
	t.Helper()
	n := 0
	for obj, err := range store.List(t.Context(), root+"/") {
		if err != nil {
			t.Fatal(err)
		}
		if !isSeal(obj) {
			n++
		}
	}
	return n
}

func wantKeys(t *testing.T, s *Store, what string, prefixes ...string) {
	t.Helper()
	for _, prefix := range prefixes {
		for i := range 10 {
			if key := fmt.Sprintf("%s/%d", prefix, i); !has(t, s, key) {
				t.Errorf("%s does not have %q", what, key)
			}
		}
	}
}

func commitTen(t *testing.T, s *Store, prefix string) {
	t.Helper()
	for i := range 10 {
		mustCommit(t, s, fmt.Sprintf("%s/%d", prefix, i))
	}
}

// TestChain checks a writer that takes over without copying the database:
// its directory continues the one before, a writer after it reads both, and
// the directories before go only when the directory of the writer has a
// snapshot and the head no longer names them. See tla/Takeover.tla,
// RemoveEarly and CutEarly.
func TestChain(t *testing.T) {
	store := newSnapshotHold()
	t.Cleanup(store.release)
	a := openStore(t, store)
	commitTen(t, a, "a")
	store.hold()

	b := openStore(t, store)
	if got := headOf(t, store); len(got.Chain) != 1 || got.Chain[0].Generation != 1 || got.Data != 2 {
		t.Fatalf("the head after a takeover is %+v, want the directory 2 that continues 1", got)
	}
	if n := countObjects(t, store, b.root+"/ltx/9/"); n != 0 {
		t.Errorf("the writer that took over put %d snapshots into its directory at its start", n)
	}
	wantKeys(t, b, "the writer that took over", "a")
	commitTen(t, b, "b")

	// It is replaced before its directory has a snapshot.
	c := openStore(t, store)
	if got := headOf(t, store); len(got.Chain) != 2 {
		t.Fatalf("the head after the second takeover is %+v, want a chain of two", got)
	}
	wantKeys(t, c, "the second writer that took over", "a", "b")
	commitTen(t, c, "c")
	if files(t, store, a.root) == 0 || files(t, store, b.root) == 0 {
		t.Fatal("a directory of the chain was removed before the chain was cut")
	}
	if err := commitKey(t, b, "late"); err == nil {
		t.Error("the writer that was replaced committed")
	}

	// The writers that were replaced stop here. One that goes on adds to
	// its directory whenever it likes, also after the directory was
	// removed: the first compacts on the clock, the second has a snapshot
	// and a commit on their way. What they leave then is for the next
	// writer to remove, and nothing this test can count.
	for _, replaced := range []*Store{a, b} {
		_ = replaced.Close(context.Background())
	}
	store.release()
	waitFor(t, "the chain to be cut", func() bool { return len(headOf(t, store).Chain) == 0 })
	if n := countObjects(t, store, c.root+"/ltx/9/"); n == 0 {
		t.Error("the chain was cut and the directory of the writer has no snapshot")
	}
	waitFor(t, "the directories of the chain to be removed", func() bool {
		return files(t, store, a.root) == 0 && files(t, store, b.root) == 0
	}, func() string {
		var keys []string
		for obj, err := range store.List(t.Context(), generationsRoot(testPrefix)) {
			if err == nil {
				keys = append(keys, obj.Key)
			}
		}
		return fmt.Sprintf("a=%s b=%s c=%s, left: %q", a.root, b.root, c.root, keys)
	})
	mustCommit(t, c, "after")

	// Now the directory of the writer alone holds everything. The next
	// writer continues it, and does not come to cut its chain before the
	// head is read here.
	store.hold()
	d := openStore(t, store)
	if got := headOf(t, store); len(got.Chain) != 1 || got.Chain[0].Generation != 3 {
		t.Errorf("the head after the cut and a takeover is %+v, want the directory 4 that continues 3", got)
	}
	wantKeys(t, d, "the writer after the cut", "a", "b", "c")
	if !has(t, d, "after") || has(t, d, "late") {
		t.Error("the writer after the cut has not what the one before had")
	}
	if got := len(dump(t, d.Scan)); got != 31 {
		t.Errorf("the writer after the cut has %d keys, want 31", got)
	}
}

// TestChainOfAReplacedWriter checks that a writer that was replaced while
// it wrote its snapshot neither cuts the chain nor removes a directory.
func TestChainOfAReplacedWriter(t *testing.T) {
	store := newSnapshotHold()
	t.Cleanup(store.release)
	a := openStore(t, store)
	commitTen(t, a, "a")
	store.hold()
	b := openStore(t, store)
	commitTen(t, b, "b")
	c := openStore(t, store)
	want := headOf(t, store)
	// Only the snapshot of the replaced writer arrives.
	store.releaseOnly(b.root)
	waitFor(t, "the snapshot of the replaced writer", func() bool {
		return countObjects(t, store, b.root+"/ltx/9/") > 0
	})
	waitFor(t, "the replaced writer to learn of it", func() bool { return b.fenced.Load() })
	time.Sleep(100 * time.Millisecond)
	if got := headOf(t, store); !got.equal(want) {
		t.Errorf("the head is %+v after the replaced writer had its snapshot, it was %+v", got, want)
	}
	if files(t, store, a.root) == 0 {
		t.Error("the replaced writer removed a directory")
	}
	commitTen(t, c, "c")
	d := openStore(t, store)
	wantKeys(t, d, "the next writer", "a", "b", "c")
}

// TestChainCompaction checks that a compaction of the writer that took over
// has the last transaction of the directory before: Litestream reads that
// one from the file that tells it where the database is.
func TestChainCompaction(t *testing.T) {
	// The first writer does not get to compact: Litestream compacts on
	// the clock, every 30 s by default, and once when it starts, which on
	// a busy machine is after the commits. Either would make this the
	// other case, so the store refuses the files of its level 1.
	t.Run("the directory before has only level 0 files", func(t *testing.T) {
		testChainCompaction(t, func(o *Options) {
			o.Compaction = Compaction{Intervals: []time.Duration{24 * time.Hour}}
		}, false)
	})
	// Then the compaction of the new writer begins after that transaction,
	// and the file of the directory before is the one that holds it.
	t.Run("the directory before was compacted", func(t *testing.T) {
		testChainCompaction(t, withFastCompaction, true)
	})
}

func testChainCompaction(t *testing.T, first func(*Options), compacted bool) {
	store := newSnapshotHold()
	t.Cleanup(store.release)
	a := openStore(t, store, first)
	if !compacted {
		// Before its first commit the writer has nothing to compact.
		store.refuse(a.root + "/ltx/1/")
	}
	commitTen(t, a, "a")
	// The last transaction of the first writer fills pages of its own.
	big := bytes.Repeat([]byte("0123456789abcdef"), 4096)
	var batch metastore.Batch
	batch.Put([]byte("big"), big)
	if err := a.Commit(t.Context(), &batch); err != nil {
		t.Fatal(err)
	}
	last := ltx.TXID(headLast(t, store, a))
	// level1 reports whether a level 1 file of a writer satisfies a
	// condition on the transactions it holds.
	level1 := func(s *Store, cond func(lo, hi ltx.TXID) bool) bool {
		for obj, err := range store.List(t.Context(), s.root+"/ltx/1/") {
			if err != nil {
				t.Fatal(err)
			}
			name := obj.Key[strings.LastIndex(obj.Key, "/")+1:]
			if lo, hi, err := ltx.ParseFilename(name); err == nil && cond(lo, hi) {
				return true
			}
		}
		return false
	}
	covers := func(lo, hi ltx.TXID) bool { return lo <= last && last <= hi }
	if compacted {
		waitFor(t, "the first writer to compact its last transaction", func() bool { return level1(a, covers) })
	}
	store.hold()
	// A writer that goes on after its last commit of this test removes the
	// level 0 files that it has compacted, also while the next one reads
	// its directory: that one then begins again, and on a busy machine
	// gives up.
	stop := func(s *Store) {
		t.Helper()
		if err := s.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	stop(a)

	b := openStore(t, store, withFastCompaction)
	commitTen(t, b, "b")
	if compacted {
		waitFor(t, "a compaction of what the new writer wrote", func() bool {
			return level1(b, func(lo, hi ltx.TXID) bool { return lo > last })
		})
	} else {
		waitFor(t, "a compaction over the last transaction of the directory before", func() bool {
			return level1(b, covers)
		}, func() string {
			var keys []string
			for obj, err := range store.List(t.Context(), generationsRoot(testPrefix)) {
				if err == nil {
					keys = append(keys, obj.Key)
				}
			}
			return fmt.Sprintf("the last transaction is %s, the writer has %s, there are: %q", last, b.root, keys)
		})
	}
	stop(b)

	c := openStore(t, store)
	got, err := c.Get(t.Context(), []byte("big"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, big) {
		t.Errorf("the value of the last transaction before the takeover has %d bytes after a compaction, want the %d that were written", len(got), len(big))
	}
	wantKeys(t, c, "the writer after the compaction", "a", "b")
	var check string
	if err := c.rdb.QueryRowContext(t.Context(), "PRAGMA integrity_check").Scan(&check); err != nil || check != "ok" {
		t.Errorf("integrity check: %q, %v", check, err)
	}
}

// headLast is the last transaction of the directory of a writer.
func headLast(t *testing.T, store objstore.Store, s *Store) uint64 {
	t.Helper()
	l, err := newReplicaClient(store, s.root, nil).list(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return uint64(l.last)
}

// TestChainFollower checks that a follower goes on with its copy when
// another process takes over, and takes over itself with what all of them
// wrote.
func TestChainFollower(t *testing.T) {
	store := newSnapshotHold()
	t.Cleanup(store.release)
	a := openStore(t, store)
	commitTen(t, a, "a")
	// What the follower reads, apart from what the writers read.
	read := newReadsOf(store)
	f := startFollower(t, read)
	waitFor(t, "the follower to restore", func() bool { return f.Status().Restored })
	// It has begun to follow when it has applied something.
	mustCommit(t, a, "a/more")
	waitFor(t, "the follower to follow", func() bool { return f.Status().TXID >= headLast2(t, store) })
	store.hold()
	read.reset()

	b := openStore(t, store)
	commitTen(t, b, "b")
	waitFor(t, "the follower to follow the new writer", func() bool {
		st := f.Status()
		return st.Generation == 2 && st.Restored && st.TXID >= headLast2(t, store)
	})
	// The chain is cut, and the follower goes on.
	store.release()
	waitFor(t, "the chain to be cut", func() bool { return len(headOf(t, store).Chain) == 0 })
	commitTen(t, b, "c")
	waitFor(t, "the follower to follow after the cut", func() bool {
		st := f.Status()
		return st.Generation == 2 && st.Restored && st.TXID >= headLast2(t, store)
	})
	if n := read.snapshots.Load(); n != 0 {
		t.Errorf("the follower read %d snapshots when the writer changed, want none", n)
	}
	f.Close()
	commitTen(t, b, "d")

	s := promote(t, f)
	if n := read.snapshots.Load(); n != 0 {
		t.Errorf("the follower read %d snapshots until it took over, want none", n)
	}
	wantKeys(t, s, "the promoted follower", "a", "b", "c", "d")
	if got := len(dump(t, s.Scan)); got != 41 {
		t.Errorf("the promoted follower has %d keys, want 41", got)
	}
	mustCommit(t, s, "new")
	next := openStore(t, store)
	wantKeys(t, next, "the writer after the promoted follower", "a", "b", "c", "d")
	if !has(t, next, "new") {
		t.Error("the writer after the promoted follower has not what it committed")
	}
}

// headLast2 is the last transaction of the replica that the head names.
func headLast2(t *testing.T, store objstore.Store) uint64 {
	t.Helper()
	l, err := headClient(store, testPrefix, headOf(t, store), nil).list(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return uint64(l.last)
}

// TestRemoveOtherGenerations checks that a writer removes the directories
// before its own, and not that of a process that claimed the store after
// it. See tla/Takeover.tla, RemoveAny.
func TestRemoveOtherGenerations(t *testing.T) {
	mem := objstore.NewMemory()
	for generation := uint64(1); generation <= 3; generation++ {
		key := generationRoot(testPrefix, generation) + "/ltx/0/0000000000000001-0000000000000001.ltx"
		if _, err := mem.Put(t.Context(), key, strings.NewReader("x"), objstore.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeOtherGenerations(t.Context(), mem, testPrefix, 2); err != nil {
		t.Fatal(err)
	}
	for generation, want := range map[uint64]int{1: 0, 2: 1, 3: 1} {
		if got := files(t, mem, generationRoot(testPrefix, generation)); got != want {
			t.Errorf("the directory of generation %d holds %d files after the writer 2 removed the others, want %d", generation, got, want)
		}
	}
}
