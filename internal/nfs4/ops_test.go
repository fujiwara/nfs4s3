package nfs4

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/vfs"
	"github.com/fujiwara/nfs4s3/internal/xdr"
)

func TestFileHandles(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	c.fail(ErrNofilehandle, op{num: opGetfh})
	c.fail(ErrNofilehandle, lookup("x"))
	c.fail(ErrNofilehandle, savefh())
	c.fail(ErrRestorefh, putrootfh(), restorefh())
	c.fail(ErrBadhandle, putfh([]byte("not a handle")))
	c.fail(ErrBadxdr, putfh(make([]byte, 200)))

	var root, dir, viaPutfh, saved []byte
	c.ok(putrootfh(), getfh(&root), mkdir("d", 0o755), getfh(&dir))
	if len(root) == 0 || bytes.Equal(root, dir) {
		t.Fatalf("handles: root %x, directory %x", root, dir)
	}
	c.ok(putfh(dir), getfh(&viaPutfh))
	if !bytes.Equal(viaPutfh, dir) {
		t.Errorf("GETFH after PUTFH = %x, want %x", viaPutfh, dir)
	}
	c.ok(putrootfh(), savefh(), lookup("d"), restorefh(), getfh(&saved))
	if !bytes.Equal(saved, root) {
		t.Errorf("GETFH after RESTOREFH = %x, want the root %x", saved, root)
	}
	// A forged handle is refused; a handle of a removed file is stale.
	forged := slices.Clone(dir)
	forged[15] ^= 1
	c.fail(ErrBadhandle, putfh(forged))
	c.ok(putrootfh(), remove("d", nil))
	var a attrs
	c.fail(ErrStale, putfh(dir), c.getattr(&a))
	c.fail(ErrStale, putfh(dir), lookup("x"))
}

func TestLookup(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	var root, parent []byte
	c.ok(putrootfh(), getfh(&root), mkdir("d", 0o755), mkdir("sub", 0o755), lookupp(), lookupp(), getfh(&parent))
	if !bytes.Equal(parent, root) {
		t.Error("LOOKUPP twice from /d/sub did not reach the root")
	}
	c.ok(putrootfh(), create(nf4Lnk, "link", "d", setAttrs{}))
	c.fail(ErrNoent, putrootfh(), lookup("missing"))
	c.fail(ErrNoent, putrootfh(), lookupp())
	c.fail(ErrSymlink, putrootfh(), lookup("link"), lookup("x"))
	c.fail(ErrInval, putrootfh(), lookup(""))
	c.fail(ErrBadname, putrootfh(), lookup("."))
	c.fail(ErrBadname, putrootfh(), lookup(".."))
	c.fail(ErrBadname, putrootfh(), lookup("a/b"))
	c.fail(ErrNametoolong, putrootfh(), lookup(strings.Repeat("x", 256)))
	c.fail(ErrBadxdr, putrootfh(), lookup(strings.Repeat("x", 5000)))

	var res openResult
	c.ok(putrootfh(), open(openArgs{access: shareAccessRead, create: true, name: "f", attrs: modeAttr(0o644)}, &res))
	c.fail(ErrNotdir, putrootfh(), lookup("f"), lookup("x"))
	c.fail(ErrNotdir, putrootfh(), lookup("f"), lookupp())
}

