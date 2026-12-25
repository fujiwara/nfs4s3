package vfs

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/fujiwara/nfs4s3/metastore"
)

func TestXattr(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	f := env.create(alice, RootIno, "f", 0o644)

	if names, err := fs.ListXattrs(ctx, alice, f.Ino); err != nil || len(names) != 0 {
		t.Fatalf("ListXattrs of a new file = %q, %v", names, err)
	}
	if _, err := fs.GetXattr(ctx, alice, f.Ino, "a"); !errors.Is(err, ErrNoXattr) {
		t.Fatalf("GetXattr of none: %v", err)
	}
	before := env.attr(f.Ino)
	cinfo, err := fs.SetXattr(ctx, alice, f.Ino, "b", []byte("one"), XattrCreate)
	if err != nil {
		t.Fatal(err)
	}
	after := env.attr(f.Ino)
	// A change of the inode, not of its data.
	if cinfo.Before != before.Change || cinfo.After != after.Change || after.Change <= before.Change {
		t.Errorf("change %+v, attribute %d to %d", cinfo, before.Change, after.Change)
	}
	if !after.Mtime.Equal(before.Mtime) || after.Ctime.Before(before.Ctime) {
		t.Errorf("times after SetXattr: mtime %v to %v, ctime %v to %v", before.Mtime, after.Mtime, before.Ctime, after.Ctime)
	}
	if _, err := fs.SetXattr(ctx, alice, f.Ino, "b", []byte("two"), XattrCreate); !errors.Is(err, ErrExist) {
		t.Errorf("create of one that exists: %v", err)
	}
	if _, err := fs.SetXattr(ctx, alice, f.Ino, "a", nil, XattrReplace); !errors.Is(err, ErrNoXattr) {
		t.Errorf("replace of none: %v", err)
	}
	if _, err := fs.SetXattr(ctx, alice, f.Ino, "b", []byte("two"), XattrReplace); err != nil {
		t.Fatal(err)
	}
	// An empty value is a value.
	if _, err := fs.SetXattr(ctx, alice, f.Ino, "a", nil, XattrEither); err != nil {
		t.Fatal(err)
	}
	big := pattern(MaxXattrValue, 5)
	if _, err := fs.SetXattr(ctx, alice, f.Ino, "c.big", big, XattrEither); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]byte{"a": {}, "b": []byte("two"), "c.big": big} {
		if got, err := fs.GetXattr(ctx, alice, f.Ino, name); err != nil || !bytes.Equal(got, want) {
			t.Errorf("GetXattr(%q) = %d bytes, %v", name, len(got), err)
		}
	}
	if names, err := fs.ListXattrs(ctx, alice, f.Ino); err != nil || !slices.Equal(names, []string{"a", "b", "c.big"}) {
		t.Errorf("ListXattrs = %q, %v", names, err)
	}

	// Limits.
	if _, err := fs.SetXattr(ctx, alice, f.Ino, "d", make([]byte, MaxXattrValue+1), XattrEither); !errors.Is(err, ErrXattrTooBig) {
		t.Errorf("a value that is too large: %v", err)
	}
	long := string(bytes.Repeat([]byte("n"), MaxXattrName))
	if _, err := fs.SetXattr(ctx, alice, f.Ino, long, nil, XattrEither); err != nil {
		t.Errorf("a name of %d bytes: %v", MaxXattrName, err)
	}
	if _, err := fs.SetXattr(ctx, alice, f.Ino, long+"n", nil, XattrEither); !errors.Is(err, ErrNameTooLong) {
		t.Errorf("a name that is too long: %v", err)
	}
	for _, name := range []string{"", "a\x00b"} {
		if _, err := fs.SetXattr(ctx, alice, f.Ino, name, nil, XattrEither); !errors.Is(err, ErrInvalid) {
			t.Errorf("name %q: %v", name, err)
		}
	}

	// Who may: reading takes the right to read, changing the right to
	// write. The file is alice's, 0644.
	if _, err := fs.GetXattr(ctx, bob, f.Ino, "b"); err != nil {
		t.Errorf("bob reads: %v", err)
	}
	if _, err := fs.SetXattr(ctx, bob, f.Ino, "b", nil, XattrEither); !errors.Is(err, ErrAccess) {
		t.Errorf("bob sets: %v", err)
	}
	if _, err := fs.RemoveXattr(ctx, bob, f.Ino, "b"); !errors.Is(err, ErrAccess) {
		t.Errorf("bob removes: %v", err)
	}
	secret := env.create(alice, RootIno, "secret", 0o600)
	if _, err := fs.SetXattr(ctx, alice, secret.Ino, "k", []byte("v"), XattrEither); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.GetXattr(ctx, bob, secret.Ino, "k"); !errors.Is(err, ErrAccess) {
		t.Errorf("bob reads what he may not: %v", err)
	}
	if _, err := fs.ListXattrs(ctx, bob, secret.Ino); !errors.Is(err, ErrAccess) {
		t.Errorf("bob lists what he may not: %v", err)
	}

	// Directories have them, other kinds of files do not.
	dir := env.mkdir(alice, RootIno, "dir", 0o755)
	if _, err := fs.SetXattr(ctx, alice, dir.Ino, "k", []byte("v"), XattrEither); err != nil {
		t.Errorf("on a directory: %v", err)
	}
	link, _, err := fs.Symlink(ctx, alice, RootIno, "link", "f")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.SetXattr(ctx, alice, link.Ino, "k", nil, XattrEither); !errors.Is(err, ErrPerm) {
		t.Errorf("on a symbolic link: %v", err)
	}

	// Removal.
	if _, err := fs.RemoveXattr(ctx, alice, f.Ino, "none"); !errors.Is(err, ErrNoXattr) {
		t.Errorf("removal of none: %v", err)
	}
	if _, err := fs.RemoveXattr(ctx, alice, f.Ino, "b"); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.GetXattr(ctx, alice, f.Ino, "b"); !errors.Is(err, ErrNoXattr) {
		t.Errorf("after its removal: %v", err)
	}

	// They last, and the check counts them.
	env.reopen()
	if got, err := env.fs.GetXattr(ctx, alice, f.Ino, "c.big"); err != nil || !bytes.Equal(got, big) {
		t.Errorf("after a restart: %d bytes, %v", len(got), err)
	}
	if report := env.checkStore(true); report.Xattrs != 5 {
		t.Errorf("the check counts %d extended attributes, want 5", report.Xattrs)
	}

	// They go with their inode: of a file, of a directory, and of a file
	// that was open when it was removed.
	xattrs := func() int { return len(env.scanAll([]byte{kindXattr})) }
	if err := tRemove(env.fs, ctx, alice, RootIno, "f"); err != nil {
		t.Fatal(err)
	}
	if err := tRemove(env.fs, ctx, alice, RootIno, "dir"); err != nil {
		t.Fatal(err)
	}
	if n := xattrs(); n != 1 {
		t.Errorf("%d extended attributes are left, want that of the last file", n)
	}
	if err := env.fs.Hold(ctx, secret.Ino); err != nil {
		t.Fatal(err)
	}
	if err := tRemove(env.fs, ctx, alice, RootIno, "secret"); err != nil {
		t.Fatal(err)
	}
	if got, err := env.fs.GetXattr(ctx, alice, secret.Ino, "k"); err != nil || string(got) != "v" {
		t.Errorf("of a removed file that is open: %q, %v", got, err)
	}
	if err := env.fs.Release(ctx, secret.Ino); err != nil {
		t.Fatal(err)
	}
	if n := xattrs(); n != 0 {
		t.Errorf("%d extended attributes are left when no inode has any", n)
	}
	env.checkStore(true)
}

