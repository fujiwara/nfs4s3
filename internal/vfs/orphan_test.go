package vfs

import (
	"errors"
	"testing"
)

// A file made without a name is there while it is held, takes a name only
// from a caller the kernel has checked, and is gone with its last Release
// when it got none.
func TestCreateUnnamed(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	checked := Cred{UID: alice.UID, GID: alice.GID, Checked: true}

	a, err := env.fs.CreateUnnamed(ctx, checked, RootIno, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	if a.Nlink != 0 || a.UID != alice.UID || a.Mode != 0o640 || a.Type != TypeRegular {
		t.Errorf("attributes %+v", a)
	}
	env.write(alice, a.Ino, 0, pattern(10_000, 1))
	env.commit(a.Ino)
	if names := env.names(RootIno); len(names) != 0 {
		t.Errorf("listed: %v", names)
	}
	// A client of NFS cannot have made it, and does not get to name it.
	if _, err := env.fs.Link(ctx, alice, a.Ino, RootIno, "named"); !errors.Is(err, ErrNotExist) {
		t.Errorf("Link without the kernel's check: %v, want ErrNotExist", err)
	}
	if _, err := env.fs.Link(ctx, checked, a.Ino, RootIno, "named"); err != nil {
		t.Fatal(err)
	}
	if err := env.fs.Release(ctx, a.Ino); err != nil {
		t.Fatal(err)
	}
	got, err := env.fs.GetAttr(ctx, a.Ino)
	if err != nil || got.Nlink != 1 {
		t.Fatalf("after its release the named file: %+v, %v", got, err)
	}
	wantContent(t, env.readAll(alice, a.Ino), pattern(10_000, 1))

	b, err := env.fs.CreateUnnamed(ctx, checked, RootIno, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.fs.Release(ctx, b.Ino); err != nil {
		t.Fatal(err)
	}
	if _, err := env.fs.GetAttr(ctx, b.Ino); !errors.Is(err, ErrStale) {
		t.Errorf("the file that got no name, after its release: %v, want ErrStale", err)
	}
	env.checkInvariants()
}
