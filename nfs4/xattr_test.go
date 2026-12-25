package nfs4

import (
	"bytes"
	"fmt"
	"slices"
	"testing"

	"github.com/fujiwara/nfs4s3/vfs"
	"github.com/fujiwara/nfs4s3/xdr"
)

func getxattr(name string, value *[]byte) op {
	return op{num: opGetxattr,
		args: func(e *xdr.Encoder) { e.String(name) },
		res:  func(d *xdr.Decoder) { *value = d.Opaque(1 << 20) },
	}
}

func setxattr(option uint32, name string, value []byte) op {
	return op{num: opSetxattr,
		args: func(e *xdr.Encoder) { e.Uint32(option); e.String(name); e.Opaque(value) },
		res:  func(d *xdr.Decoder) { decodeChangeInfo(d) },
	}
}

func removexattr(name string) op {
	return op{num: opRemovexattr,
		args: func(e *xdr.Encoder) { e.String(name) },
		res:  func(d *xdr.Decoder) { decodeChangeInfo(d) },
	}
}

type xattrList struct {
	cookie uint64
	names  []string
	eof    bool
}

func listxattrs(cookie uint64, maxcount uint32, l *xattrList) op {
	return op{num: opListxattrs,
		args: func(e *xdr.Encoder) { e.Uint64(cookie); e.Uint32(maxcount) },
		res: func(d *xdr.Decoder) {
			l.cookie = d.Uint64()
			l.names = nil
			for range d.Count(4) {
				l.names = append(l.names, d.String(1000))
			}
			l.eof = d.Bool()
		},
	}
}

func TestXattrOperations(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	c.minor = 2
	var res openResult
	var fh []byte
	c.ok(putrootfh(), open(openArgs{access: shareAccessBoth, create: true, name: "f", attrs: modeAttr(0o644)}, &res), getfh(&fh))

	// The server says that it has them, and what a user may do.
	var a attrs
	c.ok(putfh(fh), getattrBits(t, newBitmap(attrSupportedAttrs, attrXattrSupport), &a))
	if !a.present.has(attrXattrSupport) || !a.supported.has(attrXattrSupport) {
		t.Error("xattr_support is not reported")
	}
	var supported, granted uint32
	c.ok(putfh(fh), access(xattrAccess|access4Read, &supported, &granted))
	if supported != xattrAccess|access4Read || granted != xattrAccess|access4Read {
		t.Errorf("ACCESS of the owner: supported %#x, granted %#x", supported, granted)
	}
	other := s.connect(t, bob)
	other.minor = 2
	other.ok(putfh(fh), access(xattrAccess, &supported, &granted))
	if granted != access4Xaread|access4Xalist {
		t.Errorf("ACCESS of another user: granted %#x", granted)
	}

	var value []byte
	var list xattrList
	c.fail(ErrNoxattr, putfh(fh), getxattr("a", &value))
	c.ok(putfh(fh), listxattrs(0, 1000, &list))
	if len(list.names) != 0 || !list.eof {
		t.Errorf("LISTXATTRS of a new file = %+v", list)
	}
	c.ok(putfh(fh), setxattr(setxattrCreate, "a", []byte("one")))
	c.fail(ErrExist, putfh(fh), setxattr(setxattrCreate, "a", []byte("two")))
	c.fail(ErrNoxattr, putfh(fh), setxattr(setxattrReplace, "b", nil))
	c.ok(putfh(fh), setxattr(setxattrReplace, "a", []byte("two")))
	c.ok(putfh(fh), setxattr(setxattrEither, "b", nil))
	c.ok(putfh(fh), getxattr("a", &value))
	if string(value) != "two" {
		t.Errorf("GETXATTR = %q", value)
	}
	big := bytes.Repeat([]byte("v"), vfs.MaxXattrValue)
	c.ok(putfh(fh), setxattr(setxattrEither, "big", big))
	c.ok(putfh(fh), getxattr("big", &value))
	if !bytes.Equal(value, big) {
		t.Errorf("GETXATTR of the largest value: %d bytes", len(value))
	}
	c.fail(ErrXattr2big, putfh(fh), setxattr(setxattrEither, "big", append(big, 'v')))
	c.fail(ErrInval, putfh(fh), setxattr(3, "a", nil))
	c.fail(ErrInval, putfh(fh), setxattr(setxattrEither, "", nil))
	c.fail(ErrNametoolong, putfh(fh), setxattr(setxattrEither, string(bytes.Repeat([]byte("n"), vfs.MaxXattrName+1)), nil))
	c.fail(ErrNofilehandle, getxattr("a", &value))

	other.ok(putfh(fh), getxattr("a", &value))
	other.fail(ErrAccess, putfh(fh), setxattr(setxattrEither, "a", nil))
	other.fail(ErrAccess, putfh(fh), removexattr("a"))

	c.ok(putfh(fh), removexattr("b"))
	c.fail(ErrNoxattr, putfh(fh), removexattr("b"))
	c.fail(ErrNoxattr, putfh(fh), getxattr("b", &value))

	// The list, in pieces: a name of 4 bytes takes 8 bytes.
	for i := range 10 {
		c.ok(putfh(fh), setxattr(setxattrCreate, fmt.Sprintf("k%03d", i), nil))
	}
	var names []string
	cookie, requests := uint64(0), 0
	for {
		c.ok(putfh(fh), listxattrs(cookie, 16+3*8, &list))
		if len(list.names) > 3 {
			t.Fatalf("%d names in a reply that has room for 3", len(list.names))
		}
		names = append(names, list.names...)
		cookie = list.cookie
		requests++
		if list.eof {
			break
		}
		if len(list.names) == 0 || requests > 20 {
			t.Fatalf("the list does not end: %+v", list)
		}
	}
	want := []string{"a", "big", "k000", "k001", "k002", "k003", "k004", "k005", "k006", "k007", "k008", "k009"}
	if !slices.Equal(names, want) {
		t.Errorf("LISTXATTRS in pieces = %q", names)
	}
	c.fail(ErrToosmall, putfh(fh), listxattrs(0, 16+7, &list))
	c.fail(ErrBadCookie, putfh(fh), listxattrs(100, 1000, &list))
	c.ok(putfh(fh), listxattrs(uint64(len(want)), 16, &list))
	if len(list.names) != 0 || !list.eof {
		t.Errorf("LISTXATTRS from the end = %+v", list)
	}

	// A system attribute, which another front end keeps for a file, is
	// not among them: not in the list, and under no name.
	var attr vfs.Attr
	attr, err := s.fs.Lookup(t.Context(), vfs.Cred{}, vfs.RootIno, "f")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.fs.SetSystemXattr(t.Context(), attr.Ino, "security.NTACL", []byte("acl"), vfs.XattrCreate); err != nil {
		t.Fatal(err)
	}
	c.ok(putfh(fh), listxattrs(0, 1000, &list))
	if !slices.Equal(list.names, want) {
		t.Errorf("LISTXATTRS with a system attribute = %q", list.names)
	}
	c.fail(ErrNoxattr, putfh(fh), getxattr("security.NTACL", &value))
	c.fail(ErrInval, putfh(fh), getxattr("\x00security.NTACL", &value))
	c.fail(ErrInval, putfh(fh), setxattr(setxattrEither, "\x00security.NTACL", nil))
	c.fail(ErrInval, putfh(fh), removexattr("\x00security.NTACL"))
	if got, err := s.fs.GetSystemXattr(t.Context(), attr.Ino, "security.NTACL"); err != nil || string(got) != "acl" {
		t.Errorf("the system attribute is %q, %v", got, err)
	}

	// Not in a request of 4.1.
	c.minor = 1
	c.fail(ErrOpIllegal, putfh(fh), getxattr("a", &value))
}

