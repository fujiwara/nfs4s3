package vfs

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/metastore"
)

func (e *testEnv) openAttr(cred Cred, ino uint64) Attr {
	e.t.Helper()
	dir, err := e.fs.OpenAttr(e.t.Context(), cred, ino, true)
	if err != nil {
		e.t.Fatalf("OpenAttr(%d): %v", ino, err)
	}
	return dir
}

// namedAttr sets a named attribute of an inode.
func (e *testEnv) namedAttr(cred Cred, ino uint64, name string, value []byte) Attr {
	e.t.Helper()
	dir := e.openAttr(cred, ino)
	a, _, err := tCreate(e.fs, e.t.Context(), cred, dir.Ino, name, 0o600, false)
	if err != nil {
		e.t.Fatalf("create of the attribute %q: %v", name, err)
	}
	e.truncate(cred, a.Ino, 0)
	e.write(cred, a.Ino, 0, value)
	e.commit(a.Ino)
	return a
}

func (e *testEnv) inodes() int {
	e.t.Helper()
	return len(e.scanAll([]byte{kindInode}))
}

func TestNamedAttr(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	f := env.create(alice, RootIno, "f", 0o644)

	if _, err := fs.OpenAttr(ctx, alice, f.Ino, false); !errors.Is(err, ErrNotExist) {
		t.Fatalf("OpenAttr of a file without attributes: %v", err)
	}
	if env.attr(f.Ino).NamedAttr {
		t.Error("a new file says it has named attributes")
	}
	// Making the directory changes the attributes.
	if _, err := fs.OpenAttr(ctx, bob, f.Ino, true); !errors.Is(err, ErrAccess) {
		t.Fatalf("OpenAttr with create by one who may not write: %v", err)
	}
	dir := env.openAttr(alice, f.Ino)
	if dir.Type != TypeDirectory || dir.Role != RoleAttrDir || dir.Ino == f.Ino {
		t.Fatalf("the attribute directory: %+v", dir)
	}
	for _, create := range []bool{false, true} {
		if again, err := fs.OpenAttr(ctx, bob, f.Ino, create); err != nil || again.Ino != dir.Ino {
			t.Errorf("OpenAttr again (create %v) = %d, %v, want %d", create, again.Ino, err, dir.Ino)
		}
	}
	if !env.attr(f.Ino).NamedAttr {
		t.Error("the file does not say it has named attributes")
	}
	if parent, err := fs.LookupParent(ctx, alice, dir.Ino); err != nil || parent.Ino != f.Ino {
		t.Errorf("the parent of the attribute directory = %d, %v", parent.Ino, err)
	}

	// An attribute is a file: larger than an extended attribute may be.
	big := pattern(3*MaxXattrValue+17, 3)
	a := env.namedAttr(alice, f.Ino, "com.example.big", big)
	if a.Type != TypeRegular || a.Role != RoleNamedAttr {
		t.Fatalf("the attribute: %+v", a)
	}
	env.namedAttr(alice, f.Ino, "small", []byte("v"))
	if got := env.readAll(alice, a.Ino); !bytes.Equal(got, big) {
		t.Errorf("read %d bytes of the attribute, want %d", len(got), len(big))
	}
	if got := env.names(dir.Ino); !slices.Equal(sorted(got), []string{"com.example.big", "small"}) {
		t.Errorf("the attributes: %q", got)
	}
	if got := env.names(RootIno); !slices.Equal(got, []string{"f"}) {
		t.Errorf("the root lists %q", got)
	}
	if found := env.lookup(alice, dir.Ino, "small"); found.Role != RoleNamedAttr {
		t.Errorf("lookup of an attribute: %+v", found)
	}

	// Only attributes, and they stay.
	other := env.create(alice, RootIno, "other", 0o644)
	otherDir := env.openAttr(alice, other.Ino)
	if _, err := tMkdir(fs, ctx, alice, dir.Ino, "d", 0o755); !errors.Is(err, ErrPerm) {
		t.Errorf("mkdir among attributes: %v", err)
	}
	if _, err := tSymlink(fs, ctx, alice, dir.Ino, "l", "target"); !errors.Is(err, ErrPerm) {
		t.Errorf("symlink among attributes: %v", err)
	}
	if err := tLink(fs, ctx, alice, a.Ino, RootIno, "link"); !errors.Is(err, ErrCrossDevice) {
		t.Errorf("link to an attribute: %v", err)
	}
	if err := tLink(fs, ctx, alice, other.Ino, dir.Ino, "link"); !errors.Is(err, ErrCrossDevice) {
		t.Errorf("link among attributes: %v", err)
	}
	for _, to := range []uint64{RootIno, otherDir.Ino} {
		if err := tRename(fs, ctx, alice, dir.Ino, "small", to, "moved"); !errors.Is(err, ErrCrossDevice) {
			t.Errorf("rename of an attribute to directory %d: %v", to, err)
		}
	}
	if err := tRename(fs, ctx, alice, RootIno, "other", dir.Ino, "moved"); !errors.Is(err, ErrCrossDevice) {
		t.Errorf("rename of a file to the attributes: %v", err)
	}
	for _, ino := range []uint64{dir.Ino, a.Ino} {
		if _, err := fs.OpenAttr(ctx, alice, ino, true); !errors.Is(err, ErrInvalid) {
			t.Errorf("OpenAttr of inode %d, which belongs to attributes: %v", ino, err)
		}
		if _, err := fs.SetXattr(ctx, alice, ino, "k", nil, XattrEither); !errors.Is(err, ErrPerm) {
			t.Errorf("SetXattr of inode %d, which belongs to attributes: %v", ino, err)
		}
	}
	// Within the directory a rename works, also onto another attribute.
	if err := tRename(fs, ctx, alice, dir.Ino, "small", dir.Ino, "renamed"); err != nil {
		t.Fatal(err)
	}
	if err := tRename(fs, ctx, alice, dir.Ino, "renamed", dir.Ino, "com.example.big"); err != nil {
		t.Fatal(err)
	}
	if got := env.readAll(alice, env.lookup(alice, dir.Ino, "com.example.big").Ino); string(got) != "v" {
		t.Errorf("after the rename: %d bytes", len(got))
	}
	if err := tRemove(fs, ctx, alice, dir.Ino, "com.example.big"); err != nil {
		t.Fatal(err)
	}
	if got := env.names(dir.Ino); len(got) != 0 {
		t.Errorf("after the removal: %q", got)
	}
	env.checkStore(true)
}

