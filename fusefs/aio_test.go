//go:build linux

package fusefs

import (
	"bytes"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// iocb is the request of Linux's asynchronous I/O, as on a little-endian
// machine.
type iocb struct {
	data     uint64
	key      uint32
	rwFlags  uint32
	opcode   uint16
	prio     int16
	fd       uint32
	buf      uint64
	nbytes   uint64
	offset   int64
	reserved uint64
	flags    uint32
	resfd    uint32
}

const (
	aioRead  = 0
	aioWrite = 1
	aioBlock = 4096
)

// aio is a file opened with O_DIRECT and what asynchronous I/O on it needs.
type aio struct {
	t   *testing.T
	fd  int
	ctx uintptr
	// mem is aligned, as direct I/O wants its memory: one block for
	// each request.
	mem []byte
}

func openAIO(t *testing.T, path string, requests int) *aio {
	t.Helper()
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_DIRECT, 0)
	must(t, err)
	t.Cleanup(func() { unix.Close(fd) })
	a := &aio{t: t, fd: fd}
	if _, _, errno := unix.Syscall(unix.SYS_IO_SETUP, uintptr(requests), uintptr(unsafe.Pointer(&a.ctx)), 0); errno != 0 {
		t.Fatalf("io_setup: %v", errno)
	}
	t.Cleanup(func() { unix.Syscall(unix.SYS_IO_DESTROY, a.ctx, 0, 0) })
	a.mem, err = unix.Mmap(-1, 0, requests*aioBlock, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
	must(t, err)
	t.Cleanup(func() { unix.Munmap(a.mem) })
	return a
}

// submit starts one request of a block for each offset, all together.
func (a *aio) submit(opcode uint16, offsets ...int64) {
	a.t.Helper()
	reqs := make([]iocb, len(offsets))
	ptrs := make([]*iocb, len(offsets))
	for i, off := range offsets {
		reqs[i] = iocb{
			opcode: opcode,
			fd:     uint32(a.fd),
			buf:    uint64(uintptr(unsafe.Pointer(&a.mem[i*aioBlock]))),
			nbytes: aioBlock,
			offset: off,
		}
		ptrs[i] = &reqs[i]
	}
	n, _, errno := unix.Syscall(unix.SYS_IO_SUBMIT, a.ctx, uintptr(len(ptrs)), uintptr(unsafe.Pointer(&ptrs[0])))
	if errno != 0 || int(n) != len(ptrs) {
		a.t.Fatalf("io_submit: %d of %d submitted, %v", n, len(ptrs), errno)
	}
}

// wait waits for n requests to complete, each with a whole block.
func (a *aio) wait(n int) {
	a.t.Helper()
	// struct io_event: data, obj, res, res2.
	events := make([][4]uint64, n)
	for got := 0; got < n; {
		m, _, errno := unix.Syscall6(unix.SYS_IO_GETEVENTS, a.ctx, 1, uintptr(n-got), uintptr(unsafe.Pointer(&events[got])), 0, 0)
		if errno == unix.EINTR {
			continue
		}
		if errno != 0 {
			a.t.Fatalf("io_getevents: %v", errno)
		}
		got += int(m)
	}
	for i, ev := range events {
		if int64(ev[2]) != aioBlock {
			a.t.Errorf("request %d: result %d", i, int64(ev[2]))
		}
	}
}

// TestDirectRequestsTogether submits two reads of a file opened with
// O_DIRECT together, and the first is not answered before the second has
// arrived.
func TestDirectRequestsTogether(t *testing.T) {
	e := mount(t)
	must(t, os.WriteFile(e.path("f"), pattern(4*aioBlock, 1), 0o644))
	a := openAIO(t, e.path("f"), 2)

	var arrived atomic.Int32
	var alone atomic.Bool
	both := make(chan struct{})
	hook := func(bool) {
		if arrived.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
		case <-time.After(20 * time.Second):
			alone.Store(true)
		}
	}
	e.m.fs.arrived.Store(&hook)
	a.submit(aioRead, 0, 2*aioBlock)
	a.wait(2)
	if alone.Load() {
		t.Error("the first read was answered before the second arrived")
	}
}

