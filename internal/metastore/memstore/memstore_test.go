package memstore_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/metastore/memstore"
	"github.com/fujiwara/nfs4s3/internal/metastore/metastoretest"
)

type backend struct{ disk *memstore.Disk }

func (b *backend) Open(t testing.TB) (metastore.Store, error) {
	return memstore.Open(b.disk), nil
}

func TestConformance(t *testing.T) {
	metastoretest.Run(t, func(t *testing.T) metastoretest.Backend {
		return &backend{disk: memstore.NewDisk()}
	})
}

func commit(s metastore.Store, key, value string) error {
	var b metastore.Batch
	b.Put([]byte(key), []byte(value))
	return s.Commit(context.Background(), &b)
}

func get(t *testing.T, s metastore.Store, key string) string {
	t.Helper()
	v, err := s.Get(t.Context(), []byte(key))
	if err != nil {
		t.Fatal(err)
	}
	return string(v)
}

func TestHook(t *testing.T) {
	disk := memstore.NewDisk()
	s := memstore.Open(disk)
	injected := errors.New("injected")
	var seen []string
	disk.SetHook(func(b *metastore.Batch) error {
		key := string(b.Ops()[0].Key)
		seen = append(seen, key)
		switch key {
		case "fail":
			return injected
		case "lost":
			return fmt.Errorf("%w: %w", injected, memstore.ErrLostReply)
		}
		return nil
	})
	if err := commit(s, "ok", "1"); err != nil {
		t.Fatal(err)
	}
	if err := commit(s, "fail", "1"); !errors.Is(err, injected) {
		t.Errorf("Commit = %v, want the injected error", err)
	}
	if err := commit(s, "lost", "1"); !errors.Is(err, injected) {
		t.Errorf("Commit = %v, want the injected error", err)
	}
	if got := fmt.Sprint(seen); got != "[ok fail lost]" {
		t.Errorf("the hook saw %s", got)
	}
	if get(t, s, "ok") != "1" || get(t, s, "fail") != "" || get(t, s, "lost") != "1" {
		t.Errorf("ok=%q fail=%q lost=%q, want the failed commit alone to be missing", get(t, s, "ok"), get(t, s, "fail"), get(t, s, "lost"))
	}
	disk.SetHook(nil)
	if err := commit(s, "fail", "2"); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshot(t *testing.T) {
	disk := memstore.NewDisk()
	s := memstore.Open(disk)
	if err := commit(s, "a", "1"); err != nil {
		t.Fatal(err)
	}
	snap := disk.Snapshot()
	if err := commit(s, "a", "2"); err != nil {
		t.Fatal(err)
	}
	if err := commit(s, "b", "1"); err != nil {
		t.Fatal(err)
	}
	// The copy is as the disk was, and writers on it are of its own.
	old := memstore.Open(snap)
	if get(t, old, "a") != "1" || get(t, old, "b") != "" {
		t.Errorf("snapshot: a=%q b=%q", get(t, old, "a"), get(t, old, "b"))
	}
	if err := commit(old, "c", "1"); err != nil {
		t.Fatal(err)
	}
	if get(t, s, "a") != "2" || get(t, s, "c") != "" {
		t.Errorf("disk: a=%q c=%q", get(t, s, "a"), get(t, s, "c"))
	}
}
