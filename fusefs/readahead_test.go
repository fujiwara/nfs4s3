package fusefs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSetReadAhead(t *testing.T) {
	dir := t.TempDir()
	var st syscall.Stat_t
	if err := syscall.Stat(dir, &st); err != nil {
		t.Fatal(err)
	}
	bdi := t.TempDir()
	// The kernel has no such device: nothing is created for it.
	if err := setReadAhead(bdi, dir, 1024); !os.IsNotExist(err) {
		t.Errorf("without the device: %v, want that it does not exist", err)
	}
	if entries, _ := os.ReadDir(bdi); len(entries) != 0 {
		t.Errorf("created %v", entries)
	}

	device := filepath.Join(bdi, fmt.Sprintf("%d:%d", unix.Major(uint64(st.Dev)), unix.Minor(uint64(st.Dev))))
	if err := os.Mkdir(device, 0o755); err != nil {
		t.Fatal(err)
	}
	setting := filepath.Join(device, "read_ahead_kb")
	if err := os.WriteFile(setting, []byte("128\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := setReadAhead(bdi, dir, 1024); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(setting)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != "1024" {
		t.Errorf("read_ahead_kb = %q, want 1024", got)
	}
}
