package sqlitestore_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/metastore/sqlitestore"
)

func TestLocal(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s, err := sqlitestore.OpenLocal(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	var b metastore.Batch
	for i := range 10 {
		b.Put(fmt.Appendf(nil, "k/%02d", i), fmt.Appendf(nil, "v%d", i))
	}
	b.Put([]byte("empty"), nil)
	b.Put([]byte("gone"), []byte("x"))
	if err := s.Commit(ctx, &b); err != nil {
		t.Fatal(err)
	}
	b = metastore.Batch{}
	b.Delete([]byte("gone"))
	b.Put([]byte("k/03"), []byte("changed"))
	if err := s.Commit(ctx, &b); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(ctx, &metastore.Batch{}); err != nil {
		t.Errorf("an empty batch: %v", err)
	}

	// The directory has one store at a time.
	if _, err := sqlitestore.OpenLocal(ctx, dir); !errors.Is(err, sqlitestore.ErrInUse) {
		t.Errorf("a second store on the directory: %v, want ErrInUse", err)
	}

	check := func(s *sqlitestore.Local) {
		t.Helper()
		if v, err := s.Get(ctx, []byte("k/03")); err != nil || string(v) != "changed" {
			t.Errorf("Get: %q, %v", v, err)
		}
		if v, err := s.Get(ctx, []byte("gone")); err != nil || v != nil {
			t.Errorf("Get of a deleted key: %q, %v", v, err)
		}
		if v, err := s.Get(ctx, []byte("empty")); err != nil || v == nil || len(v) != 0 {
			t.Errorf("Get of an empty value: %v, %v", v, err)
		}
		vs, err := s.MultiGet(ctx, [][]byte{[]byte("k/00"), []byte("none"), []byte("k/09")})
		if err != nil || len(vs) != 3 || string(vs[0]) != "v0" || vs[1] != nil || string(vs[2]) != "v9" {
			t.Errorf("MultiGet: %q, %v", vs, err)
		}
		kvs, err := s.Scan(ctx, []byte("k/"), []byte("k/07"), 2)
		if err != nil || len(kvs) != 2 || string(kvs[0].Key) != "k/07" || string(kvs[1].Key) != "k/08" {
			t.Errorf("Scan: %v, %v", kvs, err)
		}
		if _, err := s.Scan(ctx, nil, nil, 0); err == nil {
			t.Error("a scan without a limit succeeded")
		}
	}
	check(s)
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(ctx); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if _, err := s.Get(ctx, []byte("k/03")); !errors.Is(err, metastore.ErrClosed) {
		t.Errorf("Get after Close: %v", err)
	}
	if err := s.Commit(ctx, &b); !errors.Is(err, metastore.ErrClosed) {
		t.Errorf("Commit after Close: %v", err)
	}

	// What it held is there again.
	s, err = sqlitestore.OpenLocal(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(ctx)
	check(s)
}
