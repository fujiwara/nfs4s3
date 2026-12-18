package sqlitestore_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/metastore/metastoretest"
	"github.com/fujiwara/nfs4s3/internal/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
	"github.com/fujiwara/nfs4s3/internal/testutil/s3test"
	"github.com/fujiwara/s3fault"
)

type backend struct {
	objectStore objstore.Store
	prefix      string
	pipeline    int
	lazy        time.Duration
}

// Open gives every writer its own local directory, as a new machine would.
func (b *backend) Open(t testing.TB) (metastore.Store, error) {
	store, err := sqlitestore.Open(t.Context(), sqlitestore.Options{
		ObjectStore:  b.objectStore,
		Prefix:       b.prefix,
		Dir:          t.TempDir(),
		Pipeline:     b.pipeline,
		LazyInterval: b.lazy,
	})
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	return store, nil
}

func TestMemory(t *testing.T) {
	metastoretest.Run(t, func(t *testing.T) metastoretest.Backend {
		return &backend{objectStore: objstore.NewMemory(), prefix: "fs/meta"}
	})
}

func TestMemoryPipeline(t *testing.T) {
	metastoretest.Run(t, func(t *testing.T) metastoretest.Backend {
		return &backend{objectStore: objstore.NewMemory(), prefix: "fs/meta", pipeline: 4}
	})
}

// TestMemoryLazy runs the store with an interval for lazy commits, which the
// commits of the tests do not use: they must behave as without.
func TestMemoryLazy(t *testing.T) {
	metastoretest.Run(t, func(t *testing.T) metastoretest.Backend {
		return &backend{objectStore: objstore.NewMemory(), prefix: "fs/meta", lazy: time.Hour}
	})
}