func TestGetattr(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	var a, fsAttrs attrs
	var fh []byte
	all := newBitmap()
	for n := range 96 {
		all.set(n)
	}
	c.ok(putrootfh(), getfh(&fh), c.getattr(&a), getattrBits(t, all, &fsAttrs))
	if a.typ != nf4Dir || a.mode != 0o1777 || a.nlink != 2 || a.fileid != vfs.RootIno || a.owner != "0" || a.group != "0" {
		t.Errorf("root = %+v", a)
	}
	if a.change == 0 || a.mtime.IsZero() || a.ctime.IsZero() {
		t.Errorf("root = %+v", a)
	}
	// Asked for everything, the server returns what it supports, and
	// says so in supported_attrs.
	if !slices.Equal(fsAttrs.supported, supportedAttrs) {
		t.Errorf("supported_attrs = %v, want %v", fsAttrs.supported, supportedAttrs)
	}
	want := slices.Clone(supportedAttrs)
	want[attrTimeAccessSet/32] &^= 1 << (attrTimeAccessSet % 32)
	want[attrTimeModifySet/32] &^= 1 << (attrTimeModifySet % 32)
	if !slices.Equal(fsAttrs.present, want) {
		t.Errorf("returned attributes = %v, want %v", fsAttrs.present, want)
	}
	if !bytes.Equal(fsAttrs.fh, fh) || fsAttrs.lease != 90 || fsAttrs.maxRead != 1<<20 || fsAttrs.maxWrite != 1<<20 ||
		fsAttrs.fsid[0] != s.fs.ID() || fsAttrs.spaceFree == 0 || !slices.Equal(fsAttrs.exclAttrs, settableAttrs) {
		t.Errorf("file system attributes = %+v", fsAttrs)
	}
	// No attributes at all.
	var none attrs
	c.ok(putrootfh(), getattrBits(t, nil, &none))
	if !none.present.empty() {
		t.Errorf("attributes for an empty request: %v", none.present)
	}
}

func TestCreateRemoveRename(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	var d, sym, fifo, dev attrs
	var target string
	c.ok(putrootfh(), mkdir("d", 0o750), c.getattr(&d))
	if d.typ != nf4Dir || d.mode != 0o750 || d.owner != "1000" || d.group != "1000" || d.nlink != 2 {
		t.Errorf("directory = %+v", d)
	}
	c.ok(putrootfh(), lookup("d"), create(nf4Lnk, "link", "../target", setAttrs{}), c.getattr(&sym), readlink(&target))
	if sym.typ != nf4Lnk || target != "../target" || sym.size != 9 {
		t.Errorf("symlink = %+v -> %q", sym, target)
	}
	c.ok(putrootfh(), lookup("d"), create(nf4Fifo, "fifo", "", modeAttr(0o600)), c.getattr(&fifo))
	c.ok(putrootfh(), lookup("d"), create(nf4Chr, "dev", "", modeAttr(0o600)), getattrBits(t, newBitmap(attrType, attrRawdev), &dev))
	if fifo.typ != nf4Fifo || fifo.mode != 0o600 || dev.typ != nf4Chr || dev.rawdev != [2]uint32{8, 1} {
		t.Errorf("fifo = %+v, device = %+v", fifo, dev)
	}
	c.ok(putrootfh(), lookup("d"), create(nf4Sock, "sock", "", modeAttr(0o600)))
	c.ok(putrootfh(), lookup("d"), create(nf4Blk, "blk", "", modeAttr(0o600)))

	c.fail(ErrExist, putrootfh(), mkdir("d", 0o755))
	c.fail(ErrBadtype, putrootfh(), create(nf4Reg, "f", "", modeAttr(0o644)))
	c.fail(ErrBadtype, putrootfh(), create(99, "f", "", modeAttr(0o644)))
	c.fail(ErrBadname, putrootfh(), mkdir("..", 0o755))
	c.fail(ErrInval, putrootfh(), create(nf4Lnk, "empty", "", setAttrs{}))
	c.fail(ErrWrongType, putrootfh(), readlink(&target))
	c.fail(ErrNotdir, putrootfh(), lookup("d"), lookup("fifo"), mkdir("x", 0o755))
	c.fail(ErrSymlink, putrootfh(), lookup("d"), lookup("link"), mkdir("x", 0o755))
	// Attributes that cannot be set.
	c.fail(ErrInval, putrootfh(), create(nf4Dir, "x", "", setAttrs{rawAttr: attrFileid, rawValue: make([]byte, 8)}))
	c.fail(ErrAttrnotsupp, putrootfh(), create(nf4Dir, "x", "", setAttrs{rawAttr: 12, rawValue: make([]byte, 4)}))
	c.fail(ErrBadowner, putrootfh(), create(nf4Dir, "x", "", setAttrs{owner: "alice@example.org"}))
	c.fail(ErrNoent, putrootfh(), lookup("x"))

	// LINK: the file is the saved filehandle, the directory the current one.
	var before, after attrs
	c.ok(putrootfh(), lookup("d"), lookup("fifo"), c.getattr(&before), savefh(), putrootfh(), link("hard"), restorefh(), c.getattr(&after))
	if after.nlink != 2 || after.change <= before.change {
		t.Errorf("after LINK: %+v, before: %+v", after, before)
	}
	c.fail(ErrIsdir, putrootfh(), lookup("d"), savefh(), putrootfh(), link("dirlink"))
	c.fail(ErrExist, putrootfh(), lookup("hard"), savefh(), putrootfh(), link("d"))
	c.fail(ErrNofilehandle, putrootfh(), link("x"))

	// RENAME: the source directory is the saved filehandle.
	c.ok(putrootfh(), lookup("d"), savefh(), putrootfh(), rename("fifo", "moved"))
	c.fail(ErrNoent, putrootfh(), lookup("d"), lookup("fifo"))
	c.ok(putrootfh(), lookup("moved"))
	c.fail(ErrNoent, putrootfh(), savefh(), rename("missing", "x"))
	c.fail(ErrInval, putrootfh(), savefh(), lookup("d"), rename("d", "inside"))
	c.fail(ErrNofilehandle, putrootfh(), rename("moved", "x"))
	c.fail(ErrBadname, putrootfh(), savefh(), rename("moved", "a/b"))

	// REMOVE reports how the directory changed.
	var rootBefore, rootAfter attrs
	var ci changeInfo
	c.ok(putrootfh(), c.getattr(&rootBefore), remove("moved", &ci), c.getattr(&rootAfter))
	if !ci.atomic || ci.before != rootBefore.change || ci.after != rootAfter.change || ci.after <= ci.before {
		t.Errorf("change info %+v, directory changed from %d to %d", ci, rootBefore.change, rootAfter.change)
	}
	c.fail(ErrNoent, putrootfh(), remove("moved", nil))
	c.fail(ErrNotempty, putrootfh(), remove("d", nil))
	c.fail(ErrNotdir, putrootfh(), lookup("hard"), remove("x", nil))
}

