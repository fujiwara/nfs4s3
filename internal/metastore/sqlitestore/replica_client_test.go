package sqlitestore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"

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

// TestCommitAfterSyncFailure checks that a failed sync is reported as a plain
// error, and that the store keeps working once the object store is back.
func TestCommitAfterSyncFailure(t *testing.T) {
	ctx := t.Context()
	flaky := &failingStore{Store: objstore.NewMemory()}
	open := func() *Store {
		t.Helper()
		s, err := Open(ctx, Options{ObjectStore: flaky, Prefix: "meta", Dir: t.TempDir()})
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
	flaky.failures.Store(1)
	if err := commit(s, "lost"); err == nil || errors.Is(err, metastore.ErrFenced) {
		t.Fatalf("Commit during the failure: got %v, want a plain error", err)
	}
	if err := commit(s, "ok"); err != nil {
		t.Fatalf("Commit after the failure: %v", err)
	}

	// The next sync also carries the batch whose commit reported an error.
	next := open()
	for _, key := range []string{"lost", "ok"} {
		v, err := next.Get(ctx, []byte(key))
		if err != nil || v == nil {
			t.Errorf("Get(%q) = %v, %v", key, v, err)
		}
	}
}
