package nfs4

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/rpc"
	"github.com/fujiwara/nfs4s3/vfs"
	"github.com/fujiwara/nfs4s3/xdr"
)

// exportServer is a server whose connections get what the test says.
type exportServer struct {
	*testServer
	// next is what the next connection gets. The server takes it when
	// it accepts the connection, so a test hands one over for every
	// connection it makes, and uses the connection before it makes the
	// next one.
	next chan exportOrError
}

type exportOrError struct {
	export *Export
	err    error
}

func startExportServer(t *testing.T, stores *testStores, clock *fakeClock) *exportServer {
	t.Helper()
	next := make(chan exportOrError, 1)
	cfg := Config{Export: func(net.Conn) (*Export, error) {
		x := <-next
		return x.export, x.err
	}}
	if clock != nil {
		cfg.Now, cfg.LeaseTime = clock.Now, time.Hour
	}
	return &exportServer{testServer: startTestServer(t, stores.open(t), cfg), next: next}
}

// dialAs connects a client that gets x, without a session.
func (s *exportServer) dialAs(t *testing.T, cred rpc.Cred, x *Export) *testClient {
	t.Helper()
	s.next <- exportOrError{export: x}
	return s.dial(t, cred)
}

// as connects a client that gets x, with a session of an owner of its own.
func (s *exportServer) as(t *testing.T, cred rpc.Cred, x *Export) *testClient {
	t.Helper()
	c := s.dialAs(t, cred, x)
	c.newSession(t.Name()+"/"+time.Now().String(), verifier{1})
	return c
}

// ino returns the inode of a path below the root of the file system.
func (s *testServer) ino(t *testing.T, names ...string) uint64 {
	t.Helper()
	ino := uint64(vfs.RootIno)
	for _, name := range names {
		a, err := s.fs.Lookup(t.Context(), vfs.Cred{Checked: true}, ino, name)
		if err != nil {
			t.Fatalf("lookup of %q: %v", name, err)
		}
		ino = a.Ino
	}
	return ino
}

// TestExportRoot: the clients of an export see a directory as the root, and
// get to nothing above or beside it: not by the parent, and not by a file
// handle from elsewhere.
func TestExportRoot(t *testing.T) {
	s := startExportServer(t, newTestStores(t), nil)
	whole := s.as(t, alice, nil)
	var wholeA, wholeSub, wholeB []byte
	whole.ok(putrootfh(), mkdir("a", 0o755), getfh(&wholeA), mkdir("sub", 0o755), getfh(&wholeSub))
	whole.ok(putrootfh(), mkdir("b", 0o755), getfh(&wholeB), mkdir("secret", 0o755))
	a, b := s.ino(t, "a"), s.ino(t, "b")

	c := s.as(t, alice, &Export{Root: a})
	var root, sub, back []byte
	var got attrs
	c.ok(putrootfh(), getfh(&root), c.getattr(&got))
	if got.fileid != a {
		t.Errorf("the root of the export is inode %d, want %d", got.fileid, a)
	}
	c.fail(ErrNoent, putrootfh(), lookupp())
	c.fail(ErrNoent, putrootfh(), lookup("b"))
	c.ok(putrootfh(), lookup("sub"), getfh(&sub), lookupp(), getfh(&back))
	if !bytes.Equal(back, root) {
		t.Error("the parent of a directory in the root of the export is not that root")
	}

	// The handles of the file system as a whole are not handles of the
	// export, also for what is inside it; nor the other way around, nor
	// are those of another export.
	for name, fh := range map[string][]byte{"outside": wholeB, "the root": wholeA, "inside": wholeSub} {
		if r := c.run(putfh(fh)); r.status != ErrBadhandle {
			t.Errorf("a handle of the whole file system for a directory %s the export: status %d", name, r.status)
		}
	}
	whole.fail(ErrBadhandle, putfh(sub))
	other := s.as(t, alice, &Export{Root: b})
	other.fail(ErrBadhandle, putfh(sub))
	var otherRoot []byte
	other.ok(putrootfh(), getfh(&otherRoot))
	c.fail(ErrBadhandle, putfh(otherRoot))

	// Another connection of the same export has the same handles, as
	// a client that connects again must.
	again := s.as(t, alice, &Export{Root: a})
	again.ok(putfh(sub), lookupp(), getfh(&back))
	if !bytes.Equal(back, root) {
		t.Error("another connection of the export has other handles")
	}

	// Someone who sees more moves a directory out of the export. Its
	// handle still names it, but there is no way up from it.
	c.ok(putfh(sub), mkdir("deep", 0o755))
	var deep []byte
	c.ok(putfh(sub), lookup("deep"), getfh(&deep))
	whole.ok(putfh(wholeA), savefh(), putfh(wholeB), rename("sub", "moved"))
	c.fail(ErrNoent, putrootfh(), lookup("sub"))
	c.ok(putfh(sub), c.getattr(&got))
	c.fail(ErrNoent, putfh(sub), lookupp())
	c.fail(ErrNoent, putfh(deep), lookupp())
	// Moved back, it has its parents again.
	whole.ok(putfh(wholeB), savefh(), putfh(wholeA), rename("moved", "sub"))
	c.ok(putfh(deep), lookupp(), lookupp(), getfh(&back))
	if !bytes.Equal(back, root) {
		t.Error("a directory that was moved back into the export does not lead to its root")
	}
	// The parent of a file is no more there than without an export.
	fh, _ := c.createFile("f", shareAccessBoth, shareDenyNone)
	c.fail(ErrNotdir, putfh(fh), lookupp())
}

