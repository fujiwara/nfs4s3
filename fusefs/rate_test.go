//go:build linux

package fusefs

import (
	"os"
	"testing"
	"time"

	"github.com/hanwen/go-fuse/v2/fuse"

	"github.com/fujiwara/nfs4s3/vfs"
)

// TestRate: the rates count for the user that a request names. A program
// that reads an open file is asked for with the rights of its opener, and
// is still the one that waits.
func TestRate(t *testing.T) {
	// The clock of the file system stands still, so that what was drawn
	// is not paid for by the time the test takes.
	now := time.Now()
	e := mountOn(t, Options{NoWritebackCache: noWritebackCache}, func(o *vfs.Options) { o.Now = func() time.Time { return now } })
	ctx := t.Context()
	const size = 300_000
	must(t, os.WriteFile(e.path("f"), make([]byte, 4*size), 0o644))
	attr, err := e.fs.Lookup(ctx, vfs.Cred{}, vfs.RootIno, "f")
	must(t, err)
	// A user that the test is not, so that nothing but the requests
	// below counts for it.
	const uid, gid = 4242, 4343
	user := vfs.Subject{Kind: vfs.SubjectUser, ID: uid}
	must(t, e.fs.SetLimits(ctx, user, vfs.Limits{ReadRate: 1_000_000, WriteRate: 1_000_000}))
	waits := func() uint64 { return e.fs.Stats().RateWaits }
	header := func(uid uint32) fuse.InHeader {
		return fuse.InHeader{NodeId: attr.Ino, Caller: fuse.Caller{Owner: fuse.Owner{Uid: uid, Gid: gid}}}
	}
	read := func(uid uint32, off uint64, n uint32) {
		t.Helper()
		if _, st := e.m.fs.Read(nil, &fuse.ReadIn{InHeader: header(uid), Offset: off, Size: n}, nil); st != fuse.OK {
			t.Fatalf("Read: %v", st)
		}
	}
	write := func(uid uint32, off uint64, n int) {
		t.Helper()
		if _, st := e.m.fs.Write(nil, &fuse.WriteIn{InHeader: header(uid), Offset: off, Size: uint32(n)}, make([]byte, n)); st != fuse.OK {
			t.Fatalf("Write: %v", st)
		}
	}
	// A megabyte to begin with: after four reads of 300 kB there is a
	// debt of a fifth of a second, for this user and nobody else.
	for i := range 4 {
		read(uid, uint64(i*size), size)
	}
	for i := range 8 {
		read(uid+1, uint64(i%4*size), size)
	}
	if n := waits(); n != 0 {
		t.Fatalf("%d waits for what a second gives, and of another user", n)
	}
	read(uid, 0, 1)
	if n := waits(); n != 1 {
		t.Errorf("%d waits after a read above the rate, want 1", n)
	}
	for i := range 4 {
		write(uid, uint64(i*size), size)
	}
	for i := range 8 {
		write(uid+1, uint64(i%4*size), size)
	}
	if n := waits(); n != 1 {
		t.Fatalf("%d waits, want 1: the writes that a second gives waited, or those of another user", n)
	}
	write(uid, 0, 1)
	if n := waits(); n != 2 {
		t.Errorf("%d waits after a write above the rate, want 2", n)
	}
}
