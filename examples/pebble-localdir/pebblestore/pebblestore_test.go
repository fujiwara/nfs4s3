package pebblestore_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/examples/pebble-localdir/pebblestore"
	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/metastore/metastoretest"
)

// backend opens writers on one directory, each taking over from the one
// before, as the suite wants.
type backend struct{ dir string }

func (b backend) Open(t testing.TB) (metastore.Store, error) {
	s, err := pebblestore.Open(t.Context(), pebblestore.Options{Dir: b.dir, Takeover: true})
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { s.Close(context.Background()) })
	return s, nil
}

func TestConformance(t *testing.T) {
	metastoretest.Run(t, func(t *testing.T) metastoretest.Backend {
		return backend{dir: t.TempDir()}
	})
}

func open(t *testing.T, opts pebblestore.Options) *pebblestore.Store {
	t.Helper()
	s, err := pebblestore.Open(t.Context(), opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close(context.Background()) })
	return s
}

func put(t *testing.T, s *pebblestore.Store, key, value string) {
	t.Helper()
	var b metastore.Batch
	b.Put([]byte(key), []byte(value))
	if err := s.Commit(t.Context(), &b); err != nil {
		t.Fatalf("Commit: %v", err)
	}
}

// TestInUse: without Takeover a store that is open stays with its writer,
// which goes on; once that has closed, the store can be opened.
func TestInUse(t *testing.T) {
	dir := t.TempDir()
	first := open(t, pebblestore.Options{Dir: dir})
	put(t, first, "a", "1")
	if _, err := pebblestore.Open(t.Context(), pebblestore.Options{Dir: dir}); !errors.Is(err, pebblestore.ErrInUse) {
		t.Fatalf("Open of a store in use: %v, want ErrInUse", err)
	}
	put(t, first, "b", "2")
	if err := first.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	second := open(t, pebblestore.Options{Dir: dir})
	for key, want := range map[string]string{"a": "1", "b": "2"} {
		if got, err := second.Get(t.Context(), []byte(key)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v, want %q", key, got, err, want)
		}
	}
}

// TestOnFenced: the writer is told that it was replaced, without being
// asked for anything.
func TestOnFenced(t *testing.T) {
	dir := t.TempDir()
	fenced := make(chan struct{})
	first := open(t, pebblestore.Options{Dir: dir, OnFenced: func() { close(fenced) }})
	put(t, first, "a", "1")
	open(t, pebblestore.Options{Dir: dir, Takeover: true})
	select {
	case <-fenced:
	case <-time.After(time.Minute):
		t.Fatal("the writer that was replaced was not told")
	}
	if err := first.Close(t.Context()); err != nil {
		t.Errorf("Close of a fenced store: %v", err)
	}
}

// TestLazy: a lazy batch is read at once, and is there after the store was
// opened again once Sync has returned.
func TestLazy(t *testing.T) {
	dir := t.TempDir()
	// An interval that never passes: only Sync makes the batch durable.
	s := open(t, pebblestore.Options{Dir: dir, LazyInterval: time.Hour})
	var b metastore.Batch
	b.Put([]byte("lazy"), []byte("1"))
	if err := s.CommitLazy(t.Context(), &b); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(t.Context(), []byte("lazy")); err != nil || string(got) != "1" {
		t.Fatalf("lazy = %q, %v", got, err)
	}
	if err := s.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	next := open(t, pebblestore.Options{Dir: dir, Takeover: true})
	if got, err := next.Get(t.Context(), []byte("lazy")); err != nil || string(got) != "1" {
		t.Errorf("lazy after the takeover = %q, %v", got, err)
	}
	if st := next.Stats(); st.Commits != 0 || !st.PendingSince.IsZero() {
		t.Errorf("stats of a store that committed nothing: %+v", st)
	}
	put(t, next, "x", "1")
	if st := next.Stats(); st.Commits != 1 {
		t.Errorf("stats after a commit: %+v", st)
	}
}

// TestKilledWriter: a writer that is killed leaves its lock with it, and
// what it committed is there for the next one, without a takeover.
func TestKilledWriter(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestWriterProcess$")
	cmd.Env = append(os.Environ(), "PEBBLESTORE_TEST_WRITER="+dir)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	// The process says when it has committed.
	buf := make([]byte, 16)
	if n, err := out.Read(buf); err != nil || string(buf[:n]) != "committed\n" {
		t.Fatalf("the writer said %q, %v", buf[:n], err)
	}
	if _, err := pebblestore.Open(t.Context(), pebblestore.Options{Dir: dir}); !errors.Is(err, pebblestore.ErrInUse) {
		t.Fatalf("Open while the writer is alive: %v, want ErrInUse", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	s := open(t, pebblestore.Options{Dir: dir})
	if got, err := s.Get(t.Context(), []byte("from-the-killed")); err != nil || string(got) != "1" {
		t.Errorf("what the killed writer committed = %q, %v", got, err)
	}
}

// TestWriterProcess is the process of TestKilledWriter: it commits, says so,
// and waits to be killed.
func TestWriterProcess(t *testing.T) {
	dir := os.Getenv("PEBBLESTORE_TEST_WRITER")
	if dir == "" {
		t.Skip("run by TestKilledWriter")
	}
	s, err := pebblestore.Open(context.Background(), pebblestore.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	var b metastore.Batch
	b.Put([]byte("from-the-killed"), []byte("1"))
	if err := s.Commit(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	os.Stdout.WriteString("committed\n")
	select {}
}