func TestXattrLimit(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	for i := range MaxXattrs {
		if _, err := env.fs.SetXattr(ctx, alice, f.Ino, fmt.Sprintf("k%03d", i), []byte("v"), XattrCreate); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.fs.SetXattr(ctx, alice, f.Ino, "one-more", nil, XattrEither); !errors.Is(err, ErrNoSpace) {
		t.Errorf("one more than %d: %v", MaxXattrs, err)
	}
	// One that exists can still be replaced.
	if _, err := env.fs.SetXattr(ctx, alice, f.Ino, "k000", []byte("w"), XattrEither); err != nil {
		t.Error(err)
	}
	if names, err := env.fs.ListXattrs(ctx, alice, f.Ino); err != nil || len(names) != MaxXattrs {
		t.Errorf("%d names, %v", len(names), err)
	}
	env.checkStore(true)
}

// TestXattrCheck: the check finds an attribute without an inode, and an
// inode that counts its attributes wrong.
func TestXattrCheck(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	if _, err := env.fs.SetXattr(ctx, alice, f.Ino, "k", []byte("v"), XattrEither); err != nil {
		t.Fatal(err)
	}
	var b metastore.Batch
	b.Put(xattrKey(f.Ino, "uncounted"), []byte{xattrVersion})
	b.Put(xattrKey(999, "k"), []byte{xattrVersion})
	if err := env.meta.Commit(ctx, &b); err != nil {
		t.Fatal(err)
	}
	report, err := Check(ctx, env.meta, env.objs, CheckOptions{FSID: env.opts.FSID})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Problems) != 2 {
		t.Errorf("problems: %q", report.Problems)
	}
}

