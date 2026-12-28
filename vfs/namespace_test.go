package vfs

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMkfsAndOpen(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	wantErr(t, Mkfs(ctx, env.meta, MkfsOptions{}), ErrExist)

	a := env.attr(RootIno)
	if a.Type != TypeDirectory || a.Mode != 0o1777 || a.Nlink != 2 || a.Ino != RootIno {
		t.Errorf("root = %+v", a)
	}
	parent, err := env.fs.LookupParent(ctx, alice, RootIno)
	if err != nil || parent.Ino != RootIno {
		t.Errorf("parent of the root = %+v, %v", parent, err)
	}
	if _, err := Open(ctx, env.meta, env.objs, Options{}); err == nil {
		t.Error("Open without a file system ID: expected an error")
	}
}

func TestOpenUnformatted(t *testing.T) {
	env := newEnv(t)
	var b = env.scanAll(keyFormat)
	if len(b) != 1 {
		t.Fatalf("format key: %v", b)
	}
	other := newEnvUnformatted(t)
	_, err := Open(t.Context(), other, env.objs, Options{FSID: "x"})
	wantErr(t, err, ErrNotFormatted)
}

func TestCreateAndLookup(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	before := env.attr(RootIno)
	f := env.create(alice, RootIno, "file", 0o640)
	if f.Type != TypeRegular || f.Mode != 0o640 || f.UID != 1000 || f.GID != 1000 || f.Nlink != 1 || f.Size != 0 {
		t.Errorf("created file = %+v", f)
	}
	if f.Ino == RootIno || f.Ino == 0 {
		t.Errorf("ino = %d", f.Ino)
	}
	if got := env.lookup(bob, RootIno, "file"); got != f {
		t.Errorf("Lookup = %+v, want %+v", got, f)
	}
	after := env.attr(RootIno)
	if after.Change <= before.Change || after.Mtime.Before(before.Mtime) || after.Nlink != 2 {
		t.Errorf("directory after create: %+v, before: %+v", after, before)
	}

	// Exclusive and non-exclusive creation of an existing name.
	_, _, err := tCreate(env.fs, ctx, alice, RootIno, "file", 0o600, true)
	wantErr(t, err, ErrExist)
	got, created, err := tCreate(env.fs, ctx, bob, RootIno, "file", 0o600, false)
	if err != nil || created || got != f {
		t.Errorf("non-exclusive create of an existing file = %+v, %v, %v", got, created, err)
	}

	_, err = env.fs.Lookup(ctx, alice, RootIno, "missing")
	wantErr(t, err, ErrNotExist)
	_, err = env.fs.Lookup(ctx, alice, f.Ino, "x")
	wantErr(t, err, ErrNotDir)
	_, _, err = tCreate(env.fs, ctx, alice, f.Ino, "x", 0o600, true)
	wantErr(t, err, ErrNotDir)
	_, err = env.fs.GetAttr(ctx, 999_999)
	wantErr(t, err, ErrStale)
	_, _, err = tCreate(env.fs, ctx, alice, 999_999, "x", 0o600, true)
	wantErr(t, err, ErrStale)
}

func TestNames(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	for name, want := range map[string]error{
		"":                       ErrInvalid,
		".":                      ErrInvalid,
		"..":                     ErrInvalid,
		"a/b":                    ErrInvalid,
		"a\x00b":                 ErrInvalid,
		strings.Repeat("x", 256): ErrNameTooLong,
	} {
		_, _, err := tCreate(env.fs, ctx, alice, RootIno, name, 0o600, true)
		wantErr(t, err, want)
		_, err = env.fs.Lookup(ctx, alice, RootIno, name)
		wantErr(t, err, want)
		_, err = tMkdir(env.fs, ctx, alice, RootIno, name, 0o700)
		wantErr(t, err, want)
		wantErr(t, tRemove(env.fs, ctx, alice, RootIno, name), want)
		wantErr(t, tRename(env.fs, ctx, alice, RootIno, name, RootIno, "ok"), want)
		wantErr(t, tRename(env.fs, ctx, alice, RootIno, "ok", RootIno, name), want)
	}
	for _, name := range []string{strings.Repeat("x", 255), "...", "日本語", " ", "a\nb", "\xff\xfe"} {
		f := env.create(alice, RootIno, name, 0o600)
		if got := env.lookup(alice, RootIno, name); got.Ino != f.Ino {
			t.Errorf("Lookup(%q) = %d, want %d", name, got.Ino, f.Ino)
		}
	}
}

func TestMkdirAndRmdir(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	d := env.mkdir(alice, RootIno, "dir", 0o755)
	if d.Type != TypeDirectory || d.Nlink != 2 || d.Mode != 0o755 {
		t.Errorf("dir = %+v", d)
	}
	if n := env.attr(RootIno).Nlink; n != 3 {
		t.Errorf("root nlink = %d, want 3", n)
	}
	sub := env.mkdir(alice, d.Ino, "sub", 0o755)
	if n := env.attr(d.Ino).Nlink; n != 3 {
		t.Errorf("dir nlink = %d, want 3", n)
	}
	parent, err := env.fs.LookupParent(ctx, alice, sub.Ino)
	if err != nil || parent.Ino != d.Ino {
		t.Errorf("parent of sub = %+v, %v", parent, err)
	}
	_, err = tMkdir(env.fs, ctx, alice, RootIno, "dir", 0o755)
	wantErr(t, err, ErrExist)

	wantErr(t, tRemove(env.fs, ctx, alice, RootIno, "dir"), ErrNotEmpty)
	if err := tRemove(env.fs, ctx, alice, d.Ino, "sub"); err != nil {
		t.Fatal(err)
	}
	if n := env.attr(d.Ino).Nlink; n != 2 {
		t.Errorf("dir nlink after rmdir = %d, want 2", n)
	}
	_, err = env.fs.GetAttr(ctx, sub.Ino)
	wantErr(t, err, ErrStale)
	// Nothing can be created in a removed directory.
	_, _, err = tCreate(env.fs, ctx, alice, sub.Ino, "x", 0o600, true)
	wantErr(t, err, ErrStale)
	if err := tRemove(env.fs, ctx, alice, RootIno, "dir"); err != nil {
		t.Fatal(err)
	}
	if n := env.attr(RootIno).Nlink; n != 2 {
		t.Errorf("root nlink = %d, want 2", n)
	}
	wantErr(t, tRemove(env.fs, ctx, alice, RootIno, "dir"), ErrNotExist)
}

