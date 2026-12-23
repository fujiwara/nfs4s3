package sqlitestore

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
)

func withAlive(o *Options) { o.AliveInterval = 10 * time.Millisecond }

// guarded opens as a process does that must not take the store away from
// a writer that is alive.
func guarded(t *testing.T, store objstore.Store, wait time.Duration) (*Store, error) {
	t.Helper()
	s, err := Open(t.Context(), Options{
		ObjectStore: store, Prefix: testPrefix, Dir: t.TempDir(), FenceCheckInterval: -1,
		AliveInterval: 10 * time.Millisecond, Guard: true, GuardWait: wait,
	})
	if err == nil {
		t.Cleanup(func() { _ = s.Close(context.Background()) })
	}
	return s, err
}

// A start that is to leave a live writer alone finds it and fails, and the
// writer goes on.
func TestGuardLeavesALiveWriter(t *testing.T) {
	store := objstore.NewMemory()
	first := openStore(t, store, withAlive)
	mustCommit(t, first, "a")

	// The wait ends when the writer says once more that it is alive.
	_, err := guarded(t, store, time.Minute)
	var inUse *InUseError
	if !errors.As(err, &inUse) {
		t.Fatalf("the second start: %v, want it to find the store in use", err)
	}
	if inUse.PID != os.Getpid() || inUse.Host != hostname() || inUse.Started.IsZero() {
		t.Errorf("the writer that was found: %+v", inUse)
	}
	if err := first.checkHead(t.Context()); err != nil {
		t.Errorf("the writer after the start that failed: %v", err)
	}
	mustCommit(t, first, "b")
}

// A writer that stopped is not waited for, and what it said is gone.
func TestGuardAfterAStop(t *testing.T) {
	store := objstore.NewMemory()
	first := openStore(t, store, withAlive)
	mustCommit(t, first, "a")
	if err := first.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := countObjects(t, store, aliveRoot(testPrefix)); n != 0 {
		t.Errorf("%d objects of writers that are alive after the stop", n)
	}
	// With a writer that is alive this would take the minute.
	second, err := guarded(t, store, time.Minute)
	if err != nil {
		t.Fatalf("the start after the stop: %v", err)
	}
	mustCommit(t, second, "b")
	if n := countObjects(t, store, aliveRoot(testPrefix)); n != 1 {
		t.Errorf("%d objects of writers that are alive, want that of the writer", n)
	}
}

// A writer that was killed says nothing more: the next start takes over,
// and removes what the writer left.
func TestGuardAfterAKill(t *testing.T) {
	store := objstore.NewMemory()
	first := openStore(t, store, withAlive)
	mustCommit(t, first, "a")
	// As good as killed, for whoever looks at the object store.
	first.stopBeat()
	<-first.beating

	second, err := guarded(t, store, 50*time.Millisecond)
	if err != nil {
		t.Fatalf("the start after the kill: %v", err)
	}
	mustCommit(t, second, "b")
	if err := commitKey(t, first, "c"); !errors.Is(err, metastore.ErrFenced) {
		t.Errorf("a commit of the writer that was replaced: %v", err)
	}
	waitFor(t, "what the killed writer said to be removed", func() bool {
		return countObjects(t, store, aliveRoot(testPrefix)) == 1
	})
}

// Without the guard a start takes the store over as before, and the writer
// that was replaced stops saying that it is alive.
func TestTakeoverFromALiveWriter(t *testing.T) {
	store := objstore.NewMemory()
	first := openStore(t, store, withAlive)
	mustCommit(t, first, "a")
	second := openStore(t, store, withAlive)
	mustCommit(t, second, "b")
	if err := commitKey(t, first, "c"); !errors.Is(err, metastore.ErrFenced) {
		t.Fatalf("a commit of the writer that was replaced: %v", err)
	}
	// The next one finds the second, not the first.
	_, err := guarded(t, store, time.Minute)
	if _, ok := errors.AsType[*InUseError](err); !ok {
		t.Fatalf("the third start: %v, want it to find the store in use", err)
	}
	mustCommit(t, second, "d")
}