// TestDirectWriteDropsCachedPages: a program does not wait for a direct
// write that it submitted, and reads the same block through the page cache
// while the write is under way. When the write has completed, a read gives
// what was written, and not the page of before.
func TestDirectWriteDropsCachedPages(t *testing.T) {
	e := mount(t)
	old, written := pattern(4*aioBlock, 1), pattern(aioBlock, 2)
	must(t, os.WriteFile(e.path("f"), old, 0o644))
	a := openAIO(t, e.path("f"), 1)
	buffered, err := os.Open(e.path("f"))
	must(t, err)
	defer buffered.Close()

	// The write waits at the server until the block was read into the
	// page cache.
	cached := make(chan struct{})
	atServer := make(chan struct{}, 1)
	hook := func(write bool) {
		if !write {
			return
		}
		atServer <- struct{}{}
		select {
		case <-cached:
		case <-time.After(20 * time.Second):
		}
	}
	e.m.fs.arrived.Store(&hook)
	copy(a.mem, written)
	a.submit(aioWrite, aioBlock)
	<-atServer
	got := make([]byte, aioBlock)
	_, err = buffered.ReadAt(got, aioBlock)
	must(t, err)
	if !bytes.Equal(got, old[aioBlock:2*aioBlock]) {
		t.Fatal("the block had changed before the write was let through")
	}
	close(cached)
	a.wait(1)

	_, err = buffered.ReadAt(got, aioBlock)
	must(t, err)
	if !bytes.Equal(got, written) {
		t.Error("a read after the write completed gives what was there before it")
	}
}

// TestWriteToSetIDFile checks that a write to a file with a set-ID bit is
// answered. The kernel does not gather such a write: it sends it at once
// from the pages of its cache, without the mark of a write from the cache,
// and a page that the write fills in part stays locked until the answer. A
// server that takes the write for direct I/O and tells the kernel to drop
// that page waits for the lock, and the kernel for the answer.
func TestWriteToSetIDFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the kernel gathers the writes of root to such a file like any other")
	}
	e := mount(t)
	// A server that waits like that cannot be killed, and neither can
	// this process, which it is a part of. Aborting the connection ends
	// the wait.
	var st unix.Stat_t
	must(t, unix.Stat(e.dir, &st))
	abort := fmt.Sprintf("/sys/fs/fuse/connections/%d/abort", unix.Minor(st.Dev))
	if err := unix.Access(abort, unix.W_OK); err != nil {
		t.Skipf("the connection cannot be aborted if the write hangs: %v", err)
	}
	// A part of a page that the kernel does not have.
	must(t, os.WriteFile(e.path("f"), nil, 0o644))
	must(t, unix.Chmod(e.path("f"), 0o4755))
	f, err := os.OpenFile(e.path("f"), os.O_WRONLY, 0)
	must(t, err)
	defer f.Close()
	written := pattern(100, 2)
	done := make(chan error, 1)
	go func() {
		_, err := f.WriteAt(written, 0)
		done <- err
	}()
	select {
	case err := <-done:
		must(t, err)
	case <-time.After(30 * time.Second):
		_ = os.WriteFile(abort, []byte("1"), 0)
		t.Fatalf("the write was not answered; the connection was aborted, and the write ended with %v", <-done)
	}
	got, err := os.ReadFile(e.path("f"))
	must(t, err)
	if !bytes.Equal(got, written) {
		t.Error("the file does not have what was written")
	}
	must(t, unix.Stat(e.path("f"), &st))
	if st.Mode&unix.S_ISUID != 0 {
		t.Errorf("the mode is %o after the write: the set-user-ID bit is still there", st.Mode&0o7777)
	}
}