// TestExportCred: every request of an export with credentials acts as
// them, whoever the client says it is.
func TestExportCred(t *testing.T) {
	s := startExportServer(t, newTestStores(t), nil)
	whole := s.as(t, alice, nil)
	whole.ok(putrootfh(), mkdir("private", 0o700), mkdir("inside", 0o755))

	// The client says that it is alice, to whom the directory belongs.
	c := s.as(t, alice, &Export{Cred: &vfs.Cred{UID: 2000, GID: 2000}})
	c.fail(ErrAccess, putrootfh(), lookup("private"), lookup("inside"))
	fh, _ := c.createFile("f", shareAccessBoth, shareDenyNone)
	var got attrs
	c.ok(putfh(fh), c.getattr(&got))
	if got.owner != "2000" || got.group != "2000" {
		t.Errorf("a file created through the export belongs to %s:%s, want 2000:2000", got.owner, got.group)
	}
	// Without the credentials of the export it is who the client says.
	whole.ok(putrootfh(), lookup("private"), lookup("inside"))
}

// TestExportReadOnly: a read-only export reads, and changes nothing.
func TestExportReadOnly(t *testing.T) {
	s := startExportServer(t, newTestStores(t), nil)
	whole := s.as(t, alice, nil)
	fh, id := whole.createFile("f", shareAccessBoth, shareDenyNone)
	var w writeResult
	whole.ok(putfh(fh), write(id, 0, fileSync4, []byte("content"), &w), closeOp(id))
	whole.ok(putrootfh(), mkdir("d", 0o777))
	before, err := s.fs.GetAttr(t.Context(), vfs.RootIno)
	if err != nil {
		t.Fatal(err)
	}

	c := s.as(t, alice, &Export{ReadOnly: true})
	var rootFH, fileFH []byte
	c.ok(putrootfh(), getfh(&rootFH), lookup("f"), getfh(&fileFH))
	var res openResult
	var data []byte
	var eof bool
	c.ok(putrootfh(), open(openArgs{access: shareAccessRead, name: "f"}, &res), read(res.stateid, 0, 100, &data, &eof))
	c.ok(putfh(fileFH), read(anonymousStateid, 0, 100, &data, &eof))
	if string(data) != "content" {
		t.Errorf("read %q", data)
	}
	var supported, granted uint32
	c.ok(putfh(fileFH), access(access4Read|access4Modify|access4Extend, &supported, &granted))
	if granted != access4Read {
		t.Errorf("ACCESS grants %#x on a file of a read-only export, want reading only", granted)
	}

	mode := uint32(0o600)
	for name, ops := range map[string][]op{
		"MKDIR":           {putrootfh(), mkdir("new", 0o755)},
		"OPEN to create":  {putrootfh(), open(openArgs{access: shareAccessRead, create: true, createMode: createUnchecked, name: "new"}, &res)},
		"OPEN of a file":  {putrootfh(), open(openArgs{access: shareAccessRead, create: true, createMode: createUnchecked, name: "f"}, &res)},
		"OPEN to write":   {putrootfh(), open(openArgs{access: shareAccessBoth, name: "f"}, &res)},
		"WRITE":           {putfh(fileFH), write(anonymousStateid, 0, fileSync4, []byte("x"), &w)},
		"SETATTR":         {putfh(fileFH), setattr(anonymousStateid, setAttrs{mode: &mode})},
		"REMOVE":          {putrootfh(), remove("f", nil)},
		"RENAME":          {putrootfh(), savefh(), rename("f", "g")},
		"LINK":            {putfh(fileFH), savefh(), putrootfh(), link("l")},
		"SETXATTR":        {putfh(fileFH), setxattr(0, "user.x", []byte("v"))},
		"CREATE in a dir": {putrootfh(), lookup("d"), mkdir("new", 0o755)},
	} {
		c.minor = 2
		if r := c.run(ops...); r.status != ErrRofs {
			t.Errorf("%s through a read-only export: status %d, want %d", name, r.status, ErrRofs)
		}
	}
	after, err := s.fs.GetAttr(t.Context(), vfs.RootIno)
	if err != nil {
		t.Fatal(err)
	}
	if after.Change != before.Change {
		t.Error("the root has changed")
	}
	whole.ok(putfh(fh), read(anonymousStateid, 0, 100, &data, &eof))
	if string(data) != "content" {
		t.Errorf("the file holds %q afterwards", data)
	}
}

