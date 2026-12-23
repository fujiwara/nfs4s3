// Package fusetest says whether a test can mount through FUSE.
package fusetest

import (
	"os"
	"os/exec"
	"testing"
)

// Require skips the test where FUSE cannot be mounted: without /dev/fuse
// or fusermount3. With NFS4S3_REQUIRE_FUSE set, as in the CI, the test
// fails instead: a test that is skipped there would check nothing anywhere.
func Require(t testing.TB) {
	t.Helper()
	missing := ""
	if _, err := os.Stat("/dev/fuse"); err != nil {
		missing = "/dev/fuse"
	} else if _, err := exec.LookPath("fusermount3"); err != nil {
		if _, err := exec.LookPath("fusermount"); err != nil {
			missing = "fusermount3"
		}
	}
	if missing == "" {
		return
	}
	if os.Getenv("NFS4S3_REQUIRE_FUSE") != "" {
		t.Fatalf("FUSE cannot be mounted: no %s", missing)
	}
	t.Skipf("FUSE cannot be mounted: no %s", missing)
}