func TestSymlinkAndMknod(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	l, err := tSymlink(env.fs, ctx, alice, RootIno, "link", "../some/target")
	if err != nil {
		t.Fatal(err)
	}
	if l.Type != TypeSymlink || l.Size != 14 || l.Mode != 0o777 {
		t.Errorf("symlink = %+v", l)
	}
	target, err := env.fs.ReadLink(ctx, l.Ino)
	if err != nil || target != "../some/target" {
		t.Errorf("ReadLink = %q, %v", target, err)
	}
	_, err = env.fs.ReadLink(ctx, RootIno)
	wantErr(t, err, ErrNotSymlink)
	_, err = tSymlink(env.fs, ctx, alice, RootIno, "empty", "")
	wantErr(t, err, ErrInvalid)

	for i, typ := range []FileType{TypeFIFO, TypeSocket, TypeCharDevice, TypeBlockDevice} {
		a, err := tMknod(env.fs, ctx, alice, RootIno, fmt.Sprint("node", i), typ, 0o600, 0x0102)
		if err != nil || a.Type != typ || a.Rdev != 0x0102 {
			t.Errorf("Mknod(%d) = %+v, %v", typ, a, err)
		}
		// Only regular files hold data.
		wantErr(t, env.fs.Write(ctx, alice, a.Ino, 0, []byte("x"), false), ErrInvalid)
		_, _, err = env.fs.Read(ctx, alice, a.Ino, 0, 1)
		wantErr(t, err, ErrInvalid)
	}
	for _, typ := range []FileType{TypeRegular, TypeDirectory, TypeSymlink, 0, 99} {
		_, err := tMknod(env.fs, ctx, alice, RootIno, "bad", typ, 0o600, 0)
		wantErr(t, err, ErrInvalid)
	}
	wantErr(t, env.fs.Write(ctx, alice, RootIno, 0, []byte("x"), false), ErrIsDir)
}

func TestLink(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "a", 0o644)
	env.write(alice, f.Ino, 0, pattern(10_000, 1))
	env.commit(f.Ino)
	d := env.mkdir(alice, RootIno, "dir", 0o755)

	if err := tLink(env.fs, ctx, alice, f.Ino, d.Ino, "b"); err != nil {
		t.Fatal(err)
	}
	a := env.attr(f.Ino)
	if a.Nlink != 2 || a.Change <= f.Change {
		t.Errorf("after link: %+v", a)
	}
	if got := env.lookup(alice, d.Ino, "b"); got.Ino != f.Ino {
		t.Errorf("link points to %d, want %d", got.Ino, f.Ino)
	}
	wantErr(t, tLink(env.fs, ctx, alice, f.Ino, d.Ino, "b"), ErrExist)
	wantErr(t, tLink(env.fs, ctx, alice, d.Ino, RootIno, "dirlink"), ErrPerm)
	wantErr(t, tLink(env.fs, ctx, alice, f.Ino, f.Ino, "x"), ErrNotDir)
	wantErr(t, tLink(env.fs, ctx, alice, 999_999, d.Ino, "x"), ErrStale)

	// The data lives until the last link is removed.
	if err := tRemove(env.fs, ctx, alice, RootIno, "a"); err != nil {
		t.Fatal(err)
	}
	if a := env.attr(f.Ino); a.Nlink != 1 {
		t.Errorf("nlink = %d, want 1", a.Nlink)
	}
	wantContent(t, env.readAll(alice, f.Ino), pattern(10_000, 1))
	if err := tRemove(env.fs, ctx, alice, d.Ino, "b"); err != nil {
		t.Fatal(err)
	}
	_, err := env.fs.GetAttr(ctx, f.Ino)
	wantErr(t, err, ErrStale)
	if kvs := env.scanAll(extentPrefix(f.Ino)); len(kvs) != 0 {
		t.Errorf("%d extents left behind", len(kvs))
	}
	env.checkInvariants()
}

func TestRename(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	d1 := env.mkdir(alice, RootIno, "d1", 0o755)
	d2 := env.mkdir(alice, RootIno, "d2", 0o755)
	f := env.create(alice, d1.Ino, "f", 0o644)

	// Within a directory.
	if err := tRename(fs, ctx, alice, d1.Ino, "f", d1.Ino, "g"); err != nil {
		t.Fatal(err)
	}
	if got := env.names(d1.Ino); !slices.Equal(got, []string{"g"}) {
		t.Errorf("d1 = %v", got)
	}
	if a := env.attr(f.Ino); a.Change <= f.Change || a.Nlink != 1 {
		t.Errorf("renamed file: %+v", a)
	}
	// To another directory.
	if err := tRename(fs, ctx, alice, d1.Ino, "g", d2.Ino, "h"); err != nil {
		t.Fatal(err)
	}
	if got := env.lookup(alice, d2.Ino, "h"); got.Ino != f.Ino {
		t.Errorf("moved file is inode %d, want %d", got.Ino, f.Ino)
	}
	_, err := fs.Lookup(ctx, alice, d1.Ino, "g")
	wantErr(t, err, ErrNotExist)
	wantErr(t, tRename(fs, ctx, alice, d1.Ino, "g", d2.Ino, "x"), ErrNotExist)

	// Onto an existing file, which is replaced.
	victim := env.create(alice, d2.Ino, "victim", 0o644)
	env.write(alice, victim.Ino, 0, pattern(8000, 3))
	env.commit(victim.Ino)
	if err := tRename(fs, ctx, alice, d2.Ino, "h", d2.Ino, "victim"); err != nil {
		t.Fatal(err)
	}
	if got := env.lookup(alice, d2.Ino, "victim"); got.Ino != f.Ino {
		t.Errorf("victim is inode %d, want %d", got.Ino, f.Ino)
	}
	_, err = fs.GetAttr(ctx, victim.Ino)
	wantErr(t, err, ErrStale)

	// A name onto itself, and onto another link to the same inode.
	if err := tRename(fs, ctx, alice, d2.Ino, "victim", d2.Ino, "victim"); err != nil {
		t.Errorf("rename onto itself: %v", err)
	}
	if err := tLink(fs, ctx, alice, f.Ino, d1.Ino, "hard"); err != nil {
		t.Fatal(err)
	}
	if err := tRename(fs, ctx, alice, d1.Ino, "hard", d2.Ino, "victim"); err != nil {
		t.Errorf("rename onto another link of the same inode: %v", err)
	}
	if a := env.attr(f.Ino); a.Nlink != 2 {
		t.Errorf("nlink = %d, want 2", a.Nlink)
	}

	// Type mismatches.
	wantErr(t, tRename(fs, ctx, alice, d2.Ino, "victim", RootIno, "d1"), ErrIsDir)
	wantErr(t, tRename(fs, ctx, alice, RootIno, "d1", d2.Ino, "victim"), ErrNotDir)
	env.checkInvariants()
}

