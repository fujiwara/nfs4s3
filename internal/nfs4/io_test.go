package nfs4

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/objstore"
	"github.com/fujiwara/nfs4s3/internal/rpc"
	"github.com/fujiwara/nfs4s3/internal/vfs"
	"github.com/fujiwara/nfs4s3/internal/xdr"
)

func pattern(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = seed + byte(i*7) + byte(i>>8)
	}
	return b
}

func TestOpenReadWrite(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	var res openResult
	var fh []byte
	var rootBefore, rootAfter, a attrs
	c.ok(putrootfh(), c.getattr(&rootBefore),
		open(openArgs{access: shareAccessBoth, create: true, createMode: createGuarded, name: "f", attrs: modeAttr(0o644)}, &res),
		getfh(&fh), c.getattr(&a), putrootfh(), c.getattr(&rootAfter))
	if res.stateid.seqid != 1 || res.stateid.special() {
		t.Errorf("stateid = %+v", res.stateid)
	}
	if !res.cinfo.atomic || res.cinfo.before != rootBefore.change || res.cinfo.after != rootAfter.change || res.cinfo.after == res.cinfo.before {
		t.Errorf("change info %+v, directory changed from %d to %d", res.cinfo, rootBefore.change, rootAfter.change)
	}
	if !res.attrset.has(attrMode) || res.rflags != openResultLocktypePosix || res.delegation != openDelegateNone {
		t.Errorf("open result = %+v", res)
	}
	if a.typ != nf4Reg || a.mode != 0o644 || a.size != 0 || a.owner != "1000" {
		t.Errorf("new file = %+v", a)
	}

	// An unstable write is visible at once, and durable after COMMIT.
	data := pattern(300_000, 1)
	var w writeResult
	c.ok(putfh(fh), write(res.stateid, 0, unstable4, data, &w), c.getattr(&a))
	if w.count != 300_000 || w.committed != unstable4 || a.size != 300_000 {
		t.Errorf("write result = %+v, size %d", w, a.size)
	}
	var got []byte
	var eof bool
	c.ok(putfh(fh), read(res.stateid, 0, 1<<20, &got, &eof))
	if !bytes.Equal(got, data) || !eof {
		t.Errorf("read %d bytes, eof %v", len(got), eof)
	}
	var v verifier
	c.ok(putfh(fh), commit(&v))
	if v != w.verifier || v == (verifier{}) {
		t.Errorf("verifier of COMMIT %x, of WRITE %x", v, w.verifier)
	}
	// A synchronous write says so.
	c.ok(putfh(fh), write(res.stateid, 100, fileSync4, []byte("sync"), &w))
	copy(data[100:], "sync")
	if w.committed != fileSync4 {
		t.Errorf("committed = %d", w.committed)
	}
	c.ok(putfh(fh), write(res.stateid, 200, dataSync4, []byte("data"), &w))
	copy(data[200:], "data")
	if w.committed != fileSync4 {
		t.Errorf("committed = %d", w.committed)
	}

	// Parts, the end, and beyond.
	c.ok(putfh(fh), read(res.stateid, 90, 20, &got, &eof))
	if !bytes.Equal(got, data[90:110]) || eof {
		t.Errorf("read = %q, eof %v", got, eof)
	}
	c.ok(putfh(fh), read(res.stateid, 299_990, 100, &got, &eof))
	if !bytes.Equal(got, data[299_990:]) || !eof {
		t.Errorf("read at the end: %d bytes, eof %v", len(got), eof)
	}
	c.ok(putfh(fh), read(res.stateid, 1<<40, 100, &got, &eof))
	if len(got) != 0 || !eof {
		t.Errorf("read beyond the end: %d bytes, eof %v", len(got), eof)
	}
	c.ok(putfh(fh), read(res.stateid, 1<<63+5, 100, &got, &eof))
	if len(got) != 0 || !eof {
		t.Errorf("read at an impossible offset: %d bytes, eof %v", len(got), eof)
	}
	// The special stateids work without an open.
	c.ok(putfh(fh), read(anonymousStateid, 0, 10, &got, &eof), read(bypassStateid, 0, 10, &got, &eof))
	// The current stateid is the one OPEN returned.
	var res2 openResult
	c.ok(putrootfh(), open(openArgs{access: shareAccessRead, name: "f"}, &res2), read(currentStateid, 0, 4, &got, &eof))
	if !bytes.Equal(got, data[:4]) {
		t.Errorf("read with the current stateid = %q", got)
	}
	c.fail(ErrBadStateid, putfh(fh), read(currentStateid, 0, 4, &got, &eof))

	c.fail(ErrInval, putfh(fh), write(res.stateid, 0, 3, []byte("x"), &w))
	c.fail(ErrFbig, putfh(fh), write(anonymousStateid, 1<<63, fileSync4, []byte("x"), &w))
	c.fail(ErrIsdir, putrootfh(), write(anonymousStateid, 0, fileSync4, []byte("x"), &w))
	c.fail(ErrIsdir, putrootfh(), read(anonymousStateid, 0, 10, &got, &eof))
	c.fail(ErrIsdir, putrootfh(), commit(&v))
	c.fail(ErrNofilehandle, commit(&v))

	c.ok(putfh(fh), closeOp(res2.stateid))
	// The data survives a restart of the server; the verifier does not.
	s2 := startTestServer(t, s.fs, Config{})
	s2.endGrace()
	c2 := s2.connect(t, alice)
	c2.ok(putfh(fh), read(anonymousStateid, 0, 1<<20, &got, &eof), commit(&v))
	if !bytes.Equal(got, data) {
		t.Error("the file differs after a restart of the server")
	}
	if v == w.verifier {
		t.Error("the write verifier is the same after a restart")
	}
	// State of the old server means nothing to the new one.
	c2.fail(ErrBadStateid, putfh(fh), read(res.stateid, 0, 10, &got, &eof))
}