func TestSetattr(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	var res openResult
	var fh []byte
	c.ok(putrootfh(), open(openArgs{access: shareAccessBoth, create: true, name: "f", attrs: modeAttr(0o644)}, &res), getfh(&fh))
	var a attrs
	c.ok(putfh(fh), setattr(anonymousStateid, modeAttr(0o600)), c.getattr(&a))
	if a.mode != 0o600 {
		t.Errorf("mode = %o", a.mode)
	}
	when := time.Date(2001, 2, 3, 4, 5, 6, 789, time.UTC)
	c.ok(putfh(fh), setattr(anonymousStateid, setAttrs{mtime: &when, group: "50"}), c.getattr(&a))
	if !a.mtime.Equal(when) || a.group != "50" {
		t.Errorf("after SETATTR: %+v", a)
	}
	c.ok(putfh(fh), setattr(anonymousStateid, setAttrs{touch: true}), c.getattr(&a))
	if !a.mtime.After(when) {
		t.Errorf("mtime after setting it to the server's time: %v", a.mtime)
	}
	// Nothing to set.
	c.ok(putfh(fh), setattr(anonymousStateid, setAttrs{}))

	// The size, with the stateid of the open or a special one.
	size := uint64(1000)
	c.ok(putfh(fh), setattr(res.stateid, setAttrs{size: &size}), c.getattr(&a))
	if a.size != 1000 {
		t.Errorf("size = %d", a.size)
	}
	size = 10
	c.ok(putfh(fh), setattr(anonymousStateid, setAttrs{size: &size}))
	c.fail(ErrBadStateid, putfh(fh), setattr(stateid{seqid: 1, other: stateOther{1, 2, 3}}, setAttrs{size: &size}))
	c.fail(ErrIsdir, putrootfh(), setattr(anonymousStateid, setAttrs{size: &size}))

	c.fail(ErrPerm, putfh(fh), setattr(anonymousStateid, setAttrs{owner: "0"}))
	c.fail(ErrBadowner, putfh(fh), setattr(anonymousStateid, setAttrs{owner: "alice"}))
	c.fail(ErrInval, putfh(fh), setattr(anonymousStateid, modeAttr(0o1000644)))
	// The bits of the file type, which the client of macOS sends, are
	// dropped.
	var typed attrs
	c.ok(putfh(fh), setattr(anonymousStateid, modeAttr(0o100640)), c.getattr(&typed))
	if typed.mode != 0o640 {
		t.Errorf("mode set with the bits of the type = %o", typed.mode)
	}
	c.fail(ErrInval, putfh(fh), setattr(anonymousStateid, setAttrs{rawAttr: attrMaxlink, rawValue: make([]byte, 4)}))
	c.fail(ErrAttrnotsupp, putfh(fh), setattr(anonymousStateid, setAttrs{rawAttr: 50, rawValue: make([]byte, 12)}))
	c.fail(ErrNofilehandle, setattr(anonymousStateid, modeAttr(0o600)))
	// A value that is shorter than its attribute.
	c.fail(ErrBadxdr, putfh(fh), setattr(anonymousStateid, setAttrs{rawAttr: attrTimeAccessSet, rawValue: []byte{0, 0, 0, 1}}))
	other := s.connect(t, bob)
	other.fail(ErrPerm, putfh(fh), setattr(anonymousStateid, modeAttr(0o666)))
}

