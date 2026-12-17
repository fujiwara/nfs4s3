package nfs4s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/nfs4"
	"github.com/fujiwara/nfs4s3/internal/objstore"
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
		"2g": 2 << 30, "64 M": 64 << 20, "3TB": 3 << 40,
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
		return CLI{Bucket: s3.Bucket, FSID: "fs1", Region: s3.Region, Endpoint: s3.Endpoint, PathStyle: true, Dir: t.TempDir()}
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

	// A second server on the same file system takes it over, and the
	// first one stops when it notices.
	ctx2, stop2 := context.WithCancel(t.Context())
	defer stop2()
	addr2, wait2 := startServe(t, ctx2, newCLI())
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
	objs, err := plain.openObjects(t.Context())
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

// TestAdmin checks the HTTP endpoint of a running server.
func TestAdmin(t *testing.T) {
	s3 := s3test.Start(t)
	logger := slog.New(slog.DiscardHandler)
	cli := CLI{Bucket: s3.Bucket, FSID: "fs-admin", Region: s3.Region, Endpoint: s3.Endpoint, PathStyle: true, Dir: t.TempDir()}
	cli.Init.RootMode = "0755"
	if err := cli.init(t.Context(), logger); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	adminAddr := make(chan net.Addr, 1)
	cli.Serve.AdminListen = "127.0.0.1:0"
	cli.Serve.HealthStall = 30 * time.Second
	cli.Serve.RepackThreshold = 0.5
	cli.Serve.onAdminListen = func(a net.Addr) { adminAddr <- a }
	_, wait := startServe(t, ctx, cli)
	base := "http://" + (<-adminAddr).String()

	request := func(method, path string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}
	if code, body := request(http.MethodGet, "/healthz"); code != http.StatusOK || body != "ok\n" {
		t.Errorf("/healthz: %d %q", code, body)
	}
	if code, body := request(http.MethodPost, "/gc"); code != http.StatusOK || !strings.Contains(body, "0 segments") {
		t.Errorf("POST /gc: %d %q", code, body)
	}
	if code, _ := request(http.MethodGet, "/gc"); code != http.StatusMethodNotAllowed {
		t.Errorf("GET /gc: %d, want 405", code)
	}
	code, body := request(http.MethodGet, "/metrics")
	if code != http.StatusOK {
		t.Fatalf("/metrics: %d", code)
	}
	for _, want := range []string{
		"nfs4s3_nfs_clients 0",
		"nfs4s3_nfs_grace 0",
		"nfs4s3_write_buffer_bytes 0",
		"nfs4s3_write_buffer_limit_bytes 2.68435456e+08",
		`nfs4s3_cache_blocks_total{source="s3"} 0`,
		`nfs4s3_s3_requests_total{op="put",result="ok"}`,
		`nfs4s3_s3_request_duration_seconds_bucket{op="put",le=`,
		"nfs4s3_meta_commit_pending_seconds 0",
		"nfs4s3_gc_runs_total 1",
		"nfs4s3_segments 0",
		`nfs4s3_segments_by_live_ratio{ratio="1.0"} 0`,
		"go_goroutines",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics lacks %q", want)
		}
	}
	stop()
	if err := wait(); err != nil {
		t.Errorf("serve ended with %v", err)
	}
}

// TestHealth checks what the health check says while a commit waits.
func TestHealth(t *testing.T) {
	var pending time.Time
	a := &admin{metrics: newMetrics(), stall: 30 * time.Second, pending: func() time.Time { return pending }}
	get := func() (int, string) {
		rec := httptest.NewRecorder()
		a.handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		return rec.Code, rec.Body.String()
	}
	if code, _ := get(); code != http.StatusOK {
		t.Errorf("nothing pending: %d", code)
	}
	pending = time.Now().Add(-5 * time.Second)
	if code, _ := get(); code != http.StatusOK {
		t.Errorf("pending for 5s: %d", code)
	}
	pending = time.Now().Add(-2 * time.Minute)
	if code, body := get(); code != http.StatusServiceUnavailable || !strings.Contains(body, "waiting for the object store for 2m0s") {
		t.Errorf("pending for 2m: %d %q", code, body)
	}
}

// TestMetricsOfRequests checks the labels of the metrics that are counted
// per request.
func TestMetricsOfRequests(t *testing.T) {
	m := newMetrics()
	m.observeNFS("WRITE", 0, time.Millisecond)
	m.observeNFS("WRITE", 10008, time.Millisecond)
	m.observeS3(objstore.OpPut, time.Millisecond, nil)
	m.observeS3(objstore.OpHead, time.Millisecond, fmt.Errorf("wrapped: %w", objstore.ErrNotFound))
	m.observeS3(objstore.OpPut, time.Millisecond, objstore.ErrPreconditionFailed)
	m.observeS3(objstore.OpGetRange, time.Millisecond, context.Canceled)
	m.observeS3(objstore.OpDelete, time.Millisecond, errors.New("boom"))
	m.observeCommit(3, 20*time.Millisecond)
	rec := httptest.NewRecorder()
	(&admin{metrics: m}).handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	for _, want := range []string{
		`nfs4s3_nfs_operations_total{op="WRITE",status="0"} 1`,
		`nfs4s3_nfs_operations_total{op="WRITE",status="10008"} 1`,
		`nfs4s3_nfs_operation_duration_seconds_count{op="WRITE"} 2`,
		`nfs4s3_s3_requests_total{op="put",result="ok"} 1`,
		`nfs4s3_s3_requests_total{op="head",result="not_found"} 1`,
		`nfs4s3_s3_requests_total{op="put",result="precondition_failed"} 1`,
		`nfs4s3_s3_requests_total{op="get-range",result="canceled"} 1`,
		`nfs4s3_s3_requests_total{op="delete",result="error"} 1`,
		`nfs4s3_meta_commit_duration_seconds_count 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics lacks %q", want)
		}
	}
}
