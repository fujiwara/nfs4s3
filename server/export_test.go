package server_test

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/metastore/memstore"
	"github.com/fujiwara/nfs4s3/nfs4"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/rpc"
	"github.com/fujiwara/nfs4s3/server"
	"github.com/fujiwara/nfs4s3/vfs"
	"github.com/fujiwara/nfs4s3/xdr"
)

// nfsClient speaks as much NFSv4.1 as the tests of the options need: a
// session, the root, attributes, and making a directory.
type nfsClient struct {
	t       *testing.T
	rpc     *rpc.Client
	session []byte
	seq     uint32
}

// The numbers of the protocol (RFC 8881).
const (
	opCreate        = 6
	opGetattr       = 9
	opPutrootfh     = 24
	opExchangeID    = 42
	opCreateSession = 43
	opSequence      = 53
	attrFileid      = 20
	attrOwner       = 36
	attrOwnerGroup  = 37
	nf4Dir          = 2
)

// compound sends operations and returns the status of the request and a
// decoder at the results, after the header of the reply.
func (c *nfsClient) compound(ops int, args func(e *xdr.Encoder)) (uint32, *xdr.Decoder) {
	c.t.Helper()
	e := xdr.NewEncoder(nil)
	e.String("")
	e.Uint32(1) // minor version
	e.Uint32(uint32(ops))
	args(e)
	reply, err := c.rpc.Call(1, e.Bytes())
	if err != nil {
		c.t.Fatalf("COMPOUND: %v", err)
	}
	d := xdr.NewDecoder(reply)
	status := d.Uint32()
	d.Opaque(1024)
	d.Uint32() // number of results
	return status, d
}

func dialNFS(t *testing.T, addr string) *nfsClient {
	t.Helper()
	rc, err := rpc.Dial(addr, nfs4.Program, nfs4.Version)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rc.Close() })
	// Who the client says it is.
	rc.Cred = rpc.Cred{Flavor: rpc.AuthSys, Machine: "test", UID: 1000, GID: 1000}
	c := &nfsClient{t: t, rpc: rc}
	status, d := c.compound(1, func(e *xdr.Encoder) {
		e.Uint32(opExchangeID)
		e.Fixed(make([]byte, 8))
		e.String(t.Name())
		e.Uint32(0) // flags
		e.Uint32(0) // no state protection
		e.Uint32(0) // no implementation ID
	})
	if status != nfs4.OK {
		t.Fatalf("EXCHANGE_ID: status %d", status)
	}
	d.Uint32()
	d.Uint32()
	clientID, seq := d.Uint64(), d.Uint32()
	channel := func(e *xdr.Encoder) {
		e.Uint32(0)
		e.Uint32(1 << 20)
		e.Uint32(1 << 20)
		e.Uint32(1 << 16)
		e.Uint32(16)
		e.Uint32(1)
		e.Uint32(0)
	}
	status, d = c.compound(1, func(e *xdr.Encoder) {
		e.Uint32(opCreateSession)
		e.Uint64(clientID)
		e.Uint32(seq)
		e.Uint32(0)
		channel(e)
		channel(e)
		e.Uint32(0) // callback program
		e.Uint32(0) // no security parameters
	})
	if status != nfs4.OK {
		t.Fatalf("CREATE_SESSION: status %d", status)
	}
	d.Uint32()
	d.Uint32()
	c.session = append([]byte(nil), d.Fixed(16)...)
	return c
}

// sequence encodes the SEQUENCE that begins a request.
func (c *nfsClient) sequence(e *xdr.Encoder) {
	c.seq++
	e.Uint32(opSequence)
	e.Fixed(c.session)
	e.Uint32(c.seq)
	e.Uint32(0)
	e.Uint32(0)
	e.Bool(false)
}

// skipSequence reads the result of SEQUENCE.
func skipSequence(d *xdr.Decoder) {
	d.Uint32()
	d.Uint32()
	d.Fixed(16)
	for range 5 {
		d.Uint32()
	}
}

func getattr(e *xdr.Encoder, attrs ...int) {
	e.Uint32(opGetattr)
	words := make([]uint32, 2)
	for _, a := range attrs {
		words[a/32] |= 1 << (a % 32)
	}
	e.Uint32(2)
	e.Uint32(words[0])
	e.Uint32(words[1])
}

// attrList returns a decoder at the values of a GETATTR result.
func attrList(d *xdr.Decoder) *xdr.Decoder {
	d.Uint32()
	d.Uint32()
	for range d.Count(4) {
		d.Uint32()
	}
	return xdr.NewDecoder(d.Opaque(1 << 16))
}

