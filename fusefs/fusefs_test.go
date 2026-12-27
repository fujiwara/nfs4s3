//go:build linux

package fusefs

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/fujiwara/nfs4s3/internal/testutil/fusetest"
	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/vfs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

// A mounted file system of a test, and the stores below it.
type mounted struct {
	t    *testing.T
	dir  string
	objs *objstore.Inject
	meta metastore.Store
	fs   *vfs.FS
	m    *Mount
	// fenced counts the calls of OnFenced.
	fenced atomic.Int32
}

func openMeta(t *testing.T, objs *objstore.Inject) metastore.Store {
	t.Helper()
	meta, err := sqlitestore.Open(context.Background(), sqlitestore.Options{
		ObjectStore:        objs.Store,
		Prefix:             "fs-test/meta",
		Dir:                t.TempDir(),
		FenceCheckInterval: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = meta.Close(context.Background()) })
	return meta
}

// noWritebackCache says that the tests run without the write-back cache of
// the kernel, as "make test" runs them a second time: what a mount promises
// does not depend on it.
var noWritebackCache = os.Getenv("NFS4S3_TEST_FUSE_NO_WRITEBACK_CACHE") != ""

// mount mounts a new file system. Work on the clock is off: what reaches
// the object store got there because the mount committed it.
func mount(t *testing.T) *mounted {
	t.Helper()
	return mountWith(t, Options{NoWritebackCache: noWritebackCache})
}

func mountWith(t *testing.T, opts Options) *mounted {
	t.Helper()
	return mountOn(t, opts, nil)
}

// mountOn is mountWith for a file system with options of its own.
func mountOn(t *testing.T, opts Options, modify func(*vfs.Options)) *mounted {
	t.Helper()
	fusetest.Require(t)
	ctx := context.Background()
	e := &mounted{t: t, dir: t.TempDir(), objs: objstore.NewInject(objstore.NewMemory())}
	e.meta = openMeta(t, e.objs)
	if err := vfs.Mkfs(ctx, e.meta, vfs.MkfsOptions{Mode: 0o1777, Quota: true}); err != nil {
		t.Fatal(err)
	}
	vopts := vfs.Options{FSID: "fs-test", FlushInterval: -1, GCInterval: -1, DisableRootSquash: true}
	if modify != nil {
		modify(&vopts)
	}
	fs, err := vfs.Open(ctx, e.meta, e.objs, vopts)
	if err != nil {
		t.Fatal(err)
	}
	e.fs = fs
	t.Cleanup(func() { _ = fs.Close(context.Background()) })
	opts.Timeout = time.Second
	opts.OnFenced = func() { e.fenced.Add(1) }
	m, err := New(fs, e.dir, opts)
	if err != nil {
		t.Fatalf("mount: %v", err)
	}
	e.m = m
	// Before the file system is closed.
	t.Cleanup(func() { _ = m.Close(time.Minute) })
	return e
}

func (e *mounted) path(name string) string { return filepath.Join(e.dir, name) }

// takeover opens the file system as a process does after this one died:
// with what is in the object store. The mount is fenced by it.
func (e *mounted) takeover() *vfs.FS {
	e.t.Helper()
	meta := openMeta(e.t, e.objs)
	fs, err := vfs.Open(context.Background(), meta, e.objs, vfs.Options{FSID: "fs-test", FlushInterval: -1, GCInterval: -1, DisableRootSquash: true})
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = fs.Close(context.Background()) })
	return fs
}

func pattern(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = seed + byte(i*7)
	}
	return b
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantErrno(t *testing.T, err error, want syscall.Errno) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("got %v, want %v", err, want)
	}
}

