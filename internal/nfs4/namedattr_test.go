package nfs4

import (
	"bytes"
	"slices"
	"testing"

	"github.com/fujiwara/nfs4s3/internal/xdr"
)

func openattr(create bool) op {
	return op{num: opOpenattr, args: func(e *xdr.Encoder) { e.Bool(create) }}
}

// TestNamedAttrOperations goes through what the client of macOS sends for
// the extended attributes of a file when it is mounted with namedattr.
func TestNamedAttrOperations(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	typeAndNamed := newBitmap(attrType, attrNamedAttr, attrSupportedAttrs)

	// At the mount: the server must have the attribute, and OPENATTR of
	// the root must not fail in another way than with "none".
	var a attrs
	c.ok(putrootfh(), getattrBits(t, typeAndNamed, &a))
	// named_attr is true before there is an attribute: see encodeFattr.
	if !a.supported.has(attrNamedAttr) || !a.namedAttr {
		t.Errorf("the root: named_attr supported %v, set %v", a.supported.has(attrNamedAttr), a.namedAttr)
	}
	c.fail(ErrNoent, putrootfh(), openattr(false))

	var res openResult
	var fh, dirFH, attrFH, provFH []byte
	c.ok(putrootfh(), open(openArgs{access: shareAccessBoth, create: true, name: "f", attrs: modeAttr(0o644)}, &res), getfh(&fh))
	c.ok(putfh(fh), closeOp(res.stateid))

	// Set: the directory is made, the attribute is a file in it.
	value := bytes.Repeat([]byte("resource fork "), 20_000)
	var w writeResult
	c.ok(putfh(fh), openattr(true), getfh(&dirFH),
		open(openArgs{access: shareAccessBoth, create: true, name: "com.apple.ResourceFork", attrs: modeAttr(0o600)}, &res), getfh(&attrFH))
	c.ok(putfh(attrFH), write(res.stateid, 0, fileSync4, value, &w), closeOp(res.stateid))
	c.ok(putfh(fh), openattr(true),
		open(openArgs{access: shareAccessBoth, create: true, name: "com.apple.provenance", attrs: modeAttr(0o600)}, &res), getfh(&provFH))
	c.ok(putfh(provFH), write(res.stateid, 0, fileSync4, []byte("p"), &w), closeOp(res.stateid))

	c.ok(putfh(fh), getattrBits(t, typeAndNamed, &a))
	if a.typ != nf4Reg || !a.namedAttr {
		t.Errorf("the file: type %d, named_attr %v", a.typ, a.namedAttr)
	}
	c.ok(putfh(dirFH), getattrBits(t, typeAndNamed, &a))
	if a.typ != nf4Attrdir || a.namedAttr {
		t.Errorf("the attribute directory: type %d, named_attr %v", a.typ, a.namedAttr)
	}

	// Get: in one request, as the client does.
	var got []byte
	var eof bool
	c.ok(putfh(fh), openattr(false), lookup("com.apple.ResourceFork"), getattrBits(t, typeAndNamed, &a),
		read(anonymousStateid, 0, 1<<20, &got, &eof))
	if a.typ != nf4Namedattr || a.namedAttr || !bytes.Equal(got, value) || !eof {
		t.Errorf("the attribute: type %d, %d bytes of %d, eof %v", a.typ, len(got), len(value), eof)
	}
	c.fail(ErrNoent, putfh(fh), openattr(false), lookup("none"))

	// List.
	var entries []dirEntry
	c.ok(putfh(fh), openattr(false), readdir(t, 0, 4096, typeAndNamed, &entries, &eof))
	var names []string
	for _, e := range entries {
		names = append(names, e.name)
		if e.attrs.typ != nf4Namedattr {
			t.Errorf("%s is listed with type %d", e.name, e.attrs.typ)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"com.apple.ResourceFork", "com.apple.provenance"}) || !eof {
		t.Errorf("the attributes: %q, eof %v", names, eof)
	}
	entries = nil
	c.ok(putrootfh(), readdir(t, 0, 4096, typeAndNamed, &entries, &eof))
	if len(entries) != 1 || entries[0].name != "f" {
		t.Errorf("the root lists %d entries", len(entries))
	}

	// Another user may read what the file lets it read, and no more.
	other := s.connect(t, bob)
	other.ok(putfh(fh), openattr(false), lookup("com.apple.provenance"), read(anonymousStateid, 0, 10, &got, &eof))
	other.fail(ErrAccess, putfh(fh), openattr(false),
		open(openArgs{access: shareAccessBoth, create: true, name: "mine", attrs: modeAttr(0o600)}, &res))
	other.fail(ErrAccess, putfh(fh), openattr(false), remove("com.apple.provenance", nil))

	// Nothing but attributes in the directory, and they stay there.
	c.fail(ErrPerm, putfh(dirFH), mkdir("d", 0o755))
	c.fail(ErrXdev, putfh(attrFH), savefh(), putrootfh(), link("l"))
	c.fail(ErrXdev, putfh(dirFH), savefh(), putrootfh(), rename("com.apple.provenance", "p"))
	c.fail(ErrInval, putfh(dirFH), openattr(true))
	c.fail(ErrInval, putfh(attrFH), openattr(false))
	c.fail(ErrNofilehandle, openattr(false))

	// Remove one; the other goes with the file.
	var ci changeInfo
	c.ok(putfh(fh), openattr(false), remove("com.apple.provenance", &ci))
	c.fail(ErrNoent, putfh(fh), openattr(false), lookup("com.apple.provenance"))
	c.ok(putrootfh(), remove("f", &ci))
	c.fail(ErrStale, putfh(attrFH), getattrBits(t, typeAndNamed, &a))
	c.fail(ErrStale, putfh(dirFH), getattrBits(t, typeAndNamed, &a))
}