// TestExportClients: a client of one export is another client than one of
// the same name under another root, and nobody uses the sessions of a client
// of another export.
func TestExportClients(t *testing.T) {
	s := startExportServer(t, newTestStores(t), nil)
	whole := s.as(t, alice, nil)
	whole.ok(putrootfh(), mkdir("a", 0o777))
	whole.ok(putrootfh(), mkdir("b", 0o777))
	a, b := s.ino(t, "a"), s.ino(t, "b")

	c1 := s.dialAs(t, alice, &Export{Root: a})
	c1.newSession("host", verifier{1})
	fh, id := c1.createFile("f", shareAccessBoth, shareDenyBoth)

	// The same name with another verifier is the same client after a
	// restart, whose state goes: under the same root.
	c2 := s.dialAs(t, alice, &Export{Root: b})
	c2.newSession("host", verifier{2})
	// A name that looks like the one the server keeps for c1.
	c3 := s.dialAs(t, alice, nil)
	c3.newSession((&export{scope: scopeOf(a, nil, false, vfs.AsyncDefault)}).clientOwner("host"), verifier{3})
	var w writeResult
	c1.ok(putfh(fh), write(id, 0, fileSync4, []byte("still open"), &w))
	// The same root with other credentials, or read-only, or with
	// something else that waits for S3, is another export: a client that
	// was told it is the same client would use one connection for both.
	for i, x := range []*Export{
		{Root: a, ReadOnly: true},
		{Root: a, Cred: &vfs.Cred{UID: 2000, GID: 2000}},
		{Root: a, Cred: &vfs.Cred{UID: 2000, GID: 2001}},
		{Root: a, Cred: &vfs.Cred{UID: 2001, GID: 2000}},
		{Root: a, Cred: &vfs.Cred{UID: 2000, GID: 2000, Groups: []uint32{7}}},
		{Root: a, Cred: &vfs.Cred{UID: 2000, GID: 2000}, ReadOnly: true},
		{ReadOnly: true},
		{Root: a, Async: vfs.AsyncAll},
		{Root: a, Async: vfs.AsyncNamespace},
		{Root: a, Async: vfs.AsyncNone},
		{Async: vfs.AsyncAll},
	} {
		c := s.dialAs(t, alice, x)
		c.newSession("host", verifier{byte(10 + i)})
	}
	c1.ok(putfh(fh), write(id, 0, fileSync4, []byte("still open"), &w))
	if st := s.srv.Stats(); st.Clients != 15 || st.Opens != 1 {
		t.Errorf("%d clients and %d opens, want 15 and 1", st.Clients, st.Opens)
	}

	// The session and the client ID of c1 are nothing to c2.
	stolen := *c2
	stolen.session, stolen.seq = c1.session, c1.seq
	if r := stolen.raw(1, stolen.sequence(stolen.seq+1, 0), putrootfh()); r.status != ErrBadsession {
		t.Errorf("SEQUENCE on a session of a client of another export: status %d", r.status)
	}
	var session sessionID
	var fore channelAttrs
	if r := c2.raw(1, createSession(c1.clientID, 2, defaultFore, &session, &fore)); r.status != ErrStaleClientid {
		t.Errorf("CREATE_SESSION for a client of another export: status %d", r.status)
	}
	for name, num := range map[string]uint32{"DESTROY_SESSION": opDestroySession, "BIND_CONN_TO_SESSION": opBindConnToSession} {
		r := c2.raw(1, op{num: num, args: func(e *xdr.Encoder) {
			e.Fixed(c1.session[:])
			if num == opBindConnToSession {
				e.Uint32(cdfc4Fore)
				e.Bool(false)
			}
		}})
		if r.status != ErrBadsession {
			t.Errorf("%s on a session of a client of another export: status %d", name, r.status)
		}
	}
	if r := c2.raw(1, op{num: opDestroyClientid, args: func(e *xdr.Encoder) { e.Uint64(c1.clientID) }}); r.status != ErrStaleClientid {
		t.Errorf("DESTROY_CLIENTID of a client of another export: status %d", r.status)
	}
	c1.ok(putfh(fh), write(id, 0, fileSync4, []byte("still open"), &w))

	// And of the same export it is the client again, whose state goes.
	c4 := s.dialAs(t, alice, &Export{Root: a})
	c4.newSession("host", verifier{4})
	if st := s.srv.Stats(); st.Clients != 15 || st.Opens != 0 {
		t.Errorf("%d clients and %d opens after the client came again, want 15 and 0", st.Clients, st.Opens)
	}
}

