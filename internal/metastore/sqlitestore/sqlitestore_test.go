package sqlitestore_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/metastore/metastoretest"
	"github.com/fujiwara/nfs4s3/internal/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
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