func TestRenameDirectory(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	a := env.mkdir(alice, RootIno, "a", 0o755)
	b := env.mkdir(alice, RootIno, "b", 0o755)
	sub := env.mkdir(alice, a.Ino, "sub", 0o755)
	deep := env.mkdir(alice, sub.Ino, "deep", 0o755)

	// A directory cannot be moved into itself or below itself.
	wantErr(t, tRename(fs, ctx, alice, RootIno, "a", a.Ino, "x"), ErrInvalid)
	wantErr(t, tRename(fs, ctx, alice, RootIno, "a", deep.Ino, "x"), ErrInvalid)
	wantErr(t, tRename(fs, ctx, alice, a.Ino, "sub", deep.Ino, "x"), ErrInvalid)

	// Moving a directory updates the link counts and its parent.
	if err := tRename(fs, ctx, alice, a.Ino, "sub", b.Ino, "moved"); err != nil {
		t.Fatal(err)
	}
	if n := env.attr(a.Ino).Nlink; n != 2 {
		t.Errorf("old parent nlink = %d, want 2", n)
	}
	if n := env.attr(b.Ino).Nlink; n != 3 {
		t.Errorf("new parent nlink = %d, want 3", n)
	}
	parent, err := fs.LookupParent(ctx, alice, sub.Ino)
	if err != nil || parent.Ino != b.Ino {
		t.Errorf("parent of the moved directory = %d, %v, want %d", parent.Ino, err, b.Ino)
	}
	// Now a is no longer an ancestor of deep.
	if err := tRename(fs, ctx, alice, RootIno, "a", deep.Ino, "a"); err != nil {
		t.Errorf("moving a below its former child: %v", err)
	}

	// Onto an empty directory, but not onto one with entries.
	empty := env.mkdir(alice, RootIno, "empty", 0o755)
	full := env.mkdir(alice, RootIno, "full", 0o755)
	env.create(alice, full.Ino, "f", 0o644)
	src := env.mkdir(alice, RootIno, "src", 0o755)
	wantErr(t, tRename(fs, ctx, alice, RootIno, "src", RootIno, "full"), ErrNotEmpty)
	rootLinks := env.attr(RootIno).Nlink
	if err := tRename(fs, ctx, alice, RootIno, "src", RootIno, "empty"); err != nil {
		t.Fatal(err)
	}
	if got := env.lookup(alice, RootIno, "empty"); got.Ino != src.Ino {
		t.Errorf("empty is inode %d, want %d", got.Ino, src.Ino)
	}
	_, err = fs.GetAttr(ctx, empty.Ino)
	wantErr(t, err, ErrStale)
	if n := env.attr(RootIno).Nlink; n != rootLinks-1 {
		t.Errorf("root nlink = %d, want %d", n, rootLinks-1)
	}
}