// TestExportReclaim: after a restart, the client of an export takes back
// what it had, and a client of the same name under another root does not.
func TestExportReclaim(t *testing.T) {
	stores := newTestStores(t)
	clock := newFakeClock()
	s := startExportServer(t, stores, clock)
	whole := s.as(t, alice, nil)
	whole.ok(putrootfh(), mkdir("a", 0o777))
	whole.ok(putrootfh(), mkdir("b", 0o777))
	a, b := s.ino(t, "a"), s.ino(t, "b")
	c := s.dialAs(t, alice, &Export{Root: a})
	c.newSession("host", verifier{1})
	fh, _ := c.createFile("f", shareAccessBoth, shareDenyBoth)

	clock.advance(time.Minute)
	s = startExportServer(t, stores, clock)
	other := s.dialAs(t, alice, &Export{Root: b})
	other.sessionOnly("host", verifier{1})
	var res openResult
	var otherRoot []byte
	other.ok(putrootfh(), getfh(&otherRoot))
	other.fail(ErrNoGrace, putfh(otherRoot), open(openArgs{access: shareAccessRead, claim: claimPrevious}, &res))

	c = s.dialAs(t, alice, &Export{Root: a})
	c.sessionOnly("host", verifier{1})
	c.ok(putfh(fh), open(openArgs{access: shareAccessBoth, deny: shareDenyBoth, claim: claimPrevious}, &res))
}

// TestExportRefuses: a connection that gets no export gets no answer.
func TestExportRefuses(t *testing.T) {
	s := startExportServer(t, newTestStores(t), nil)
	s.next <- exportOrError{err: errors.New("not one of ours")}
	c := s.dial(t, alice)
	c.tolerant = true
	if r := c.raw(1, c.exchangeID("refused", verifier{1}, 0, new(uint64), new(uint32), new(uint32))); r.status != lostReply {
		t.Errorf("a request on a refused connection: status %d", r.status)
	}
	if st := s.srv.Stats(); st.Clients != 0 {
		t.Errorf("%d clients", st.Clients)
	}
	// The next one is served.
	s.as(t, alice, nil).ok(putrootfh())
}

