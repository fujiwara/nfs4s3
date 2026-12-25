package dirstore_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fujiwara/nfs4s3/examples/pebble-localdir/dirstore"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/objstore/objstoretest"
)

func open(t *testing.T, dir string) *dirstore.Store {
	t.Helper()
	s, err := dirstore.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestConformance(t *testing.T) {
	objstoretest.Run(t, open(t, t.TempDir()))
}

func keys(t *testing.T, s *dirstore.Store, prefix string) string {
	t.Helper()
	var got []string
	for o, err := range s.List(t.Context(), prefix) {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, o.Key)
	}
	return strings.Join(got, " ")
}

// TestListOrder: the keys come in their own order, which is not that of
// the names in a directory, and a prefix may end inside a name.
func TestListOrder(t *testing.T) {
	s := open(t, t.TempDir())
	for _, key := range []string{"fs/seg/0a/2", "fs/seg/0a/1", "fs/seg.x", "fs/seg/ff/3", "fs/other", "fs2/seg/00/9"} {
		if _, err := s.Put(t.Context(), key, strings.NewReader(key), objstore.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for prefix, want := range map[string]string{
		"fs/seg/":   "fs/seg/0a/1 fs/seg/0a/2 fs/seg/ff/3",
		"fs/seg":    "fs/seg.x fs/seg/0a/1 fs/seg/0a/2 fs/seg/ff/3",
		"fs/seg/0":  "fs/seg/0a/1 fs/seg/0a/2",
		"fs":        "fs/other fs/seg.x fs/seg/0a/1 fs/seg/0a/2 fs/seg/ff/3 fs2/seg/00/9",
		"":          "fs/other fs/seg.x fs/seg/0a/1 fs/seg/0a/2 fs/seg/ff/3 fs2/seg/00/9",
		"none/":     "",
		"fs/seg/0b": "",
	} {
		if got := keys(t, s, prefix); got != want {
			t.Errorf("List(%q) = %q, want %q", prefix, got, want)
		}
	}
}

// TestKeys: keys that cannot be paths are refused, and nothing leaves the
// directory.
func TestKeys(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	for _, key := range []string{"", "/a", "a/", "a//b", "../x", "a/../../x", "a/./b"} {
		if _, err := s.Put(t.Context(), key, strings.NewReader("x"), objstore.PutOptions{}); err == nil {
			t.Errorf("Put(%q) succeeded", key)
		}
		if _, err := s.Head(t.Context(), key); err == nil {
			t.Errorf("Head(%q) succeeded", key)
		}
	}
	// A key below an object, and one that is a directory, are missing.
	if _, err := s.Put(t.Context(), "a/b", strings.NewReader("x"), objstore.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a", "a/b/c"} {
		if _, err := s.Head(t.Context(), key); !errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("Head(%q) = %v, want ErrNotFound", key, err)
		}
		if _, _, err := s.Get(t.Context(), key); !errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("Get(%q) = %v, want ErrNotFound", key, err)
		}
		if err := s.Delete(t.Context(), key); key == "a/b/c" && err != nil {
			t.Errorf("Delete(%q) = %v", key, err)
		}
	}
}

// TestNothingLeftBehind: a write leaves no temporary file, whether it was
// refused or not, and what a killed process left is removed at the start.
func TestNothingLeftBehind(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	tmp := func() int {
		t.Helper()
		entries, err := os.ReadDir(filepath.Join(dir, "tmp"))
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	if _, err := s.Put(t.Context(), "k", strings.NewReader("1"), objstore.PutOptions{IfNoneMatch: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(t.Context(), "k", strings.NewReader("2"), objstore.PutOptions{IfNoneMatch: true}); !errors.Is(err, objstore.ErrPreconditionFailed) {
		t.Fatalf("second put: %v", err)
	}
	if _, err := s.Put(t.Context(), "k", strings.NewReader("3"), objstore.PutOptions{IfMatch: `"stale"`}); !errors.Is(err, objstore.ErrPreconditionFailed) {
		t.Fatalf("put with a stale ETag: %v", err)
	}
	if err := s.Copy(t.Context(), "k", "k2"); err != nil {
		t.Fatal(err)
	}
	if n := tmp(); n != 0 {
		t.Errorf("%d temporary files after the writes", n)
	}
	if err := os.WriteFile(filepath.Join(dir, "tmp", "put-killed"), []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	s = open(t, dir)
	if n := tmp(); n != 0 {
		t.Errorf("%d temporary files after a start", n)
	}
	if got := keys(t, s, ""); got != "k k2" {
		t.Errorf("objects after a start: %q", got)
	}
}
