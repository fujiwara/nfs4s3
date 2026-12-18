package sqlitestore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
)

// TestWriteLTXFileIsIdempotent checks that writing the same file again, as a
// retry after a lost response does, is not taken for another writer.
func TestWriteLTXFileIsIdempotent(t *testing.T) {
	ctx := t.Context()
	mem := objstore.NewMemory()
	s, err := Open(ctx, Options{ObjectStore: mem, Prefix: "meta", Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(ctx)

	// The snapshot that Open has just written is a valid LTX file.
	client := newReplicaClient(mem, s.root, slog.New(slog.DiscardHandler))
	rc, err := client.OpenLTXFile(ctx, 9, 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatal(err)
	}

	// Any valid LTX file will do as the content of a level 0 file.
	if _, err := client.WriteLTXFile(ctx, 0, 100, 100, bytes.NewReader(data)); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if _, err := client.WriteLTXFile(ctx, 0, 100, 100, bytes.NewReader(data)); err != nil {
		t.Errorf("rewriting the same content: %v", err)
	}
	other := bytes.Clone(data)
	other[len(other)-1] ^= 0xff
	if _, err := client.WriteLTXFile(ctx, 0, 100, 100, bytes.NewReader(other)); !errors.Is(err, objstore.ErrPreconditionFailed) {
		t.Errorf("writing different content: got %v, want ErrPreconditionFailed", err)
	}
}

// failingStore fails the next writes with an error that is not a lost
// conditional write.
type failingStore struct {
	objstore.Store
	failures atomic.Int32
}

func (f *failingStore) Put(ctx context.Context, key string, body io.Reader, opts objstore.PutOptions) (string, error) {
	if f.failures.Add(-1) >= 0 {
		return "", errors.New("injected failure")
	}
	return f.Store.Put(ctx, key, body, opts)
}

// TestCommitRetriesSync checks that a commit outlasts a failure of the object
// store: it returns once the batch has been persisted, not before.
func TestCommitRetriesSync(t *testing.T) {
	ctx := t.Context()
	flaky := &failingStore{Store: objstore.NewMemory()}
	var observed atomic.Int64
	open := func() *Store {
		t.Helper()
		s, err := Open(ctx, Options{ObjectStore: flaky, Prefix: "meta", Dir: t.TempDir(), OnCommit: func(batches int, d time.Duration) {
			observed.Add(int64(batches))
		}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close(context.Background()) })
		return s
	}
	commit := func(s *Store, key string) error {
		var b metastore.Batch
		b.Put([]byte(key), []byte("v"))
		return s.Commit(ctx, &b)
	}

	s := open()
	flaky.failures.Store(2)
	if err := commit(s, "retried"); err != nil {
		t.Fatalf("Commit during the failure: %v", err)
	}
	if left := flaky.failures.Load(); left > 0 {
		t.Errorf("Commit returned with %d failures still to come", left)
	}
	if err := commit(s, "ok"); err != nil {
		t.Fatalf("Commit after the failure: %v", err)
	}
	if st := s.Stats(); st.Commits != 2 || st.Batches != 2 || st.SyncRetries != 2 || !st.PendingSince.IsZero() {
		t.Errorf("Stats = %+v, want 2 commits, 2 batches, 2 retries and nothing pending", st)
	}
	if n := observed.Load(); n != 2 {
		t.Errorf("OnCommit saw %d batches, want 2", n)
	}

	next := open()
	for _, key := range []string{"retried", "ok"} {
		v, err := next.Get(ctx, []byte(key))
		if err != nil || v == nil {
			t.Errorf("Get(%q) = %v, %v", key, v, err)
		}
	}
}

// TestCloseEndsRetries checks that closing the store ends a commit that
// cannot reach the object store, with an error.
func TestCloseEndsRetries(t *testing.T) {
	ctx := t.Context()
	inject := objstore.NewInject(objstore.NewMemory())
	s, err := Open(ctx, Options{ObjectStore: inject, Prefix: "meta", Dir: t.TempDir(), FenceCheckInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	failed := make(chan struct{}, 1)
	inject.SetHook(func(op objstore.Op, key string) error {
		if op != objstore.OpPut {
			return nil
		}
		select {
		case failed <- struct{}{}:
		default:
		}
		return errors.New("injected failure")
	})
	result := make(chan error, 1)
	go func() {
		var b metastore.Batch
		b.Put([]byte("k"), []byte("v"))
		result <- s.Commit(ctx, &b)
	}()
	<-failed
	select {
	case err := <-result:
		t.Fatalf("Commit returned %v while the object store was failing", err)
	case <-time.After(50 * time.Millisecond):
	}
	// The commit that waits is what tells that the object store is out
	// of reach.
	if st := s.Stats(); st.PendingSince.IsZero() || time.Since(st.PendingSince) < 50*time.Millisecond || st.Commits != 0 || st.SyncRetries == 0 {
		t.Errorf("Stats during the failure = %+v", st)
	}
	// Close reports what it could not persist either.
	_ = s.Close(ctx)
	if err := <-result; !errors.Is(err, metastore.ErrClosed) {
		t.Errorf("Commit = %v, want ErrClosed", err)
	}
}

// TestGroupCommitWindow checks that the commits that arrive within the window
// share one upload.
func TestGroupCommitWindow(t *testing.T) {
	ctx := t.Context()
	inject := objstore.NewInject(objstore.NewMemory())
	s, err := Open(ctx, Options{
		ObjectStore: inject, Prefix: "meta", Dir: t.TempDir(), FenceCheckInterval: -1,
		GroupCommitWindow: 200 * time.Millisecond,
		Compaction:        Compaction{Intervals: []time.Duration{time.Hour}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	before := inject.Count(objstore.OpPut)
	const commits = 8
	errs := make(chan error, commits)
	for i := range commits {
		go func() {
			var b metastore.Batch
			b.Put(fmt.Appendf(nil, "k/%d", i), []byte("v"))
			errs <- s.Commit(ctx, &b)
		}()
	}
	for range commits {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if puts := inject.Count(objstore.OpPut) - before; puts != 1 {
		t.Errorf("%d commits took %d uploads, want 1", commits, puts)
	}
}

// openBodies counts the responses of Get that have not been closed.
type openBodies struct {
	objstore.Store
	mu        sync.Mutex
	open, max int
}

type countedBody struct {
	io.ReadCloser
	once  sync.Once
	count *openBodies
}

func (b *countedBody) Close() error {
	b.once.Do(func() {
		b.count.mu.Lock()
		b.count.open--
		b.count.mu.Unlock()
	})
	return b.ReadCloser.Close()
}

func (o *openBodies) Get(ctx context.Context, key string) (io.ReadCloser, objstore.ObjectInfo, error) {
	rc, info, err := o.Store.Get(ctx, key)
	if err != nil {
		return nil, info, err
	}
	o.mu.Lock()
	o.open++
	o.max = max(o.max, o.open)
	o.mu.Unlock()
	return &countedBody{ReadCloser: rc, count: o}, info, nil
}

// TestRestoreAfterManyCommits checks that a restore does not hold a request
// open for every commit since the last compaction. Litestream opens all files
// of the plan before it reads any; with a thousand of them a server did not
// come back.
func TestRestoreAfterManyCommits(t *testing.T) {
	store := &openBodies{Store: objstore.NewMemory()}
	s := openStore(t, store, func(o *Options) {
		// No compaction: every commit stays a file of its own.
		o.Compaction.Intervals = []time.Duration{time.Hour}
	})
	const commits = 300
	for i := range commits {
		mustCommit(t, s, fmt.Sprintf("k/%03d", i))
	}
	// And a commit that is too large to be read into memory.
	var large metastore.Batch
	large.Put([]byte("large"), bytes.Repeat([]byte("0123456789abcdef"), 3*maxBufferedLTX/16))
	if err := s.Commit(t.Context(), &large); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		mustCommit(t, s, fmt.Sprintf("after/%d", i))
	}
	store.mu.Lock()
	store.max = 0
	store.mu.Unlock()

	next := openStore(t, store)
	if v, err := next.Get(t.Context(), fmt.Appendf(nil, "k/%03d", commits-1)); err != nil || v == nil {
		t.Fatalf("the last commit after the restore: %q, %v", v, err)
	}
	if v, err := next.Get(t.Context(), []byte("large")); err != nil || len(v) != 3*maxBufferedLTX {
		t.Fatalf("the large value after the restore: %d bytes, %v", len(v), err)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.max > 32 {
		t.Errorf("the restore of %d commits held %d responses open at a time", commits, store.max)
	}
}

// TestOpenLTXFileLetsTheRequestGo checks that a file that was opened holds
// no response of the object store, small or large, and reads the same.
func TestOpenLTXFileLetsTheRequestGo(t *testing.T) {
	store := &openBodies{Store: objstore.NewMemory()}
	client := newReplicaClient(store, "root", slog.New(slog.DiscardHandler))
	client.spill = t.TempDir()
	for _, size := range []int{100, maxBufferedLTX, maxBufferedLTX + 1, 3 * maxBufferedLTX} {
		want := bytes.Repeat([]byte{byte(size)}, size)
		key := litestream.LTXFilePath("root", 1, 2, 3)
		if _, err := store.Put(t.Context(), key, bytes.NewReader(want), objstore.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		rc, err := client.OpenLTXFile(t.Context(), 1, 2, 3, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		store.mu.Lock()
		open := store.open
		store.mu.Unlock()
		if open != 0 {
			t.Errorf("an open file of %d bytes holds %d responses", size, open)
		}
		got, err := io.ReadAll(rc)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("a file of %d bytes read back as %d bytes, %v", size, len(got), err)
		}
		if err := rc.Close(); err != nil {
			t.Error(err)
		}
	}
	if left, err := os.ReadDir(client.spill); err != nil || len(left) != 0 {
		t.Errorf("files left on the local disk: %v, %v", left, err)
	}
}
