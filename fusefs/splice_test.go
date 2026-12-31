//go:build linux

package fusefs

import (
	"bytes"
	"log"
	"os"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestLargeReadLogsNothing checks that a read of 1 MiB, the largest the
// kernel asks for, is answered without a word of the library in the log. It
// tried to splice the reply, which with its header is more than a pipe can
// be, and said so at every such read.
func TestLargeReadLogsNothing(t *testing.T) {
	var out lockedBuffer
	before := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(before) })

	e := mount(t)
	const size = 1 << 20
	want := bytes.Repeat([]byte("0123456789abcdef"), 2*size/16)
	must(t, os.WriteFile(e.path("large"), want, 0o644))
	// Direct, so that the kernel asks for what the program asks for.
	fd, err := unix.Open(e.path("large"), unix.O_RDONLY|unix.O_DIRECT, 0)
	must(t, err)
	defer unix.Close(fd)
	// Memory of whole pages, as direct I/O wants it.
	buf, err := unix.Mmap(-1, 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
	must(t, err)
	defer unix.Munmap(buf)
	n, err := unix.Pread(fd, buf, 0)
	must(t, err)
	if n != size || !bytes.Equal(buf, want[:size]) {
		t.Fatalf("read %d bytes, want the first %d of the file", n, size)
	}
	if got := out.String(); got != "" {
		t.Errorf("the read was logged:\n%s", got)
	}
}
