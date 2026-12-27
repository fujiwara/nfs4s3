package nfs4

import (
	"net"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/vfs"
)

// TestQuota: a client is told that a quota is used up, and one whose
// export says who it is sees its limits as the size of the file system.
func TestQuota(t *testing.T) {
	s := startExportServer(t, newTestStores(t), nil)
	ctx := t.Context()
	user := vfs.Subject{Kind: vfs.SubjectUser, ID: alice.UID}
	if err := s.fs.SetLimits(ctx, user, vfs.Limits{Bytes: 10_000, Inodes: 2}); err != nil {
		t.Fatal(err)
	}
	c := s.as(t, alice, nil)
	fh, id := c.createFile("f", shareAccessBoth, shareDenyNone)
	var w writeResult
	c.ok(putfh(fh), write(id, 0, fileSync4, pattern(8000, 1), &w))
	c.fail(ErrDquot, putfh(fh), write(id, 8000, fileSync4, pattern(4000, 2), &w))
	c.fail(ErrDquot, putfh(fh), write(id, 8000, unstable4, pattern(4000, 2), &w))
	c.ok(putrootfh(), mkdir("d", 0o755))
	c.fail(ErrDquot, putrootfh(), mkdir("d2", 0o755))
	var res openResult
	c.fail(ErrDquot, putrootfh(), open(openArgs{access: shareAccessBoth, create: true, createMode: createUnchecked, name: "g", attrs: modeAttr(0o644)}, &res))

	// What the limits leave, for a client that is that user to the
	// server. The others see the file system.
	space := newBitmap(attrSpaceTotal, attrSpaceFree, attrFilesTotal, attrFilesFree)
	var a attrs
	c.ok(putrootfh(), getattrBits(t, space, &a))
	if a.spaceTotal == 10_000 || a.filesTotal == 2 {
		t.Errorf("a client of any user sees a file system of %d bytes and %d files", a.spaceTotal, a.filesTotal)
	}
	fixed := s.as(t, bob, &Export{Cred: &vfs.Cred{UID: alice.UID, GID: alice.GID}})
	fixed.ok(putrootfh(), getattrBits(t, space, &a))
	if a.spaceTotal != 10_000 || a.spaceFree != 2000 || a.filesTotal != 2 || a.filesFree != 0 {
		t.Errorf("the client of an export of the user sees %d of %d bytes and %d of %d files free",
			a.spaceFree, a.spaceTotal, a.filesFree, a.filesTotal)
	}

	// The file system is full for everybody.
	if err := s.fs.SetLimits(ctx, vfs.Subject{Kind: vfs.SubjectFS}, vfs.Limits{Inodes: 3}); err != nil {
		t.Fatal(err)
	}
	other := s.as(t, bob, nil)
	other.fail(ErrNospc, putrootfh(), mkdir("d3", 0o755))
}

// TestRate: a client that writes and reads faster than its user may waits,
// and so does the client of an export that makes it that user; the others
// do not.
func TestRate(t *testing.T) {
	// The clock of the file system stands still, so that what was drawn
	// is not paid for by the time the test takes: a wait is as long as
	// the debt, and there is one whenever there is a debt.
	now := time.Now()
	next := make(chan exportOrError, 1)
	fs := newTestStores(t).open(t, func(o *vfs.Options) { o.Now = func() time.Time { return now } })
	s := &exportServer{next: next, testServer: startTestServer(t, fs, Config{Export: func(net.Conn) (*Export, error) {
		x := <-next
		return x.export, x.err
	}})}
	ctx := t.Context()
	user := vfs.Subject{Kind: vfs.SubjectUser, ID: alice.UID}
	c := s.as(t, alice, nil)
	fh, id := c.createFile("f", shareAccessBoth, shareDenyNone)
	other := s.as(t, bob, nil)
	ofh, oid := other.createFile("g", shareAccessBoth, shareDenyNone)
	waits := func() uint64 { return s.fs.Stats().RateWaits }

	// A megabyte to begin with: the fifth write of 300 kB finds a debt
	// of a fifth of a second.
	if err := s.fs.SetLimits(ctx, user, vfs.Limits{WriteRate: 1_000_000, ReadRate: 1_000_000}); err != nil {
		t.Fatal(err)
	}
	const size = 300_000
	var w writeResult
	for i := range 4 {
		c.ok(putfh(fh), write(id, uint64(i*size), unstable4, pattern(size, byte(i)), &w))
		other.ok(putfh(ofh), write(oid, uint64(i*size), unstable4, pattern(size, byte(i)), &w))
	}
	if n := waits(); n != 0 {
		t.Fatalf("%d waits for what a second gives", n)
	}
	for i := range 4 {
		other.ok(putfh(ofh), write(oid, uint64(i*size), unstable4, pattern(size, byte(i)), &w))
	}
	if n := waits(); n != 0 {
		t.Fatalf("%d waits of a user without a limit", n)
	}
	c.ok(putfh(fh), write(id, 0, unstable4, pattern(1, 9), &w))
	if n := waits(); n != 1 {
		t.Errorf("%d waits after a write above the rate, want 1", n)
	}

	var data []byte
	var eof bool
	for i := range 4 {
		c.ok(putfh(fh), read(id, uint64(i*size), size, &data, &eof))
	}
	if n := waits(); n != 1 {
		t.Fatalf("%d waits, want 1: the reads that a second gives waited", n)
	}
	c.ok(putfh(fh), read(id, 0, 1, &data, &eof))
	if n := waits(); n != 2 {
		t.Errorf("%d waits after a read above the rate, want 2", n)
	}

	// Whoever the client says it is, its export makes it the user.
	if err := s.fs.SetLimits(ctx, user, vfs.Limits{OpsRate: 100}); err != nil {
		t.Fatal(err)
	}
	fixed := s.as(t, bob, &Export{Cred: &vfs.Cred{UID: alice.UID, GID: alice.GID}})
	before := waits()
	for range 105 {
		fixed.ok(putrootfh(), lookup("f"))
	}
	if n := waits() - before; n < 4 {
		t.Errorf("%d waits of the client of an export of the user after 105 operations with 100 to begin with", n)
	}
	before = waits()
	for range 105 {
		other.ok(putrootfh(), lookup("f"))
	}
	if n := waits() - before; n != 0 {
		t.Errorf("%d waits of another user", n)
	}
}