// TestExportTimeLimit: a peer that connects and says nothing does not keep
// the function that is asked about its connection, and a connection that
// was given an export has no limit left on it.
func TestExportTimeLimit(t *testing.T) {
	asked := make(chan error, 1)
	var answers atomic.Bool
	s := startTestServer(t, newTestFS(t), Config{
		ExportTimeout: 10 * time.Millisecond,
		Export: func(conn net.Conn) (*Export, error) {
			if answers.Load() {
				return nil, nil
			}
			// As a handshake does: wait for the peer.
			_, err := conn.Read(make([]byte, 1))
			asked <- err
			return nil, err
		},
	})
	conn, err := net.Dial("tcp", s.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	select {
	case err := <-asked:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("the read of a silent connection ended with %v, want the deadline", err)
		}
	case <-time.After(time.Minute):
		t.Fatal("the read of a silent connection did not end")
	}
	// The connection is closed.
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Error("the silent connection was answered")
	}

	// One that got an export is read from for as long as it takes.
	answers.Store(true)
	c := s.connect(t, alice)
	time.Sleep(50 * time.Millisecond)
	c.ok(putrootfh())
}

// TestExportEndsWithServer: the server stops while it waits for a peer to
// say who it is.
func TestExportEndsWithServer(t *testing.T) {
	asked := make(chan struct{})
	ended := make(chan error, 1)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(newTestFS(t), Config{
		ExportTimeout: time.Hour,
		Export: func(conn net.Conn) (*Export, error) {
			close(asked)
			_, err := conn.Read(make([]byte, 1))
			ended <- err
			return nil, err
		},
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, l) }()
	conn, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	select {
	case <-asked:
	case <-time.After(time.Minute):
		t.Fatal("the server did not ask about the connection")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
	case <-time.After(time.Minute):
		t.Fatal("Serve did not return while it asked about a connection")
	}
	select {
	case err := <-ended:
		if err == nil {
			t.Error("the read of the connection succeeded")
		}
	default:
		t.Error("Serve returned before the function that was asked about the connection")
	}
}

// TestExportAsync: the changes of the clients of an export that says so are
// answered before they are in S3, and those of the other clients of the
// same file system are not.
func TestExportAsync(t *testing.T) {
	// The metadata is uploaded through the store that counts, and what
	// does not wait is uploaded when somebody waits, not by the clock.
	objs := objstore.NewInject(objstore.NewMemory())
	meta, err := sqlitestore.Open(t.Context(), sqlitestore.Options{
		ObjectStore:        objs,
		Prefix:             "fs-test/meta",
		Dir:                t.TempDir(),
		FenceCheckInterval: -1,
		LazyInterval:       time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = meta.Close(context.Background()) })
	if err := vfs.Mkfs(t.Context(), meta, vfs.MkfsOptions{Mode: 0o1777}); err != nil {
		t.Fatal(err)
	}
	s := startExportServer(t, &testStores{objs: objs, meta: meta}, nil)
	puts := func() int64 { return objs.Count(objstore.OpPut) }

	waits := s.as(t, alice, nil)
	names := s.as(t, alice, &Export{Async: vfs.AsyncNamespace})
	all := s.as(t, alice, &Export{Async: vfs.AsyncAll})
	// The first creation reserves inode numbers, which waits.
	waits.ok(putrootfh(), mkdir("first", 0o755))

	before := puts()
	names.ok(putrootfh(), mkdir("early", 0o755))
	fh, id := all.createFile("f", shareAccessBoth, shareDenyNone)
	// Too large to be stored with the metadata.
	data := bytes.Repeat([]byte("data"), 10_000)
	var (
		w writeResult
		v verifier
	)
	all.ok(putfh(fh), write(id, 0, fileSync4, data, &w), commit(&v))
	if w.committed != fileSync4 {
		t.Errorf("a synchronous write was answered as %d, want as stored (%d)", w.committed, fileSync4)
	}
	if n := puts() - before; n != 0 {
		t.Errorf("the changes of the exports that do not wait took %d uploads, want none", n)
	}

	// The same of an export whose data waits, and of one where all does.
	before = puts()
	namesFH, namesID := names.createFile("g", shareAccessBoth, shareDenyNone)
	if n := puts() - before; n != 0 {
		t.Errorf("a creation through the export whose names do not wait took %d uploads, want none", n)
	}
	names.ok(putfh(namesFH), write(namesID, 0, fileSync4, data, &w))
	if puts() == before {
		t.Error("a synchronous write through the export whose names do not wait took no upload")
	}
	before = puts()
	waits.ok(putrootfh(), mkdir("waited", 0o755))
	if puts() == before {
		t.Error("a change of a client that waits took no upload")
	}
}
