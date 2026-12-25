// Package objstoretest is the conformance test suite that every
// objstore.Store implementation must pass.
package objstoretest

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/objstore"
)

// Run checks a store, which must be empty: it leaves objects behind. The
// file system needs all of it but the writes with IfMatch, which only the
// metadata store on SQLite makes.
func Run(t *testing.T, store objstore.Store) {
	ctx := t.Context()
	put := func(t *testing.T, key, value string, opts objstore.PutOptions) (string, error) {
		t.Helper()
		return store.Put(ctx, key, strings.NewReader(value), opts)
	}

	t.Run("PutGetHeadDelete", func(t *testing.T) {
		etag, err := put(t, "a/1", "hello", objstore.PutOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if etag == "" {
			t.Error("empty ETag")
		}
		rc, info, err := store.Get(ctx, "a/1")
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(rc)
		rc.Close()
		if string(got) != "hello" || info.Size != 5 || info.ETag != etag {
			t.Errorf("got %q, info=%+v, want ETag %s", got, info, etag)
		}
		head, err := store.Head(ctx, "a/1")
		if err != nil {
			t.Fatal(err)
		}
		if head.Size != 5 || head.ETag != etag {
			t.Errorf("head=%+v", head)
		}
		if err := store.Delete(ctx, "a/1"); err != nil {
			t.Fatal(err)
		}
		if err := store.Delete(ctx, "a/1"); err != nil {
			t.Errorf("deleting a missing object: %v", err)
		}
	})

	t.Run("Copy", func(t *testing.T) {
		if _, err := put(t, "c/src 1", "copied", objstore.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := put(t, "c/dst", "old", objstore.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		for _, dst := range []string{"c/new", "c/dst"} {
			if err := store.Copy(ctx, "c/src 1", dst); err != nil {
				t.Fatalf("Copy to %s: %v", dst, err)
			}
			rc, _, err := store.Get(ctx, dst)
			if err != nil {
				t.Fatal(err)
			}
			data, _ := io.ReadAll(rc)
			rc.Close()
			if string(data) != "copied" {
				t.Errorf("%s holds %q", dst, data)
			}
		}
		if err := store.Copy(ctx, "c/missing", "c/x"); !errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("Copy of a missing object = %v, want ErrNotFound", err)
		}
		for _, key := range []string{"c/src 1", "c/dst", "c/new"} {
			if err := store.Delete(ctx, key); err != nil {
				t.Fatal(err)
			}
		}
	})

	t.Run("NotFound", func(t *testing.T) {
		if _, _, err := store.Get(ctx, "missing"); !errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("Get: got %v, want ErrNotFound", err)
		}
		if _, err := store.GetRange(ctx, "missing", 0, 1); !errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("GetRange: got %v, want ErrNotFound", err)
		}
		if _, err := store.Head(ctx, "missing"); !errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("Head: got %v, want ErrNotFound", err)
		}
	})

	t.Run("GetRange", func(t *testing.T) {
		if _, err := put(t, "range", "0123456789", objstore.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			offset, length int64
			want           string
		}{
			{0, 3, "012"},
			{4, 4, "4567"},
			{8, 2, "89"},
			{8, 100, "89"},
		} {
			rc, err := store.GetRange(ctx, "range", tc.offset, tc.length)
			if err != nil {
				t.Fatalf("offset=%d length=%d: %v", tc.offset, tc.length, err)
			}
			got, _ := io.ReadAll(rc)
			rc.Close()
			if string(got) != tc.want {
				t.Errorf("offset=%d length=%d: got %q, want %q", tc.offset, tc.length, got, tc.want)
			}
		}
	})

	t.Run("IfNoneMatch", func(t *testing.T) {
		if _, err := put(t, "once", "first", objstore.PutOptions{IfNoneMatch: true}); err != nil {
			t.Fatal(err)
		}
		_, err := put(t, "once", "second", objstore.PutOptions{IfNoneMatch: true})
		if !errors.Is(err, objstore.ErrPreconditionFailed) {
			t.Fatalf("got %v, want ErrPreconditionFailed", err)
		}
		if got := mustGet(t, store, "once"); string(got) != "first" {
			t.Errorf("object was overwritten: %q", got)
		}
	})

	t.Run("IfMatch", func(t *testing.T) {
		etag1, err := put(t, "cas", "v1", objstore.PutOptions{})
		if err != nil {
			t.Fatal(err)
		}
		etag2, err := put(t, "cas", "v2", objstore.PutOptions{IfMatch: etag1})
		if err != nil {
			t.Fatal(err)
		}
		if etag2 == etag1 {
			t.Error("ETag did not change")
		}
		if _, err := put(t, "cas", "v3", objstore.PutOptions{IfMatch: etag1}); !errors.Is(err, objstore.ErrPreconditionFailed) {
			t.Fatalf("stale ETag: got %v, want ErrPreconditionFailed", err)
		}
		if got := mustGet(t, store, "cas"); string(got) != "v2" {
			t.Errorf("got %q, want v2", got)
		}
	})

	t.Run("BothConditions", func(t *testing.T) {
		if _, err := put(t, "both", "x", objstore.PutOptions{IfNoneMatch: true, IfMatch: `"x"`}); err == nil {
			t.Error("expected an error")
		}
	})

	t.Run("List", func(t *testing.T) {
		for _, key := range []string{"list/b", "list/a", "list/c/1", "listing"} {
			if _, err := put(t, key, key, objstore.PutOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		var got []string
		for info, err := range store.List(ctx, "list/") {
			if err != nil {
				t.Fatal(err)
			}
			if info.Size != int64(len(info.Key)) {
				t.Errorf("%s: size=%d", info.Key, info.Size)
			}
			// The garbage collection leaves alone what is younger
			// than an age, and goes by this time.
			if age := time.Since(info.LastModified); age < -time.Minute || age > time.Hour {
				t.Errorf("%s: last modified %s", info.Key, info.LastModified)
			}
			got = append(got, info.Key)
		}
		if want := "list/a,list/b,list/c/1"; strings.Join(got, ",") != want {
			t.Errorf("got %v, want %s", got, want)
		}
	})

	t.Run("CanceledContext", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := store.Put(cctx, "canceled", strings.NewReader("x"), objstore.PutOptions{}); err == nil {
			t.Error("expected an error")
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