func newS3(t testing.TB) objstore.Store {
	t.Helper()
	srv := s3test.Start(t)
	objectStore, err := objstore.NewS3(t.Context(), objstore.S3Config{
		Bucket:       srv.Bucket,
		Region:       srv.Region,
		Endpoint:     srv.Endpoint,
		UsePathStyle: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return objectStore
}

// TestRestoreWithFewConnections restores a store with far more commits than
// there are connections to S3. A restore that holds a request open for every
// file never gets to the end of them.
func TestRestoreWithFewConnections(t *testing.T) {
	srv := s3test.Start(t)
	objectStore, err := objstore.NewS3(t.Context(), objstore.S3Config{
		Bucket: srv.Bucket, Region: srv.Region, Endpoint: srv.Endpoint, UsePathStyle: true,
		MaxConnections: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	open := func(ctx context.Context) *sqlitestore.Store {
		t.Helper()
		store, err := sqlitestore.Open(ctx, sqlitestore.Options{
			ObjectStore: objectStore, Prefix: "few/meta", Dir: t.TempDir(),
			// No compaction: every commit stays a file of its own.
			Compaction: sqlitestore.Compaction{Intervals: []time.Duration{time.Hour}},
		})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		t.Cleanup(func() { _ = store.Close(context.Background()) })
		return store
	}
	first := open(t.Context())
	const commits = 100
	for i := range commits {
		var b metastore.Batch
		b.Put(fmt.Appendf(nil, "k/%03d", i), []byte("v"))
		if err := first.Commit(t.Context(), &b); err != nil {
			t.Fatal(err)
		}
	}
	// A commit too large to be read into memory, which goes to the disk.
	var large metastore.Batch
	large.Put([]byte("large"), bytes.Repeat([]byte("0123456789abcdef"), 200_000))
	if err := first.Commit(t.Context(), &large); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	next := open(ctx)
	if v, err := next.Get(ctx, fmt.Appendf(nil, "k/%03d", commits-1)); err != nil || v == nil {
		t.Errorf("the last small commit after the restore: %q, %v", v, err)
	}
	if v, err := next.Get(ctx, []byte("large")); err != nil || len(v) != 3_200_000 {
		t.Errorf("the large value after the restore: %d bytes, %v", len(v), err)
	}
}

func TestS3(t *testing.T) {
	objectStore := newS3(t)
	n := 0
	metastoretest.Run(t, func(t *testing.T) metastoretest.Backend {
		n++
		return &backend{objectStore: objectStore, prefix: fmt.Sprintf("fs%02d/meta", n)}
	})
}

func BenchmarkCommitS3(b *testing.B) {
	metastoretest.BenchmarkCommit(b, &backend{objectStore: newS3(b), prefix: "bench/meta"})
}

// TestCommitWithLostReply checks, through the AWS SDK and against a real
// server, that a commit whose upload arrived while its reply was lost is
// neither reported as failed nor taken for the write of another writer.
func TestCommitWithLostReply(t *testing.T) {
	srv := s3test.Start(t)
	var faults *s3fault.Transport
	objectStore, err := objstore.NewS3(t.Context(), objstore.S3Config{
		Bucket: srv.Bucket, Region: srv.Region, Endpoint: srv.Endpoint, UsePathStyle: true,
		WrapTransport: func(base http.RoundTripper) http.RoundTripper {
			faults = s3fault.New(base)
			return faults
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	b := &backend{objectStore: objectStore, prefix: "lost/meta"}
	s, err := b.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	commit := func(s metastore.Store, key string) {
		t.Helper()
		var batch metastore.Batch
		batch.Put([]byte(key), []byte("v"))
		if err := s.Commit(t.Context(), &batch); err != nil {
			t.Fatalf("Commit(%q): %v", key, err)
		}
	}
	commit(s, "before")
	for _, kind := range []s3fault.Fault{s3fault.LostReply, s3fault.ConnError, s3fault.SlowDown} {
		faults.FailNext(s3fault.PutObject, 1, kind)
		commit(s, fmt.Sprint("during/", kind))
	}
	commit(s, "after")

	// The same for the first write of a start, which claims the store.
	want := 5
	for _, kind := range []s3fault.Fault{s3fault.LostReply, s3fault.ConnError, s3fault.SlowDown} {
		faults.FailNext(s3fault.PutObject, 1, kind)
		next, err := b.Open(t)
		if err != nil {
			t.Fatalf("Open with %v on the claim: %v", kind, err)
		}
		kvs, err := next.Scan(t.Context(), nil, nil, 10)
		if err != nil || len(kvs) != want {
			t.Errorf("the next writer finds %d keys, %v, want %d", len(kvs), err, want)
		}
		commit(next, fmt.Sprint("opened/", kind))
		want++
	}
}

// TestSnapshot checks that a snapshot shows what was committed, without
// taking the store away from its writer.
func TestSnapshot(t *testing.T) {
	ctx := t.Context()
	objectStore := objstore.NewMemory()
	opts := func() sqlitestore.Options {
		return sqlitestore.Options{ObjectStore: objectStore, Prefix: "snap/meta", Dir: t.TempDir()}
	}
	if _, err := sqlitestore.OpenSnapshot(ctx, opts()); !errors.Is(err, sqlitestore.ErrEmpty) {
		t.Fatalf("snapshot of nothing: %v, want ErrEmpty", err)
	}
	b := &backend{objectStore: objectStore, prefix: "snap/meta"}
	s, err := b.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	put := func(key, value string) {
		t.Helper()
		var batch metastore.Batch
		batch.Put([]byte(key), []byte(value))
		if err := s.Commit(ctx, &batch); err != nil {
			t.Fatal(err)
		}
	}
	put("a", "1")
	put("b", "2")

	snap, err := sqlitestore.OpenSnapshot(ctx, opts())
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close(ctx)
	// The writer goes on, and the snapshot does not follow.
	put("c", "3")
	kvs, err := snap.Scan(ctx, nil, nil, 10)
	if err != nil || len(kvs) != 2 || string(kvs[1].Key) != "b" {
		t.Errorf("snapshot holds %v, %v, want a and b", kvs, err)
	}
	if v, err := snap.Get(ctx, []byte("a")); err != nil || string(v) != "1" {
		t.Errorf("Get(a) = %q, %v", v, err)
	}
	if vs, err := snap.MultiGet(ctx, [][]byte{[]byte("b"), []byte("c")}); err != nil || string(vs[0]) != "2" || vs[1] != nil {
		t.Errorf("MultiGet = %q, %v", vs, err)
	}
	var batch metastore.Batch
	batch.Put([]byte("x"), []byte("y"))
	if err := snap.Commit(ctx, &batch); !errors.Is(err, metastore.ErrReadOnly) {
		t.Errorf("Commit on a snapshot: %v, want ErrReadOnly", err)
	}

	later, err := sqlitestore.OpenSnapshot(ctx, opts())
	if err != nil {
		t.Fatal(err)
	}
	defer later.Close(ctx)
	if v, err := later.Get(ctx, []byte("c")); err != nil || string(v) != "3" {
		t.Errorf("a later snapshot: Get(c) = %q, %v", v, err)
	}
}
