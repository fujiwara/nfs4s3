package vfs

import (
	"bytes"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/fujiwara/nfs4s3/metastore"
)

// TestReadOnlyCred: with read-only credentials every call that would change
// something fails, also for root and where the modes allow it, and the
// metadata store sees no commit.
func TestReadOnlyCred(t *testing.T) {
	env := newEnv(t)
	fs, ctx := env.fs, t.Context()
	file, _, _, err := fs.Create(ctx, alice, RootIno, "f", 0o666, true)
	if err != nil {
		t.Fatal(err)
	}
	other, _, _, err := fs.Create(ctx, alice, RootIno, "g", 0o666, true)
	if err != nil {
		t.Fatal(err)
	}
	dir, _, err := fs.Mkdir(ctx, alice, RootIno, "d", 0o777)
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.Write(ctx, alice, file.Ino, 0, []byte("content"), true); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.SetXattr(ctx, alice, file.Ino, "user.x", []byte("v"), XattrEither); err != nil {
		t.Fatal(err)
	}
	// Every commit from here on is one too many.
	var commits atomic.Int64
	env.disk.SetHook(func(*metastore.Batch) error { commits.Add(1); return nil })
	defer env.disk.SetHook(nil)

	mode, size := uint32(0o600), uint64(0)
	for _, cred := range []Cred{{UID: 1000, GID: 1000, ReadOnly: true}, {ReadOnly: true}, {UID: 1000, GID: 1000, Checked: true, ReadOnly: true}} {
		calls := map[string]func() error{
			"Create":          func() error { _, _, _, err := fs.Create(ctx, cred, RootIno, "new", 0o644, false); return err },
			"Create existing": func() error { _, _, _, err := fs.Create(ctx, cred, RootIno, "f", 0o644, false); return err },
			"CreateExclusive": func() error {
				_, _, err := fs.CreateExclusive(ctx, cred, RootIno, "new", 0o644, [VerifierSize]byte{1})
				return err
			},
			"CreateUnnamed": func() error { _, err := fs.CreateUnnamed(ctx, cred, RootIno, 0o644); return err },
			"Mkdir":         func() error { _, _, err := fs.Mkdir(ctx, cred, dir.Ino, "new", 0o755); return err },
			"Symlink":       func() error { _, _, err := fs.Symlink(ctx, cred, RootIno, "new", "f"); return err },
			"Mknod":         func() error { _, _, err := fs.Mknod(ctx, cred, RootIno, "new", TypeFIFO, 0o644, 0); return err },
			"Link":          func() error { _, err := fs.Link(ctx, cred, file.Ino, RootIno, "new"); return err },
			"Remove":        func() error { _, err := fs.Remove(ctx, cred, RootIno, "f"); return err },
			"Rename":        func() error { _, _, err := fs.Rename(ctx, cred, RootIno, "f", dir.Ino, "f"); return err },
			"SetAttr mode":  func() error { _, err := fs.SetAttr(ctx, cred, file.Ino, SetAttr{Mode: &mode}); return err },
			"SetAttr size":  func() error { _, err := fs.SetAttr(ctx, cred, file.Ino, SetAttr{Size: &size}); return err },
			"Write":         func() error { return fs.Write(ctx, cred, file.Ino, 0, []byte("x"), true) },
			"Allocate":      func() error { return fs.Allocate(ctx, cred, file.Ino, 0, 100) },
			"Deallocate":    func() error { return fs.Deallocate(ctx, cred, file.Ino, 0, 3) },
			"Copy":          func() error { _, err := fs.Copy(ctx, cred, file.Ino, 0, other.Ino, 0, 7); return err },
			"Clone":         func() error { return fs.Clone(ctx, cred, file.Ino, 0, other.Ino, 0, 0) },
			"SetXattr": func() error {
				_, err := fs.SetXattr(ctx, cred, file.Ino, "user.y", []byte("v"), XattrEither)
				return err
			},
			"RemoveXattr": func() error { _, err := fs.RemoveXattr(ctx, cred, file.Ino, "user.x"); return err },
			"OpenAttr":    func() error { _, err := fs.OpenAttr(ctx, cred, file.Ino, true); return err },
		}
		for name, call := range calls {
			if err := call(); !errors.Is(err, ErrReadOnly) {
				t.Errorf("%s with %+v: %v, want ErrReadOnly", name, cred, err)
			}
		}
		// Reading is as without.
		if data, _, err := fs.Read(ctx, cred, file.Ino, 0, 100); err != nil || string(data) != "content" {
			t.Errorf("Read with %+v: %q, %v", cred, data, err)
		}
		if _, err := fs.Lookup(ctx, cred, RootIno, "f"); err != nil {
			t.Errorf("Lookup with %+v: %v", cred, err)
		}
		if v, err := fs.GetXattr(ctx, cred, file.Ino, "user.x"); err != nil || string(v) != "v" {
			t.Errorf("GetXattr with %+v: %q, %v", cred, v, err)
		}
		if got, err := fs.Access(ctx, cred, file.Ino, AccessRead|AccessWrite); err != nil || got != AccessRead {
			t.Errorf("Access with %+v: %#x, %v, want reading only", cred, got, err)
		}
	}
	if err := fs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if n := commits.Load(); n != 0 {
		t.Errorf("%d commits by calls with read-only credentials", n)
	}
}

