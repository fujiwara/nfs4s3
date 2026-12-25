//go:build linux

package nfs4s3

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/testutil/fusetest"
	"github.com/fujiwara/nfs4s3/internal/testutil/s3test"
	"github.com/fujiwara/nfs4s3/metastore"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

// startFuse runs the serve command with a FUSE mount at a new directory, and
// returns the directory and a function that waits for the command to end.
func startFuse(t *testing.T, ctx context.Context, cli CLI) (string, func() error) {
	t.Helper()
	dir := t.TempDir()
	mounted := make(chan string, 1)
	done := make(chan error, 1)
	cli.Serve.FuseMount = dir
	// Nothing is to listen: a port that is taken would fail the start.
	cli.Serve.Listen = "127.0.0.1:1"
	cli.Serve.FlushInterval = time.Second
	cli.Serve.CacheMemory, cli.Serve.CacheDisk = 16<<20, 16<<20
	cli.Serve.ShutdownTimeout = time.Minute
	cli.Serve.OnMount = func(d string) { mounted <- d }
	go func() { done <- cli.serve(ctx, slog.New(slog.DiscardHandler)) }()
	wait := func() error {
		select {
		case err := <-done:
			return err
		case <-time.After(time.Minute):
			t.Fatal("serve did not return")
			return nil
		}
	}
	select {
	case <-mounted:
		return dir, wait
	case err := <-done:
		t.Fatalf("serve: %v", err)
	case <-time.After(time.Minute):
		t.Fatal("serve did not mount")
	}
	return "", nil
}

func isMounted(t *testing.T, dir string) bool {
	t.Helper()
	var d, parent syscall.Stat_t
	if err := syscall.Stat(dir, &d); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Stat(filepath.Dir(dir), &parent); err != nil {
		t.Fatal(err)
	}
	return d.Dev != parent.Dev
}

// With --fuse-mount the serve command mounts the file system instead of
// serving NFS, unmounts when it is stopped, and what was written is there
// for the next mount.
func TestServeFuseMount(t *testing.T) {
	fusetest.Require(t)
	s3 := s3test.Start(t)
	logger := slog.New(slog.DiscardHandler)
	newCLI := func() CLI {
		return CLI{Bucket: s3.Bucket, FSID: "fuse", Region: s3.Region, Endpoint: s3.Endpoint, PathStyle: true, Dir: t.TempDir()}
	}
	cli := newCLI()
	cli.Init.RootMode = "1777"
	if err := cli.init(t.Context(), logger); err != nil {
		t.Fatalf("init: %v", err)
	}

	ctx1, stop1 := context.WithCancel(t.Context())
	defer stop1()
	dir1, wait1 := startFuse(t, ctx1, newCLI())
	if !isMounted(t, dir1) {
		t.Fatal("the directory is not a mount")
	}
	// The list of mounts names the file system.
	mounts, err := os.ReadFile("/proc/self/mounts")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mounts), "fuse "+dir1+" fuse.nfs4s3 ") {
		t.Errorf("no mount of the device fuse at %s in:\n%s", dir1, mounts)
	}
	if err := os.WriteFile(filepath.Join(dir1, "file"), []byte("content"), 0o644); err != nil {
		t.Fatal(err)
	}
	stop1()
	if err := wait1(); err != nil {
		t.Fatalf("the stopped server ended with %v", err)
	}
	if isMounted(t, dir1) {
		t.Error("the directory is still a mount after the server has ended")
	}

	// The next one finds the file. A third takes the file system over,
	// and the second ends when it notices.
	ctx2, stop2 := context.WithCancel(t.Context())
	defer stop2()
	dir2, wait2 := startFuse(t, ctx2, newCLI())
	got, err := os.ReadFile(filepath.Join(dir2, "file"))
	if err != nil || string(got) != "content" {
		t.Errorf("after a restart: %q, %v", got, err)
	}
	ctx3, stop3 := context.WithCancel(t.Context())
	defer stop3()
	third := newCLI()
	third.Takeover = true
	dir3, wait3 := startFuse(t, ctx3, third)
	if err := wait2(); !errors.Is(err, metastore.ErrFenced) {
		t.Errorf("the second server ended with %v, want it to be fenced", err)
	}
	if isMounted(t, dir2) {
		t.Error("the directory of the fenced server is still a mount")
	}
	if err := os.WriteFile(filepath.Join(dir3, "other"), []byte("x"), 0o644); err != nil {
		t.Errorf("writing through the third mount: %v", err)
	}
	stop3()
	if err := wait3(); err != nil {
		t.Fatalf("the third server ended with %v", err)
	}
	check := newCLI()
	if err := check.fsck(t.Context(), logger); err != nil {
		t.Errorf("fsck: %v", err)
	}
}

// With --fuse-no-writeback-cache every write of a program is a request to
// the mount; without it the kernel gathers them.
func TestServeFuseNoWritebackCache(t *testing.T) {
	fusetest.Require(t)
	// Whatever the environment of the test run says, export nothing.
	t.Setenv("OTEL_SDK_DISABLED", "true")
	s3 := s3test.Start(t)
	const writes = 256
	requests := func(fsid string, noCache bool) int {
		t.Helper()
		cli := CLI{Bucket: s3.Bucket, FSID: fsid, Region: s3.Region, Endpoint: s3.Endpoint, PathStyle: true, Dir: t.TempDir()}
		cli.Init.RootMode = "1777"
		if err := cli.init(t.Context(), slog.New(slog.DiscardHandler)); err != nil {
			t.Fatalf("init: %v", err)
		}
		reader := sdkmetric.NewManualReader()
		cli.Serve.MetricReader = reader
		cli.Serve.FuseNoWritebackCache = noCache
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		dir, wait := startFuse(t, ctx, cli)
		count := func() int {
			t.Helper()
			for line := range strings.SplitSeq(collectLines(t, reader), "\n") {
				if v, ok := strings.CutPrefix(line, "nfs4s3.fuse.requests{} "); ok {
					n, err := strconv.Atoi(v)
					if err != nil {
						t.Fatal(err)
					}
					return n
				}
			}
			t.Fatal("no nfs4s3.fuse.requests among the metrics")
			return 0
		}
		f, err := os.Create(filepath.Join(dir, "file"))
		if err != nil {
			t.Fatal(err)
		}
		before := count()
		for range writes {
			if _, err := f.Write(make([]byte, 1024)); err != nil {
				t.Fatal(err)
			}
		}
		asked := count() - before
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		stop()
		if err := wait(); err != nil {
			t.Fatalf("the stopped server ended with %v", err)
		}
		return asked
	}
	if n := requests("gathered", false); n >= writes/4 {
		t.Errorf("%d requests for %d writes with the write-back cache", n, writes)
	}
	if n := requests("each", true); n < writes {
		t.Errorf("%d requests for %d writes without the write-back cache", n, writes)
	}
}
