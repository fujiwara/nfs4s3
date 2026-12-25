package objstore_test

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/objstore/objstoretest"
)

func TestObserved(t *testing.T) {
	type seen struct {
		op   objstore.Op
		size int64
		err  error
	}
	var got []seen
	store := objstore.NewObserved(objstore.NewMemory(), func(r objstore.Request) {
		if r.Duration < 0 {
			t.Errorf("%s took %s", r.Op, r.Duration)
		}
		got = append(got, seen{r.Op, r.Size, r.Err})
	})
	// The wrapper is a store like any other.
	objstoretest.Run(t, store)
	got = nil

	ctx := t.Context()
	if _, err := store.Put(ctx, "k", strings.NewReader("value"), objstore.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	// A body that says nothing about its size.
	_, err := store.Put(ctx, "k", io.MultiReader(strings.NewReader("value")), objstore.PutOptions{IfNoneMatch: true})
	if !errors.Is(err, objstore.ErrPreconditionFailed) {
		t.Fatal(err)
	}
	rc, _, err := store.Get(ctx, "k")
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	rc, err = store.GetRange(ctx, "k", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(rc); string(b) != "al" {
		t.Errorf("GetRange = %q", b)
	}
	rc.Close()
	if _, err := store.Head(ctx, "missing"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatal(err)
	}
	for _, err := range store.List(ctx, "") {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Delete(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	want := []seen{
		{objstore.OpPut, 5, nil}, {objstore.OpPut, -1, objstore.ErrPreconditionFailed},
		{objstore.OpGet, 5, nil}, {objstore.OpGetRange, 2, nil},
		{objstore.OpHead, -1, objstore.ErrNotFound}, {objstore.OpList, -1, nil}, {objstore.OpDelete, -1, nil},
	}
	if len(got) != len(want) {
		t.Fatalf("observed %d requests, want %d: %v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].size != w.size {
			t.Errorf("request %d: %s of %d bytes, want %d", i, got[i].op, got[i].size, w.size)
		}
		if got[i].op != w.op || !errors.Is(got[i].err, w.err) || (w.err == nil) != (got[i].err == nil) {
			t.Errorf("request %d: %s %v, want %s %v", i, got[i].op, got[i].err, w.op, w.err)
		}
	}
}