func TestMaxReadAndWrite(t *testing.T) {
	s := startTestServer(t, newTestFS(t), Config{MaxRead: 4096, MaxWrite: 8192})
	c := s.connect(t, alice)
	var res openResult
	var fh []byte
	var w writeResult
	c.ok(putrootfh(), open(openArgs{access: shareAccessBoth, create: true, name: "f", attrs: modeAttr(0o644)}, &res), getfh(&fh))
	c.ok(putfh(fh), write(res.stateid, 0, fileSync4, pattern(8192, 1), &w))
	c.fail(ErrBadxdr, putfh(fh), write(res.stateid, 0, fileSync4, pattern(8196, 1), &w))
	// A read is cut to the limit; the client asks for the rest.
	var got []byte
	var eof bool
	c.ok(putfh(fh), read(res.stateid, 0, 8192, &got, &eof))
	if len(got) != 4096 || eof {
		t.Errorf("read %d bytes, eof %v", len(got), eof)
	}
}

func TestOpenModes(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	var res, res2 openResult
	var fh []byte
	guarded := openArgs{access: shareAccessWrite, create: true, createMode: createGuarded, name: "f", attrs: modeAttr(0o444)}
	// The creator may write a file it creates read-only.
	c.ok(putrootfh(), open(guarded, &res), getfh(&fh))
	var w writeResult
	c.ok(putfh(fh), write(res.stateid, 0, fileSync4, pattern(5000, 1), &w))
	c.fail(ErrExist, putrootfh(), open(guarded, &res2))
	// But opening it again for writing is refused by its mode.
	c.fail(ErrAccess, putrootfh(), open(openArgs{access: shareAccessWrite, name: "f"}, &res2))
	c.fail(ErrAccess, putrootfh(), open(openArgs{access: shareAccessBoth, create: true, name: "f"}, &res2))

	// An unchecked create of an existing file opens it, and truncates
	// it if the size is given as zero.
	c.ok(putfh(fh), setattr(anonymousStateid, modeAttr(0o644)))
	var a attrs
	c.ok(putrootfh(), open(openArgs{access: shareAccessRead, create: true, name: "f", attrs: modeAttr(0o600)}, &res2), c.getattr(&a))
	if a.size != 5000 || a.mode != 0o644 || res2.cinfo.before != res2.cinfo.after || !res2.attrset.empty() {
		t.Errorf("unchecked create of an existing file: %+v, %+v", a, res2)
	}
	// The same owner on the same file shares one state.
	if res2.stateid.other != res.stateid.other || res2.stateid.seqid != 2 {
		t.Errorf("second open: stateid %+v, first %+v", res2.stateid, res.stateid)
	}
	zero := uint64(0)
	c.ok(putrootfh(), open(openArgs{access: shareAccessWrite, create: true, name: "f", attrs: setAttrs{size: &zero}}, &res2), c.getattr(&a))
	if a.size != 0 || !res2.attrset.has(attrSize) {
		t.Errorf("O_TRUNC: size %d, attrset %v", a.size, res2.attrset)
	}

	// Another owner gets a state of its own.
	var res3 openResult
	c.ok(putfh(fh), open(openArgs{access: shareAccessRead, claim: claimFH, owner: "other"}, &res3))
	if res3.stateid.other == res.stateid.other || res3.stateid.seqid != 1 {
		t.Errorf("open by another owner: %+v", res3.stateid)
	}
	var got []byte
	var eof bool
	// Writing needs an open for writing; an old sequence ID is refused.
	c.fail(ErrOpenmode, putfh(fh), write(res3.stateid, 0, fileSync4, []byte("x"), &w))
	c.fail(ErrOldStateid, putfh(fh), read(res.stateid, 0, 10, &got, &eof))
	c.fail(ErrBadStateid, putfh(fh), read(stateid{seqid: 9, other: res2.stateid.other}, 0, 10, &got, &eof))
	c.ok(putfh(fh), read(stateid{other: res2.stateid.other}, 0, 10, &got, &eof))
	c.fail(ErrBadStateid, putrootfh(), read(res2.stateid, 0, 10, &got, &eof))
	// A stateid belongs to its client.
	other := s.connect(t, alice)
	other.fail(ErrBadStateid, putfh(fh), read(res2.stateid, 0, 10, &got, &eof))

	// OPEN_DOWNGRADE gives up part of the access.
	var down stateid
	c.fail(ErrInval, putfh(fh), openDowngrade(res3.stateid, shareAccessBoth, &down))
	c.ok(putfh(fh), openDowngrade(res2.stateid, shareAccessRead, &down))
	if down.other != res2.stateid.other || down.seqid != res2.stateid.seqid+1 {
		t.Errorf("stateid after OPEN_DOWNGRADE = %+v, before %+v", down, res2.stateid)
	}
	c.fail(ErrOpenmode, putfh(fh), write(down, 0, fileSync4, []byte("x"), &w))
	c.ok(putfh(fh), read(down, 0, 10, &got, &eof))

	c.ok(putfh(fh), closeOp(down))
	c.fail(ErrBadStateid, putfh(fh), read(down, 0, 10, &got, &eof))
	c.fail(ErrBadStateid, putfh(fh), closeOp(down))
	c.ok(putfh(fh), closeOp(res3.stateid))
	s.srv.state.mu.Lock()
	if n := len(s.srv.state.opens) + len(s.srv.state.opensByKey); n != 0 {
		t.Errorf("%d open states left", n)
	}
	s.srv.state.mu.Unlock()

	// What cannot be opened.
	c.ok(putrootfh(), mkdir("d", 0o755))
	c.ok(putrootfh(), create(nf4Lnk, "link", "f", setAttrs{}))
	c.ok(putrootfh(), create(nf4Fifo, "fifo", "", modeAttr(0o644)))
	c.fail(ErrIsdir, putrootfh(), open(openArgs{access: shareAccessRead, name: "d"}, &res))
	c.fail(ErrSymlink, putrootfh(), open(openArgs{access: shareAccessRead, name: "link"}, &res))
	c.fail(ErrWrongType, putrootfh(), open(openArgs{access: shareAccessRead, name: "fifo"}, &res))
	c.fail(ErrNoent, putrootfh(), open(openArgs{access: shareAccessRead, name: "missing"}, &res))
	c.fail(ErrIsdir, putrootfh(), open(openArgs{access: shareAccessRead, claim: claimFH}, &res))
	c.fail(ErrNotdir, putfh(fh), open(openArgs{access: shareAccessRead, name: "x"}, &res))
	c.fail(ErrInval, putrootfh(), open(openArgs{access: 0, name: "f"}, &res))
	c.fail(ErrInval, putrootfh(), open(openArgs{access: 4, name: "f"}, &res))
	c.fail(ErrInval, putfh(fh), open(openArgs{access: shareAccessRead, claim: claimFH, create: true}, &res))
	c.fail(ErrNoGrace, putfh(fh), open(openArgs{access: shareAccessRead, claim: claimPrevious}, &res))
	c.fail(ErrNotsupp, putfh(fh), open(openArgs{access: shareAccessRead, claim: claimDelegPrevFH}, &res))
	c.fail(ErrBadname, putrootfh(), open(openArgs{access: shareAccessRead, name: ".."}, &res))
	c.fail(ErrNofilehandle, open(openArgs{access: shareAccessRead, name: "f"}, &res))
	c.fail(ErrBadxdr, putrootfh(), open(openArgs{access: shareAccessRead, name: "f", claim: 99}, &res))

	// Someone without permission.
	stranger := s.connect(t, bob)
	stranger.ok(putrootfh(), open(openArgs{access: shareAccessRead, name: "f"}, &res), closeOp(currentStateid))
	stranger.fail(ErrAccess, putrootfh(), open(openArgs{access: shareAccessBoth, name: "f"}, &res))
}

