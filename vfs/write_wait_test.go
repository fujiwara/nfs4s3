package vfs

import (
	"bytes"
	"testing"
	"time"
)

// A flush holds the lock of the inode while it commits, which for a file
// that was written at many places takes long. A write of the file goes into
// its buffer meanwhile.
func TestWriteDoesNotWaitForTheLockOfTheInode(t *testing.T) {
	env := newEnv(t)
	f := env.create(alice, RootIno, "f", 0o644)

	unlock := env.fs.lock(f.Ino)
	done := make(chan error, 1)
	go func() { done <- env.fs.Write(t.Context(), alice, f.Ino, 0, []byte("data"), false) }()
	select {
	case err := <-done:
		unlock()
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		unlock()
		t.Fatal("the write waits for the lock of the inode")
	}
	if got := env.readAll(alice, f.Ino); !bytes.Equal(got, []byte("data")) {
		t.Errorf("read %q", got)
	}
}

func TestOverlappingChunks(t *testing.T) {
	chunks := []chunk{{off: 10, data: make([]byte, 10)}, {off: 30, data: make([]byte, 10)}, {off: 50, data: make([]byte, 10)}}
	for _, tc := range []struct {
		off, end  uint64
		from, len int
	}{
		{0, 10, 0, 0}, {0, 11, 0, 1}, {19, 20, 0, 1}, {20, 30, 1, 0}, {20, 31, 1, 1},
		{15, 55, 0, 3}, {35, 36, 1, 1}, {60, 70, 3, 0}, {0, 100, 0, 3}, {40, 50, 2, 0},
	} {
		got := overlappingChunks(chunks, tc.off, tc.end)
		if len(got) != tc.len || len(got) > 0 && got[0].off != chunks[tc.from].off {
			t.Errorf("[%d, %d): %d chunks from %v, want %d from chunk %d", tc.off, tc.end, len(got), got, tc.len, tc.from)
		}
	}
}