func sorted(s []string) []string {
	s = slices.Clone(s)
	slices.Sort(s)
	return s
}

// TestNamedAttrAccess: the file decides who may use its attributes, also
// after its mode or its owner changed.
func TestNamedAttrAccess(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	f := env.create(alice, RootIno, "f", 0o644)
	a := env.namedAttr(alice, f.Ino, "k", []byte("value"))
	dir := env.openAttr(alice, f.Ino)
	chmod := func(mode uint32) {
		t.Helper()
		if _, err := fs.SetAttr(ctx, alice, f.Ino, SetAttr{Mode: &mode}); err != nil {
			t.Fatal(err)
		}
	}
	can := func(cred Cred) (read, write bool) {
		t.Helper()
		_, _, rerr := fs.Read(ctx, cred, a.Ino, 0, 10)
		_, lerr := fs.Lookup(ctx, cred, dir.Ino, "k")
		_, _, derr := fs.ReadDir(ctx, cred, dir.Ino, 0, 10)
		if (rerr == nil) != (lerr == nil) || (rerr == nil) != (derr == nil) {
			t.Errorf("read %v, lookup %v, list %v", rerr, lerr, derr)
		}
		werr := fs.Write(ctx, cred, a.Ino, 0, []byte("V"), true)
		_, _, cerr := tCreate(fs, ctx, cred, dir.Ino, fmt.Sprintf("new%d", cred.UID), 0o600, false)
		if (werr == nil) != (cerr == nil) {
			t.Errorf("write %v, create %v", werr, cerr)
		}
		for _, err := range []error{rerr, lerr, derr, werr, cerr} {
			if err != nil && !errors.Is(err, ErrAccess) {
				t.Errorf("refused with %v", err)
			}
		}
		return rerr == nil, werr == nil
	}
	if r, w := can(bob); !r || w {
		t.Errorf("mode 644: another user reads %v, writes %v", r, w)
	}
	chmod(0o600)
	if r, w := can(bob); r || w {
		t.Errorf("mode 600: another user reads %v, writes %v", r, w)
	}
	chmod(0o666)
	if r, w := can(bob); !r || !w {
		t.Errorf("mode 666: another user reads %v, writes %v", r, w)
	}
	// The owner may, whatever the mode says, as with the data of the file.
	chmod(0o400)
	if r, w := can(alice); !r || !w {
		t.Errorf("mode 400: the owner reads %v, writes %v", r, w)
	}
	if _, err := fs.SetAttr(ctx, root, f.Ino, SetAttr{UID: &bob.UID}); err != nil {
		t.Fatal(err)
	}
	if r, w := can(alice); r || w {
		t.Errorf("after the file was given away: reads %v, writes %v", r, w)
	}
	if r, w := can(bob); !r || !w {
		t.Errorf("the new owner reads %v, writes %v", r, w)
	}
	env.checkStore(true)
}