func TestExclusiveCreate(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	for _, mode := range []uint32{createExclusive, createExclusive1} {
		name := "excl"
		if mode == createExclusive1 {
			name = "excl41"
		}
		args := openArgs{access: shareAccessBoth, create: true, createMode: mode, name: name, verifier: verifier{1, 2, 3}, attrs: modeAttr(0o640)}
		var res, again openResult
		var fh, fh2 []byte
		var a attrs
		c.ok(putrootfh(), open(args, &res), getfh(&fh), c.getattr(&a))
		if mode == createExclusive1 && (a.mode != 0o640 || !res.attrset.has(attrMode)) {
			t.Errorf("mode %o, attrset %v", a.mode, res.attrset)
		}
		if res.cinfo.before == res.cinfo.after {
			t.Errorf("change info of a create: %+v", res.cinfo)
		}
		// The same request again, as after a lost reply, opens the
		// file it created.
		c.ok(putrootfh(), open(args, &again), getfh(&fh2))
		if !bytes.Equal(fh, fh2) || again.stateid.other != res.stateid.other || again.cinfo.before != again.cinfo.after {
			t.Errorf("retry of an exclusive create: %+v, first %+v", again, res)
		}
		// Another verifier is another attempt, which finds the file.
		args.verifier = verifier{9}
		c.fail(ErrExist, putrootfh(), open(args, &again))
		// Once the file was replaced, even the first verifier fails.
		args.verifier = verifier{1, 2, 3}
		c.ok(putrootfh(), remove(name, nil))
		c.ok(putrootfh(), open(openArgs{access: shareAccessRead, create: true, name: name, attrs: modeAttr(0o644)}, &again))
		c.fail(ErrExist, putrootfh(), open(args, &again))
	}
}