// TestSystemXattr: the system attributes of a file are kept apart from the
// attributes of users. No name of an attribute of a user reaches one, and
// the list of those does not have them; they are counted and go with the
// inode as the others do.
func TestSystemXattr(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	f := env.create(alice, RootIno, "f", 0o600)
	const name = "security.NTACL"
	acl := []byte("an access control list")

	if _, err := fs.GetSystemXattr(ctx, f.Ino, name); !errors.Is(err, ErrNoXattr) {
		t.Errorf("a system attribute that was not set: %v", err)
	}
	if _, err := fs.SetSystemXattr(ctx, f.Ino, name, acl, XattrCreate); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.SetSystemXattr(ctx, f.Ino, name, acl, XattrCreate); !errors.Is(err, ErrExist) {
		t.Errorf("creating a system attribute that exists: %v", err)
	}
	got, err := fs.GetSystemXattr(ctx, f.Ino, name)
	if err != nil || !bytes.Equal(got, acl) {
		t.Errorf("the system attribute is %q, %v", got, err)
	}
	if names, err := fs.ListSystemXattrs(ctx, f.Ino); err != nil || !slices.Equal(names, []string{name}) {
		t.Errorf("the system attributes are %q, %v", names, err)
	}

	// As a user, even as the owner and as root: it is not there.
	for _, cred := range []Cred{alice, {Checked: true}} {
		if names, err := fs.ListXattrs(ctx, cred, f.Ino); err != nil || len(names) != 0 {
			t.Errorf("the attributes of users are %q, %v", names, err)
		}
		if _, err := fs.GetXattr(ctx, cred, f.Ino, name); !errors.Is(err, ErrNoXattr) {
			t.Errorf("the system attribute, asked for as one of a user: %v", err)
		}
		// The stored name is not a name.
		stored := systemXattr + name
		if _, err := fs.GetXattr(ctx, cred, f.Ino, stored); !errors.Is(err, ErrInvalid) {
			t.Errorf("GetXattr of the stored name: %v", err)
		}
		if _, err := fs.SetXattr(ctx, cred, f.Ino, stored, nil, XattrEither); !errors.Is(err, ErrInvalid) {
			t.Errorf("SetXattr of the stored name: %v", err)
		}
		if _, err := fs.RemoveXattr(ctx, cred, f.Ino, stored); !errors.Is(err, ErrInvalid) {
			t.Errorf("RemoveXattr of the stored name: %v", err)
		}
	}
	// An attribute of a user with the same name is another one.
	if _, err := fs.SetXattr(ctx, alice, f.Ino, name, []byte("of a user"), XattrCreate); err != nil {
		t.Fatal(err)
	}
	if names, err := fs.ListXattrs(ctx, alice, f.Ino); err != nil || !slices.Equal(names, []string{name}) {
		t.Errorf("the attributes of users are %q, %v", names, err)
	}
	if _, err := fs.RemoveXattr(ctx, alice, f.Ino, name); err != nil {
		t.Fatal(err)
	}
	if got, err := fs.GetSystemXattr(ctx, f.Ino, name); err != nil || !bytes.Equal(got, acl) {
		t.Errorf("after the attribute of a user was removed the system attribute is %q, %v", got, err)
	}

	// The longest name is one byte shorter: the stored one has the mark.
	long := strings.Repeat("n", MaxXattrName)
	if _, err := fs.SetSystemXattr(ctx, f.Ino, long, nil, XattrEither); !errors.Is(err, ErrNameTooLong) {
		t.Errorf("a system attribute with a name of %d bytes: %v", len(long), err)
	}
	if _, err := fs.SetSystemXattr(ctx, f.Ino, long[1:], nil, XattrEither); err != nil {
		t.Errorf("a system attribute with a name of %d bytes: %v", len(long)-1, err)
	}
	if _, err := fs.RemoveSystemXattr(ctx, f.Ino, long[1:]); err != nil {
		t.Error(err)
	}
	if _, err := fs.RemoveSystemXattr(ctx, f.Ino, long[1:]); !errors.Is(err, ErrNoXattr) {
		t.Errorf("removing a system attribute that is gone: %v", err)
	}

	// Counted with the others, and gone with the file.
	for _, p := range env.checkStore(false).Problems {
		t.Error(p)
	}
	if err := tRemove(fs, ctx, alice, RootIno, "f"); err != nil {
		t.Fatal(err)
	}
	report := env.checkStore(false)
	for _, p := range report.Problems {
		t.Error(p)
	}
	if report.Xattrs != 0 {
		t.Errorf("%d extended attributes are left of a file that was removed", report.Xattrs)
	}
}
