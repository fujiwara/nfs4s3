package sqlitestore_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/metastore/metastoretest"
	"github.com/fujiwara/nfs4s3/internal/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
	"github.com/fujiwara/nfs4s3/internal/testutil/s3fault"
	"github.com/fujiwara/nfs4s3/internal/testutil/s3test"
)

type backend struct {
	objectStore objstore.Store
	prefix      string
}

// Open gives every writer its own local directory, as a new machine would.
func (b *backend) Open(t testing.TB) (metastore.Store, error) {
	store, err := sqlitestore.Open(t.Context(), sqlitestore.Options{
		ObjectStore: b.objectStore,
		Prefix:      b.prefix,
		Dir:         t.TempDir(),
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

	next, err := b.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	kvs, err := next.Scan(t.Context(), nil, nil, 10)
	if err != nil || len(kvs) != 5 {
		t.Errorf("the next writer finds %d keys, %v, want 5", len(kvs), err)
	}
}
