package objstore_test

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"testing"

	"github.com/fujiwara/nfs4s3/internal/testutil/s3test"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/objstore/objstoretest"
)

func TestMemory(t *testing.T) {
	objstoretest.Run(t, objstore.NewMemory())
}

func TestS3(t *testing.T) {
	srv := s3test.Start(t)
	store, err := objstore.NewS3(t.Context(), objstore.S3Config{
		Bucket:       srv.Bucket,
		Region:       srv.Region,
		Endpoint:     srv.Endpoint,
		UsePathStyle: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	objstoretest.Run(t, store)

	t.Run("MultipartIfNoneMatch", func(t *testing.T) {
		ctx := t.Context()
		// Above the uploader's multipart threshold of 16 MiB.
		data := make([]byte, 20<<20)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Put(ctx, "big", bytes.NewReader(data), objstore.PutOptions{IfNoneMatch: true}); err != nil {
			t.Fatalf("first put: %v", err)
		}
		_, err := store.Put(ctx, "big", bytes.NewReader(data), objstore.PutOptions{IfNoneMatch: true})
		if !errors.Is(err, objstore.ErrPreconditionFailed) {
			t.Fatalf("second put: got %v, want ErrPreconditionFailed", err)
		}
		if got := mustGet(t, store, "big"); !bytes.Equal(got, data) {
			t.Fatal("content mismatch")
		}
	})
}

func mustGet(t *testing.T, store objstore.Store, key string) []byte {
	t.Helper()
	rc, _, err := store.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