func TestFilesAndDirectories(t *testing.T) {
	e := mount(t)
	data := pattern(3<<20+123, 1)
	must(t, os.WriteFile(e.path("a"), data, 0o640))
	got, err := os.ReadFile(e.path("a"))
	must(t, err)
	if !bytes.Equal(got, data) {
		t.Fatal("what was read is not what was written")
	}
	st, err := os.Stat(e.path("a"))
	must(t, err)
	if st.Size() != int64(len(data)) || st.Mode().Perm() != 0o640&^os.FileMode(umask()) {
		t.Errorf("size %d mode %v", st.Size(), st.Mode())
	}
	if sys := st.Sys().(*syscall.Stat_t); sys.Uid != uint32(os.Getuid()) || sys.Gid != uint32(os.Getgid()) {
		t.Errorf("owner %d:%d, want that of the process", sys.Uid, sys.Gid)
	}

	must(t, os.Mkdir(e.path("d"), 0o755))
	must(t, os.Rename(e.path("a"), e.path("d/b")))
	_, err = os.Stat(e.path("a"))
	wantErrno(t, err, syscall.ENOENT)
	must(t, os.Link(e.path("d/b"), e.path("d/hard")))
	must(t, os.Symlink("b", e.path("d/soft")))
	target, err := os.Readlink(e.path("d/soft"))
	must(t, err)
	if target != "b" {
		t.Errorf("link to %q", target)
	}
	st, err = os.Stat(e.path("d/soft"))
	must(t, err)
	if st.Sys().(*syscall.Stat_t).Nlink != 2 {
		t.Errorf("%d links, want 2", st.Sys().(*syscall.Stat_t).Nlink)
	}

	must(t, os.Truncate(e.path("d/b"), 1000))
	got, err = os.ReadFile(e.path("d/hard"))
	must(t, err)
	if !bytes.Equal(got, data[:1000]) {
		t.Error("the truncated file reads differently")
	}

	wantErrno(t, os.Remove(e.path("d")), syscall.ENOTEMPTY)
	wantErrno(t, syscall.Unlink(e.path("d")), syscall.EISDIR)
	wantErrno(t, syscall.Rmdir(e.path("d/b")), syscall.ENOTDIR)
	wantErrno(t, os.Mkdir(e.path("d"), 0o755), syscall.EEXIST)
	_, err = os.OpenFile(e.path("d/b"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	wantErrno(t, err, syscall.EEXIST)

	// More names than one answer to a listing holds.
	must(t, os.Mkdir(e.path("many"), 0o755))
	var want []string
	for i := range 300 {
		name := fmt.Sprintf("file-%04d", i)
		want = append(want, name)
		must(t, os.WriteFile(e.path("many/"+name), nil, 0o644))
	}
	entries, err := os.ReadDir(e.path("many"))
	must(t, err)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !slices.Equal(names, want) {
		t.Errorf("listed %d names, want %d", len(names), len(want))
	}
	must(t, os.RemoveAll(e.path("many")))
	must(t, os.RemoveAll(e.path("d")))
	entries, err = os.ReadDir(e.dir)
	must(t, err)
	if len(entries) != 0 {
		t.Errorf("%d names left", len(entries))
	}

	var sfs syscall.Statfs_t
	must(t, syscall.Statfs(e.dir, &sfs))
	if sfs.Blocks == 0 || sfs.Namelen != 255 {
		t.Errorf("statfs: %+v", sfs)
	}
}

func umask() int {
	m := syscall.Umask(0)
	syscall.Umask(m)
	return m
}

// A file that is removed while it is open is there until it is closed.
func TestRemovedWhileOpen(t *testing.T) {
	e := mount(t)
	f, err := os.Create(e.path("f"))
	must(t, err)
	defer f.Close()
	data := pattern(100_000, 3)
	_, err = f.Write(data)
	must(t, err)
	must(t, os.Remove(e.path("f")))
	_, err = f.WriteAt([]byte("tail"), int64(len(data)))
	must(t, err)
	got := make([]byte, len(data)+4)
	_, err = f.ReadAt(got, 0)
	must(t, err)
	if !bytes.Equal(got, append(slices.Clone(data), "tail"...)) {
		t.Error("the removed file reads differently")
	}
	must(t, f.Close())
}

func TestSparseFilesAndCopies(t *testing.T) {
	e := mount(t)
	f, err := os.Create(e.path("sparse"))
	must(t, err)
	defer f.Close()
	data := pattern(4<<20, 5)
	_, err = f.Write(data)
	must(t, err)
	must(t, f.Sync())
	const keepSize, punchHole = 1, 2
	must(t, syscall.Fallocate(int(f.Fd()), keepSize|punchHole, 1<<20, 2<<20))
	hole, err := f.Seek(0, unix.SEEK_HOLE)
	must(t, err)
	next, err := f.Seek(1<<20, unix.SEEK_DATA)
	must(t, err)
	if hole != 1<<20 || next != 3<<20 {
		t.Errorf("the hole begins at %d and ends at %d, want %d and %d", hole, next, 1<<20, 3<<20)
	}
	must(t, syscall.Fallocate(int(f.Fd()), 0, 0, 6<<20))
	st, err := f.Stat()
	must(t, err)
	if st.Size() != 6<<20 {
		t.Errorf("size %d after allocating", st.Size())
	}

	dst, err := os.Create(e.path("copy"))
	must(t, err)
	defer dst.Close()
	var in, out int64
	for left := 4 << 20; left > 0; {
		n, err := unix.CopyFileRange(int(f.Fd()), &in, int(dst.Fd()), &out, left, 0)
		must(t, err)
		if n == 0 {
			t.Fatal("the copy ended early")
		}
		left -= n
	}
	must(t, dst.Close())
	got, err := os.ReadFile(e.path("copy"))
	must(t, err)
	want := slices.Clone(data)
	clear(want[1<<20 : 3<<20])
	if !bytes.Equal(got, want) {
		t.Error("the copy differs from the file with its hole")
	}
}

func TestExtendedAttributes(t *testing.T) {
	e := mount(t)
	p := e.path("f")
	must(t, os.WriteFile(p, nil, 0o644))
	must(t, unix.Setxattr(p, "user.a", []byte("one"), unix.XATTR_CREATE))
	wantErrno(t, unix.Setxattr(p, "user.a", []byte("x"), unix.XATTR_CREATE), syscall.EEXIST)
	wantErrno(t, unix.Setxattr(p, "user.b", []byte("x"), unix.XATTR_REPLACE), syscall.ENODATA)
	must(t, unix.Setxattr(p, "user.b", pattern(5000, 9), 0))

	buf := make([]byte, 8192)
	n, err := unix.Getxattr(p, "user.b", buf)
	must(t, err)
	if !bytes.Equal(buf[:n], pattern(5000, 9)) {
		t.Error("the value differs")
	}
	// Asked with no room, it says how much there is; with too little, so.
	n, err = unix.Getxattr(p, "user.b", nil)
	must(t, err)
	if n != 5000 {
		t.Errorf("size %d, want 5000", n)
	}
	_, err = unix.Getxattr(p, "user.b", buf[:10])
	wantErrno(t, err, syscall.ERANGE)
	_, err = unix.Getxattr(p, "user.none", buf)
	wantErrno(t, err, syscall.ENODATA)

	n, err = unix.Listxattr(p, buf)
	must(t, err)
	if string(buf[:n]) != "user.a\x00user.b\x00" {
		t.Errorf("listed %q", buf[:n])
	}
	must(t, unix.Removexattr(p, "user.a"))
	wantErrno(t, unix.Removexattr(p, "user.a"), syscall.ENODATA)

	// Only the user namespace, and under the names a client of NFS sees.
	_, err = unix.Getxattr(p, "security.capability", buf)
	wantErrno(t, err, syscall.EOPNOTSUPP)
	ctx := context.Background()
	a, err := e.fs.Lookup(ctx, vfs.Cred{}, vfs.RootIno, "f")
	must(t, err)
	if v, err := e.fs.GetXattr(ctx, vfs.Cred{}, a.Ino, "b"); err != nil || !bytes.Equal(v, pattern(5000, 9)) {
		t.Errorf("the attribute user.b as the file system layer has it: %d bytes, %v", len(v), err)
	}
}

// What was written is in the object store when the file has been closed,
// and when it has been synced: a process that takes over finds it.
func TestClosedAndSyncedFilesSurvive(t *testing.T) {
	e := mount(t)
	closed := pattern(200_000, 1)
	must(t, os.WriteFile(e.path("closed"), closed, 0o644))

	f, err := os.Create(e.path("synced"))
	must(t, err)
	defer f.Close()
	synced := pattern(300_000, 2)
	_, err = f.Write(synced)
	must(t, err)
	must(t, f.Sync())
	_, err = f.Write([]byte("not synced"))
	must(t, err)

	fs := e.takeover()
	ctx := context.Background()
	for name, want := range map[string][]byte{"closed": closed, "synced": synced} {
		a, err := fs.Lookup(ctx, vfs.Cred{}, vfs.RootIno, name)
		must(t, err)
		got, _, err := fs.Read(ctx, vfs.Cred{}, a.Ino, 0, len(want)+100)
		must(t, err)
		if !bytes.Equal(got, want) {
			t.Errorf("%s: %d bytes after the takeover, want the %d that were acknowledged", name, len(got), len(want))
		}
	}
}

// After another process has taken the file system over, a change fails and
// the owner of the mount is told.
func TestFencedMount(t *testing.T) {
	e := mount(t)
	must(t, os.WriteFile(e.path("before"), []byte("x"), 0o644))
	e.takeover()
	err := os.Mkdir(e.path("after"), 0o755)
	wantErrno(t, err, syscall.EIO)
	if e.fenced.Load() == 0 {
		t.Error("the owner of the mount was not told that it is fenced")
	}
}

// Unmounting while a program has a file open detaches the directory; the
// program can still read the file and close it.
func TestCloseWithOpenFile(t *testing.T) {
	e := mount(t)
	must(t, os.WriteFile(e.path("f"), []byte("content"), 0o644))
	h := startHolder(t, "open", e.path("f"))
	closed := make(chan error, 1)
	go func() { closed <- e.m.Close(time.Minute) }()
	// The directory is detached before Close waits for the file.
	deadline := time.Now().Add(time.Minute)
	for {
		if _, err := os.Stat(e.path("f")); errors.Is(err, syscall.ENOENT) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the directory is still mounted after a minute")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := h.finish(); got != "content" {
		t.Errorf("read %q through the detached mount", got)
	}
	must(t, <-closed)
	select {
	case <-e.m.Done():
	case <-time.After(time.Minute):
		t.Error("the mount did not end after its last file was closed")
	}
}

// holder is another process that has files of the mount open.
//
// The process of the test must not start a program while it has a file of
// its own mount open: the child closes that file before it runs, the kernel
// asks the file system about it, and the process that would answer is held
// until the child runs. With a garbage collection at that moment it is held
// for good.
type holder struct {
	t     *testing.T
	cmd   *exec.Cmd
	in    io.WriteCloser
	out   *bufio.Reader
	ready []string
}

// startHolder starts the process and waits until it has its files open.
// It returns what the process said about them.
func startHolder(t *testing.T, what, path string) *holder {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHolderProcess$")
	cmd.Env = append(os.Environ(), "FUSEFS_HOLD="+what, "FUSEFS_HOLD_PATH="+path)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	must(t, err)
	out, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	h := &holder{t: t, cmd: cmd, in: in, out: bufio.NewReader(out)}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	h.ready = strings.Fields(h.line("READY"))
	return h
}

// line returns the rest of the line of the process that begins with word.
func (h *holder) line(word string) string {
	h.t.Helper()
	for {
		l, err := h.out.ReadString('\n')
		if err != nil {
			h.t.Fatalf("the process with the open files: %v", err)
		}
		if rest, ok := strings.CutPrefix(strings.TrimSpace(l), word); ok {
			return strings.TrimSpace(rest)
		}
	}
}

// finish has the process read its file, close it and end, and returns
// what it read.
func (h *holder) finish() string {
	h.t.Helper()
	_, err := io.WriteString(h.in, "go\n")
	must(h.t, err)
	got := h.line("CONTENT")
	must(h.t, h.cmd.Wait())
	return got
}

// TestHolderProcess is the process of a holder.
func TestHolderProcess(t *testing.T) {
	what, path := os.Getenv("FUSEFS_HOLD"), os.Getenv("FUSEFS_HOLD_PATH")
	if what == "" {
		t.Skip("run by startHolder")
	}
	var f *os.File
	var err error
	switch what {
	case "open":
		f, err = os.Open(path)
		must(t, err)
		fmt.Println("READY")
	case "leftover":
		// A file that is removed while open, and one without a name.
		f, err = os.Create(filepath.Join(path, "removed"))
		must(t, err)
		_, err = f.Write(pattern(10_000, 1))
		must(t, err)
		must(t, f.Sync())
		st, err := f.Stat()
		must(t, err)
		must(t, os.Remove(filepath.Join(path, "removed")))
		fd, err := unix.Open(path, unix.O_TMPFILE|unix.O_RDWR, 0o600)
		must(t, err)
		var ust unix.Stat_t
		must(t, unix.Fstat(fd, &ust))
		fmt.Println("READY", st.Sys().(*syscall.Stat_t).Ino, ust.Ino)
	}
	// Until the test says to go on, or kills the process.
	if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
		return
	}
	got, err := io.ReadAll(f)
	must(t, err)
	must(t, f.Close())
	fmt.Println("CONTENT", string(got))
}

// A file made without a name can be written, and is given a name later or
// is gone when it is closed.
func TestUnnamedFile(t *testing.T) {
	e := mount(t)
	fd, err := unix.Open(e.dir, unix.O_TMPFILE|unix.O_RDWR, 0o600)
	must(t, err)
	f := os.NewFile(uintptr(fd), "unnamed")
	defer f.Close()
	data := pattern(50_000, 4)
	_, err = f.Write(data)
	must(t, err)
	entries, err := os.ReadDir(e.dir)
	must(t, err)
	if len(entries) != 0 {
		t.Errorf("the file without a name is listed: %v", entries)
	}
	must(t, unix.Linkat(unix.AT_FDCWD, fmt.Sprintf("/proc/self/fd/%d", fd), unix.AT_FDCWD, e.path("named"), unix.AT_SYMLINK_FOLLOW))
	must(t, f.Close())
	got, err := os.ReadFile(e.path("named"))
	must(t, err)
	if !bytes.Equal(got, data) {
		t.Error("the file reads differently under its name")
	}
	// With its name it outlives the process.
	fs := e.takeover()
	if _, err := fs.Lookup(context.Background(), vfs.Cred{}, vfs.RootIno, "named"); err != nil {
		t.Errorf("after a takeover: %v", err)
	}
	must(t, fs.ReclaimOrphans(context.Background()))
	if _, err := fs.Lookup(context.Background(), vfs.Cred{}, vfs.RootIno, "named"); err != nil {
		t.Errorf("after the files without a name were cleared: %v", err)
	}
}

func TestUnnamedFileIsGoneWhenClosed(t *testing.T) {
	e := mount(t)
	fd, err := unix.Open(e.dir, unix.O_TMPFILE|unix.O_RDWR, 0o600)
	must(t, err)
	var st unix.Stat_t
	must(t, unix.Fstat(fd, &st))
	if _, err := e.fs.GetAttr(context.Background(), st.Ino); err != nil {
		t.Fatalf("while open: %v", err)
	}
	must(t, unix.Close(fd))
	// The kernel sends the release after close has returned.
	deadline := time.Now().Add(time.Minute)
	for {
		_, err := e.fs.GetAttr(context.Background(), st.Ino)
		if errors.Is(err, vfs.ErrStale) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the file is still there a minute after it was closed: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// What a process that died left open and without a name is deleted by the
// next mount.
func TestMountClearsFilesWithoutName(t *testing.T) {
	e := mount(t)
	h := startHolder(t, "leftover", e.dir)
	var inos []uint64
	for _, word := range h.ready {
		ino, err := strconv.ParseUint(word, 10, 64)
		must(t, err)
		inos = append(inos, ino)
	}
	if len(inos) != 2 {
		t.Fatalf("the process with the open files said %q", h.ready)
	}

	fs := e.takeover()
	ctx := context.Background()
	for _, ino := range inos {
		if _, err := fs.GetAttr(ctx, ino); err != nil {
			t.Fatalf("inode %d before the next mount: %v", ino, err)
		}
	}
	m, err := New(fs, t.TempDir(), Options{Timeout: time.Second})
	must(t, err)
	defer m.Close(time.Minute)
	for _, ino := range inos {
		if _, err := fs.GetAttr(ctx, ino); !errors.Is(err, vfs.ErrStale) {
			t.Errorf("inode %d after the next mount: %v, want it gone", ino, err)
		}
	}
}

// Locks are kept by the kernel: one host is all there is.
func TestLocks(t *testing.T) {
	e := mount(t)
	must(t, os.WriteFile(e.path("f"), []byte("x"), 0o644))
	a, err := os.OpenFile(e.path("f"), os.O_RDWR, 0)
	must(t, err)
	defer a.Close()
	b, err := os.OpenFile(e.path("f"), os.O_RDWR, 0)
	must(t, err)
	defer b.Close()
	must(t, unix.Flock(int(a.Fd()), unix.LOCK_EX|unix.LOCK_NB))
	wantErrno(t, unix.Flock(int(b.Fd()), unix.LOCK_EX|unix.LOCK_NB), syscall.EWOULDBLOCK)
	must(t, unix.Flock(int(a.Fd()), unix.LOCK_UN))
	must(t, unix.Flock(int(b.Fd()), unix.LOCK_EX|unix.LOCK_NB))

	// A byte-range lock of this process, asked about as open file
	// descriptions do: those conflict within one process.
	lock := unix.Flock_t{Type: unix.F_WRLCK, Start: 0, Len: 10}
	must(t, unix.FcntlFlock(a.Fd(), unix.F_OFD_SETLK, &lock))
	other := unix.Flock_t{Type: unix.F_WRLCK, Start: 5, Len: 10}
	wantErrno(t, unix.FcntlFlock(b.Fd(), unix.F_OFD_SETLK, &other), syscall.EAGAIN)
	beside := unix.Flock_t{Type: unix.F_WRLCK, Start: 10, Len: 10}
	must(t, unix.FcntlFlock(b.Fd(), unix.F_OFD_SETLK, &beside))
}

// A file that is mapped and written through the mapping is in the object
// store once it has been synced.
func TestMappedFile(t *testing.T) {
	e := mount(t)
	const size = 1 << 20
	// Another process maps the file. In this one, a thread that waits in
	// a page fault for the file system that this process serves would
	// hold up the garbage collector, and with it the answer it waits for.
	cmd := exec.Command(os.Args[0], "-test.run=^TestMapHelper$")
	cmd.Env = append(os.Environ(), "FUSEFS_MAP_FILE="+e.path("mapped"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the process that maps the file: %v\n%s", err, out)
	}

	fs := e.takeover()
	ctx := context.Background()
	a, err := fs.Lookup(ctx, vfs.Cred{}, vfs.RootIno, "mapped")
	must(t, err)
	got, _, err := fs.Read(ctx, vfs.Cred{}, a.Ino, 0, size)
	must(t, err)
	if !bytes.Equal(got, pattern(size, 7)) {
		t.Error("what was written through the mapping is not what a takeover finds")
	}
}

// TestMapHelper is the other process of TestMappedFile.
func TestMapHelper(t *testing.T) {
	name := os.Getenv("FUSEFS_MAP_FILE")
	if name == "" {
		t.Skip("run by TestMappedFile")
	}
	const size = 1 << 20
	f, err := os.Create(name)
	must(t, err)
	defer f.Close()
	must(t, f.Truncate(size))
	m, err := unix.Mmap(int(f.Fd()), 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	must(t, err)
	copy(m, pattern(size, 7))
	must(t, unix.Msync(m, unix.MS_SYNC))
	must(t, unix.Munmap(m))
	must(t, f.Sync())
}

// Small writes are gathered by the kernel: it does not ask once for each,
// neither to write it nor about anything else.
func TestSmallWritesAreGathered(t *testing.T) {
	e := mountWith(t, Options{})
	f, err := os.Create(e.path("f"))
	must(t, err)
	defer f.Close()
	const writes = 8192
	buf := pattern(4096, 1)
	before := e.m.fs.requests.Load()
	for range writes {
		_, err := f.Write(buf)
		must(t, err)
	}
	must(t, f.Sync())
	if asked := e.m.fs.requests.Load() - before; asked > writes/8 {
		t.Errorf("%d requests for %d writes of 4 KiB", asked, writes)
	}
	got, err := os.ReadFile(e.path("f"))
	must(t, err)
	if len(got) != writes*4096 {
		t.Errorf("%d bytes written", len(got))
	}
}

// Without the write-back cache every write of a program is a request, and
// the server has the data when the write returns: nothing that was written
// is unknown to it when a later request, such as a rename, arrives.
func TestWritesWithoutTheWritebackCache(t *testing.T) {
	e := mountWith(t, Options{NoWritebackCache: true})
	f, err := os.Create(e.path("f"))
	must(t, err)
	defer f.Close()
	st, err := f.Stat()
	must(t, err)
	ino := st.Sys().(*syscall.Stat_t).Ino
	const writes = 64
	buf := pattern(4096, 1)
	before := e.m.fs.requests.Load()
	for range writes {
		_, err := f.Write(buf)
		must(t, err)
	}
	if asked := e.m.fs.requests.Load() - before; asked < writes {
		t.Errorf("%d requests for %d writes", asked, writes)
	}
	// Nothing was synced or closed.
	a, err := e.fs.GetAttr(context.Background(), ino)
	must(t, err)
	if a.Size != writes*4096 {
		t.Errorf("the server has %d bytes of the %d that were written", a.Size, writes*4096)
	}
	must(t, os.Rename(e.path("f"), e.path("g")))
	got, _, err := e.fs.Read(context.Background(), vfs.Cred{}, ino, 0, writes*4096)
	must(t, err)
	if !bytes.Equal(got, bytes.Repeat(buf, writes)) {
		t.Errorf("the server has %d bytes that are not what was written", len(got))
	}
}

// A write by someone else than the owner clears the set-ID bits, as does a
// truncation: the kernel leaves that to the file system.
func TestSetIDBitsAreCleared(t *testing.T) {
	e := mount(t)
	p := e.path("f")
	must(t, os.WriteFile(p, []byte("content"), 0o755))
	set := func() {
		t.Helper()
		must(t, os.Chmod(p, 0o755|os.ModeSetuid|os.ModeSetgid))
		st, err := os.Stat(p)
		must(t, err)
		if st.Mode()&(os.ModeSetuid|os.ModeSetgid) != os.ModeSetuid|os.ModeSetgid {
			t.Fatalf("mode %v after setting the bits", st.Mode())
		}
	}
	cleared := func(what string) {
		t.Helper()
		st, err := os.Stat(p)
		must(t, err)
		if st.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
			t.Errorf("mode %v after %s", st.Mode(), what)
		}
	}
	set()
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	must(t, err)
	_, err = f.Write([]byte("more"))
	must(t, err)
	must(t, f.Close())
	cleared("a write")
	set()
	must(t, os.Truncate(p, 2))
	cleared("a truncation")
	set()
	f, err = os.OpenFile(p, os.O_WRONLY|os.O_TRUNC, 0)
	must(t, err)
	must(t, f.Close())
	cleared("an open that truncates")
}

// names lists a directory as the kernel gives it, with "." and "..".
func names(t *testing.T, dir string) []string {
	t.Helper()
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	must(t, err)
	defer unix.Close(fd)
	var got []string
	// A small buffer, so that a listing takes several requests.
	buf := make([]byte, 1024)
	for {
		n, err := unix.Getdents(fd, buf)
		must(t, err)
		if n == 0 {
			return got
		}
		for b := buf[:n]; len(b) > 0; {
			reclen := int(b[16]) | int(b[17])<<8
			name := b[19:reclen]
			got = append(got, string(name[:bytes.IndexByte(name, 0)]))
			b = b[reclen:]
		}
	}
}

// A listing has "." and ".." once, and every name once, however many
// requests it takes.
func TestListingHasDots(t *testing.T) {
	e := mount(t)
	must(t, os.Mkdir(e.path("d"), 0o755))
	want := []string{".", ".."}
	for i := range 300 {
		name := fmt.Sprintf("file-%03d", i)
		must(t, os.WriteFile(filepath.Join(e.path("d"), name), nil, 0o644))
		want = append(want, name)
	}
	got := names(t, e.path("d"))
	if !slices.Equal(got[:2], want[:2]) {
		t.Errorf("the listing begins with %q", got[:2])
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("%d names, want %d: %q", len(got), len(want), got)
	}
	if got := names(t, e.dir); !slices.Equal(got, []string{".", "..", "d"}) {
		t.Errorf("the root lists %q", got)
	}
	// ".." is the directory above.
	up, err := os.Stat(filepath.Join(e.path("d"), ".."))
	must(t, err)
	root, err := os.Stat(e.dir)
	must(t, err)
	if !os.SameFile(up, root) {
		t.Error("d/.. is not the root")
	}
}

// The set-ID bits go with every change of the content by someone who is
// not root, also with those that the kernel says nothing about.
func TestSetIDBitsAreClearedByOtherChanges(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root keeps the bits")
	}
	e := mount(t)
	p := e.path("f")
	must(t, os.WriteFile(p, pattern(8192, 1), 0o644))
	must(t, os.WriteFile(e.path("src"), pattern(8192, 2), 0o644))
	// Without a bit for execution the bit of the group means something
	// else and stays.
	for name, change := range map[string]func(fd int) error{
		"a direct write": func(int) error {
			fd, err := unix.Open(p, unix.O_WRONLY|unix.O_DIRECT, 0)
			if err != nil {
				return err
			}
			defer unix.Close(fd)
			// Direct I/O wants its memory aligned.
			buf, err := unix.Mmap(-1, 0, 4096, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
			if err != nil {
				return err
			}
			defer unix.Munmap(buf)
			_, err = unix.Pwrite(fd, buf, 0)
			return err
		},
		"an allocation": func(fd int) error { return unix.Fallocate(fd, 0, 0, 16384) },
		"a hole": func(fd int) error {
			return unix.Fallocate(fd, unix.FALLOC_FL_PUNCH_HOLE|unix.FALLOC_FL_KEEP_SIZE, 0, 4096)
		},
		"a copy": func(fd int) error {
			src, err := unix.Open(e.path("src"), unix.O_RDONLY, 0)
			if err != nil {
				return err
			}
			defer unix.Close(src)
			var in, out int64
			_, err = unix.CopyFileRange(src, &in, fd, &out, 4096, 0)
			return err
		},
	} {
		must(t, os.Chmod(p, 0o644|os.ModeSetuid|os.ModeSetgid))
		fd, err := unix.Open(p, unix.O_WRONLY, 0)
		must(t, err)
		if err := change(fd); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		must(t, unix.Close(fd))
		// Only the mode is asked for, as stat(1) does for its %A: asked
		// for more, the kernel gets all of it from the server again.
		var st unix.Statx_t
		must(t, unix.Statx(unix.AT_FDCWD, p, 0, unix.STATX_MODE, &st))
		if st.Mode&(unix.S_ISUID|unix.S_ISGID) != unix.S_ISGID {
			t.Errorf("mode %o after %s", st.Mode, name)
		}
	}
}

// Without a bit for execution the bit of the group stays only for a member
// of the group of the file, as far as the kernel names their groups.
func TestSetGroupIDOfAnotherGroup(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root keeps the bits")
	}
	groups, err := os.Getgroups()
	must(t, err)
	other := -1
	for _, g := range groups {
		if g != os.Getegid() {
			other = g
		}
	}
	if other < 0 {
		t.Skip("needs a second group")
	}
	e := mount(t)
	p := e.path("f")
	must(t, os.WriteFile(p, pattern(8192, 1), 0o644))
	must(t, os.Chown(p, -1, other))
	must(t, os.Chmod(p, 0o644|os.ModeSetuid|os.ModeSetgid))
	fd, err := unix.Open(p, unix.O_WRONLY, 0)
	must(t, err)
	must(t, unix.Fallocate(fd, 0, 0, 16384))
	must(t, unix.Close(fd))
	var st unix.Statx_t
	must(t, unix.Statx(unix.AT_FDCWD, p, 0, unix.STATX_MODE, &st))
	if st.Mode&(unix.S_ISUID|unix.S_ISGID) != 0 {
		t.Errorf("mode %o after an allocation by someone of another group", st.Mode)
	}
}

// A directory that is removed, or replaced by a rename, while a program
// has it open still says what it is, with no link.
func TestRemovedDirectoryThatIsOpen(t *testing.T) {
	e := mount(t)
	for name, remove := range map[string]func(dir string) error{
		"removed": os.Remove,
		"replaced": func(dir string) error {
			other := e.path("other")
			if err := os.Mkdir(other, 0o755); err != nil {
				return err
			}
			// os.Rename refuses a directory as the target itself.
			return unix.Rename(other, dir)
		},
	} {
		dir := e.path("d-" + name)
		must(t, os.Mkdir(dir, 0o750))
		fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		must(t, err)
		if err := remove(dir); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			t.Errorf("%s: fstat: %v", name, err)
		} else if st.Nlink != 0 || st.Mode != unix.S_IFDIR|0o750 {
			t.Errorf("%s: %d links, mode %o", name, st.Nlink, st.Mode)
		}
		must(t, unix.Close(fd))
	}
}

// A time that an inode cannot hold becomes the nearest that it can.
func TestTimesOutOfRange(t *testing.T) {
	e := mount(t)
	p := e.path("f")
	must(t, os.WriteFile(p, nil, 0o644))
	// The year 3000, in seconds: os.Chtimes counts nanoseconds itself.
	far := unix.Timespec{Sec: time.Date(3000, 1, 1, 0, 0, 0, 0, time.UTC).Unix()}
	must(t, unix.UtimesNanoAt(unix.AT_FDCWD, p, []unix.Timespec{far, far}, 0))
	// The kernel goes on showing the time that it was given. What the
	// next mount will show is what the inode holds.
	st, err := os.Stat(p)
	must(t, err)
	a, err := e.fs.GetAttr(context.Background(), st.Sys().(*syscall.Stat_t).Ino)
	must(t, err)
	if got := a.Mtime.UTC().Year(); got != 2262 {
		t.Errorf("the year 3000 was stored as %v", a.Mtime.UTC())
	}
}

// TestRenameNoReplace: renameat2 with RENAME_NOREPLACE moves to a free name
// and fails when the name is taken; the other flags are refused.
func TestRenameNoReplace(t *testing.T) {
	e := mount(t)
	rename := func(from, to string, flags uint) error {
		return unix.Renameat2(unix.AT_FDCWD, e.path(from), unix.AT_FDCWD, e.path(to), flags)
	}
	must(t, os.WriteFile(e.path("a"), []byte("a"), 0o644))
	must(t, os.WriteFile(e.path("b"), []byte("b"), 0o644))
	must(t, rename("a", "c", unix.RENAME_NOREPLACE))
	if got, err := os.ReadFile(e.path("c")); err != nil || string(got) != "a" {
		t.Errorf("the moved file holds %q, %v", got, err)
	}
	if err := rename("c", "b", unix.RENAME_NOREPLACE); !errors.Is(err, syscall.EEXIST) {
		t.Errorf("a rename that must not replace, to a name that is taken: %v, want EEXIST", err)
	}
	if got, err := os.ReadFile(e.path("b")); err != nil || string(got) != "b" {
		t.Errorf("the file that was not to be replaced holds %q, %v", got, err)
	}
	// A name that appeared behind the back of the kernel, which was just
	// told that it is free: whoever is asked says that it is taken.
	if _, err := os.Stat(e.path("unseen")); !errors.Is(err, syscall.ENOENT) {
		t.Fatalf("stat of a name that is free: %v", err)
	}
	_, _, _, err := e.fs.Create(context.Background(), vfs.Cred{}, vfs.RootIno, "unseen", 0o644, false)
	must(t, err)
	if err := rename("c", "unseen", unix.RENAME_NOREPLACE); !errors.Is(err, syscall.EEXIST) {
		t.Errorf("a rename that must not replace, to a name that the kernel has not seen: %v, want EEXIST", err)
	}
	if err := rename("c", "b", unix.RENAME_EXCHANGE); !errors.Is(err, syscall.EINVAL) {
		t.Errorf("a rename that exchanges: %v, want EINVAL", err)
	}

	// The kernel looks first and does not send a request for a name that
	// it finds taken, so the above does not show who refuses. A request
	// as the kernel sends it when the name appears after it has looked:
	in := &fuse.RenameIn{Flags: unix.RENAME_NOREPLACE, Newdir: vfs.RootIno}
	in.NodeId = vfs.RootIno
	if st := e.m.fs.Rename(nil, in, "c", "b"); st != fuse.Status(syscall.EEXIST) {
		t.Errorf("a request to rename without replacing, to a name that is taken: %v, want EEXIST", st)
	}
	if got, err := os.ReadFile(e.path("b")); err != nil || string(got) != "b" {
		t.Errorf("the file that was not to be replaced holds %q, %v", got, err)
	}
}

// TestTimesAreStored: the change time and the modification time that the
// mount shows for a file are those that the inode holds, which the next
// mount shows.
func TestTimesAreStored(t *testing.T) {
	e := mount(t)
	p := e.path("f")
	// shown is what stat says, and stored what the inode holds once the
	// kernel has sent what it keeps: it does when the file is synced.
	check := func(what string) {
		t.Helper()
		f, err := os.Open(p)
		must(t, err)
		must(t, f.Sync())
		must(t, f.Close())
		st, err := os.Stat(p)
		must(t, err)
		sys := st.Sys().(*syscall.Stat_t)
		a, err := e.fs.GetAttr(context.Background(), sys.Ino)
		must(t, err)
		if shown := time.Unix(sys.Ctim.Unix()); !a.Ctime.Equal(shown) {
			t.Errorf("after %s the mount shows the change time %v, and the inode holds %v (%v later)", what, shown.UTC(), a.Ctime.UTC(), a.Ctime.Sub(shown))
		}
		if shown := time.Unix(sys.Mtim.Unix()); !a.Mtime.Equal(shown) {
			t.Errorf("after %s the mount shows the modification time %v, and the inode holds %v (%v later)", what, shown.UTC(), a.Mtime.UTC(), a.Mtime.Sub(shown))
		}
	}
	// The times of the kernel and of the server are apart by what lies
	// between a request and its answer; a pause makes a stale one seen.
	pause := func() { time.Sleep(20 * time.Millisecond) }

	must(t, os.WriteFile(p, []byte("data"), 0o644))
	check("a write")
	pause()
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0)
	must(t, err)
	_, err = f.Write(bytes.Repeat([]byte("more"), 100_000))
	must(t, err)
	pause()
	must(t, f.Close())
	check("a write that was closed later")
	pause()
	must(t, os.Chmod(p, 0o600))
	check("a change of the mode")
	pause()
	must(t, os.Truncate(p, 10))
	check("a truncation")
	pause()
	must(t, os.Link(p, e.path("link")))
	check("a link")
	pause()
	must(t, os.Rename(p, e.path("g")))
	p = e.path("g")
	check("a rename")
	pause()
	must(t, os.Remove(e.path("link")))
	check("the removal of a link")
	pause()
	now := time.Now()
	must(t, os.Chtimes(p, now, now))
	check("a change of the times")
	pause()
	// The bits go with a change that the kernel sends the change time
	// with, in a change of the mode that the front end makes itself.
	must(t, os.Chmod(p, 0o6755))
	check("setting the set-ID bits")
	pause()
	must(t, os.Truncate(p, 5))
	if st, err := os.Stat(p); err != nil || os.Geteuid() != 0 && st.Mode()&os.ModeSetuid != 0 {
		t.Errorf("a truncated file has the mode %v, %v", st.Mode(), err)
	}
	check("a truncation that clears the set-ID bits")
}

// TestSentTimes: the times that the kernel sends for the writes of a file
// are those of the writes that arrive after them, up to the next sync: the
// kernel sends the data without waiting, so the times can be first. A write
// past the page cache, and one after other attributes were set, has the
// time of the server.
//
// The requests are made as the kernel makes them: the order in which it
// sends them is not in the hands of a program.
func TestSentTimes(t *testing.T) {
	e := mount(t)
	sent := time.Unix(1_000_000_000, 0)
	for name, c := range map[string]struct {
		write uint32 // the flags of the write
		chmod bool   // the mode is set between the times and the write
		kept  bool   // the file has the times that were sent
	}{
		"gathered writes":        {write: fuse.WRITE_CACHE, kept: true},
		"past the page cache":    {write: 0},
		"after a change of mode": {write: fuse.WRITE_CACHE, chmod: true},
	} {
		t.Run(name, func(t *testing.T) {
			a, _, _, err := e.fs.Create(context.Background(), vfs.Cred{}, vfs.RootIno, strings.ReplaceAll(name, " ", "-"), 0o644, false)
			must(t, err)
			status := func(what string, st fuse.Status) {
				t.Helper()
				if st != fuse.OK {
					t.Fatalf("%s: %v", what, st)
				}
			}
			times := &fuse.SetAttrIn{}
			times.NodeId = a.Ino
			times.Valid = fuse.FATTR_MTIME | fuse.FATTR_CTIME
			times.Mtime, times.Ctime = uint64(sent.Unix()), uint64(sent.Unix())
			status("the times", e.m.fs.SetAttr(nil, times, &fuse.AttrOut{}))
			if c.chmod {
				mode := &fuse.SetAttrIn{}
				mode.NodeId = a.Ino
				mode.Valid = fuse.FATTR_MODE
				mode.Mode = 0o600
				status("the mode", e.m.fs.SetAttr(nil, mode, &fuse.AttrOut{}))
			}
			write := &fuse.WriteIn{Size: 4, WriteFlags: c.write}
			write.NodeId = a.Ino
			_, st := e.m.fs.Write(nil, write, []byte("data"))
			status("the write", st)
			flush := &fuse.FlushIn{}
			flush.NodeId = a.Ino
			status("the flush", e.m.fs.Flush(nil, flush))

			got, err := e.fs.GetAttr(context.Background(), a.Ino)
			must(t, err)
			if kept := got.Mtime.Equal(sent) && got.Ctime.Equal(sent); kept != c.kept {
				t.Errorf("the file has the times %v and %v; the kernel sent %v", got.Mtime.UTC(), got.Ctime.UTC(), sent.UTC())
			}
		})
	}
}

// TestNTACL: the attribute in which Samba keeps the access control list of
// a file is taken, kept apart from the attributes of users, and no other
// name of its namespace is.
func TestNTACL(t *testing.T) {
	e := mount(t)
	p := e.path("f")
	must(t, os.WriteFile(p, nil, 0o644))
	must(t, unix.Setxattr(p, "user.a", []byte("of a user"), 0))
	st, err := os.Stat(p)
	must(t, err)
	ino := st.Sys().(*syscall.Stat_t).Ino
	acl := []byte("an access control list")

	// The kernel lets only a privileged process set it, so the request
	// is made as the kernel makes it.
	set := func(name string, value []byte) fuse.Status {
		in := &fuse.SetXAttrIn{}
		in.NodeId = ino
		return e.m.fs.SetXAttr(nil, in, name, value)
	}
	if os.Geteuid() != 0 {
		wantErrno(t, unix.Setxattr(p, "security.NTACL", acl, 0), syscall.EPERM)
	}
	if st := set("security.NTACL", acl); st != fuse.OK {
		t.Fatalf("setting security.NTACL: %v", st)
	}
	buf := make([]byte, 100)
	n, err := unix.Getxattr(p, "security.NTACL", buf)
	must(t, err)
	if !bytes.Equal(buf[:n], acl) {
		t.Errorf("security.NTACL is %q", buf[:n])
	}
	n, err = unix.Listxattr(p, buf)
	must(t, err)
	if got := string(buf[:n]); got != "user.a\x00security.NTACL\x00" {
		t.Errorf("the list of attributes is %q", got)
	}
	// Not among the attributes of users, which a client of NFS has.
	if names, err := e.fs.ListXattrs(context.Background(), vfs.Cred{}, ino); err != nil || !slices.Equal(names, []string{"a"}) {
		t.Errorf("the attributes of users are %q, %v", names, err)
	}
	// The other names of the namespace mean something to the kernel.
	for _, name := range []string{"security.capability", "security.selinux", "security.", "security.NTACL2", "trusted.x", "system.posix_acl_access"} {
		if st := set(name, []byte("x")); st != fuse.Status(syscall.EOPNOTSUPP) {
			t.Errorf("setting %s: %v, want EOPNOTSUPP", name, st)
		}
	}
	h := &fuse.InHeader{NodeId: ino}
	if st := e.m.fs.RemoveXAttr(nil, h, "security.NTACL"); st != fuse.OK {
		t.Fatalf("removing security.NTACL: %v", st)
	}
	_, err = unix.Getxattr(p, "security.NTACL", buf)
	wantErrno(t, err, syscall.ENODATA)
}

// TestMountFails: a mount that cannot be made is an error that says where
// and how, and not a server that waits.
func TestMountFails(t *testing.T) {
	e := mount(t)
	missing := filepath.Join(t.TempDir(), "missing")
	m, err := New(e.fs, missing, Options{})
	if err == nil {
		_ = m.Close(0)
		t.Fatal("mounted at a directory that does not exist")
	}
	for _, want := range []string{missing, "FUSE", "fusermount3"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error %q does not say %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "\n") {
		t.Errorf("the error %q has more than one line", err)
	}
}

// TestSyncAfterRemove syncs the file system after files and their directory
// were removed.
func TestSyncAfterRemove(t *testing.T) {
	e := mount(t)
	syncfs := func() error {
		d, err := os.Open(e.dir)
		if err != nil {
			return err
		}
		defer d.Close()
		return unix.Syncfs(int(d.Fd()))
	}
	for round := range 2 {
		dir := e.path(fmt.Sprintf("small-%d", round))
		must(t, os.MkdirAll(filepath.Join(dir, "d0"), 0o755))
		for i := range 50 {
			must(t, os.WriteFile(filepath.Join(dir, "d0", fmt.Sprintf("f%d", i)), pattern(4096, byte(i)), 0o644))
		}
		must(t, syncfs())
		must(t, os.RemoveAll(dir))
		if err := syncfs(); err != nil {
			t.Fatalf("round %d: syncfs after the removal: %v", round, err)
		}
	}
}

// TestSyncedWriteIsOneCommit: the kernel sends the time of a write apart
// from the write, before it asks for the sync. Both go to the object store
// in the commit of the sync, and the time is what the kernel showed.
func TestSyncedWriteIsOneCommit(t *testing.T) {
	e := mount(t)
	batches := func() uint64 { return e.meta.(*sqlitestore.Store).Stats().Batches }
	f, err := os.OpenFile(e.path("f"), os.O_CREATE|os.O_RDWR, 0o644)
	must(t, err)
	defer f.Close()
	_, err = f.Write(pattern(1<<20, 1))
	must(t, err)
	must(t, f.Sync())
	for i := range 3 {
		before := batches()
		_, err = f.WriteAt(pattern(4096, byte(i)), int64(i)*65536)
		must(t, err)
		must(t, f.Sync())
		if n := batches() - before; n != 1 {
			t.Errorf("write %d: %d commits of metadata for a synced write, want 1", i, n)
		}
	}
	shown, err := f.Stat()
	must(t, err)
	fs := e.takeover()
	a, err := fs.Lookup(context.Background(), vfs.Cred{}, vfs.RootIno, "f")
	must(t, err)
	if !a.Mtime.Equal(shown.ModTime()) {
		t.Errorf("modification time in the object store: %v, the mount showed %v", a.Mtime, shown.ModTime())
	}
}

// TestTimesOfAnOpenFile: the times that the kernel sends for a file that is
// open for writing, while none of its writes is buffered, are not a commit
// of their own. The next sync or close of the file stores them: with the
// data that came after them, or alone.
//
// The requests are made as the kernel makes them.
func TestTimesOfAnOpenFile(t *testing.T) {
	e := mount(t)
	if noWritebackCache {
		t.Skip("without the write-back cache the kernel keeps no times")
	}
	ctx := context.Background()
	batches := func() uint64 { return e.meta.(*sqlitestore.Store).Stats().Batches }
	sent := time.Unix(1_000_000_000, 0)
	status := func(what string, st fuse.Status) {
		t.Helper()
		if st != fuse.OK {
			t.Fatalf("%s: %v", what, st)
		}
	}
	// file creates a file and sends its times as the kernel does for one
	// that is open for writing. Nothing is committed for them.
	file := func(name string) uint64 {
		t.Helper()
		a, _, _, err := e.fs.Create(ctx, vfs.Cred{}, vfs.RootIno, name, 0o644, false)
		must(t, err)
		must(t, e.fs.Hold(ctx, a.Ino))
		before := batches()
		times := &fuse.SetAttrIn{}
		times.NodeId = a.Ino
		times.Valid = fuse.FATTR_MTIME | fuse.FATTR_CTIME | fuse.FATTR_FH
		times.Mtime, times.Ctime = uint64(sent.Unix()), uint64(sent.Unix())
		out := &fuse.AttrOut{}
		status("the times", e.m.fs.SetAttr(nil, times, out))
		if n := batches() - before; n != 0 {
			t.Errorf("%d commits for the times of a file that is open for writing, want none", n)
		}
		if out.Mtime != uint64(sent.Unix()) || out.Ctime != uint64(sent.Unix()) {
			t.Errorf("the answer has the times %d and %d, want those that were sent", out.Mtime, out.Ctime)
		}
		return a.Ino
	}
	write := func(ino uint64, flags uint32, open uint32) {
		t.Helper()
		in := &fuse.WriteIn{Size: 4, WriteFlags: flags, Flags: open}
		in.NodeId = ino
		_, st := e.m.fs.Write(nil, in, []byte("data"))
		status("the write", st)
	}
	flush := func(ino uint64) {
		t.Helper()
		in := &fuse.FlushIn{}
		in.NodeId = ino
		status("the flush", e.m.fs.Flush(nil, in))
	}
	// times says whether the inode has the times that were sent.
	times := func(ino uint64) (mtime, ctime bool) {
		t.Helper()
		a, err := e.fs.GetAttr(ctx, ino)
		must(t, err)
		return a.Mtime.Equal(sent), a.Ctime.Equal(sent)
	}
	want := func(ino uint64, mtime, ctime bool) {
		t.Helper()
		if m, c := times(ino); m != mtime || c != ctime {
			t.Errorf("the inode has the modification time that was sent: %v, the change time: %v; want %v and %v", m, c, mtime, ctime)
		}
	}

	t.Run("data after the times", func(t *testing.T) {
		ino := file("data-after")
		before := batches()
		write(ino, fuse.WRITE_CACHE, 0)
		flush(ino)
		if n := batches() - before; n != 1 {
			t.Errorf("%d commits for the data and the times, want 1", n)
		}
		want(ino, true, true)
	})
	t.Run("no data", func(t *testing.T) {
		ino := file("no-data")
		want(ino, false, false)
		before := batches()
		flush(ino)
		if n := batches() - before; n != 1 {
			t.Errorf("%d commits for the times, want 1", n)
		}
		want(ino, true, true)
	})
	t.Run("a sync", func(t *testing.T) {
		ino := file("sync")
		in := &fuse.FsyncIn{}
		in.NodeId = ino
		status("the sync", e.m.fs.Fsync(nil, in))
		want(ino, true, true)
	})
	t.Run("the last close", func(t *testing.T) {
		ino := file("release")
		in := &fuse.ReleaseIn{}
		in.NodeId = ino
		e.m.fs.Release(nil, in)
		want(ino, true, true)
	})
	t.Run("a change of the mode", func(t *testing.T) {
		ino := file("mode")
		in := &fuse.SetAttrIn{}
		in.NodeId = ino
		in.Valid = fuse.FATTR_MODE
		in.Mode = 0o600
		status("the mode", e.m.fs.SetAttr(nil, in, &fuse.AttrOut{}))
		// The change time is that of the change of the mode.
		want(ino, true, false)
		flush(ino)
		want(ino, true, false)
	})
	t.Run("a truncation", func(t *testing.T) {
		ino := file("size")
		in := &fuse.SetAttrIn{}
		in.NodeId = ino
		in.Valid = fuse.FATTR_SIZE
		in.Size = 10
		status("the size", e.m.fs.SetAttr(nil, in, &fuse.AttrOut{}))
		flush(ino)
		want(ino, false, false)
	})
	t.Run("a write past the page cache", func(t *testing.T) {
		ino := file("direct")
		write(ino, 0, openDirect)
		flush(ino)
		want(ino, false, false)
	})
	t.Run("later times", func(t *testing.T) {
		ino := file("later")
		later := &fuse.SetAttrIn{}
		later.NodeId = ino
		later.Valid = fuse.FATTR_MTIME | fuse.FATTR_CTIME | fuse.FATTR_FH
		later.Mtime, later.Ctime = uint64(sent.Unix())+5, uint64(sent.Unix())+5
		status("the later times", e.m.fs.SetAttr(nil, later, &fuse.AttrOut{}))
		flush(ino)
		a, err := e.fs.GetAttr(ctx, ino)
		must(t, err)
		if want := sent.Add(5 * time.Second); !a.Mtime.Equal(want) || !a.Ctime.Equal(want) {
			t.Errorf("the inode has the times %v and %v, want the later ones", a.Mtime.UTC(), a.Ctime.UTC())
		}
	})
	t.Run("the end of the mount", func(t *testing.T) {
		ino := file("unmount")
		must(t, e.m.Close(time.Minute))
		want(ino, true, true)
	})
}

// TestTimesThatAreKept: the times of 4,096 files are kept. Those that are
// owed to a file are not dropped for others, and when all are owed, no more
// are taken.
func TestTimesThatAreKept(t *testing.T) {
	f := &FS{}
	at := time.Unix(1, 0)
	for ino := range uint64(maxSentTimes) {
		if !f.keepTimes(ino, sentTimes{mtime: at, owed: ino%2 == 0}) {
			t.Fatalf("the times of file %d were not kept", ino)
		}
	}
	// One more: those that are not owed go.
	if !f.keepTimes(maxSentTimes, sentTimes{mtime: at, owed: true}) {
		t.Fatal("times were not kept while others could be dropped")
	}
	if _, ok := f.takeTimes(1); ok {
		t.Error("times that were not owed are still kept beyond the limit")
	}
	if _, ok := f.takeTimes(0); !ok {
		t.Error("times that were owed were dropped")
	}
	for ino := uint64(maxSentTimes) + 1; len(f.sent) < maxSentTimes; ino++ {
		f.keepTimes(ino, sentTimes{mtime: at, owed: true})
	}
	if f.keepTimes(1<<40, sentTimes{mtime: at, owed: true}) {
		t.Error("more times were taken than are kept")
	}
	// Those of a file that has some are replaced.
	if !f.keepTimes(2, sentTimes{mtime: at.Add(time.Second), owed: true}) {
		t.Error("later times of a file whose times are kept were not taken")
	}
}

// TestSmallFileIsTwoCommits: a file that is created, written and closed is
// two commits, its creation and its content. The kernel sends the times of
// the write before the data, and they are not a third.
func TestSmallFileIsTwoCommits(t *testing.T) {
	e := mount(t)
	batches := func() uint64 { return e.meta.(*sqlitestore.Store).Stats().Batches }
	// The first file of a file system also reserves inode numbers.
	must(t, os.WriteFile(e.path("first"), nil, 0o644))
	for i := range 5 {
		before := batches()
		p := e.path(fmt.Sprintf("f%d", i))
		must(t, os.WriteFile(p, pattern(4096, byte(i)), 0o644))
		if n := batches() - before; n != 2 {
			t.Errorf("file %d: %d commits of metadata for a file that was created, written and closed, want 2", i, n)
		}
		st, err := os.Stat(p)
		must(t, err)
		a, err := e.fs.GetAttr(context.Background(), st.Sys().(*syscall.Stat_t).Ino)
		must(t, err)
		if !a.Mtime.Equal(st.ModTime()) {
			t.Errorf("file %d: the mount shows the modification time %v, and the inode holds %v", i, st.ModTime().UTC(), a.Mtime.UTC())
		}
	}
}

// TestTimeSetByAProgram: a modification time that a program sets is stored
// when it is set, also for a file that is open for writing: the request
// then does not name an open file, as the one with the times of the
// kernel's own writes does.
func TestTimeSetByAProgram(t *testing.T) {
	e := mount(t)
	p := e.path("f")
	must(t, os.WriteFile(p, []byte("data"), 0o644))
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	must(t, err)
	defer f.Close()
	st, err := f.Stat()
	must(t, err)
	ino := st.Sys().(*syscall.Stat_t).Ino
	set := time.Unix(1_000_000_000, 0)
	omit := unix.Timespec{Nsec: unix.UTIME_OMIT}
	for what, change := range map[string]func() error{
		"by its name": func() error {
			return unix.UtimesNanoAt(unix.AT_FDCWD, p, []unix.Timespec{omit, unix.NsecToTimespec(set.UnixNano())}, 0)
		},
		"by the open file": func() error {
			return unix.UtimesNanoAt(unix.AT_FDCWD, fmt.Sprintf("/proc/self/fd/%d", f.Fd()), []unix.Timespec{omit, unix.NsecToTimespec(set.UnixNano())}, 0)
		},
	} {
		must(t, change())
		a, err := e.fs.GetAttr(context.Background(), ino)
		must(t, err)
		if !a.Mtime.Equal(set) {
			t.Errorf("a modification time set %s: the inode holds %v, want %v", what, a.Mtime.UTC(), set.UTC())
		}
		set = set.Add(time.Hour)
	}
}

// TestTimesOfARemovedFile: the kernel sends the change time of a file that
// it has just removed. That does not wait for a flush of the file that is
// under way, as a change of the times of a file that is there does.
func TestTimesOfARemovedFile(t *testing.T) {
	e := mount(t)
	ctx := context.Background()
	a, _, _, err := e.fs.Create(ctx, vfs.Cred{}, vfs.RootIno, "f", 0o644, false)
	must(t, err)
	// The flush waits for its upload, until the test lets it go.
	uploading, release := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	e.objs.SetHook(func(op objstore.Op, key string) error {
		if op == objstore.OpPut && once.CompareAndSwap(false, true) {
			close(uploading)
			<-release
		}
		return nil
	})
	write := &fuse.WriteIn{Size: 1 << 20, WriteFlags: fuse.WRITE_CACHE}
	write.NodeId = a.Ino
	if _, st := e.m.fs.Write(nil, write, pattern(1<<20, 1)); st != fuse.OK {
		t.Fatalf("the write: %v", st)
	}
	flushed := make(chan fuse.Status, 1)
	go func() {
		in := &fuse.FlushIn{}
		in.NodeId = a.Ino
		flushed <- e.m.fs.Flush(nil, in)
	}()
	<-uploading
	_, err = e.fs.Unlink(ctx, vfs.Cred{}, vfs.RootIno, "f")
	must(t, err)

	answered := make(chan fuse.Status, 1)
	go func() {
		times := &fuse.SetAttrIn{}
		times.NodeId = a.Ino
		times.Valid = fuse.FATTR_MTIME | fuse.FATTR_CTIME
		times.Mtime, times.Ctime = 1_000_000_000, 1_000_000_000
		answered <- e.m.fs.SetAttr(nil, times, &fuse.AttrOut{})
	}()
	select {
	case st := <-answered:
		if st != fuse.OK {
			t.Errorf("the times of a removed file: %v", st)
		}
	case <-time.After(30 * time.Second):
		t.Error("the times of a removed file were not answered while the flush of the file was under way")
	}
	close(release)
	if st := <-flushed; st != fuse.OK {
		t.Errorf("the flush: %v", st)
	}
}

// TestNamesAreKept: the kernel keeps what it was told about a name, also
// that there is none, and asks again only after a change of its own.
func TestNamesAreKept(t *testing.T) {
	e := mount(t)
	p := e.path("f")
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a name that is not there: %v", err)
	}
	before := e.m.Requests()
	for range 3 {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a name that is not there: %v", err)
		}
	}
	if n := e.m.Requests() - before; n != 0 {
		t.Errorf("%d requests for a name that the kernel was told is not there, want none", n)
	}
	must(t, os.WriteFile(p, []byte("data"), 0o644))
	if _, err := os.Lstat(p); err != nil {
		t.Errorf("the name after its file was created: %v", err)
	}
	must(t, os.Rename(p, e.path("g")))
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the name after its file was renamed: %v", err)
	}
	if _, err := os.Lstat(e.path("g")); err != nil {
		t.Errorf("the new name: %v", err)
	}
	must(t, os.Remove(e.path("g")))
	if _, err := os.Lstat(e.path("g")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the name after its file was removed: %v", err)
	}
}