func TestAccess(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	var res openResult
	c.ok(putrootfh(), mkdir("d", 0o750), open(openArgs{access: shareAccessRead, create: true, name: "f", attrs: modeAttr(0o640)}, &res))
	const all = 0x3f
	for _, tc := range []struct {
		who       string
		path      []string
		supported uint32
		granted   uint32
	}{
		{"owner", []string{"d"}, all &^ access4Execute, all &^ access4Execute},
		{"group", []string{"d"}, all &^ access4Execute, access4Read | access4Lookup},
		{"other", []string{"d"}, all &^ access4Execute, 0},
		{"owner", []string{"d", "f"}, all &^ (access4Lookup | access4Delete), access4Read | access4Modify | access4Extend},
		{"group", []string{"d", "f"}, all &^ (access4Lookup | access4Delete), access4Read},
	} {
		cl := c
		switch tc.who {
		case "group":
			cred := bob
			cred.GIDs = []uint32{1000}
			cl = s.connect(t, cred)
		case "other":
			cl = s.connect(t, bob)
		}
		ops := []op{putrootfh()}
		for _, name := range tc.path {
			ops = append(ops, lookup(name))
		}
		var supported, granted uint32
		cl.ok(append(ops, access(all, &supported, &granted))...)
		if supported != tc.supported || granted != tc.granted {
			t.Errorf("%s on %v: supported %#x, granted %#x, want %#x and %#x", tc.who, tc.path, supported, granted, tc.supported, tc.granted)
		}
	}
	var supported, granted uint32
	c.ok(putrootfh(), access(access4Read, &supported, &granted))
	if supported != access4Read || granted != access4Read {
		t.Errorf("only what was asked for: supported %#x, granted %#x", supported, granted)
	}
}

func TestSecinfo(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	var flavors []uint32
	decode := func(d *xdr.Decoder) {
		flavors = nil
		for range d.Uint32() {
			flavors = append(flavors, d.Uint32())
		}
	}
	noName := func(style uint32) op {
		return op{num: opSecinfoNoName, args: func(e *xdr.Encoder) { e.Uint32(style) }, res: decode}
	}
	c.ok(putrootfh(), noName(0))
	if !slices.Equal(flavors, []uint32{1, 0}) {
		t.Errorf("flavors = %v", flavors)
	}
	// SECINFO consumes the current filehandle.
	c.fail(ErrNofilehandle, putrootfh(), noName(0), op{num: opGetfh})
	c.fail(ErrNoent, putrootfh(), noName(1))
	c.fail(ErrInval, putrootfh(), noName(2))
	c.ok(putrootfh(), mkdir("d", 0o755), noName(1))
	c.ok(putrootfh(), nameOp(opSecinfo, "d", decode))
	c.fail(ErrNoent, putrootfh(), nameOp(opSecinfo, "missing", decode))
	c.fail(ErrNofilehandle, putrootfh(), nameOp(opSecinfo, "d", decode), op{num: opGetfh})
}