// TestXattrRepeatAfterRestart: a SETXATTR that must create, and a
// REMOVEXATTR, that the client sends again after the server was killed get
// the answer of the first time, not an error.
func TestXattrRepeatAfterRestart(t *testing.T) {
	stores := newTestStores(t)
	start := func() (*testServer, *testClient) {
		s := startTestServer(t, stores.open(t), Config{})
		s.endGrace()
		c := s.connect(t, alice)
		c.minor = 2
		return s, c
	}
	var res openResult
	var fh []byte
	_, c := start()
	c.ok(putrootfh(), open(openArgs{access: shareAccessBoth, create: true, name: "f", attrs: modeAttr(0o644)}, &res), getfh(&fh))
	c.ok(putfh(fh), setxattr(setxattrEither, "gone", []byte("v")))
	requests := []struct {
		name string
		ops  []op
		sent []byte
	}{
		{name: "setxattr", ops: []op{putfh(fh), setxattr(setxattrCreate, "made", []byte("once"))}},
		{name: "removexattr", ops: []op{putfh(fh), removexattr("gone")}},
	}
	for i := range requests {
		r := &requests[i]
		r.ops = append([]op{c.sequence(1, uint32(i+1))}, r.ops...)
		if res := c.raw(2, r.ops...); res.status != OK {
			t.Fatalf("%s: status %d", r.name, res.status)
		}
		r.sent = c.lastRequest
	}
	old := c.session

	srv, c := start()
	// The attribute was changed since.
	c.ok(putfh(fh), setxattr(setxattrReplace, "made", []byte("twice")))
	again := srv.dial(t, alice)
	again.session = old
	for _, r := range requests {
		if res := again.send(r.sent, r.ops); res.status != OK {
			t.Errorf("%s again: status %d from operation %d", r.name, res.status, len(res.statuses)-1)
		}
	}
	// Nothing was done a second time.
	var value []byte
	c.ok(putfh(fh), getxattr("made", &value))
	if string(value) != "twice" {
		t.Errorf("the attribute after the repeated request: %q", value)
	}
}
