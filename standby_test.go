//go:build !windows

package nfs4s3

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"golang.org/x/sys/unix"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/internal/nfs4"
	"github.com/fujiwara/nfs4s3/internal/rpc"
	"github.com/fujiwara/nfs4s3/internal/testutil/s3test"
)

// standby is a server that was started with --standby.
type standby struct {
	follower chan *sqlitestore.Follower
	admin    chan net.Addr
	addr     chan net.Addr
	done     chan error
	reader   *sdkmetric.ManualReader
}

func startStandby(t *testing.T, ctx context.Context, cli CLI) *standby {
	t.Helper()
	s := &standby{
		follower: make(chan *sqlitestore.Follower, 1),
		admin:    make(chan net.Addr, 1),
		addr:     make(chan net.Addr, 1),
		done:     make(chan error, 1),
	}
	cli.Serve.Standby = true
	cli.Serve.StandbyInterval = 50 * time.Millisecond
	cli.Serve.Listen = "127.0.0.1:0"
	cli.Serve.AdminListen = "127.0.0.1:0"
	cli.Serve.CacheMemory, cli.Serve.CacheDisk = 16<<20, 16<<20
	s.reader = sdkmetric.NewManualReader()
	cli.Serve.metricReader = s.reader
	cli.Serve.onStandby = func(f *sqlitestore.Follower) { s.follower <- f }
	cli.Serve.onAdminListen = func(a net.Addr) { s.admin <- a }
	cli.Serve.onListen = func(a net.Addr) { s.addr <- a }
	go func() { s.done <- cli.serve(ctx, slog.New(slog.DiscardHandler)) }()
	return s
}

func receive[T any](t *testing.T, what string, c chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(30 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

func null(t *testing.T, addr string) {
	t.Helper()
	c, err := rpc.Dial(addr, nfs4.Program, nfs4.Version)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Call(0, nil); err != nil {
		t.Fatalf("NULL: %v", err)
	}
}

// TestStandby starts servers that stand by, and tells them to take over:
// one by the admin endpoint, the next by a signal.
func TestStandby(t *testing.T) {
	// Whatever the environment of the test run says, export nothing.
	t.Setenv("OTEL_SDK_DISABLED", "true")
	s3 := s3test.Start(t)
	logger := slog.New(slog.DiscardHandler)
	newCLI := func() CLI {
		return CLI{Bucket: s3.Bucket, FSID: "fs1", Region: s3.Region, Endpoint: s3.Endpoint, PathStyle: true, Dir: t.TempDir()}
	}
	cli := newCLI()
	cli.Init.RootMode = "0755"
	if err := cli.init(t.Context(), logger); err != nil {
		t.Fatal(err)
	}
	_, waitFirst := startServe(t, t.Context(), newCLI())

	request := func(admin net.Addr, method, path string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, "http://"+admin.String()+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	following := func(s *standby) net.Addr {
		t.Helper()
		admin := receive(t, "the admin endpoint of the standby", s.admin)
		f := receive(t, "the standby to follow", s.follower)
		deadline := time.Now().Add(30 * time.Second)
		for !f.Status().Restored {
			if time.Now().After(deadline) {
				t.Fatal("the standby did not restore")
			}
			time.Sleep(20 * time.Millisecond)
		}
		if code, body := request(admin, http.MethodGet, "/healthz"); code != http.StatusOK || !strings.HasPrefix(body, "standby generation=") || !strings.Contains(body, "restored=true") {
			t.Errorf("/healthz of a standby: %d %q", code, body)
		}
		wantLines(t, collectLines(t, s.reader), "nfs4s3.standby.restored{} 1\n", "nfs4s3.standby.generation{} ", "nfs4s3.standby.txid{} ")
		select {
		case a := <-s.addr:
			t.Fatalf("a standby serves NFS on %s", a)
		default:
		}
		return admin
	}

	// By the admin endpoint.
	second := startStandby(t, t.Context(), newCLI())
	admin := following(second)
	if code, body := request(admin, http.MethodPost, "/gc"); code != http.StatusConflict {
		t.Errorf("POST /gc of a standby: %d %q", code, body)
	}
	if code, body := request(admin, http.MethodPost, "/promote"); code != http.StatusAccepted {
		t.Fatalf("POST /promote: %d %q", code, body)
	}
	null(t, receive(t, "the standby to serve", second.addr).String())
	if err := waitFirst(); !errors.Is(err, metastore.ErrFenced) {
		t.Errorf("the server that was replaced ended with %v, want it to be fenced", err)
	}
	if code, body := request(admin, http.MethodGet, "/healthz"); code != http.StatusOK || body != "ok\n" {
		t.Errorf("/healthz after taking over: %d %q", code, body)
	}
	if code, body := request(admin, http.MethodPost, "/promote"); code != http.StatusConflict {
		t.Errorf("POST /promote of a server that serves: %d %q", code, body)
	}

	// By a signal.
	third := startStandby(t, t.Context(), newCLI())
	following(third)
	if err := unix.Kill(os.Getpid(), unix.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	null(t, receive(t, "the second standby to serve", third.addr).String())
	if err := receive(t, "the server that was replaced to end", second.done); !errors.Is(err, metastore.ErrFenced) {
		t.Errorf("the server that was replaced ended with %v, want it to be fenced", err)
	}

	// A standby that is stopped before it was told to take over ends
	// without having touched the file system.
	ctx, stop := context.WithCancel(t.Context())
	fourth := startStandby(t, ctx, newCLI())
	following(fourth)
	stop()
	if err := receive(t, "the standby to stop", fourth.done); err != nil {
		t.Errorf("a standby that was stopped ended with %v", err)
	}
	select {
	case err := <-third.done:
		t.Errorf("the server ended when a standby stopped: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
}
