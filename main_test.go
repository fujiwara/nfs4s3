package nfs4s3

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/nfs4"
	"github.com/fujiwara/nfs4s3/internal/rpc"
	"github.com/fujiwara/nfs4s3/internal/segment"
	"github.com/fujiwara/nfs4s3/internal/testutil/s3test"
	"github.com/fujiwara/nfs4s3/internal/vfs"
)

func TestRunArgs(t *testing.T) {
	ctx := t.Context()
	if err := RunArgs(ctx, []string{"version"}); err != nil {
		t.Errorf("version: %v", err)
	}
	if err := RunArgs(ctx, []string{"serve"}); err == nil {
		t.Error("serve without a bucket: expected an error")
	}
	if err := RunArgs(ctx, []string{"frobnicate"}); err == nil {
		t.Error("unknown command: expected an error")
	}
	if err := RunArgs(ctx, []string{"--bucket", "b", "--fs-id", "f", "init", "--root-mode", "999"}); err == nil {
		t.Error("invalid mode: expected an error")
	}
	if err := RunArgs(ctx, []string{"--bucket", "b", "--fs-id", "f", "serve", "--lease-time", "10ms"}); err == nil || !strings.Contains(err.Error(), "lease time") {
		t.Errorf("short lease time: %v", err)
	}
}

func TestSize(t *testing.T) {
	for text, want := range map[string]int64{
		"0": 0, "123": 123, "10b": 10, "4KiB": 4 << 10, "256MiB": 256 << 20, "1GiB": 1 << 30,
		"2g": 2 << 30, "64 M": 64 << 20, "3TB": 3 << 40, "1PiB": 1 << 50, "2p": 2 << 50,
	} {
		var s Size
		if err := s.UnmarshalText([]byte(text)); err != nil || int64(s) != want {
			t.Errorf("%q = %d, %v, want %d", text, s, err, want)
		}
	}
	for _, text := range []string{"", "MiB", "-1", "1.5G", "1XB", "9999999999999GiB"} {
		var s Size
		if err := s.UnmarshalText([]byte(text)); err == nil {
			t.Errorf("%q was accepted as %d", text, s)
		}
	}
	ctx := t.Context()
	if err := RunArgs(ctx, []string{"--bucket", "b", "--fs-id", "f", "serve", "--cache-memory", "lots"}); err == nil || !strings.Contains(err.Error(), "invalid size") {
		t.Errorf("invalid size on the command line: %v", err)
	}
}

