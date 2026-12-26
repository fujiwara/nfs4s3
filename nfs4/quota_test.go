package nfs4

import (
	"testing"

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
