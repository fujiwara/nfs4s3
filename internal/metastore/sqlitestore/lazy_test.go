package sqlitestore

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
)

func withLazy(d time.Duration) func(*Options) {
	return func(o *Options) {
		o.LazyInterval = d
		// Keep compaction out of the counts.
		o.Compaction.Intervals = []time.Duration{time.Hour}
	}
}

func commitLazy(t *testing.T, s *Store, key string) {
	t.Helper()
	var b metastore.Batch
	b.Put([]byte(key), []byte("v"))
	if err := s.CommitLazy(t.Context(), &b); err != nil {
		t.Fatalf("CommitLazy(%q): %v", key, err)
	}
}

func has(t *testing.T, s *Store, key string) bool {
	t.Helper()
	v, err := s.Get(t.Context(), []byte(key))
	if err != nil {
		t.Fatalf("Get(%q): %v", key, err)
	}
	return v != nil
}

func newCounting() *countingStore {
	return &countingStore{Store: objstore.NewMemory(), counts: map[string]int{}}
}

func (c *countingStore) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.counts)
}

func (c *countingStore) puts() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.counts["PUT"]
}

// TestLazyCommitsShareAnUpload checks that lazy commits are readable at once
// and uploaded by the next commit that waits, all in one file.
func TestLazyCommitsShareAnUpload(t *testing.T) {
	counting := newCounting()
	s := openStore(t, counting, withLazy(time.Hour))
	counting.reset()

	const lazy = 20
	for i := range lazy {
		commitLazy(t, s, fmt.Sprintf("lazy/%02d", i))
	}
	if !has(t, s, "lazy/00") || !has(t, s, fmt.Sprintf("lazy/%02d", lazy-1)) {
		t.Fatal("a lazy commit cannot be read")
	}
	if n := counting.puts(); n != 0 {
		t.Fatalf("%d lazy commits took %d uploads, want none", lazy, n)
	}
	mustCommit(t, s, "sync")
	if n := counting.puts(); n != 1 {
		t.Errorf("the commit after %d lazy ones took %d uploads, want 1", lazy, n)
	}
	if st := s.Stats(); st.Commits != 1 || st.Batches != lazy+1 {
		t.Errorf("stats say %d commits of %d batches, want 1 of %d", st.Commits, st.Batches, lazy+1)
	}

	// What a new writer finds is what was uploaded.
	next := openStore(t, counting)
	if !has(t, next, "lazy/00") || !has(t, next, "sync") {
		t.Error("the next writer does not see commits that were uploaded")
	}
}