// rootFileid returns the inode that the client sees as the root.
func (c *nfsClient) rootFileid() uint64 {
	c.t.Helper()
	status, d := c.compound(3, func(e *xdr.Encoder) {
		c.sequence(e)
		e.Uint32(opPutrootfh)
		getattr(e, attrFileid)
	})
	if status != nfs4.OK {
		c.t.Fatalf("PUTROOTFH, GETATTR: status %d", status)
	}
	skipSequence(d)
	d.Uint32()
	d.Uint32()
	return attrList(d).Uint64()
}

// mkdir makes a directory in the root and returns the status, and the owner
// and group of the directory when it was made.
func (c *nfsClient) mkdir(name string) (status uint32, owner, group string) {
	c.t.Helper()
	status, d := c.compound(4, func(e *xdr.Encoder) {
		c.sequence(e)
		e.Uint32(opPutrootfh)
		e.Uint32(opCreate)
		e.Uint32(nf4Dir)
		e.String(name)
		e.Uint32(0) // no attributes
		e.Uint32(0)
		getattr(e, attrOwner, attrOwnerGroup)
	})
	if status != nfs4.OK {
		return status, "", ""
	}
	skipSequence(d)
	d.Uint32()
	d.Uint32()
	// CREATE: the change of the directory and the attributes it set.
	d.Uint32()
	d.Uint32()
	d.Bool()
	d.Uint64()
	d.Uint64()
	for range d.Count(4) {
		d.Uint32()
	}
	a := attrList(d)
	return status, a.String(255), a.String(255)
}

