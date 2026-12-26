//go:build linux

package fusefs

import (
	"errors"
	"os"
	"syscall"
	"testing"

	"github.com/fujiwara/nfs4s3/vfs"
)

// TestQuota: a program is told that the quota of its user is used up, and
// sees what the quota leaves as the size of the file system.
func TestQuota(t *testing.T) {
	e := mount(t)
	const block = 4096
	user := vfs.Subject{Kind: vfs.SubjectUser, ID: uint32(os.Getuid())}
	if err := e.fs.SetLimits(t.Context(), user, vfs.Limits{Bytes: 25 * block, Inodes: 2}); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(e.path("f"))
	must(t, err)
	defer f.Close()
	_, err = f.Write(make([]byte, 20*block))
	must(t, err)
	must(t, f.Sync())
	// With the cache of the kernel for writes, the write is accepted and
	// the error comes when the data is sent.
	_, err = f.WriteAt(make([]byte, 10*block), 20*block)
	if err == nil {
		err = f.Sync()
	}
	if !errors.Is(err, syscall.EDQUOT) {
		t.Errorf("a write above the quota: %v, want EDQUOT", err)
	}
	must(t, os.Mkdir(e.path("d"), 0o755))
	if err := os.Mkdir(e.path("d2"), 0o755); !errors.Is(err, syscall.EDQUOT) {
		t.Errorf("a directory above the quota: %v, want EDQUOT", err)
	}

	var sfs syscall.Statfs_t
	must(t, syscall.Statfs(e.dir, &sfs))
	if sfs.Blocks != 25 || sfs.Bfree != 5 || sfs.Files != 2 || sfs.Ffree != 0 {
		t.Errorf("statfs: %d of %d blocks and %d of %d files free, want 5 of 25 and 0 of 2", sfs.Bfree, sfs.Blocks, sfs.Ffree, sfs.Files)
	}

	// The file system is full for everybody.
	if err := e.fs.SetLimits(t.Context(), user, vfs.Limits{}); err != nil {
		t.Fatal(err)
	}
	if err := e.fs.SetLimits(t.Context(), vfs.Subject{Kind: vfs.SubjectFS}, vfs.Limits{Inodes: 3}); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(e.path("d3"), 0o755); !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("a directory in a file system that is full: %v, want ENOSPC", err)
	}
}