func TestPermissions(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	d := env.mkdir(alice, RootIno, "private", 0o750)
	f := env.create(alice, d.Ino, "f", 0o640)
	group := Cred{UID: 2000, GID: 2000, Groups: []uint32{1000}}

	// Others have no access at all.
	_, err := fs.Lookup(ctx, bob, d.Ino, "f")
	wantErr(t, err, ErrAccess)
	_, _, err = fs.ReadDir(ctx, bob, d.Ino, 0, 10)
	wantErr(t, err, ErrAccess)
	_, _, err = tCreate(fs, ctx, bob, d.Ino, "x", 0o600, true)
	wantErr(t, err, ErrAccess)
	wantErr(t, tRemove(fs, ctx, bob, d.Ino, "f"), ErrAccess)
	wantErr(t, tRename(fs, ctx, bob, d.Ino, "f", RootIno, "stolen"), ErrAccess)
	wantErr(t, tLink(fs, ctx, bob, f.Ino, d.Ino, "l"), ErrAccess)
	_, err = fs.LookupParent(ctx, bob, d.Ino)
	wantErr(t, err, ErrAccess)

	// The group may search and list, but not modify.
	if _, err := fs.Lookup(ctx, group, d.Ino, "f"); err != nil {
		t.Errorf("Lookup by a group member: %v", err)
	}
	if _, _, err := fs.ReadDir(ctx, group, d.Ino, 0, 10); err != nil {
		t.Errorf("ReadDir by a group member: %v", err)
	}
	_, _, err = tCreate(fs, ctx, group, d.Ino, "x", 0o600, true)
	wantErr(t, err, ErrAccess)
	// Whether a name exists is not revealed without write permission either.
	_, _, err = tCreate(fs, ctx, group, d.Ino, "f", 0o600, true)
	wantErr(t, err, ErrExist)

	// Reading and writing follow the mode of the file; the owner always may.
	wantErr(t, fs.Write(ctx, group, f.Ino, 0, []byte("x"), false), ErrAccess)
	if _, _, err := fs.Read(ctx, group, f.Ino, 0, 1); err != nil {
		t.Errorf("Read by a group member: %v", err)
	}
	_, _, err = fs.Read(ctx, bob, f.Ino, 0, 1)
	wantErr(t, err, ErrAccess)
	// Whoever may execute a file may read it: a client reads a program
	// to run it. That does not let them write it.
	exec := uint32(0o710)
	if _, err := fs.SetAttr(ctx, alice, f.Ino, SetAttr{Mode: &exec}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fs.Read(ctx, group, f.Ino, 0, 1); err != nil {
		t.Errorf("Read of an execute-only file: %v", err)
	}
	wantErr(t, fs.Write(ctx, group, f.Ino, 0, []byte("x"), false), ErrAccess)
	_, _, err = fs.Read(ctx, bob, f.Ino, 0, 1)
	wantErr(t, err, ErrAccess)
	zero := uint32(0)
	if _, err := fs.SetAttr(ctx, alice, f.Ino, SetAttr{Mode: &zero}); err != nil {
		t.Fatal(err)
	}
	if err := fs.Write(ctx, alice, f.Ino, 0, []byte("x"), false); err != nil {
		t.Errorf("Write by the owner of a mode 0 file: %v", err)
	}

	for _, tc := range []struct {
		cred Cred
		ino  uint64
		want uint32
	}{
		{alice, d.Ino, 7},
		{group, d.Ino, 5},
		{bob, d.Ino, 0},
		{root, d.Ino, 7},
		{root, f.Ino, 6}, // nobody may execute the file, so root may not either
		{alice, f.Ino, 0},
	} {
		got, err := fs.Access(ctx, tc.cred, tc.ino, 7)
		if err != nil || got != tc.want {
			t.Errorf("Access(uid %d, inode %d) = %o, %v, want %o", tc.cred.UID, tc.ino, got, err, tc.want)
		}
	}
	// Root is not held back by modes.
	if _, _, err := tCreate(fs, ctx, root, d.Ino, "by-root", 0o600, true); err != nil {
		t.Errorf("Create by root: %v", err)
	}
}

func TestStickyDirectory(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	// The root of the test file system is sticky and world-writable.
	env.create(alice, RootIno, "alices", 0o666)
	env.mkdir(alice, RootIno, "alices-dir", 0o777)
	wantErr(t, tRemove(fs, ctx, bob, RootIno, "alices"), ErrPerm)
	wantErr(t, tRemove(fs, ctx, bob, RootIno, "alices-dir"), ErrPerm)
	wantErr(t, tRename(fs, ctx, bob, RootIno, "alices", RootIno, "bobs"), ErrPerm)
	// Nor may bob replace alice's file by renaming onto it.
	env.create(bob, RootIno, "bobs", 0o666)
	wantErr(t, tRename(fs, ctx, bob, RootIno, "bobs", RootIno, "alices"), ErrPerm)

	if err := tRename(fs, ctx, alice, RootIno, "alices", RootIno, "renamed"); err != nil {
		t.Errorf("rename by the owner: %v", err)
	}
	if err := tRemove(fs, ctx, alice, RootIno, "renamed"); err != nil {
		t.Errorf("remove by the owner: %v", err)
	}
	// The owner of the directory may remove what others put there.
	d := env.mkdir(alice, RootIno, "shared", 0o1777)
	env.create(bob, d.Ino, "bobs", 0o600)
	if err := tRemove(fs, ctx, alice, d.Ino, "bobs"); err != nil {
		t.Errorf("remove by the owner of the directory: %v", err)
	}
	if err := tRemove(fs, ctx, root, RootIno, "alices-dir"); err != nil {
		t.Errorf("remove by root: %v", err)
	}
}

func TestSetGIDDirectory(t *testing.T) {
	env := newEnv(t)
	d := env.mkdir(alice, RootIno, "team", 0o2777)
	gid50 := uint32(50)
	if _, err := env.fs.SetAttr(t.Context(), alice, d.Ino, SetAttr{GID: &gid50}); err != nil {
		t.Fatal(err)
	}
	if a := env.attr(d.Ino); a.Mode != 0o2777 || a.GID != 50 {
		t.Fatalf("directory = %+v", a)
	}
	f := env.create(bob, d.Ino, "f", 0o2644)
	// Bob is not in group 50, so the file gets the group but not the bit.
	if f.GID != 50 || f.UID != 1001 || f.Mode != 0o644 {
		t.Errorf("file = %+v", f)
	}
	sub := env.mkdir(bob, d.Ino, "sub", 0o755)
	if sub.GID != 50 || sub.Mode != 0o2755 {
		t.Errorf("subdirectory = %+v", sub)
	}
}

func TestSetAttr(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	f := env.create(alice, RootIno, "f", 0o644)
	u32 := func(v uint32) *uint32 { return &v }

	// chmod: the owner and root only.
	a, err := fs.SetAttr(ctx, alice, f.Ino, SetAttr{Mode: u32(0o4755)})
	if err != nil || a.Mode != 0o4755 || a.Change <= f.Change || !a.Ctime.After(f.Ctime.Add(-1)) {
		t.Errorf("chmod = %+v, %v", a, err)
	}
	_, err = fs.SetAttr(ctx, bob, f.Ino, SetAttr{Mode: u32(0o777)})
	wantErr(t, err, ErrPerm)
	// Bits above the mode are ignored.
	if a, _ := fs.SetAttr(ctx, alice, f.Ino, SetAttr{Mode: u32(0o170644)}); a.Mode != 0o644 {
		t.Errorf("mode = %o", a.Mode)
	}
	// The set-group-ID bit needs membership of the file's group.
	if _, err := fs.SetAttr(ctx, root, f.Ino, SetAttr{GID: u32(7777)}); err != nil {
		t.Fatal(err)
	}
	if a, _ := fs.SetAttr(ctx, alice, f.Ino, SetAttr{Mode: u32(0o2755)}); a.Mode != 0o755 {
		t.Errorf("mode = %o, want the set-group-ID bit dropped", a.Mode)
	}

	// chown: root only. chgrp: the owner, to a group they are in.
	_, err = fs.SetAttr(ctx, alice, f.Ino, SetAttr{UID: u32(1001)})
	wantErr(t, err, ErrPerm)
	_, err = fs.SetAttr(ctx, alice, f.Ino, SetAttr{GID: u32(1001)})
	wantErr(t, err, ErrPerm)
	_, err = fs.SetAttr(ctx, bob, f.Ino, SetAttr{GID: u32(1001)})
	wantErr(t, err, ErrPerm)
	// Someone else may not even set the owner and group the file has;
	// the owner may.
	_, err = fs.SetAttr(ctx, bob, f.Ino, SetAttr{UID: u32(1000), GID: u32(7777)})
	wantErr(t, err, ErrPerm)
	_, err = fs.SetAttr(ctx, bob, f.Ino, SetAttr{GID: u32(7777)})
	wantErr(t, err, ErrPerm)
	if _, err := fs.SetAttr(ctx, alice, f.Ino, SetAttr{UID: u32(1000), GID: u32(7777)}); err != nil {
		t.Errorf("chown by the owner to what the file has: %v", err)
	}
	if a, err := fs.SetAttr(ctx, alice, f.Ino, SetAttr{GID: u32(50)}); err != nil || a.GID != 50 {
		t.Errorf("chgrp by the owner = %+v, %v", a, err)
	}
	// Setting the current owner is not a change and is allowed.
	if _, err := fs.SetAttr(ctx, alice, f.Ino, SetAttr{UID: u32(1000), GID: u32(50)}); err != nil {
		t.Errorf("chown to the current owner: %v", err)
	}
	// A change of owner drops the set-ID bits of a file, but not of a directory.
	if _, err := fs.SetAttr(ctx, alice, f.Ino, SetAttr{Mode: u32(0o6755)}); err != nil {
		t.Fatal(err)
	}
	if a, err := fs.SetAttr(ctx, root, f.Ino, SetAttr{UID: u32(1001)}); err != nil || a.UID != 1001 || a.Mode != 0o755 {
		t.Errorf("chown by root = %+v, %v", a, err)
	}
	// Also when the owner stays who it is, as on Linux.
	if _, err := fs.SetAttr(ctx, root, f.Ino, SetAttr{Mode: u32(0o6755)}); err != nil {
		t.Fatal(err)
	}
	if a, err := fs.SetAttr(ctx, root, f.Ino, SetAttr{UID: u32(1001)}); err != nil || a.Mode != 0o755 {
		t.Errorf("chown to the same owner = %+v, %v", a, err)
	}
	d := env.mkdir(alice, RootIno, "d", 0o2755)
	if a, err := fs.SetAttr(ctx, root, d.Ino, SetAttr{UID: u32(1001)}); err != nil || a.Mode != 0o2755 {
		t.Errorf("chown of a directory = %+v, %v", a, err)
	}

	// Times.
	g := env.create(alice, RootIno, "g", 0o664)
	when := time.Date(2001, 2, 3, 4, 5, 6, 789, time.UTC)
	a, err = fs.SetAttr(ctx, alice, g.Ino, SetAttr{Atime: &when, Mtime: &when})
	if err != nil || !a.Atime.Equal(when) || !a.Mtime.Equal(when) || a.Ctime.Equal(when) {
		t.Errorf("utimes = %+v, %v", a, err)
	}
	_, err = fs.SetAttr(ctx, bob, g.Ino, SetAttr{Mtime: &when})
	wantErr(t, err, ErrPerm)
	_, err = fs.SetAttr(ctx, bob, g.Ino, SetAttr{MtimeNow: true})
	wantErr(t, err, ErrAccess)
	// Someone who may write the file may set its times to now.
	writer := Cred{UID: 3000, GID: 1000}
	a, err = fs.SetAttr(ctx, writer, g.Ino, SetAttr{MtimeNow: true, AtimeNow: true})
	if err != nil || !a.Mtime.After(when) || !a.Atime.After(when) {
		t.Errorf("touch = %+v, %v", a, err)
	}

	// Size.
	size := uint64(10)
	_, err = fs.SetAttr(ctx, alice, RootIno, SetAttr{Size: &size})
	wantErr(t, err, ErrIsDir)
	_, err = fs.SetAttr(ctx, bob, g.Ino, SetAttr{Size: &size})
	wantErr(t, err, ErrAccess)
	huge := uint64(1 << 63)
	_, err = fs.SetAttr(ctx, alice, g.Ino, SetAttr{Size: &huge})
	wantErr(t, err, ErrFileTooBig)
	_, err = fs.SetAttr(ctx, alice, 999_999, SetAttr{Mode: u32(0)})
	wantErr(t, err, ErrStale)
}

func TestRootSquash(t *testing.T) {
	env := newEnv(t, func(o *Options) { o.DisableRootSquash = false })
	ctx := t.Context()
	f := env.create(root, RootIno, "by-root", 0o600)
	if f.UID != 65534 || f.GID != 65534 {
		t.Errorf("file created by root belongs to %d:%d, want 65534:65534", f.UID, f.GID)
	}
	d := env.mkdir(alice, RootIno, "alices", 0o700)
	_, _, err := tCreate(env.fs, ctx, root, d.Ino, "x", 0o600, true)
	wantErr(t, err, ErrAccess)
	_, err = env.fs.SetAttr(ctx, root, d.Ino, SetAttr{UID: new(uint32)})
	wantErr(t, err, ErrPerm)
	// A supplementary group 0 is squashed as well.
	g := env.create(alice, RootIno, "g", 0o060)
	if _, err := env.fs.SetAttr(ctx, root, g.Ino, SetAttr{GID: new(uint32)}); err == nil {
		t.Fatal("chgrp by squashed root: expected an error")
	}
	wheel := Cred{UID: 2000, GID: 2000, Groups: []uint32{0}}
	_, _, err = env.fs.Read(ctx, wheel, g.Ino, 0, 1)
	wantErr(t, err, ErrAccess)
	member := Cred{UID: 2000, GID: 2000, Groups: []uint32{1000}}
	if _, _, err := env.fs.Read(ctx, member, g.Ino, 0, 1); err != nil {
		t.Errorf("Read by a group member: %v", err)
	}
}

func TestReadDir(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	d := env.mkdir(alice, RootIno, "d", 0o755)
	if entries, eof, err := fs.ReadDir(ctx, alice, d.Ino, 0, 10); err != nil || !eof || len(entries) != 0 {
		t.Errorf("empty directory = %v, %v, %v", entries, eof, err)
	}

	// More entries than one batch of inode numbers.
	fs.inoBatch = 64
	const n = 300
	want := make(map[string]uint64)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for i := w; i < n; i += 8 {
				name := fmt.Sprintf("entry-%04d", i)
				attr, _, err := tCreate(fs, ctx, alice, d.Ino, name, 0o644, true)
				if err != nil {
					t.Errorf("Create(%s): %v", name, err)
					return
				}
				mu.Lock()
				want[name] = attr.Ino
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	inos := make(map[uint64]bool)
	for _, ino := range want {
		inos[ino] = true
	}
	if len(want) != n || len(inos) != n {
		t.Fatalf("%d names with %d distinct inodes, want %d", len(want), len(inos), n)
	}

	for _, limit := range []int{1, 7, 100, 5000} {
		t.Logf("limit %d", limit)
		got := make(map[string]uint64)
		var cookie, calls uint64
		for {
			entries, eof, err := fs.ReadDir(ctx, alice, d.Ino, cookie, limit)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) > limit {
				t.Fatalf("got %d entries with limit %d", len(entries), limit)
			}
			for _, de := range entries {
				if _, dup := got[de.Name]; dup {
					t.Fatalf("limit %d: %s listed twice", limit, de.Name)
				}
				if de.Cookie < 3 || de.Cookie <= cookie || de.Type != TypeRegular {
					t.Fatalf("entry %+v after cookie %d", de, cookie)
				}
				got[de.Name] = de.Ino
				cookie = de.Cookie
			}
			calls++
			if eof {
				break
			}
			if len(entries) == 0 {
				t.Fatal("no entries before the end")
			}
		}
		if len(got) != n {
			t.Errorf("limit %d: listed %d entries, want %d", limit, len(got), n)
		}
		for name, ino := range want {
			if got[name] != ino {
				t.Errorf("limit %d: %s is inode %d, want %d", limit, name, got[name], ino)
				break
			}
		}
	}

	// A listing that is resumed after entries came and went still shows
	// every entry that existed throughout, exactly once.
	first, _, err := fs.ReadDir(ctx, alice, d.Ino, 0, 120)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	for _, de := range first {
		seen[de.Name] = true
	}
	for i := 0; i < n; i += 3 {
		if err := tRemove(fs, ctx, alice, d.Ino, fmt.Sprintf("entry-%04d", i)); err != nil {
			t.Fatal(err)
		}
	}
	env.create(alice, d.Ino, "newcomer", 0o644)
	cookie := first[len(first)-1].Cookie
	for {
		entries, eof, err := fs.ReadDir(ctx, alice, d.Ino, cookie, 120)
		if err != nil {
			t.Fatal(err)
		}
		for _, de := range entries {
			if seen[de.Name] {
				t.Fatalf("%s listed twice", de.Name)
			}
			seen[de.Name] = true
			cookie = de.Cookie
		}
		if eof {
			break
		}
	}
	for i := range n {
		if name := fmt.Sprintf("entry-%04d", i); i%3 != 0 && !seen[name] {
			t.Fatalf("%s was never listed", name)
		}
	}

	_, _, err = fs.ReadDir(ctx, alice, d.Ino, 0, 0)
	wantErr(t, err, ErrInvalid)
	_, _, err = fs.ReadDir(ctx, alice, d.Ino, 1<<63, 10)
	wantErr(t, err, ErrBadCookie)
	_, _, err = fs.ReadDir(ctx, alice, want["entry-0001"], 0, 10)
	wantErr(t, err, ErrNotDir)
}

func TestChangeAttribute(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	f := env.create(alice, RootIno, "f", 0o644)
	last := f.Change
	step := func(what string, fn func() error) {
		t.Helper()
		if err := fn(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		a := env.attr(f.Ino)
		if a.Change <= last {
			t.Errorf("%s did not advance the change attribute: %d -> %d", what, last, a.Change)
		}
		last = a.Change
	}
	mode := uint32(0o600)
	step("chmod", func() error { _, err := fs.SetAttr(ctx, alice, f.Ino, SetAttr{Mode: &mode}); return err })
	step("buffered write", func() error { return fs.Write(ctx, alice, f.Ino, 0, []byte("a"), false) })
	step("buffered write", func() error { return fs.Write(ctx, alice, f.Ino, 0, []byte("b"), false) })
	shown := env.attr(f.Ino)
	if err := fs.Commit(ctx, Cred{}, f.Ino); err != nil {
		t.Fatal(err)
	}
	// Persisting a write that clients already see changes nothing for them.
	if a := env.attr(f.Ino); a.Change < shown.Change || !a.Mtime.Equal(shown.Mtime) || a.Size != shown.Size {
		t.Errorf("after commit: %+v, before: %+v", a, shown)
	}
	last = env.attr(f.Ino).Change
	step("link", func() error { return tLink(fs, ctx, alice, f.Ino, RootIno, "l") })
	step("rename", func() error { return tRename(fs, ctx, alice, RootIno, "f", RootIno, "g") })
	step("unlink", func() error { return tRemove(fs, ctx, alice, RootIno, "l") })
	step("truncate", func() error {
		size := uint64(0)
		_, err := fs.SetAttr(ctx, alice, f.Ino, SetAttr{Size: &size})
		return err
	})
	step("sync write", func() error { return fs.Write(ctx, alice, f.Ino, 0, []byte("c"), true) })

	// The change attribute survives a restart and keeps growing.
	env.reopen()
	if a := env.attr(f.Ino); a.Change != last {
		t.Errorf("change after reopen = %d, want %d", a.Change, last)
	}
	fs = env.fs
	step("chmod after reopen", func() error { _, err := fs.SetAttr(ctx, alice, f.Ino, SetAttr{Mode: &mode}); return err })
}

func TestConcurrentNamespace(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	a := env.mkdir(alice, RootIno, "a", 0o755)
	b := env.mkdir(alice, RootIno, "b", 0o755)
	const workers, rounds = 8, 20
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			from, to := a.Ino, b.Ino
			if w%2 == 1 {
				from, to = to, from
			}
			for i := range rounds {
				name := fmt.Sprintf("w%d-%d", w, i)
				if _, err := tMkdir(fs, ctx, alice, from, name, 0o755); err != nil {
					t.Errorf("Mkdir: %v", err)
					return
				}
				// Directories cross in both directions at once.
				if err := tRename(fs, ctx, alice, from, name, to, name); err != nil {
					t.Errorf("Rename: %v", err)
					return
				}
				if i%2 == 0 {
					if err := tRemove(fs, ctx, alice, to, name); err != nil {
						t.Errorf("Remove: %v", err)
						return
					}
				}
			}
		})
	}
	wg.Wait()
	// Each worker leaves half of its directories in the directory it moved them to.
	for _, d := range []uint64{a.Ino, b.Ino} {
		entries := len(env.names(d))
		if want := workers / 2 * rounds / 2; entries != want {
			t.Errorf("%d entries, want %d", entries, want)
		}
		if n := env.attr(d).Nlink; int(n) != 2+entries {
			t.Errorf("nlink = %d with %d subdirectories", n, entries)
		}
	}
}