// TestNamedAttrDeleted: the attributes go with their inode, in whatever
// way it goes.
func TestNamedAttrDeleted(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	base := env.inodes()
	withAttrs := func(name string) (Attr, Attr) {
		t.Helper()
		f := env.create(alice, RootIno, name, 0o644)
		env.write(alice, f.Ino, 0, pattern(5000, 1))
		env.commit(f.Ino)
		env.namedAttr(alice, f.Ino, "inline", []byte("v"))
		return f, env.namedAttr(alice, f.Ino, "stored", pattern(200_000, 2))
	}
	gone := func(what string, a Attr) {
		t.Helper()
		if _, err := fs.GetAttr(ctx, a.Ino); !errors.Is(err, ErrStale) {
			t.Errorf("%s: the attribute: %v", what, err)
		}
		if n := env.inodes(); n != base {
			t.Errorf("%s: %d inodes, want %d", what, n, base)
		}
		env.checkStore(true)
	}

	_, a := withAttrs("removed")
	if err := tRemove(fs, ctx, alice, RootIno, "removed"); err != nil {
		t.Fatal(err)
	}
	gone("removed", a)

	_, a = withAttrs("replaced")
	env.create(alice, RootIno, "new", 0o644)
	if err := tRename(fs, ctx, alice, RootIno, "new", RootIno, "replaced"); err != nil {
		t.Fatal(err)
	}
	if err := tRemove(fs, ctx, alice, RootIno, "replaced"); err != nil {
		t.Fatal(err)
	}
	gone("replaced by a rename", a)

	d := env.mkdir(alice, RootIno, "dir", 0o755)
	a = env.namedAttr(alice, d.Ino, "of-a-directory", pattern(100_000, 4))
	if err := tRemove(fs, ctx, alice, RootIno, "dir"); err != nil {
		t.Fatal(err)
	}
	gone("a directory", a)

	// A second name keeps them.
	f, a := withAttrs("linked")
	if err := tLink(fs, ctx, alice, f.Ino, RootIno, "linked2"); err != nil {
		t.Fatal(err)
	}
	if err := tRemove(fs, ctx, alice, RootIno, "linked"); err != nil {
		t.Fatal(err)
	}
	if got := env.readAll(alice, a.Ino); len(got) != 200_000 {
		t.Errorf("with a name left: %d bytes", len(got))
	}
	if err := tRemove(fs, ctx, alice, RootIno, "linked2"); err != nil {
		t.Fatal(err)
	}
	gone("the last name", a)

	// So does an open of the file, until it ends.
	f, a = withAttrs("open")
	if err := fs.Hold(ctx, f.Ino); err != nil {
		t.Fatal(err)
	}
	if err := tRemove(fs, ctx, alice, RootIno, "open"); err != nil {
		t.Fatal(err)
	}
	if got := env.readAll(alice, a.Ino); len(got) != 200_000 {
		t.Errorf("of a removed file that is open: %d bytes", len(got))
	}
	env.checkStore(true)
	if err := fs.Release(ctx, f.Ino); err != nil {
		t.Fatal(err)
	}
	gone("released", a)

	// And when the server stops before the open ends.
	f, a = withAttrs("crashed")
	if err := fs.Hold(ctx, f.Ino); err != nil {
		t.Fatal(err)
	}
	if err := tRemove(fs, ctx, alice, RootIno, "crashed"); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	env.crash()
	fs = env.fs
	if err := fs.ReclaimOrphans(ctx); err != nil {
		t.Fatal(err)
	}
	gone("reclaimed after a restart", a)

	// An attribute that is open goes at once, with its name or with its
	// file: it does not wait for the open to end.
	_, a = withAttrs("attr-open")
	dir := env.openAttr(alice, env.lookup(alice, RootIno, "attr-open").Ino)
	if err := fs.Hold(ctx, a.Ino); err != nil {
		t.Fatal(err)
	}
	if err := tRemove(fs, ctx, alice, dir.Ino, "stored"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fs.Read(ctx, alice, a.Ino, 0, 10); !errors.Is(err, ErrStale) {
		t.Errorf("read of a removed attribute that is open: %v", err)
	}
	env.checkStore(true)
	inline := env.lookup(alice, dir.Ino, "inline")
	if err := fs.Hold(ctx, inline.Ino); err != nil {
		t.Fatal(err)
	}
	if err := tRemove(fs, ctx, alice, RootIno, "attr-open"); err != nil {
		t.Fatal(err)
	}
	for _, ino := range []uint64{a.Ino, inline.Ino} {
		if err := fs.Release(ctx, ino); err != nil {
			t.Fatal(err)
		}
	}
	gone("with an attribute open", a)
}

// TestNamedAttrWrittenWhileDeleted: a write to an attribute that meets the
// removal of the file leaves nothing behind. The removal takes the locks of
// the attributes for that.
func TestNamedAttrWrittenWhileDeleted(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	base := env.inodes()
	for i := range 80 {
		name := fmt.Sprintf("f%d", i)
		f := env.create(alice, RootIno, name, 0o644)
		// Every other file is open, and goes when the open ends.
		open := i%2 == 1
		if open {
			if err := fs.Hold(ctx, f.Ino); err != nil {
				t.Fatal(err)
			}
			if err := tRemove(fs, ctx, alice, RootIno, name); err != nil {
				t.Fatal(err)
			}
		}
		attrs := []Attr{env.namedAttr(alice, f.Ino, "a", []byte("v")), env.namedAttr(alice, f.Ino, "b", []byte("v"))}
		var wg sync.WaitGroup
		start := make(chan struct{})
		for _, a := range attrs {
			wg.Go(func() {
				<-start
				for n := range 200 {
					if err := fs.Write(ctx, alice, a.Ino, uint64(n)*10, pattern(5000, byte(n)), true); err != nil {
						if !errors.Is(err, ErrStale) {
							t.Errorf("write: %v", err)
						}
						return
					}
				}
			})
		}
		close(start)
		var err error
		if open {
			err = fs.Release(ctx, f.Ino)
		} else {
			err = tRemove(fs, ctx, alice, RootIno, name)
		}
		if err != nil {
			t.Fatal(err)
		}
		wg.Wait()
	}
	if err := fs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if n := env.inodes(); n != base {
		t.Errorf("%d inodes, want %d", n, base)
	}
	env.checkStore(false)
}

func TestNamedAttrLimit(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	dir := env.openAttr(alice, f.Ino)
	for i := range MaxNamedAttrs {
		if _, _, err := tCreate(env.fs, ctx, alice, dir.Ino, fmt.Sprintf("k%04d", i), 0o600, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := tCreate(env.fs, ctx, alice, dir.Ino, "one-more", 0o600, true); !errors.Is(err, ErrNoSpace) {
		t.Errorf("one more than %d: %v", MaxNamedAttrs, err)
	}
	if err := tRemove(env.fs, ctx, alice, RootIno, "f"); err != nil {
		t.Fatal(err)
	}
	if n := env.inodes(); n != 1 {
		t.Errorf("%d inodes are left", n)
	}
	env.checkStore(true)
}

// TestNamedAttrCheck: the check finds attributes that belong to nothing.
func TestNamedAttrCheck(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	a := env.namedAttr(alice, f.Ino, "k", []byte("v"))
	g := env.create(alice, RootIno, "g", 0o644)
	problems := func() int {
		t.Helper()
		report, err := Check(ctx, env.meta, env.objs, CheckOptions{FSID: env.opts.FSID})
		if err != nil {
			t.Fatal(err)
		}
		t.Log(report.Problems)
		return len(report.Problems)
	}
	if n := problems(); n != 0 {
		t.Fatalf("%d problems before", n)
	}
	change := func(ino uint64, fn func(*inode)) {
		t.Helper()
		n, err := env.fs.storedInode(ctx, ino)
		if err != nil {
			t.Fatal(err)
		}
		fn(n)
		var b metastore.Batch
		putInode(&b, n)
		if err := env.meta.Commit(ctx, &b); err != nil {
			t.Fatal(err)
		}
	}
	// The file forgets its attributes: the directory belongs to nothing.
	dir := env.openAttr(alice, f.Ino)
	change(f.Ino, func(n *inode) { n.AttrDir = 0 })
	if n := problems(); n != 1 {
		t.Errorf("a directory that no inode names: %d problems", n)
	}
	// Another file names it too.
	change(f.Ino, func(n *inode) { n.AttrDir = dir.Ino })
	change(g.Ino, func(n *inode) { n.AttrDir = dir.Ino })
	if n := problems(); n != 1 {
		t.Errorf("a directory that two inodes name: %d problems", n)
	}
	change(g.Ino, func(n *inode) { n.AttrDir = 0 })
	// An attribute that says it belongs to another file.
	change(a.Ino, func(n *inode) { n.Parent = g.Ino })
	if n := problems(); n != 1 {
		t.Errorf("an attribute of another file: %d problems", n)
	}
}

// TestNamedAttrDeleteTakesLocks: whatever deletes an inode waits for the one
// who holds the lock of one of its attributes, as a write to it does.
func TestNamedAttrDeleteTakesLocks(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	// An attribute whose lock is no other lock of the operation.
	withAttr := func(name string, others ...uint64) (Attr, Attr) {
		t.Helper()
		f := env.create(alice, RootIno, name, 0o644)
		dir := env.openAttr(alice, f.Ino)
		for i := 0; ; i++ {
			a := env.namedAttr(alice, f.Ino, fmt.Sprintf("a%d", i), []byte("v"))
			used := append([]uint64{RootIno, f.Ino, dir.Ino}, others...)
			if !slices.ContainsFunc(used, func(ino uint64) bool { return stripe(ino) == stripe(a.Ino) }) {
				return f, a
			}
			if err := tRemove(fs, ctx, alice, dir.Ino, fmt.Sprintf("a%d", i)); err != nil {
				t.Fatal(err)
			}
		}
	}
	waits := func(what string, a Attr, delete func() error) {
		t.Helper()
		unlock := fs.lock(a.Ino)
		done := make(chan error, 1)
		go func() { done <- delete() }()
		select {
		case err := <-done:
			unlock()
			t.Fatalf("%s did not wait for the lock of the attribute: %v", what, err)
		case <-time.After(100 * time.Millisecond):
		}
		unlock()
		if err := <-done; err != nil {
			t.Errorf("%s: %v", what, err)
		}
		if _, err := fs.GetAttr(ctx, a.Ino); !errors.Is(err, ErrStale) {
			t.Errorf("%s: the attribute: %v", what, err)
		}
	}

	_, a := withAttr("removed")
	waits("a removal", a, func() error { return tRemove(fs, ctx, alice, RootIno, "removed") })

	other := env.create(alice, RootIno, "other", 0o644)
	_, a = withAttr("replaced", other.Ino)
	waits("a rename onto the file", a, func() error { return tRename(fs, ctx, alice, RootIno, "other", RootIno, "replaced") })

	f, a := withAttr("open")
	if err := fs.Hold(ctx, f.Ino); err != nil {
		t.Fatal(err)
	}
	if err := tRemove(fs, ctx, alice, RootIno, "open"); err != nil {
		t.Fatal(err)
	}
	waits("the end of an open", a, func() error { return fs.Release(ctx, f.Ino) })

	f, a = withAttr("crashed")
	if err := fs.Hold(ctx, f.Ino); err != nil {
		t.Fatal(err)
	}
	if err := tRemove(fs, ctx, alice, RootIno, "crashed"); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	env.crash()
	fs = env.fs
	waits("the reclaim after a restart", a, func() error { return fs.ReclaimOrphans(ctx) })
	env.checkStore(true)
}
