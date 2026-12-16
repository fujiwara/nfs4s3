//go:build slatedb

package slatedbstore_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	slatedb "slatedb.io/slatedb-go/uniffi"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/metastore/metastoretest"
	"github.com/fujiwara/nfs4s3/internal/metastore/slatedbstore"
	"github.com/fujiwara/nfs4s3/internal/testutil/s3test"
)

type backend struct {
	objectStore *slatedb.ObjectStore
	path        string
}

func (b *backend) Open(t testing.TB) (metastore.Store, error) {
	store, err := slatedbstore.Open(t.Context(), slatedbstore.Options{
		ObjectStore:   b.objectStore,
		Path:          b.path,
		FlushInterval: 10 * time.Millisecond,
	})
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	return store, nil
}

func TestMemory(t *testing.T) {
	metastoretest.Run(t, func(t *testing.T) metastoretest.Backend {
		objectStore, err := slatedb.ObjectStoreResolve("memory:///")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(objectStore.Destroy)
		return &backend{objectStore: objectStore, path: "fs/meta"}
	})
}

func newS3(t testing.TB) *slatedb.ObjectStore {
	t.Helper()
	srv := s3test.Start(t)
	objectStore, err := slatedbstore.NewS3ObjectStore(slatedbstore.S3Config{
		Bucket:   srv.Bucket,
		Region:   srv.Region,
		Endpoint: srv.Endpoint,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(objectStore.Destroy)
	return objectStore
}

func TestS3(t *testing.T) {
	objectStore := newS3(t)
	n := 0
	metastoretest.Run(t, func(t *testing.T) metastoretest.Backend {
		n++
		// Each subtest gets its own database in the shared bucket.
		return &backend{objectStore: objectStore, path: fmt.Sprintf("fs%02d/meta", n)}
	})
}

func BenchmarkCommitS3(b *testing.B) {
	metastoretest.BenchmarkCommit(b, &backend{objectStore: newS3(b), path: "bench/meta"})
}