func TestResolve(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	if a, err := env.fs.Resolve(ctx, f.Ino, f.Generation); err != nil || a.Ino != f.Ino {
		t.Errorf("Resolve = %+v, %v", a, err)
	}
	_, err := env.fs.Resolve(ctx, f.Ino, f.Generation+1)
	wantErr(t, err, ErrStale)
	if err := tRemove(env.fs, ctx, alice, RootIno, "f"); err != nil {
		t.Fatal(err)
	}
	_, err = env.fs.Resolve(ctx, f.Ino, f.Generation)
	wantErr(t, err, ErrStale)

	st, err := env.fs.StatFS(ctx)
	if err != nil || st.BytesFree == 0 || st.FilesFree == 0 {
		t.Errorf("StatFS = %+v, %v", st, err)
	}
}

func TestChangeInfo(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	a := env.mkdir(alice, RootIno, "a", 0o755)
	b := env.mkdir(alice, RootIno, "b", 0o755)
	check := func(what string, dir uint64, before uint64, cinfo ChangeInfo, err error) uint64 {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		after := env.attr(dir).Change
		if cinfo.Before != before || cinfo.After != after || after <= before {
			t.Errorf("%s: change info %+v, want %d -> %d", what, cinfo, before, after)
		}
		return after
	}
	ca, cb := a.Change, b.Change
	f, created, cinfo, err := fs.Create(ctx, alice, a.Ino, "f", 0o644, true)
	ca = check("create", a.Ino, ca, cinfo, err)
	if !created {
		t.Error("not created")
	}
	// Opening an existing file does not change the directory.
	_, created, cinfo, err = fs.Create(ctx, alice, a.Ino, "f", 0o644, false)
	if err != nil || created || cinfo.Before != ca || cinfo.After != ca {
		t.Errorf("create of an existing file: %v, %+v, %v", created, cinfo, err)
	}
	_, cinfo, err = fs.Mkdir(ctx, alice, a.Ino, "d", 0o755)
	ca = check("mkdir", a.Ino, ca, cinfo, err)
	_, cinfo, err = fs.Symlink(ctx, alice, a.Ino, "s", "f")
	ca = check("symlink", a.Ino, ca, cinfo, err)
	_, cinfo, err = fs.Mknod(ctx, alice, a.Ino, "p", TypeFIFO, 0o644, 0)
	ca = check("mknod", a.Ino, ca, cinfo, err)
	cinfo, err = fs.Link(ctx, alice, f.Ino, b.Ino, "l")
	cb = check("link", b.Ino, cb, cinfo, err)
	src, dst, err := fs.Rename(ctx, alice, a.Ino, "f", b.Ino, "g")
	ca = check("rename (source)", a.Ino, ca, src, err)
	cb = check("rename (target)", b.Ino, cb, dst, err)
	src, dst, err = fs.Rename(ctx, alice, b.Ino, "g", b.Ino, "h")
	if src != dst {
		t.Errorf("rename within a directory: %+v and %+v", src, dst)
	}
	cb = check("rename within a directory", b.Ino, cb, src, err)
	cinfo, err = fs.Remove(ctx, alice, b.Ino, "h")
	check("remove", b.Ino, cb, cinfo, err)
	if got := env.attr(a.Ino).Change; got != ca {
		t.Errorf("change of the untouched directory = %d, want %d", got, ca)
	}
}

