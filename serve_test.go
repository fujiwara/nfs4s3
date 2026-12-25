package nfs4s3_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/alecthomas/kong"
	"github.com/fujiwara/nfs4s3"
	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/metastore/memstore"
	"github.com/fujiwara/nfs4s3/nfs4"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/rpc"
	"github.com/fujiwara/nfs4s3/vfs"
)

// ownServer is a server as a command outside this module builds it: on
// stores of its own, here the ones in memory, with what the packages export.
type ownServer struct {
	disk    *memstore.Disk
	meta    *memstore.Store
	objects objstore.Store
	env     *nfs4s3.ServeEnv
	addr    string
	admin   string
	reader  *sdkmetric.ManualReader
	done    chan error
}

func startOwnServer(t *testing.T, ctx context.Context) *ownServer {
	t.Helper()
	// Whatever the environment of the test run says, export nothing.
	t.Setenv("OTEL_SDK_DISABLED", "true")
	s := &ownServer{
		disk:    memstore.NewDisk(),
		objects: objstore.NewMemory(),
		reader:  sdkmetric.NewManualReader(),
		done:    make(chan error, 1),
	}
	formatting := memstore.Open(s.disk)
	if err := vfs.Mkfs(ctx, formatting, vfs.MkfsOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := formatting.Close(ctx); err != nil {
		t.Fatal(err)
	}
	addr, admin := make(chan net.Addr, 1), make(chan net.Addr, 1)
	opts := nfs4s3.ServeOptions{
		FSID:          "own",
		Logger:        slog.New(slog.DiscardHandler),
		Listen:        "127.0.0.1:0",
		AdminListen:   "127.0.0.1:0",
		HealthStall:   30 * time.Second,
		FlushInterval: time.Second,
		CacheMemory:   16 << 20,
		OnListen:      func(a net.Addr) { addr <- a },
		OnAdminListen: func(a net.Addr) { admin <- a },
		MetricReader:  s.reader,
	}
	go func() {
		s.done <- nfs4s3.Serve(ctx, opts, func(_ context.Context, env *nfs4s3.ServeEnv) (*nfs4s3.Stores, error) {
			s.env = env
			s.meta = memstore.Open(s.disk)
			return &nfs4s3.Stores{Meta: s.meta, Objects: objstore.NewObserved(s.objects, env.ObserveRequest)}, nil
		})
	}()
	// The addresses come after the stores were opened, so env and meta
	// are set when they are read.
	for _, c := range []struct {
		from chan net.Addr
		to   *string
	}{{admin, &s.admin}, {addr, &s.addr}} {
		select {
		case a := <-c.from:
			*c.to = a.String()
		case err := <-s.done:
			t.Fatalf("Serve: %v", err)
		case <-time.After(time.Minute):
			t.Fatal("Serve did not start")
		}
	}
	return s
}

func (s *ownServer) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-s.done:
		return err
	case <-time.After(time.Minute):
		t.Fatal("Serve did not return")
		return nil
	}
}

// metricNames are the names of the metrics that the server has.
func (s *ownServer) metricNames(t *testing.T) map[string]bool {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := s.reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			names[m.Name] = true
		}
	}
	return names
}

// TestServeOnOwnStores serves a file system that is neither in S3 nor in
// SQLite, with a metadata store that counts nothing.
func TestServeOnOwnStores(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	s := startOwnServer(t, ctx)
	if s.env.Logger == nil || s.env.Fenced == nil || s.env.ObserveRequest == nil || s.env.ObserveCommit == nil {
		t.Errorf("the environment of open lacks something: %+v", s.env)
	}

	c, err := rpc.Dial(s.addr, nfs4.Program, nfs4.Version)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Call(0, nil); err != nil {
		t.Fatalf("NULL: %v", err)
	}

	request := func(method, path string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, "http://"+s.admin+path, nil)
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
	// Without counts of the metadata store the server is healthy, and
	// has no metrics of it.
	if code, body := request(http.MethodGet, "/healthz"); code != http.StatusOK || body != "ok\n" {
		t.Errorf("/healthz: %d %q", code, body)
	}
	// The garbage collection lists the object store, through the wrapper
	// that the metrics count.
	if code, body := request(http.MethodPost, "/gc"); code != http.StatusOK || !strings.Contains(body, "0 segments") {
		t.Errorf("POST /gc: %d %q", code, body)
	}
	names := s.metricNames(t)
	for _, name := range []string{"nfs4s3.nfs.clients", "nfs4s3.gc.runs", "nfs4s3.s3.requests"} {
		if !names[name] {
			t.Errorf("no metric %s", name)
		}
	}
	for _, name := range []string{"nfs4s3.meta.commits", "nfs4s3.meta.commit.pending"} {
		if names[name] {
			t.Errorf("metric %s of a store that does not count", name)
		}
	}

	stop()
	if err := s.wait(t); err != nil {
		t.Errorf("Serve ended with %v", err)
	}
	// Serve closed the metadata store.
	if err := s.meta.Commit(t.Context(), &metastore.Batch{}); !errors.Is(err, metastore.ErrClosed) {
		t.Errorf("commit after Serve returned: %v, want ErrClosed", err)
	}
}

// TestServeOnOwnStoresFenced: a metadata store that finds another writer
// says so, and the server stops.
func TestServeOnOwnStoresFenced(t *testing.T) {
	s := startOwnServer(t, t.Context())
	s.env.Fenced()
	if err := s.wait(t); !errors.Is(err, metastore.ErrFenced) {
		t.Errorf("Serve ended with %v, want ErrFenced", err)
	}
}

// TestServeOpenFails: what open returns is what Serve returns.
func TestServeOpenFails(t *testing.T) {
	failed := errors.New("no stores")
	err := nfs4s3.Serve(t.Context(), nfs4s3.ServeOptions{FSID: "own", Logger: slog.New(slog.DiscardHandler)},
		func(context.Context, *nfs4s3.ServeEnv) (*nfs4s3.Stores, error) { return nil, failed })
	if !errors.Is(err, failed) {
		t.Errorf("Serve: %v", err)
	}
	err = nfs4s3.Serve(t.Context(), nfs4s3.ServeOptions{}, nil)
	if err == nil || !strings.Contains(err.Error(), "ID of the file system") {
		t.Errorf("Serve without an ID: %v", err)
	}
}

// TestServeOptionsEmbedded: a command of its own that embeds the options
// has the flags of serve with their defaults, and none that are not flags.
func TestServeOptionsEmbedded(t *testing.T) {
	var cli struct {
		FSID                string `name:"fs-id" required:""`
		nfs4s3.ServeOptions `embed:""`
	}
	parser, err := kong.New(&cli)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"--fs-id", "own", "--cache-memory", "1MiB"}); err != nil {
		t.Fatal(err)
	}
	o := cli.ServeOptions
	if o.Listen != "0.0.0.0:2049" || o.GCGrace != time.Hour || o.HealthStall != 30*time.Second || o.CacheMemory != 1<<20 {
		t.Errorf("parsed %+v", o)
	}
	if o.FSID != "" || cli.FSID != "own" {
		t.Errorf("the ID of the file system is a flag of the options: %q, %q", o.FSID, cli.FSID)
	}
	if _, err := parser.Parse([]string{"--fs-id", "own", "--standby"}); err == nil {
		t.Error("--standby, which is of the store on SQLite, is a flag of the options")
	}
}
