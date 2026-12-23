package sqlitestore

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
)

func withNote(o *Options) { o.Note = true }

// guarded opens as a process does that must not take the store away from
// a writer that has not stopped.
func guarded(t *testing.T, store objstore.Store) (*Store, error) {
	t.Helper()
	s, err := Open(t.Context(), Options{
		ObjectStore: store, Prefix: testPrefix, Dir: t.TempDir(), FenceCheckInterval: -1,
		Note: true, Guard: true,
	})
	if err == nil {
		t.Cleanup(func() { _ = s.Close(context.Background()) })
	}
	return s, err
}

func wantInUse(t *testing.T, err error) *InUseError {
	t.Helper()
	var inUse *InUseError
	if !errors.As(err, &inUse) {
		t.Fatalf("the start: %v, want it to find the store in use", err)
	}
	return inUse
}

// rewriteOwner changes the note of the writer, as if another process had
// left it.
func rewriteOwner(t *testing.T, store objstore.Store, s *Store, change func(*owner)) {
	t.Helper()
	o, found, err := readOwner(t.Context(), store, s.ownerKey)
	if err != nil || !found {
		t.Fatalf("the note of the writer: found %v, %v", found, err)
	}
	change(&o)
	if err := writeOwner(t.Context(), store, s.ownerKey, o); err != nil {
		t.Fatal(err)
	}
}

// A start that is to leave a writer alone finds its note and fails, and
// the writer goes on.
func TestGuardLeavesTheWriter(t *testing.T) {
	store := objstore.NewMemory()
	first := openStore(t, store, withNote)
	mustCommit(t, first, "a")

	_, err := guarded(t, store)
	inUse := wantInUse(t, err)
	if inUse.PID != os.Getpid() || inUse.Node == "" || inUse.Started.IsZero() {
		t.Errorf("the writer that was found: %+v", inUse)
	}
	if err := first.checkHead(t.Context()); err != nil {
		t.Errorf("the writer after the start that failed: %v", err)
	}
	mustCommit(t, first, "b")
}

// A writer that stopped took its note back.
func TestGuardAfterAStop(t *testing.T) {
	store := objstore.NewMemory()
	first := openStore(t, store, withNote)
	mustCommit(t, first, "a")
	if err := first.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := countObjects(t, store, ownerRoot(testPrefix)); n != 0 {
		t.Errorf("%d notes after the stop", n)
	}
	second, err := guarded(t, store)
	if err != nil {
		t.Fatalf("the start after the stop: %v", err)
	}
	mustCommit(t, second, "b")
	if n := countObjects(t, store, ownerRoot(testPrefix)); n != 1 {
		t.Errorf("%d notes, want that of the writer", n)
	}
}

// A writer that was killed left its note. On its own host the next start
// sees that its process is gone; elsewhere nobody can know.
func TestGuardAfterAKill(t *testing.T) {
	// A process that has ended.
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	ended := cmd.Process.Pid

	for name, c := range map[string]struct {
		change func(*owner)
		gone   bool
	}{
		"the process is gone":              {func(o *owner) { o.PID = ended }, true},
		"another process has had the ID":   {func(o *owner) { writers.Delete(o.Writer) }, true},
		"the host has booted since":        {func(o *owner) { o.Boot = "other" }, true},
		"the process is there":             {func(o *owner) { o.PID = os.Getppid() }, false},
		"another node":                     {func(o *owner) { o.Node = "elsewhere" }, false},
		"another node, a process not here": {func(o *owner) { o.Node, o.PID = "elsewhere", ended }, false},
	} {
		t.Run(name, func(t *testing.T) {
			store := objstore.NewMemory()
			first := openStore(t, store, withNote)
			mustCommit(t, first, "a")
			rewriteOwner(t, store, first, c.change)
			second, err := guarded(t, store)
			if !c.gone {
				wantInUse(t, err)
				mustCommit(t, first, "b")
				return
			}
			if err != nil {
				t.Fatalf("the start after the kill: %v", err)
			}
			mustCommit(t, second, "b")
			if err := commitKey(t, first, "c"); !errors.Is(err, metastore.ErrFenced) {
				t.Errorf("a commit of the writer that was replaced: %v", err)
			}
			waitFor(t, "the note of the killed writer to be removed", func() bool {
				return countObjects(t, store, ownerRoot(testPrefix)) == 1
			})
		})
	}
}

// Without the guard a start takes the store over as before, and the next
// one finds the new writer.
func TestTakeoverFromAWriter(t *testing.T) {
	store := objstore.NewMemory()
	first := openStore(t, store, withNote)
	mustCommit(t, first, "a")
	second := openStore(t, store, withNote)
	mustCommit(t, second, "b")
	if err := commitKey(t, first, "c"); !errors.Is(err, metastore.ErrFenced) {
		t.Fatalf("a commit of the writer that was replaced: %v", err)
	}
	// The writer that was replaced takes back its own note only.
	if err := first.Close(t.Context()); err != nil && !errors.Is(err, metastore.ErrFenced) {
		t.Fatal(err)
	}
	_, err := guarded(t, store)
	wantInUse(t, err)
	mustCommit(t, second, "d")
}

// The node is what the process was given, and a process of another node
// cannot tell whether the writer is gone.
func TestGuardKnowsItsNode(t *testing.T) {
	store := objstore.NewMemory()
	first := openStore(t, store, withNote, func(o *Options) { o.Node = "node-a" })
	mustCommit(t, first, "a")
	// As if its process had ended without a stop.
	writers.Delete(first.writer)

	open := func(node string) (*Store, error) {
		s, err := Open(t.Context(), Options{
			ObjectStore: store, Prefix: testPrefix, Dir: t.TempDir(), FenceCheckInterval: -1,
			Note: true, Guard: true, Node: node,
		})
		if err == nil {
			t.Cleanup(func() { _ = s.Close(context.Background()) })
		}
		return s, err
	}
	_, err := open("node-b")
	if inUse := wantInUse(t, err); inUse.Node != "node-a" {
		t.Errorf("the writer that was found: %+v", inUse)
	}
	second, err := open("node-a")
	if err != nil {
		t.Fatalf("the start on the node of the writer that is gone: %v", err)
	}
	mustCommit(t, second, "b")
}
