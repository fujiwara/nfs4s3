package objstore_test

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/objstore"
)

func TestObserved(t *testing.T) {
	type seen struct {
		op  objstore.Op
		err error
	}
	var got []seen
	store := objstore.NewObserved(objstore.NewMemory(), func(op objstore.Op, d time.Duration, err error) {
		if d < 0 {
			t.Errorf("%s took %s", op, d)
		}
		got = append(got, seen{op, err})
	})
	// The wrapper is a store like any other.
	testStore(t, store)
	got = nil

	ctx := t.Context()
	if _, err := store.Put(ctx, "k", strings.NewReader("value"), objstore.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	_, err := store.Put(ctx, "k", strings.NewReader("value"), objstore.PutOptions{IfNoneMatch: true})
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
		{objstore.OpPut, nil}, {objstore.OpPut, objstore.ErrPreconditionFailed},
		{objstore.OpGet, nil}, {objstore.OpGetRange, nil},
		{objstore.OpHead, objstore.ErrNotFound}, {objstore.OpList, nil}, {objstore.OpDelete, nil},
	}
	if len(got) != len(want) {
		t.Fatalf("observed %d requests, want %d: %v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].op != w.op || !errors.Is(got[i].err, w.err) || (w.err == nil) != (got[i].err == nil) {
			t.Errorf("request %d: %s %v, want %s %v", i, got[i].op, got[i].err, w.op, w.err)
		}
	}
}