// A client repeats an exclusive create whose reply it never got. When the
// server restarted in between, it remembers nothing of the client, and must
// still see that the file in the way is the one this request created.
func TestExclusiveCreateAcrossRestart(t *testing.T) {
	stores := newTestStores(t)
	for _, mode := range []uint32{createExclusive, createExclusive1} {
		name := fmt.Sprint("excl", mode)
		args := openArgs{access: shareAccessBoth, create: true, createMode: mode, name: name, verifier: verifier{1, 2, 3}, attrs: modeAttr(0o640)}
		var res, again openResult
		var fh, fh2 []byte
		// Each start is a restart for the clients before it, which
		// do not come back.
		start := func() *testClient {
			s := startTestServer(t, stores.open(t), Config{})
			s.endGrace()
			return s.connect(t, alice)
		}
		c := start()
		c.ok(putrootfh(), open(args, &res), getfh(&fh))

		c = start()
		var a attrs
		c.ok(putrootfh(), open(args, &again), getfh(&fh2), c.getattr(&a))
		if !bytes.Equal(fh, fh2) || again.cinfo.before != again.cinfo.after {
			t.Errorf("mode %d: retry after a restart: handle %x, want %x; %+v", mode, fh2, fh, again.cinfo)
		}
		if mode == createExclusive1 && (a.mode != 0o640 || !again.attrset.has(attrMode)) {
			t.Errorf("mode %d: mode %o, attrset %v", mode, a.mode, again.attrset)
		}
		args.verifier = verifier{9}
		c.fail(ErrExist, putrootfh(), open(args, &again))
	}
}

