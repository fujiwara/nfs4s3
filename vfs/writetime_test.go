package vfs

import (
	"testing"
	"time"
)

// TestWriteTimes: the times that a front end gives for the buffered writes
// of a file are the times that their flush stores, also when the inode has
// a later change time by the server's clock.
func TestWriteTimes(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	// Before every time of the server's clock in this test.
	mtime := time.Unix(1_000_000_000, 1)
	ctime := time.Unix(1_000_000_000, 2)

	if env.fs.SetWriteTime(f.Ino, mtime, &ctime) {
		t.Fatal("times were taken for a file that has no buffered writes")
	}
	// A write that is flushed has the time of the server.
	env.write(alice, f.Ino, 0, []byte("one"))
	env.commit(f.Ino)
	if a := env.attr(f.Ino); !a.Ctime.After(ctime) || !a.Mtime.After(mtime) {
		t.Fatalf("a flushed write has the times %v and %v", a.Mtime, a.Ctime)
	}
	// One that is given times has them, when it is buffered and when it
	// is flushed.
	env.write(alice, f.Ino, 3, []byte("two"))
	if !env.fs.SetWriteTime(f.Ino, mtime, &ctime) {
		t.Fatal("times were not taken for a file that has buffered writes")
	}
	check := func(when string, wantM, wantC time.Time) {
		t.Helper()
		if a := env.attr(f.Ino); !a.Mtime.Equal(wantM) || !a.Ctime.Equal(wantC) {
			t.Errorf("%s the times are %v and %v, want %v and %v", when, a.Mtime.UTC(), a.Ctime.UTC(), wantM.UTC(), wantC.UTC())
		}
	}
	check("with the write buffered", mtime, ctime)
	env.commit(f.Ino)
	check("with the write flushed", mtime, ctime)

	// A change time that is set after the times were given is the one
	// that stays: the flush does not put the earlier one back.
	env.write(alice, f.Ino, 6, []byte("three"))
	env.fs.SetWriteTime(f.Ino, mtime, &ctime)
	later := time.Unix(1_000_000_000, 3)
	mode := uint32(0o600)
	if _, err := env.fs.SetAttr(ctx, alice, f.Ino, SetAttr{Mode: &mode, Ctime: &later}); err != nil {
		t.Fatal(err)
	}
	check("with a change time set", mtime, later)
	env.commit(f.Ino)
	check("with a change time set and the write flushed", mtime, later)

	// A write after the times were given has the time of the server
	// again.
	env.write(alice, f.Ino, 0, []byte("four"))
	env.fs.SetWriteTime(f.Ino, mtime, &ctime)
	env.write(alice, f.Ino, 0, []byte("five"))
	env.commit(f.Ino)
	if a := env.attr(f.Ino); !a.Ctime.After(later) || !a.Mtime.After(mtime) {
		t.Errorf("a write after the times were given has the times %v and %v", a.Mtime, a.Ctime)
	}
}
