package vfs

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

// An operation that is named with a Once is carried out once: when it is
// requested again as a replay, also after a restart, it returns what it
// returned and changes nothing.
func TestOnce(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	named := func(id byte, replay bool) context.Context {
		return WithOnce(ctx, Once{ID: []byte{'s', id}, Tag: []byte("request"), Replay: replay})
	}
	lookup := func(name string) (Attr, error) {
		return env.fs.Lookup(ctx, alice, RootIno, name)
	}

	// Each case does its operation with a name of its own, then makes a
	// change that a second execution would trip over or undo.
	dir, mkdirInfo, err := env.fs.Mkdir(named(1, false), alice, RootIno, "dir", 0o755)
	if err != nil {
		t.Fatal(err)
	}
	link, _, err := env.fs.Symlink(named(2, false), alice, RootIno, "symlink", "target")
	if err != nil {
		t.Fatal(err)
	}
	fifo, _, err := env.fs.Mknod(named(3, false), alice, RootIno, "fifo", TypeFIFO, 0o644, 0)
	if err != nil {
		t.Fatal(err)
	}
	file, _, _, err := env.fs.Create(ctx, alice, RootIno, "file", 0o644, false)
	if err != nil {
		t.Fatal(err)
	}
	linkInfo, err := env.fs.Link(named(4, false), alice, file.Ino, RootIno, "hardlink")
	if err != nil {
		t.Fatal(err)
	}
	srcInfo, dstInfo, err := env.fs.Rename(named(5, false), alice, RootIno, "file", RootIno, "renamed")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := env.fs.Create(ctx, alice, RootIno, "victim", 0o644, false); err != nil {
		t.Fatal(err)
	}
	removeInfo, err := env.fs.Remove(named(6, false), alice, RootIno, "victim")
	if err != nil {
		t.Fatal(err)
	}
	// Someone else uses the names that became free: a second execution
	// of the remove or the rename would take these away.
	another, _, _, err := env.fs.Create(ctx, alice, RootIno, "victim", 0o644, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := env.fs.Create(ctx, alice, RootIno, "file", 0o644, false); err != nil {
		t.Fatal(err)
	}
	// And removes what one of the creates made.
	if _, err := env.fs.Remove(ctx, alice, RootIno, "fifo"); err != nil {
		t.Fatal(err)
	}

	check := func(when string) {
		t.Helper()
		if a, cinfo, err := env.fs.Mkdir(named(1, true), alice, RootIno, "dir", 0o755); err != nil || a.Ino != dir.Ino || a.Type != TypeDirectory || cinfo != mkdirInfo {
			t.Errorf("%s: mkdir again = %+v, %+v, %v; want inode %d and %+v", when, a, cinfo, err, dir.Ino, mkdirInfo)
		}
		if a, _, err := env.fs.Symlink(named(2, true), alice, RootIno, "symlink", "target"); err != nil || a.Ino != link.Ino {
			t.Errorf("%s: symlink again = %+v, %v", when, a, err)
		}
		// What it made is gone, but it made it.
		if a, _, err := env.fs.Mknod(named(3, true), alice, RootIno, "fifo", TypeFIFO, 0o644, 0); err != nil || a.Ino != fifo.Ino || a.Generation != fifo.Generation || a.Type != TypeFIFO {
			t.Errorf("%s: mknod again = %+v, %v", when, a, err)
		}
		if _, err := lookup("fifo"); !errors.Is(err, ErrNotExist) {
			t.Errorf("%s: the removed fifo: %v", when, err)
		}
		if cinfo, err := env.fs.Link(named(4, true), alice, file.Ino, RootIno, "hardlink"); err != nil || cinfo != linkInfo {
			t.Errorf("%s: link again = %+v, %v", when, cinfo, err)
		}
		if a, err := env.fs.GetAttr(ctx, file.Ino); err != nil || a.Nlink != 2 {
			t.Errorf("%s: the linked file has %d links, %v", when, a.Nlink, err)
		}
		if src, dst, err := env.fs.Rename(named(5, true), alice, RootIno, "file", RootIno, "renamed"); err != nil || src != srcInfo || dst != dstInfo {
			t.Errorf("%s: rename again = %+v, %+v, %v", when, src, dst, err)
		}
		if a, err := lookup("renamed"); err != nil || a.Ino != file.Ino {
			t.Errorf("%s: the renamed file: %+v, %v", when, a, err)
		}
		if a, err := lookup("file"); err != nil || a.Ino == file.Ino {
			t.Errorf("%s: the file that took the old name: %+v, %v", when, a, err)
		}
		if cinfo, err := env.fs.Remove(named(6, true), alice, RootIno, "victim"); err != nil || cinfo != removeInfo {
			t.Errorf("%s: remove again = %+v, %v", when, cinfo, err)
		}
		if a, err := lookup("victim"); err != nil || a.Ino != another.Ino {
			t.Errorf("%s: the file that took the name of the removed one: %+v, %v", when, a, err)
		}
	}
	check("at once")
	env.crash()
	check("after a restart")

	// A request that is no replay is carried out, and fails here.
	if _, _, err := env.fs.Mkdir(named(1, false), alice, RootIno, "dir", 0o755); !errors.Is(err, ErrExist) {
		t.Errorf("mkdir that is no replay: %v", err)
	}
	// So is one with another tag: the record is of an earlier request.
	other := WithOnce(ctx, Once{ID: []byte{'s', 6}, Tag: []byte("another"), Replay: true})
	if _, err := env.fs.Remove(other, alice, RootIno, "victim"); err != nil {
		t.Errorf("remove with another tag: %v", err)
	}
	if _, err := lookup("victim"); !errors.Is(err, ErrNotExist) {
		t.Errorf("the name after the second remove: %v", err)
	}
	// It replaced the record.
	if _, err := env.fs.Remove(named(6, true), alice, RootIno, "victim"); !errors.Is(err, ErrNotExist) {
		t.Errorf("the replay of the request whose record was replaced: %v", err)
	}
	// An operation that failed left no record, and is carried out.
	failed := WithOnce(ctx, Once{ID: []byte{'s', 7}, Tag: []byte("request")})
	if _, err := env.fs.Remove(failed, alice, RootIno, "missing"); !errors.Is(err, ErrNotExist) {
		t.Fatalf("remove of a missing name: %v", err)
	}
	if _, _, _, err := env.fs.Create(ctx, alice, RootIno, "missing", 0o644, false); err != nil {
		t.Fatal(err)
	}
	failed = WithOnce(ctx, Once{ID: []byte{'s', 7}, Tag: []byte("request"), Replay: true})
	if _, err := env.fs.Remove(failed, alice, RootIno, "missing"); err != nil {
		t.Errorf("the replay of a request that had failed: %v", err)
	}

	records, err := env.fs.OnceRecords(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 7 {
		t.Errorf("%d records, want 7", len(records))
	}
	for _, r := range records {
		if len(r.ID) != 2 || r.ID[0] != 's' || (!bytes.Equal(r.Tag, []byte("request")) && !bytes.Equal(r.Tag, []byte("another"))) {
			t.Errorf("record %q with tag %q", r.ID, r.Tag)
		}
	}
	// Records are removed by the prefix of their ID.
	if err := env.fs.DeleteOnceRecords(ctx, []byte{'s', 1}, []byte{'s', 2}); err != nil {
		t.Fatal(err)
	}
	if records, err = env.fs.OnceRecords(ctx); err != nil || len(records) != 5 {
		t.Errorf("%d records after deleting two, %v", len(records), err)
	}
	if _, _, err := env.fs.Mkdir(named(1, true), alice, RootIno, "dir", 0o755); !errors.Is(err, ErrExist) {
		t.Errorf("mkdir whose record was deleted: %v", err)
	}
	if err := env.fs.DeleteOnceRecords(ctx, []byte{'s'}); err != nil {
		t.Fatal(err)
	}
	if records, err = env.fs.OnceRecords(ctx); err != nil || len(records) != 0 {
		t.Errorf("%d records after deleting all, %v", len(records), err)
	}
	env.checkStore(true)
}