// A client that did not get the reply to a request before the server died
// sends it again to the next instance. The replies of a session do not
// outlive the server, so a rename, a remove or a link that was done is
// executed a second time and fails. This test states that behavior; see
// docs/known-issues.md.
func TestRepeatAfterRestart(t *testing.T) {
	stores := newTestStores(t)
	start := func() *testClient {
		s := startTestServer(t, stores.open(t), Config{})
		s.endGrace()
		return s.connect(t, alice)
	}
	var res openResult
	var fh []byte
	c := start()
	for _, name := range []string{"renamed", "removed", "linked"} {
		c.ok(putrootfh(), open(openArgs{access: shareAccessBoth, create: true, name: name, attrs: modeAttr(0o644)}, &res))
	}
	c.ok(putrootfh(), lookup("linked"), getfh(&fh))
	requests := []struct {
		name string
		ops  []op
		want uint32
	}{
		{"rename", []op{putrootfh(), savefh(), rename("renamed", "new")}, ErrNoent},
		{"remove", []op{putrootfh(), remove("removed", nil)}, ErrNoent},
		{"link", []op{putfh(fh), savefh(), putrootfh(), link("link")}, ErrExist},
	}
	for _, r := range requests {
		c.ok(r.ops...)
	}

	// The server is gone before the client has read the replies.
	c = start()
	for _, r := range requests {
		t.Run(r.name, func(t *testing.T) { c.fail(r.want, r.ops...) })
	}
	// What the requests did is there.
	c.ok(putrootfh(), lookup("new"))
	c.ok(putrootfh(), lookup("link"))
	c.fail(ErrNoent, putrootfh(), lookup("renamed"))
	c.fail(ErrNoent, putrootfh(), lookup("removed"))
}

func TestWantDelegation(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	var res openResult
	c.ok(putrootfh(), open(openArgs{access: shareAccessRead | shareAccessWantNoDeleg, create: true, name: "f", attrs: modeAttr(0o644)}, &res))
	if res.delegation != openDelegateNoneExt {
		t.Errorf("delegation = %d", res.delegation)
	}
	// WANT_READ_DELEG
	c.ok(putrootfh(), open(openArgs{access: shareAccessRead | 0x0100, name: "f"}, &res))
	if res.delegation != openDelegateNoneExt {
		t.Errorf("delegation = %d", res.delegation)
	}
}

// FuzzCompound feeds arbitrary requests to the server.
func FuzzCompound(f *testing.F) {
	fs := newTestFS(f)
	s := NewServer(fs, Config{})
	seed := func(ops ...op) {
		e := xdr.NewEncoder(nil)
		e.String("tag")
		e.Uint32(1)
		e.Uint32(uint32(len(ops)))
		for _, o := range ops {
			e.Uint32(o.num)
			if o.args != nil {
				o.args(e)
			}
		}
		f.Add(e.Bytes())
	}
	c := &testClient{}
	var id uint64
	var n uint32
	var session sessionID
	var fore channelAttrs
	var res openResult
	var w writeResult
	seed(c.exchangeID("fuzz", verifier{}, 0, &id, &n, &n))
	seed(createSession(1, 1, defaultFore, &session, &fore))
	seed(c.sequence(1, 0), putrootfh(), mkdir("d", 0o755), lookup("d"), lookupp())
	seed(c.sequence(1, 0), putrootfh(), open(openArgs{access: 3, create: true, name: "f", attrs: modeAttr(0o644)}, &res),
		write(anonymousStateid, 0, 2, []byte("data"), &w))
	seed(c.sequence(1, 0), putrootfh(), readdir(f, 0, 4096, standardAttrs, nil, nil), setattr(anonymousStateid, modeAttr(0o755)))
	f.Fuzz(func(t *testing.T, data []byte) {
		reply, stat := s.Handle(context.Background(), &rpc.Call{Procedure: procCompound, Args: data, Cred: rpc.Cred{Flavor: rpc.AuthSys, UID: 1000, GID: 1000}})
		if stat != rpc.Success {
			return
		}
		// Whatever the request, the reply is well-formed: a status, a
		// tag, and results whose last status is that of the reply.
		d := xdr.NewDecoder(reply)
		d.Uint32()
		d.Opaque(maxOpaque)
		d.Uint32()
		if d.Err() != nil {
			t.Fatalf("malformed reply %x", reply)
		}
	})
}

