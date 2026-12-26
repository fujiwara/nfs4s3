package fusefs

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// readAheadKiB is how far the kernel reads ahead of a program that reads a
// file in order: as much as one request holds. The kernel starts a FUSE
// mount with 128 KiB, and lets the file system ask for less only. A read of
// a megabyte is then eight requests, each of them a thread that is woken on
// either side.
const readAheadKiB = 1024

// bdiDir is where the kernel shows the settings of the devices that files
// are written back to, one of which a mount is.
var bdiDir = "/sys/class/bdi"

// setReadAhead tells the kernel how far to read ahead on the mount at dir.
// That takes root.
func setReadAhead(bdiDir, dir string, kib int) error {
	var st syscall.Stat_t
	if err := syscall.Stat(dir, &st); err != nil {
		return fmt.Errorf("stat %s: %w", dir, err)
	}
	dev := uint64(st.Dev)
	name := filepath.Join(bdiDir, fmt.Sprintf("%d:%d", unix.Major(dev), unix.Minor(dev)), "read_ahead_kb")
	f, err := os.OpenFile(name, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "%d\n", kib)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