// serveExport runs a server with the options on a file system that has the
// directory /a/b, and returns the address, the inode of b, and what waits
// for the server to end.
func serveExport(t *testing.T, ctx context.Context, modify func(*server.Options)) (addr string, b uint64, wait func() error) {
	t.Helper()
	t.Setenv("OTEL_SDK_DISABLED", "true")
	disk, objects := memstore.NewDisk(), objstore.NewMemory()
	meta := memstore.Open(disk)
	if err := vfs.Mkfs(ctx, meta, vfs.MkfsOptions{Mode: 0o1777, Quota: true}); err != nil {
		t.Fatal(err)
	}
	fs, err := vfs.Open(ctx, meta, objects, vfs.Options{FSID: "own", FlushInterval: -1, GCInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	cred := vfs.Cred{UID: 1000, GID: 1000}
	dir, _, err := fs.Mkdir(ctx, cred, vfs.RootIno, "a", 0o755)
	if err != nil {
		t.Fatal(err)
	}
	sub, _, err := fs.Mkdir(ctx, cred, dir.Ino, "b", 0o777)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := fs.Create(ctx, cred, dir.Ino, "file", 0o644, true); err != nil {
		t.Fatal(err)
	}
	if err := fs.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := meta.Close(ctx); err != nil {
		t.Fatal(err)
	}

	listening := make(chan net.Addr, 1)
	opts := server.Options{
		FSID:          "own",
		Logger:        slog.New(slog.DiscardHandler),
		Listen:        "127.0.0.1:0",
		FlushInterval: time.Second,
		OnListen:      func(a net.Addr) { listening <- a },
	}
	modify(&opts)
	opened := false
	done := make(chan error, 1)
	go func() {
		done <- server.Serve(ctx, opts, func(context.Context, *server.Env) (*server.Stores, error) {
			opened = true
			return &server.Stores{Meta: memstore.Open(disk), Objects: objects}, nil
		})
	}()
	wait = func() error {
		t.Helper()
		select {
		case err := <-done:
			if !opened && err == nil {
				t.Error("the server ended before it opened the stores, without an error")
			}
			return err
		case <-time.After(time.Minute):
			t.Fatal("Serve did not return")
			return nil
		}
	}
	select {
	case a := <-listening:
		return a.String(), sub.Ino, wait
	case err := <-done:
		// For the tests of options that are refused.
		done <- err
		if opened {
			return "opened", sub.Ino, wait
		}
		return "", sub.Ino, wait
	case <-time.After(time.Minute):
		t.Fatal("the server does not listen")
		return "", 0, nil
	}
}

// TestExportOptions: the options of the command for what the clients get.
// The semantics are tested with the NFS server; this is that the options
// get there.
func TestExportOptions(t *testing.T) {
	uid, gid := uint32(1234), uint32(5678)
	t.Run("root and credentials", func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		addr, b, wait := serveExport(t, ctx, func(o *server.Options) {
			o.ExportRoot, o.ExportUID, o.ExportGID = "/a//b/", &uid, &gid
		})
		if addr == "" || addr == "opened" {
			t.Fatalf("the server did not start: %v", wait())
		}
		c := dialNFS(t, addr)
		if got := c.rootFileid(); got != b {
			t.Errorf("the root is inode %d, want %d", got, b)
		}
		status, owner, group := c.mkdir("new")
		if status != nfs4.OK || owner != "1234" || group != "5678" {
			t.Errorf("a directory made by a client that says it is 1000: status %d, owner %s:%s, want 1234:5678", status, owner, group)
		}
		stop()
		if err := wait(); err != nil {
			t.Errorf("Serve ended with %v", err)
		}
	})
	t.Run("read-only", func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		addr, _, wait := serveExport(t, ctx, func(o *server.Options) { o.ReadOnly = true })
		if addr == "" || addr == "opened" {
			t.Fatalf("the server did not start: %v", wait())
		}
		c := dialNFS(t, addr)
		if got := c.rootFileid(); got != vfs.RootIno {
			t.Errorf("the root is inode %d, want that of the file system", got)
		}
		if status, _, _ := c.mkdir("new"); status != nfs4.ErrRofs {
			t.Errorf("making a directory: status %d, want %d", status, nfs4.ErrRofs)
		}
		stop()
		if err := wait(); err != nil {
			t.Errorf("Serve ended with %v", err)
		}
	})
	t.Run("without them", func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		addr, _, wait := serveExport(t, ctx, func(*server.Options) {})
		c := dialNFS(t, addr)
		if got := c.rootFileid(); got != vfs.RootIno {
			t.Errorf("the root is inode %d, want that of the file system", got)
		}
		if status, owner, group := c.mkdir("new"); status != nfs4.OK || owner != "1000" || group != "1000" {
			t.Errorf("a directory made by a client that says it is 1000: status %d, owner %s:%s", status, owner, group)
		}
		stop()
		if err := wait(); err != nil {
			t.Errorf("Serve ended with %v", err)
		}
	})

	// A root that is not there, or is no directory, is found when the
	// file system is open; the rest before, so that a server that
	// cannot start takes the file system from nobody.
	for name, tc := range map[string]struct {
		modify func(*server.Options)
		opens  bool
		want   string
		is     error
	}{
		"a root that is missing":                   {modify: func(o *server.Options) { o.ExportRoot = "/a/missing" }, opens: true, is: vfs.ErrNotExist},
		"a root that is a file":                    {modify: func(o *server.Options) { o.ExportRoot = "/a/file" }, opens: true, is: vfs.ErrNotDir},
		"a root below a file":                      {modify: func(o *server.Options) { o.ExportRoot = "/a/file/x" }, opens: true, is: vfs.ErrNotDir},
		"a path with ..":                           {modify: func(o *server.Options) { o.ExportRoot = "/a/b/../b" }, opens: true, is: vfs.ErrInvalid},
		"a path that is not absolute":              {modify: func(o *server.Options) { o.ExportRoot = "a/b" }, want: "not a path from the root"},
		"a UID without a GID":                      {modify: func(o *server.Options) { o.ExportUID = &uid }, want: "given together"},
		"a GID without a UID":                      {modify: func(o *server.Options) { o.ExportGID = &gid }, want: "given together"},
		"no write-back cache without a FUSE mount": {modify: func(o *server.Options) { o.FuseNoWritebackCache = true }, want: "needs --fuse-mount"},
		"with a FUSE mount":                        {modify: func(o *server.Options) { o.ReadOnly, o.FuseMount = true, t.TempDir() }, want: "not for a FUSE mount"},
		"with another front end":                   {modify: func(o *server.Options) { o.ReadOnly, o.Frontend = true, &ownFrontend{} }, want: "not for another front end"},
		"with exports per connection, by a pointer": {modify: func(o *server.Options) {
			o.ExportRoot = "/a"
			o.Frontend = &server.NFS{Export: func(net.Conn) (*nfs4.Export, error) { return nil, nil }}
		}, want: "decides for each connection"},
		"with exports per connection": {modify: func(o *server.Options) {
			o.ExportRoot = "/a"
			o.Frontend = server.NFS{Export: func(net.Conn) (*nfs4.Export, error) { return nil, nil }}
		}, want: "decides for each connection"},
	} {
		t.Run(name, func(t *testing.T) {
			addr, _, wait := serveExport(t, t.Context(), tc.modify)
			if addr != "" && addr != "opened" {
				t.Fatal("the server serves")
			}
			err := wait()
			if err == nil || (tc.want != "" && !strings.Contains(err.Error(), tc.want)) || (tc.is != nil && !errors.Is(err, tc.is)) {
				t.Errorf("Serve ended with %v", err)
			}
			if opened := addr == "opened"; opened != tc.opens {
				t.Errorf("the stores were opened: %v, want %v", opened, tc.opens)
			}
		})
	}
}