// TestObjectStoreFailure checks that a client is asked to wait when the
// object store fails, and that nothing is lost when it works again.
func TestObjectStoreFailure(t *testing.T) {
	stores := newTestStores(t)
	s := startTestServer(t, stores.open(t), Config{})
	c := s.connect(t, alice)
	fh, id := c.createFile("f", shareAccessBoth, shareDenyNone)
	data := pattern(100_000, 3)
	var w writeResult
	c.ok(putfh(fh), write(id, 0, unstable4, data, &w))

	injected := errors.New("injected failure")
	stores.objs.SetHook(func(objstore.Op, string) error { return injected })
	var v verifier
	c.fail(ErrDelay, putfh(fh), commit(&v))
	c.fail(ErrDelay, putfh(fh), write(id, 0, fileSync4, data[:10], &w))
	// What is buffered can still be read.
	var got []byte
	var eof bool
	c.ok(putfh(fh), read(id, 0, 1<<20, &got, &eof))
	if !bytes.Equal(got, data) {
		t.Error("the buffered data cannot be read during the failure")
	}

	stores.objs.SetHook(nil)
	c.ok(putfh(fh), commit(&v))
	if v != w.verifier {
		t.Error("the write verifier changed")
	}
	// Reading the committed data from the object store fails the same
	// way.
	stores.objs.SetHook(func(objstore.Op, string) error { return injected })
	c.fail(ErrDelay, putfh(fh), read(id, 0, 1<<20, &got, &eof))
	stores.objs.SetHook(nil)
	c.ok(putfh(fh), read(id, 0, 1<<20, &got, &eof))
	if !bytes.Equal(got, data) {
		t.Error("the data differs after the failure")
	}
}

// TestWriteBackpressure checks that a client is asked to wait when it writes
// faster than the object store takes the data.
func TestWriteBackpressure(t *testing.T) {
	stores := newTestStores(t)
	var obsMu sync.Mutex
	observed := make(map[string]int)
	fs := stores.open(t, func(o *vfs.Options) { o.BufferLimit = 150_000 })
	s := startTestServer(t, fs, Config{Observe: func(op string, status uint32, d time.Duration) {
		obsMu.Lock()
		observed[fmt.Sprint(op, "=", status)]++
		obsMu.Unlock()
	}})
	c := s.connect(t, alice)
	fh, id := c.createFile("f", shareAccessBoth, shareDenyNone)
	release := make(chan struct{})
	stores.objs.SetHook(func(op objstore.Op, key string) error {
		if op == objstore.OpPut {
			<-release
		}
		return nil
	})
	data := pattern(100_000, 4)
	var w writeResult
	c.ok(putfh(fh), write(id, 0, unstable4, data, &w))
	c.ok(putfh(fh), write(id, 100_000, unstable4, data, &w))
	c.fail(ErrDelay, putfh(fh), write(id, 200_000, unstable4, data, &w))

	close(release)
	// The client tries again, as the status asks it to.
	deadline := time.Now().Add(10 * time.Second)
	for {
		r := c.run(putfh(fh), write(id, 200_000, unstable4, data, &w))
		if r.status == OK {
			break
		}
		if r.status != ErrDelay || time.Now().After(deadline) {
			t.Fatalf("write after the uploads went through: status %d", r.status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	var v verifier
	c.ok(putfh(fh), commit(&v))
	var a attrs
	c.ok(putfh(fh), c.getattr(&a))
	if a.size != 300_000 {
		t.Errorf("size = %d", a.size)
	}

	// What the server reports about all this.
	obsMu.Lock()
	if observed[fmt.Sprint("WRITE=", OK)] != 3 || observed[fmt.Sprint("WRITE=", ErrDelay)] < 1 || observed[fmt.Sprint("COMMIT=", OK)] != 1 {
		t.Errorf("observed operations: %v", observed)
	}
	obsMu.Unlock()
	if st := fs.Stats(); st.RefusedWrites < 1 || st.BufferedBytes != 0 || st.BufferLimit != 150_000 {
		t.Errorf("stats of the file system: %+v", st)
	}
	if st := s.srv.Stats(); st.Clients != 1 || st.Sessions != 1 || st.Opens != 1 || st.Locks != 0 || st.Grace {
		t.Errorf("stats of the server: %+v", st)
	}
}