// TestLazyCommitIsLostWithoutSync pins what lazy means: a writer that is
// replaced before the upload loses the commit, and Sync prevents that.
func TestLazyCommitIsLostWithoutSync(t *testing.T) {
	store := objstore.NewMemory()
	s := openStore(t, store, withLazy(time.Hour))
	commitLazy(t, s, "synced")
	if err := s.Sync(t.Context()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	commitLazy(t, s, "lost")

	next := openStore(t, store)
	if !has(t, next, "synced") {
		t.Error("a lazy commit is missing after Sync")
	}
	if has(t, next, "lost") {
		t.Error("a lazy commit that was never uploaded is there")
	}
}

// TestSyncWithNothingToDo checks that Sync costs nothing when every commit is
// uploaded already.
func TestSyncWithNothingToDo(t *testing.T) {
	counting := newCounting()
	s := openStore(t, counting, withLazy(time.Hour))
	mustCommit(t, s, "k")
	counting.reset()
	for range 3 {
		if err := s.Sync(t.Context()); err != nil {
			t.Fatalf("Sync: %v", err)
		}
	}
	counting.mu.Lock()
	defer counting.mu.Unlock()
	// A compaction goes by the clock, not by Sync.
	delete(counting.counts, "PUT of a higher level")
	if len(counting.counts) != 0 {
		t.Errorf("Sync with nothing to do took %v", counting.counts)
	}
}

// TestLazyInterval checks that lazy commits are uploaded on their own after
// the interval.
func TestLazyInterval(t *testing.T) {
	counting := newCounting()
	s := openStore(t, counting, withLazy(50*time.Millisecond))
	counting.reset()
	commitLazy(t, s, "a")
	commitLazy(t, s, "b")
	waitFor(t, "the upload of the lazy commits", func() bool { return counting.puts() == 1 })

	// The interval starts again with the next lazy commit.
	commitLazy(t, s, "c")
	waitFor(t, "the second upload", func() bool { return counting.puts() == 2 })
	next := openStore(t, counting)
	if !has(t, next, "a") || !has(t, next, "c") {
		t.Error("the next writer does not see commits that were uploaded")
	}
}

// TestCloseUploadsLazyCommits checks that a store that is closed leaves
// nothing behind.
func TestCloseUploadsLazyCommits(t *testing.T) {
	store := objstore.NewMemory()
	s := openStore(t, store, withLazy(time.Hour))
	commitLazy(t, s, "k")
	if err := s.Close(t.Context()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if next := openStore(t, store); !has(t, next, "k") {
		t.Error("a lazy commit is missing after Close")
	}
}

// TestLazyWithoutInterval checks that CommitLazy waits for the upload when
// the store has no interval.
func TestLazyWithoutInterval(t *testing.T) {
	counting := newCounting()
	s := openStore(t, counting, withLazy(0))
	counting.reset()
	commitLazy(t, s, "k")
	if n := counting.puts(); n != 1 {
		t.Errorf("the commit took %d uploads before it returned, want 1", n)
	}
}

// TestFencedLazyWriter checks that a writer that was replaced finds out when
// its lazy commits are uploaded, and fails from then on.
func TestFencedLazyWriter(t *testing.T) {
	store := objstore.NewMemory()
	old := openStore(t, store, withLazy(time.Hour))
	mustCommit(t, old, "before")
	openStore(t, store)
	commitLazy(t, old, "lost")
	if err := old.Sync(t.Context()); !errors.Is(err, metastore.ErrFenced) {
		t.Fatalf("Sync of a replaced writer: %v, want ErrFenced", err)
	}
	var b metastore.Batch
	b.Put([]byte("after"), []byte("v"))
	if err := old.CommitLazy(t.Context(), &b); !errors.Is(err, metastore.ErrFenced) {
		t.Errorf("CommitLazy of a fenced writer: %v, want ErrFenced", err)
	}
}

// TestSyncWaitsForACommitOnItsWay checks Sync on a store without lazy
// commits: a commit is applied, and readers see it, before its upload has
// arrived, and Sync must not return before that.
func TestSyncWaitsForACommitOnItsWay(t *testing.T) {
	for _, pipeline := range []int{1, 4} {
		t.Run(fmt.Sprint("pipeline ", pipeline), func(t *testing.T) {
			gated := &gateStore{Store: objstore.NewMemory()}
			s := openStore(t, gated, withPipeline(pipeline))
			gated.hold()
			committed := commitAsync(t, s, "k")
			gate := gated.waitGates(t, 1)[0]
			waitFor(t, "the commit to be applied", func() bool {
				v, err := s.Get(t.Context(), []byte("k"))
				return err == nil && v != nil
			})
			synced := make(chan error, 1)
			go func() { synced <- s.Sync(context.Background()) }()
			if !pending(synced) {
				t.Fatal("Sync returned while a commit that readers see is not uploaded")
			}
			gate.pass <- nil
			if err := <-synced; err != nil {
				t.Fatalf("Sync: %v", err)
			}
			if err := <-committed; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestSyncBehindAnUploadThatWasGivenUp is tla/Lazy.fails.cfg: the store is
// closed while a commit cannot be uploaded, and a Sync waits behind it.
func TestSyncBehindAnUploadThatWasGivenUp(t *testing.T) {
	for _, lazy := range []time.Duration{0, time.Hour} {
		t.Run(fmt.Sprint("lazy ", lazy), func(t *testing.T) {
			inject := objstore.NewInject(objstore.NewMemory())
			s := openStore(t, inject, withLazy(lazy))
			down := errors.New("the object store is down")
			inject.SetHook(func(op objstore.Op, key string) error {
				if op == objstore.OpPut {
					return down
				}
				return nil
			})
			committed := commitAsync(t, s, "k")
			waitFor(t, "the upload to be tried again", func() bool { return s.Stats().SyncRetries > 0 })
			synced := make(chan error, 1)
			go func() { synced <- s.Sync(context.Background()) }()
			// The Sync is queued behind the commit.
			time.Sleep(50 * time.Millisecond)
			closed := make(chan error, 1)
			go func() { closed <- s.Close(context.Background()) }()
			if err := <-committed; !errors.Is(err, metastore.ErrClosed) {
				t.Errorf("Commit = %v, want %v", err, metastore.ErrClosed)
			}
			if err := <-synced; err == nil {
				t.Error("Sync succeeded behind a commit that is not in S3")
			}
			<-closed
		})
	}
}

// TestLazyCommitDuringAnUpload checks that an upload holds up nobody who
// does not wait for it: a lazy commit is applied and answered while the
// upload of another commit is under way.
func TestLazyCommitDuringAnUpload(t *testing.T) {
	gated := &gateStore{Store: objstore.NewMemory()}
	s := openStore(t, gated, withPipeline(1), withLazy(time.Hour))
	// Before the store is closed, also when the test fails.
	t.Cleanup(gated.release)
	gated.hold()
	committed := commitAsync(t, s, "waits")
	gate := gated.waitGates(t, 1)[0]

	answered := make(chan error, 1)
	go func() {
		var b metastore.Batch
		b.Put([]byte("lazy"), []byte("v"))
		answered <- s.CommitLazy(context.Background(), &b)
	}()
	select {
	case err := <-answered:
		if err != nil {
			t.Fatalf("CommitLazy: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("a lazy commit waits for the upload of another commit")
	}
	if !pending(committed) {
		t.Error("the commit was answered before its upload arrived")
	}
	gate.pass <- nil
	if err := <-committed; err != nil {
		t.Fatal(err)
	}
	if !has(t, s, "lazy") {
		t.Error("the lazy commit cannot be read")
	}
}

// TestCommitDuringAnUpload is tla/Lazy.joins.fails.cfg: a commit that is
// applied while an upload is under way is not in that upload, and must not
// be answered with it.
func TestCommitDuringAnUpload(t *testing.T) {
	gated := &gateStore{Store: objstore.NewMemory()}
	s := openStore(t, gated, withPipeline(1))
	t.Cleanup(gated.release)
	gated.hold()
	first := commitAsync(t, s, "first")
	gates := gated.waitGates(t, 1)
	second := commitAsync(t, s, "second")
	waitFor(t, "the second commit to be applied", func() bool { return has(t, s, "second") })

	gates[0].pass <- nil
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if !pending(second) {
		t.Fatal("a commit was answered with an upload that began before it was applied")
	}
	gates = gated.waitGates(t, 2)
	gates[1].pass <- nil
	if err := <-second; err != nil {
		t.Fatal(err)
	}

	// What a new writer finds is what was uploaded.
	gated.release()
	next := openStore(t, gated)
	if !has(t, next, "first") || !has(t, next, "second") {
		t.Error("the next writer does not see commits that were answered")
	}
}
