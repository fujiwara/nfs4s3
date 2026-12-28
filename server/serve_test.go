package server_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/alecthomas/kong"
	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/metastore/memstore"
	"github.com/fujiwara/nfs4s3/nfs4"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/rpc"
	"github.com/fujiwara/nfs4s3/server"
	"github.com/fujiwara/nfs4s3/vfs"
)

// ownServer is a server as a command outside this module builds it: on
// stores of its own, here the ones in memory, with what the packages export.
type ownServer struct {
	disk    *memstore.Disk
	meta    *memstore.Store
	objects objstore.Store
	env     *server.Env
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
	opts := server.Options{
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
		s.done <- server.Serve(ctx, opts, func(_ context.Context, env *server.Env) (*server.Stores, error) {
			s.env = env
			s.meta = memstore.Open(s.disk)
			return &server.Stores{Meta: s.meta, Objects: objstore.NewObserved(s.objects, env.ObserveRequest)}, nil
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
	err := server.Serve(t.Context(), server.Options{FSID: "own", Logger: slog.New(slog.DiscardHandler)},
		func(context.Context, *server.Env) (*server.Stores, error) { return nil, failed })
	if !errors.Is(err, failed) {
		t.Errorf("Serve: %v", err)
	}
	err = server.Serve(t.Context(), server.Options{}, nil)
	if err == nil || !strings.Contains(err.Error(), "ID of the file system") {
		t.Errorf("Serve without an ID: %v", err)
	}
}

// TestServeOptionsEmbedded: a command of its own that embeds the options
// has the flags of serve with their defaults, and none that are not flags.
func TestServeOptionsEmbedded(t *testing.T) {
	var cli struct {
		FSID           string `name:"fs-id" required:""`
		server.Options `embed:""`
	}
	parser, err := kong.New(&cli)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"--fs-id", "own", "--cache-memory", "1MiB"}); err != nil {
		t.Fatal(err)
	}
	o := cli.Options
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

// ownFrontend is a front end as a command outside this module brings it. It
// does what serve says once the server has the file system, and tells when
// that returned.
type ownFrontend struct {
	serve  func(ctx context.Context, fs *vfs.FS, env *server.Env) error
	served chan struct{}
}

func (f *ownFrontend) Serve(ctx context.Context, fs *vfs.FS, env *server.Env) error {
	defer close(f.served)
	return f.serve(ctx, fs, env)
}

// serveWith runs a server on stores in memory with a front end of its own,
// and returns the stores, what reads the names of the metrics, and what
// waits for the server to end.
func serveWith(t *testing.T, ctx context.Context, serve func(context.Context, *vfs.FS, *server.Env) error) (*memstore.Disk, objstore.Store, *ownFrontend, func() map[string]bool, func() error) {
	t.Helper()
	t.Setenv("OTEL_SDK_DISABLED", "true")
	disk, objects := memstore.NewDisk(), objstore.NewMemory()
	formatting := memstore.Open(disk)
	if err := vfs.Mkfs(ctx, formatting, vfs.MkfsOptions{Mode: 0o1777}); err != nil {
		t.Fatal(err)
	}
	if err := formatting.Close(ctx); err != nil {
		t.Fatal(err)
	}
	front := &ownFrontend{serve: serve, served: make(chan struct{})}
	reader := sdkmetric.NewManualReader()
	opts := server.Options{
		FSID:   "own",
		Logger: slog.New(slog.DiscardHandler),
		// An address that cannot be listened on, and no directory to
		// mount at: neither NFS nor FUSE may be started.
		Listen:        "256.0.0.1:0",
		FlushInterval: time.Second,
		Frontend:      front,
		OnListen:      func(net.Addr) { t.Error("the server listens for NFS beside the front end") },
		MetricReader:  reader,
	}
	done := make(chan error, 1)
	go func() {
		done <- server.Serve(ctx, opts, func(context.Context, *server.Env) (*server.Stores, error) {
			return &server.Stores{Meta: memstore.Open(disk), Objects: objects}, nil
		})
	}()
	names := func() map[string]bool {
		t.Helper()
		var rm metricdata.ResourceMetrics
		if err := reader.Collect(t.Context(), &rm); err != nil {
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
	wait := func() error {
		t.Helper()
		select {
		case err := <-done:
			return err
		case <-time.After(time.Minute):
			t.Fatal("Serve did not return")
			return nil
		}
	}
	return disk, objects, front, names, wait
}

// TestFrontend: a front end of its own gets the file system, and the server
// is neither NFS nor a mount. What it wrote and committed is in the stores
// when the server has stopped.
func TestFrontend(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	cred := vfs.Cred{UID: 1000, GID: 1000}
	wrote := make(chan error, 1)
	disk, objects, front, names, wait := serveWith(t, ctx, func(ctx context.Context, fs *vfs.FS, env *server.Env) error {
		if env.Logger == nil || env.Fenced == nil || env.Meter == nil {
			t.Errorf("the environment of the front end lacks something: %+v", env)
		}
		wrote <- func() error {
			attr, _, _, err := fs.Create(ctx, cred, vfs.RootIno, "file", 0o644, false)
			if err != nil {
				return err
			}
			if err := fs.Write(ctx, cred, attr.Ino, 0, []byte("through a front end"), false); err != nil {
				return err
			}
			return fs.Commit(ctx, vfs.Cred{}, attr.Ino)
		}()
		<-ctx.Done()
		return nil
	})
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatalf("writing through the file system: %v", err)
		}
	case <-time.After(time.Minute):
		t.Fatal("the front end was not called")
	}
	got := names()
	if !got["nfs4s3.write_buffer.size"] {
		t.Error("no metrics of the file system")
	}
	for name := range got {
		if strings.HasPrefix(name, "nfs4s3.nfs.") {
			t.Errorf("metric %s of a server without NFS", name)
		}
	}
	stop()
	if err := wait(); err != nil {
		t.Errorf("Serve ended with %v", err)
	}
	select {
	case <-front.served:
	default:
		t.Error("Serve returned before the front end")
	}

	// The server is gone; the file is there.
	meta := memstore.Open(disk)
	defer meta.Close(t.Context())
	fs, err := vfs.Open(t.Context(), meta, objects, vfs.Options{FSID: "own", FlushInterval: -1, GCInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Close(t.Context())
	attr, err := fs.Lookup(t.Context(), cred, vfs.RootIno, "file")
	if err != nil {
		t.Fatal(err)
	}
	if data, _, err := fs.Read(t.Context(), cred, attr.Ino, 0, 100); err != nil || string(data) != "through a front end" {
		t.Errorf("read %q, %v", data, err)
	}
}

// TestFrontendEnds: a server stops when its front end returns, with the
// error of the front end if it has one; and a front end that says that the
// file system was taken over ends the server as fenced.
func TestFrontendEnds(t *testing.T) {
	failed := errors.New("the front end failed")
	for name, tc := range map[string]struct {
		serve func(context.Context, *vfs.FS, *server.Env) error
		check func(error) bool
	}{
		"nobody left to serve": {
			serve: func(context.Context, *vfs.FS, *server.Env) error { return nil },
			check: func(err error) bool { return err == nil },
		},
		"an error": {
			serve: func(context.Context, *vfs.FS, *server.Env) error { return failed },
			check: func(err error) bool { return errors.Is(err, failed) },
		},
		"fenced": {
			serve: func(ctx context.Context, _ *vfs.FS, env *server.Env) error {
				env.Fenced()
				<-ctx.Done()
				return nil
			},
			check: func(err error) bool { return errors.Is(err, metastore.ErrFenced) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, _, _, wait := serveWith(t, t.Context(), tc.serve)
			if err := wait(); !tc.check(err) {
				t.Errorf("Serve ended with %v", err)
			}
		})
	}
}

// testCert returns a certificate that signs itself, for the given name.
func testCert(t *testing.T, name string) tls.Certificate {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		DNSNames:     []string{name},
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// TestNFSFrontend: the NFS front end with a listener and exports of the
// caller: TLS in front of NFS, and what a connection gets, or that it gets
// nothing, decided by the certificate of its peer.
func TestNFSFrontend(t *testing.T) {
	t.Setenv("OTEL_SDK_DISABLED", "true")
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	disk, objects := memstore.NewDisk(), objstore.NewMemory()
	formatting := memstore.Open(disk)
	if err := vfs.Mkfs(ctx, formatting, vfs.MkfsOptions{Mode: 0o1777}); err != nil {
		t.Fatal(err)
	}
	if err := formatting.Close(ctx); err != nil {
		t.Fatal(err)
	}

	serverCert := testCert(t, "server")
	var mu sync.Mutex
	exported := map[string]*nfs4.Export{}
	listening := make(chan net.Addr, 1)
	reader := sdkmetric.NewManualReader()
	opts := server.Options{
		FSID:   "own",
		Logger: slog.New(slog.DiscardHandler),
		// Not where the server listens: the front end has a listener.
		Listen:        "256.0.0.1:0",
		FlushInterval: time.Second,
		MetricReader:  reader,
		OnListen:      func(addr net.Addr) { listening <- addr },
		// A pointer is the same front end.
		Frontend: &server.NFS{
			Listen: func() (net.Listener, error) {
				return tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
					Certificates: []tls.Certificate{serverCert},
					ClientAuth:   tls.RequireAnyClientCert,
				})
			},
			Export: func(conn net.Conn) (*nfs4.Export, error) {
				tc, ok := conn.(*tls.Conn)
				if !ok {
					return nil, fmt.Errorf("a connection of type %T", conn)
				}
				if err := tc.HandshakeContext(ctx); err != nil {
					return nil, err
				}
				name := tc.ConnectionState().PeerCertificates[0].Subject.CommonName
				if name == "stranger" {
					return nil, errors.New("not one of ours")
				}
				x := &nfs4.Export{ReadOnly: name == "reader"}
				mu.Lock()
				exported[name] = x
				mu.Unlock()
				return x, nil
			},
		},
	}
	done := make(chan error, 1)
	go func() {
		done <- server.Serve(ctx, opts, func(context.Context, *server.Env) (*server.Stores, error) {
			return &server.Stores{Meta: memstore.Open(disk), Objects: objects}, nil
		})
	}()
	var addr net.Addr
	select {
	case addr = <-listening:
	case err := <-done:
		t.Fatalf("Serve ended before it listened: %v", err)
	case <-time.After(time.Minute):
		t.Fatal("the server does not listen")
	}

	// The NULL procedure of NFS, which a client calls first.
	call := func(name string) error {
		t.Helper()
		conn, err := tls.Dial("tcp", addr.String(), &tls.Config{
			Certificates:       []tls.Certificate{testCert(t, name)},
			InsecureSkipVerify: true, // a test certificate that signs itself
		})
		if err != nil {
			t.Fatal(err)
		}
		c := rpc.NewClient(conn, nfs4.Program, nfs4.Version)
		defer c.Close()
		_, err = c.Call(0, nil)
		return err
	}
	for _, name := range []string{"writer", "reader"} {
		if err := call(name); err != nil {
			t.Errorf("a call of %s: %v", name, err)
		}
	}
	if err := call("stranger"); err == nil {
		t.Error("a peer that gets no export was answered")
	}
	mu.Lock()
	if len(exported) != 2 || exported["writer"] == nil || exported["writer"].ReadOnly || exported["reader"] == nil || !exported["reader"].ReadOnly {
		t.Errorf("the exports that were asked for: %v", exported)
	}
	mu.Unlock()

	// It is the NFS front end of the server, with its metrics.
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			found = found || m.Name == "nfs4s3.nfs.clients"
		}
	}
	if !found {
		t.Error("no metrics of the state of NFS")
	}
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve ended with %v", err)
		}
	case <-time.After(time.Minute):
		t.Fatal("Serve did not return")
	}
}