// startServe runs the serve command and returns its address and a function
// that waits for it to end.
func startServe(t *testing.T, ctx context.Context, cli CLI) (string, func() error) {
	t.Helper()
	addr := make(chan net.Addr, 1)
	done := make(chan error, 1)
	cli.Serve.Listen = "127.0.0.1:0"
	cli.Serve.FlushInterval = time.Second
	cli.Serve.CacheMemory, cli.Serve.CacheDisk = 16<<20, 16<<20
	cli.Serve.onListen = func(a net.Addr) { addr <- a }
	go func() { done <- cli.serve(ctx, slog.New(slog.DiscardHandler)) }()
	wait := func() error {
		select {
		case err := <-done:
			return err
		case <-time.After(30 * time.Second):
			t.Fatal("serve did not return")
			return nil
		}
	}
	select {
	case a := <-addr:
		return a.String(), wait
	case err := <-done:
		t.Fatalf("serve: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("serve did not start")
	}
	return "", nil
}

func TestInitAndServe(t *testing.T) {
	s3 := s3test.Start(t)
	logger := slog.New(slog.DiscardHandler)
	newCLI := func() CLI {
		return CLI{Bucket: s3.Bucket, FSID: "fs1", Region: s3.Region, Endpoint: s3.Endpoint, PathStyle: true, Dir: t.TempDir(), aliveInterval: 100 * time.Millisecond}
	}

	// Serving needs a file system, and a file system is created once.
	cli := newCLI()
	if err := cli.serve(t.Context(), logger); !errors.Is(err, vfs.ErrNotFormatted) {
		t.Fatalf("serve before init: %v", err)
	}
	if err := cli.fsck(t.Context(), logger); !errors.Is(err, vfs.ErrNotFormatted) {
		t.Fatalf("fsck before init: %v", err)
	}
	cli.Init.RootMode = "1777"
	if err := cli.init(t.Context(), logger); err != nil {
		t.Fatalf("init: %v", err)
	}
	if err := cli.init(t.Context(), logger); !errors.Is(err, vfs.ErrExist) {
		t.Fatalf("second init: %v", err)
	}

	ctx1, stop1 := context.WithCancel(t.Context())
	defer stop1()
	addr1, wait1 := startServe(t, ctx1, newCLI())
	c, err := rpc.Dial(addr1, nfs4.Program, nfs4.Version)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Call(0, nil); err != nil {
		t.Fatalf("NULL: %v", err)
	}

	// A command that needs the file system for itself leaves it to the
	// server that is alive.
	refused := newCLI()
	// The wait ends when the server shows that it is alive.
	refused.guardWait = time.Minute
	refused.Init.RootMode = "1777"
	for name, run := range map[string]func(context.Context, *slog.Logger) error{
		"serve": refused.serve, "gc": refused.gc, "init": refused.init,
	} {
		if err := run(t.Context(), logger); err == nil || !strings.Contains(err.Error(), "is served by process") {
			t.Errorf("%s while a server is alive: %v", name, err)
		}
	}
	if _, err := c.Call(0, nil); err != nil {
		t.Fatalf("NULL after the commands that were refused: %v", err)
	}

	// With --takeover a second server on the same file system takes it
	// over, and the first one stops when it notices.
	ctx2, stop2 := context.WithCancel(t.Context())
	defer stop2()
	second := newCLI()
	second.Takeover = true
	addr2, wait2 := startServe(t, ctx2, second)
	if err := wait1(); !errors.Is(err, metastore.ErrFenced) {
		t.Errorf("the first server ended with %v, want it to be fenced", err)
	}
	c2, err := rpc.Dial(addr2, nfs4.Program, nfs4.Version)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if _, err := c2.Call(0, nil); err != nil {
		t.Fatalf("NULL on the second server: %v", err)
	}
	// A check reads the file system without taking it over.
	check := newCLI()
	var report strings.Builder
	check.Fsck.out = &report
	check.Fsck.VerifyData = true
	if err := check.fsck(t.Context(), logger); err != nil {
		t.Errorf("fsck: %v\n%s", err, &report)
	}
	if !strings.Contains(report.String(), "1 directories") || !strings.Contains(report.String(), "0 problems") {
		t.Errorf("fsck reported:\n%s", &report)
	}
	if _, err := c2.Call(0, nil); err != nil {
		t.Errorf("the server after a check: %v", err)
	}
	// A signal stops a server cleanly.
	stop2()
	if err := wait2(); err != nil {
		t.Errorf("the second server ended with %v", err)
	}

	// The gc command removes what a server left behind: here, a segment
	// that was uploaded and never referred to.
	plain := newCLI()
	objs, err := plain.openObjects(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	w, err := segment.NewWriter("fs1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Append(2, 0, []byte("never committed")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Upload(t.Context(), objs); err != nil {
		t.Fatal(err)
	}
	fsckOutput := func() string {
		t.Helper()
		c := newCLI()
		var out strings.Builder
		c.Fsck.out = &out
		if err := c.fsck(t.Context(), logger); err != nil {
			t.Fatalf("fsck: %v\n%s", err, &out)
		}
		return out.String()
	}
	if out := fsckOutput(); !strings.Contains(out, "1 objects with") {
		t.Errorf("fsck before the gc:\n%s", out)
	}
	collect := newCLI()
	var summary strings.Builder
	collect.GC.out = &summary
	collect.GC.RepackThreshold = 0.5
	if err := collect.gc(t.Context(), logger); err != nil {
		t.Fatalf("gc: %v", err)
	}
	if !strings.Contains(summary.String(), "deleted 0 segments (0 bytes) and 1 stray objects") {
		t.Errorf("gc reported:\n%s", &summary)
	}
	if out := fsckOutput(); !strings.Contains(out, "0 objects with") {
		t.Errorf("fsck after the gc:\n%s", out)
	}
	collect.GC.RepackThreshold = 2
	if err := collect.gc(t.Context(), logger); err == nil {
		t.Error("gc with a threshold of 2: expected an error")
	}
}

func TestNewLogger(t *testing.T) {
	var buf bytes.Buffer
	// JSON is the default.
	for _, format := range []string{"", "json"} {
		buf.Reset()
		logger, err := NewLogger(&buf, "info", format)
		if err != nil {
			t.Fatal(err)
		}
		logger.Debug("hidden")
		logger.Info("hello", "bucket", "b", "n", 3)
		var rec map[string]any
		if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
			t.Fatalf("format %q: %v in %q", format, err, buf.String())
		}
		if rec["msg"] != "hello" || rec["level"] != "INFO" || rec["bucket"] != "b" || rec["n"] != float64(3) || rec["time"] == nil {
			t.Errorf("format %q: %v", format, rec)
		}
	}
	buf.Reset()
	logger, err := NewLogger(&buf, "debug", "text")
	if err != nil {
		t.Fatal(err)
	}
	logger.Debug("shown", "k", "v")
	if out := buf.String(); !strings.Contains(out, "level=DEBUG msg=shown k=v") {
		t.Errorf("text: %q", out)
	}
	buf.Reset()
	if logger, err = NewLogger(&buf, "", ""); err != nil {
		t.Fatal(err)
	}
	logger.Debug("hidden")
	logger.Warn("shown")
	if out := buf.String(); strings.Contains(out, "hidden") || !strings.Contains(out, `"level":"WARN"`) {
		t.Errorf("default level: %q", out)
	}
	if _, err := NewLogger(&buf, "loud", "json"); err == nil {
		t.Error("level loud: expected an error")
	}
	if _, err := NewLogger(&buf, "info", "xml"); err == nil {
		t.Error("format xml: expected an error")
	}
}