func TestReaddir(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	var dir []byte
	c.ok(putrootfh(), mkdir("d", 0o755), getfh(&dir))
	var entries []dirEntry
	var eof bool
	request := newBitmap(attrType, attrFileid, attrMode)
	c.ok(putfh(dir), readdir(t, 0, 4096, request, &entries, &eof))
	if len(entries) != 0 || !eof {
		t.Errorf("empty directory: %d entries, eof %v", len(entries), eof)
	}

	want := make(map[string]uint32)
	for i := range 60 {
		name := fmt.Sprintf("entry-%02d-%s", i, strings.Repeat("x", i))
		if i%2 == 0 {
			c.ok(putfh(dir), mkdir(name, 0o700))
			want[name] = nf4Dir
		} else {
			c.ok(putfh(dir), create(nf4Lnk, name, "t", setAttrs{}))
			want[name] = nf4Lnk
		}
	}
	for _, maxCount := range []uint32{300, 1000, 1 << 20} {
		got := make(map[string]uint32)
		var cookie uint64
		calls := 0
		for {
			entries, eof = nil, false
			c.ok(putfh(dir), readdir(t, cookie, maxCount, request, &entries, &eof))
			calls++
			for _, de := range entries {
				if _, dup := got[de.name]; dup {
					t.Fatalf("maxcount %d: %s listed twice", maxCount, de.name)
				}
				if de.cookie <= 2 || de.attrs.fileid == 0 {
					t.Fatalf("entry %+v", de)
				}
				got[de.name] = de.attrs.typ
				cookie = de.cookie
			}
			if eof {
				break
			}
			if len(entries) == 0 {
				t.Fatalf("maxcount %d: no entries and no end", maxCount)
			}
		}
		if len(got) != len(want) {
			t.Errorf("maxcount %d: %d entries, want %d", maxCount, len(got), len(want))
		}
		for name, typ := range want {
			if got[name] != typ {
				t.Errorf("maxcount %d: %s has type %d, want %d", maxCount, name, got[name], typ)
				break
			}
		}
		if maxCount == 300 && calls < 10 {
			t.Errorf("maxcount 300: only %d calls", calls)
		}
		if maxCount == 1<<20 && calls != 1 {
			t.Errorf("maxcount 1 MiB: %d calls, want 1", calls)
		}
	}
	// Entries without attributes.
	entries = nil
	c.ok(putfh(dir), readdir(t, 0, 1<<20, nil, &entries, &eof))
	if len(entries) != 60 || !entries[0].attrs.present.empty() {
		t.Errorf("%d entries without attributes", len(entries))
	}

	c.fail(ErrToosmall, putfh(dir), readdir(t, 0, 8, request, &entries, &eof))
	c.fail(ErrToosmall, putfh(dir), readdir(t, 0, 30, request, &entries, &eof))
	c.fail(ErrBadCookie, putfh(dir), readdir(t, 1, 4096, request, &entries, &eof))
	c.fail(ErrBadCookie, putfh(dir), readdir(t, 1<<63, 4096, request, &entries, &eof))
	c.fail(ErrNotdir, putfh(dir), lookup("entry-01-x"), readdir(t, 0, 4096, request, &entries, &eof))
	other := s.connect(t, bob)
	other.ok(putfh(dir), readdir(t, 0, 1<<20, request, &entries, &eof))
	c.ok(putfh(dir), setattr(anonymousStateid, modeAttr(0o700)))
	other.fail(ErrAccess, putfh(dir), readdir(t, 0, 4096, request, &entries, &eof))
}