// TestLookupParentWithin: nothing is above the root of the caller, and a
// directory that is no longer below that root has no parent.
func TestLookupParentWithin(t *testing.T) {
	env := newEnv(t)
	fs, ctx := env.fs, t.Context()
	mkdir := func(dir uint64, name string) uint64 {
		t.Helper()
		a, _, err := fs.Mkdir(ctx, alice, dir, name, 0o755)
		if err != nil {
			t.Fatal(err)
		}
		return a.Ino
	}
	a := mkdir(RootIno, "a")
	b := mkdir(RootIno, "b")
	sub := mkdir(a, "sub")
	deep := mkdir(sub, "deep")
	file, _, _, err := fs.Create(ctx, alice, a, "f", 0o644, true)
	if err != nil {
		t.Fatal(err)
	}
	parent := func(dir, root uint64) (uint64, error) {
		attr, err := fs.LookupParentWithin(ctx, alice, dir, root)
		return attr.Ino, err
	}
	for _, tc := range []struct {
		name      string
		dir, root uint64
		want      uint64
		err       error
	}{
		{"the root of the caller", a, a, 0, ErrNotExist},
		{"a directory in it", sub, a, a, nil},
		{"a directory below that", deep, a, sub, nil},
		{"a directory beside it", b, a, 0, ErrNotExist},
		{"a directory above it", RootIno, a, 0, ErrNotExist},
		{"a directory below another root", deep, b, 0, ErrNotExist},
		{"a file", file.Ino, a, 0, ErrNotDir},
		{"the root of the file system as the root", sub, RootIno, a, nil},
	} {
		if got, err := parent(tc.dir, tc.root); got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("the parent of %s: %d, %v, want %d, %v", tc.name, got, err, tc.want, tc.err)
		}
	}
	// Moved out of the root, with what is below it.
	if _, _, err := fs.Rename(ctx, alice, a, "sub", b, "sub"); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]uint64{"a directory that was moved out": sub, "a directory below one that was moved out": deep} {
		if got, err := parent(dir, a); !errors.Is(err, ErrNotExist) {
			t.Errorf("the parent of %s: %d, %v, want ErrNotExist", name, got, err)
		}
	}
	if got, err := parent(deep, b); got != sub || err != nil {
		t.Errorf("under the root it was moved to: %d, %v", got, err)
	}
	// The directory of the named attributes of a file leads to the file.
	attrDir, err := fs.OpenAttr(ctx, alice, file.Ino, true)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := parent(attrDir.Ino, a); got != file.Ino || err != nil {
		t.Errorf("the parent of a directory of named attributes: %d, %v, want the file", got, err)
	}
}

// TestBoundHandles: the handles of one root are not those of another, nor
// of the file system as a whole, and are the same whenever they are made.
func TestBoundHandles(t *testing.T) {
	whole, err := NewHandleCodec(1, bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	a, b := whole.Bound(10), whole.Bound(11)
	h := a.Encode(42, 3)
	if len(h) != HandleSize {
		t.Errorf("a bound handle is %d bytes long, want %d", len(h), HandleSize)
	}
	if ino, gen, err := whole.Bound(10).Decode(h); err != nil || ino != 42 || gen != 3 {
		t.Errorf("Decode under its root: %d, %d, %v", ino, gen, err)
	}
	if !bytes.Equal(h, whole.Bound(10).Encode(42, 3)) {
		t.Error("the handle differs the next time")
	}
	for name, c := range map[string]*HandleCodec{"another root": b, "the whole file system": whole} {
		if _, _, err := c.Decode(h); !errors.Is(err, ErrBadHandle) {
			t.Errorf("a handle of a root decoded for %s: %v", name, err)
		}
	}
	if _, _, err := a.Decode(whole.Encode(42, 3)); !errors.Is(err, ErrBadHandle) {
		t.Errorf("a handle of the whole file system decoded for a root: %v", err)
	}
	// The root of the file system is no root to bind to.
	if !bytes.Equal(whole.Bound(RootIno).Encode(42, 3), whole.Encode(42, 3)) {
		t.Error("the handles of the root of the file system are not those of the file system")
	}
}