func TestRemoveWhileOpen(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	f := env.create(alice, RootIno, "f", 0o644)
	env.write(alice, f.Ino, 0, pattern(20_000, 1))
	env.commit(f.Ino)
	wantErr(t, fs.Hold(ctx, 999_999), ErrStale)
	if err := fs.Hold(ctx, f.Ino); err != nil {
		t.Fatal(err)
	}
	if err := fs.Hold(ctx, f.Ino); err != nil {
		t.Fatal(err)
	}

	// Removed, the file has no name and no links, but still works.
	if err := tRemove(fs, ctx, alice, RootIno, "f"); err != nil {
		t.Fatal(err)
	}
	_, err := fs.Lookup(ctx, alice, RootIno, "f")
	wantErr(t, err, ErrNotExist)
	if a := env.attr(f.Ino); a.Nlink != 0 || a.Size != 20_000 || a.Change <= f.Change {
		t.Errorf("removed open file: %+v", a)
	}
	env.write(alice, f.Ino, 20_000, pattern(5000, 2))
	env.commit(f.Ino)
	wantContent(t, env.readAll(alice, f.Ino), append(pattern(20_000, 1), pattern(5000, 2)...))
	// It cannot get a name again.
	wantErr(t, tLink(fs, ctx, alice, f.Ino, RootIno, "back"), ErrNotExist)
	// The name is free for another file.
	g := env.create(alice, RootIno, "f", 0o644)
	if g.Ino == f.Ino {
		t.Error("the new file reuses the inode of the removed one")
	}

	// It goes with the last release, not before.
	if err := fs.Release(ctx, f.Ino); err != nil {
		t.Fatal(err)
	}
	if a := env.attr(f.Ino); a.Nlink != 0 {
		t.Errorf("after the first release: %+v", a)
	}
	env.write(alice, f.Ino, 0, pattern(100, 3)) // still buffered at the end
	if err := fs.Release(ctx, f.Ino); err != nil {
		t.Fatal(err)
	}
	_, err = fs.GetAttr(ctx, f.Ino)
	wantErr(t, err, ErrStale)
	if n := len(env.scanAll(extentPrefix(f.Ino))) + len(env.scanAll([]byte{kindOrphan})); n != 0 {
		t.Errorf("%d keys left of the removed file", n)
	}
	if err := fs.Sync(ctx); err != nil {
		t.Errorf("Sync: %v", err)
	}
	env.checkInvariants()

	// A file that keeps a name survives its release; so does one that
	// was replaced by a rename while open, until then.
	if err := fs.Hold(ctx, g.Ino); err != nil {
		t.Fatal(err)
	}
	h := env.create(alice, RootIno, "h", 0o644)
	if err := tRename(fs, ctx, alice, RootIno, "h", RootIno, "f"); err != nil {
		t.Fatal(err)
	}
	if a := env.attr(g.Ino); a.Nlink != 0 {
		t.Errorf("file replaced by a rename while open: %+v", a)
	}
	if err := fs.Hold(ctx, h.Ino); err != nil {
		t.Fatal(err)
	}
	if err := fs.Release(ctx, h.Ino); err != nil {
		t.Fatal(err)
	}
	if a := env.attr(h.Ino); a.Nlink != 1 {
		t.Errorf("released file with a name: %+v", a)
	}
	// Releasing more often than holding does nothing.
	if err := fs.Release(ctx, h.Ino); err != nil {
		t.Fatal(err)
	}

	// A restart deletes what was still open and removed.
	env.write(alice, g.Ino, 0, pattern(9000, 4))
	env.commit(g.Ino)
	env.crash()
	// It is there until the reclamation, which spares what is held.
	if a := env.attr(g.Ino); a.Nlink != 0 || a.Size != 9000 {
		t.Errorf("orphan after a restart: %+v", a)
	}
	if err := env.fs.Hold(ctx, g.Ino); err != nil {
		t.Fatal(err)
	}
	if err := env.fs.ReclaimOrphans(ctx); err != nil {
		t.Fatal(err)
	}
	if a := env.attr(g.Ino); a.Nlink != 0 || a.Size != 9000 {
		t.Errorf("held orphan after the reclamation: %+v", a)
	}
	if err := env.fs.Release(ctx, g.Ino); err != nil {
		t.Fatal(err)
	}
	_, err = env.fs.GetAttr(ctx, g.Ino)
	wantErr(t, err, ErrStale)
	// Another one, which nobody holds.
	o := env.create(alice, RootIno, "o", 0o644)
	if err := env.fs.Hold(ctx, o.Ino); err != nil {
		t.Fatal(err)
	}
	if err := tRemove(env.fs, ctx, alice, RootIno, "o"); err != nil {
		t.Fatal(err)
	}
	env.crash()
	if err := env.fs.ReclaimOrphans(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = env.fs.GetAttr(ctx, o.Ino)
	wantErr(t, err, ErrStale)
	if n := len(env.scanAll(extentPrefix(g.Ino))) + len(env.scanAll([]byte{kindOrphan})); n != 0 {
		t.Errorf("%d keys left of the orphan after a restart", n)
	}
	if a := env.attr(h.Ino); a.Nlink != 1 {
		t.Errorf("file with a name after a restart: %+v", a)
	}
	env.checkInvariants()
}

func TestClientRecords(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	for _, name := range []string{"client a", "client b", "client a"} {
		if err := env.fs.PutClientRecord(ctx, []byte(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := env.fs.DeleteClientRecord(ctx, []byte("unknown")); err != nil {
		t.Fatal(err)
	}
	env.crash()
	names, err := env.fs.ClientRecords(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range names {
		got = append(got, string(n))
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"client a", "client b"}) {
		t.Errorf("records = %q", got)
	}
	if err := env.fs.DeleteClientRecord(ctx, []byte("client a")); err != nil {
		t.Fatal(err)
	}
	if names, err = env.fs.ClientRecords(ctx); err != nil || len(names) != 1 || string(names[0]) != "client b" {
		t.Errorf("records after a delete = %q, %v", names, err)
	}
	env.checkInvariants()
}

func TestCreateExclusive(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	verf := [VerifierSize]byte{1, 2, 3}
	other := [VerifierSize]byte{9}

	first, cinfo, err := env.fs.CreateExclusive(ctx, alice, RootIno, "f", 0o640, verf)
	if err != nil || first.Mode != 0o640 || cinfo.Before == cinfo.After {
		t.Fatalf("CreateExclusive = %+v, %+v, %v", first, cinfo, err)
	}
	// The same request again finds the file it created, and changes
	// nothing.
	again, cinfo, err := env.fs.CreateExclusive(ctx, alice, RootIno, "f", 0o640, verf)
	if err != nil || again.Ino != first.Ino || cinfo.Before != cinfo.After {
		t.Errorf("repeated CreateExclusive = %+v, %+v, %v", again, cinfo, err)
	}
	// Also after a restart without a clean shutdown.
	env.crash()
	again, _, err = env.fs.CreateExclusive(ctx, alice, RootIno, "f", 0o640, verf)
	if err != nil || again.Ino != first.Ino {
		t.Errorf("repeated CreateExclusive after a restart = %+v, %v", again, err)
	}
	// And after the file changed.
	env.write(alice, first.Ino, 0, []byte("data"))
	env.commit(first.Ino)
	if again, _, err = env.fs.CreateExclusive(ctx, alice, RootIno, "f", 0o640, verf); err != nil || again.Size != 4 {
		t.Errorf("repeated CreateExclusive of a written file = %+v, %v", again, err)
	}

	// Another verifier is another request, which finds the file in
	// its way; so does one that needs no verifier.
	_, _, err = env.fs.CreateExclusive(ctx, alice, RootIno, "f", 0o640, other)
	wantErr(t, err, ErrExist)
	_, _, _, err = env.fs.Create(ctx, alice, RootIno, "f", 0o640, true)
	wantErr(t, err, ErrExist)

	// A file that was not created with a verifier matches none, not
	// even the zero verifier; neither does a directory.
	env.create(alice, RootIno, "plain", 0o644)
	_, _, err = env.fs.CreateExclusive(ctx, alice, RootIno, "plain", 0o644, [VerifierSize]byte{})
	wantErr(t, err, ErrExist)
	env.mkdir(alice, RootIno, "dir", 0o755)
	_, _, err = env.fs.CreateExclusive(ctx, alice, RootIno, "dir", 0o644, verf)
	wantErr(t, err, ErrExist)

	// The verifier is of the file, not of the name: once another file
	// has the name, the request finds that in its way, and the file
	// under its new name still answers.
	if _, _, err := env.fs.Rename(ctx, alice, RootIno, "f", RootIno, "g"); err != nil {
		t.Fatal(err)
	}
	env.create(alice, RootIno, "f", 0o644)
	_, _, err = env.fs.CreateExclusive(ctx, alice, RootIno, "f", 0o640, verf)
	wantErr(t, err, ErrExist)
	if again, _, err = env.fs.CreateExclusive(ctx, alice, RootIno, "g", 0o640, verf); err != nil || again.Ino != first.Ino {
		t.Errorf("CreateExclusive of the renamed file = %+v, %v", again, err)
	}

	// Who may not search the directory learns nothing.
	env.mkdir(alice, RootIno, "private", 0o700)
	priv := env.lookup(alice, RootIno, "private").Ino
	if _, _, err := env.fs.CreateExclusive(ctx, alice, priv, "f", 0o644, verf); err != nil {
		t.Fatal(err)
	}
	_, _, err = env.fs.CreateExclusive(ctx, bob, priv, "f", 0o644, verf)
	wantErr(t, err, ErrAccess)
	env.checkStore(true)
}

// TestRenameNoReplace: a rename that must not replace moves an entry to a
// free name, and changes nothing when the name is taken.
func TestRenameNoReplace(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	noReplace := func(srcName, dstName string) error {
		_, _, err := fs.RenameNoReplace(ctx, alice, RootIno, srcName, RootIno, dstName)
		return err
	}
	f := env.create(alice, RootIno, "f", 0o644)
	other := env.create(alice, RootIno, "other", 0o644)
	dir := env.mkdir(alice, RootIno, "dir", 0o755)
	empty := env.mkdir(alice, RootIno, "empty", 0o755)

	// A free name.
	if err := noReplace("f", "g"); err != nil {
		t.Fatal(err)
	}
	if got := env.lookup(alice, RootIno, "g"); got.Ino != f.Ino {
		t.Errorf("the moved file is inode %d, want %d", got.Ino, f.Ino)
	}
	_, err := fs.Lookup(ctx, alice, RootIno, "f")
	wantErr(t, err, ErrNotExist)

	// A name that is taken, by whatever: a plain rename would replace the
	// file and the empty directory.
	before := env.names(RootIno)
	wantErr(t, noReplace("g", "other"), ErrExist)
	wantErr(t, noReplace("dir", "empty"), ErrExist)
	wantErr(t, noReplace("g", "dir"), ErrExist)
	// Both names are links to one file: a plain rename does nothing and
	// succeeds.
	if err := tLink(fs, ctx, alice, f.Ino, RootIno, "link"); err != nil {
		t.Fatal(err)
	}
	wantErr(t, noReplace("g", "link"), ErrExist)
	wantErr(t, noReplace("g", "g"), ErrExist)
	if got := env.names(RootIno); len(got) != len(before)+1 {
		t.Errorf("the directory holds %v after renames that were refused, and held %v with one link less", got, before)
	}
	for name, ino := range map[string]uint64{"g": f.Ino, "link": f.Ino, "other": other.Ino, "dir": dir.Ino, "empty": empty.Ino} {
		if got := env.lookup(alice, RootIno, name); got.Ino != ino {
			t.Errorf("%q is inode %d after renames that were refused, want %d", name, got.Ino, ino)
		}
	}
	// What is missing is said before what exists.
	wantErr(t, noReplace("missing", "other"), ErrNotExist)
	// Into another directory, and a directory.
	if _, _, err := fs.RenameNoReplace(ctx, alice, RootIno, "empty", dir.Ino, "moved"); err != nil {
		t.Fatal(err)
	}
	if got := env.lookup(alice, dir.Ino, "moved"); got.Ino != empty.Ino {
		t.Errorf("the moved directory is inode %d, want %d", got.Ino, empty.Ino)
	}
	env.checkInvariants()
}

// Unlink removes what is not a directory and Rmdir a directory; each
// refuses the other, and leaves it there.
func TestUnlinkAndRmdir(t *testing.T) {
	env := newEnv(t)
	fs, ctx := env.fs, t.Context()
	env.create(alice, RootIno, "f", 0o644)
	if _, _, err := fs.Mkdir(ctx, alice, RootIno, "d", 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := fs.Unlink(ctx, alice, RootIno, "d")
	wantErr(t, err, ErrIsDir)
	_, err = fs.Rmdir(ctx, alice, RootIno, "f")
	wantErr(t, err, ErrNotDir)
	for _, name := range []string{"f", "d"} {
		if _, err := fs.Lookup(ctx, alice, RootIno, name); err != nil {
			t.Errorf("%s after a removal that was refused: %v", name, err)
		}
	}
	if _, err := fs.Unlink(ctx, alice, RootIno, "f"); err != nil {
		t.Errorf("Unlink of a file: %v", err)
	}
	if _, err := fs.Rmdir(ctx, alice, RootIno, "d"); err != nil {
		t.Errorf("Rmdir of a directory: %v", err)
	}
	for _, name := range []string{"f", "d"} {
		_, err := fs.Lookup(ctx, alice, RootIno, name)
		wantErr(t, err, ErrNotExist)
	}
	_, err = fs.Unlink(ctx, alice, RootIno, "f")
	wantErr(t, err, ErrNotExist)
}
