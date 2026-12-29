package vfs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/fujiwara/nfs4s3/segment"
)

// treeNode is everything of a path that a client can see.
type treeNode struct {
	attr    Attr
	content string
	// extra is the extended and the named attributes.
	extra string
}

// tree walks a file system and returns what is at every path, "." for
// the root.
func tree(t *testing.T, fs *FS) map[string]treeNode {
	t.Helper()
	ctx := t.Context()
	list := func(dir uint64) []DirEntry {
		var all []DirEntry
		var cookie uint64
		for {
			entries, eof, err := fs.ReadDir(ctx, root, dir, cookie, 100)
			if err != nil {
				t.Fatalf("ReadDir(%d): %v", dir, err)
			}
			for _, de := range entries {
				all = append(all, de)
				cookie = de.Cookie
			}
			if eof {
				return all
			}
		}
	}
	nodes := make(map[string]treeNode)
	var visit func(path string, ino uint64)
	visit = func(path string, ino uint64) {
		attr, err := fs.GetAttr(ctx, ino)
		if err != nil {
			t.Fatalf("GetAttr(%s): %v", path, err)
		}
		n := treeNode{attr: attr}
		switch attr.Type {
		case TypeRegular:
			data, err := readFile(ctx, fs, ino)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			n.content = string(data)
		case TypeSymlink:
			if n.content, err = fs.ReadLink(ctx, ino); err != nil {
				t.Fatalf("ReadLink(%s): %v", path, err)
			}
		}
		// A symbolic link has no attributes of a user.
		var names []string
		if attr.Type != TypeSymlink {
			if names, err = fs.ListXattrs(ctx, root, ino); err != nil {
				t.Fatalf("ListXattrs(%s): %v", path, err)
			}
		}
		slices.Sort(names)
		for _, name := range names {
			value, err := fs.GetXattr(ctx, root, ino, name)
			if err != nil {
				t.Fatalf("GetXattr(%s, %s): %v", path, name, err)
			}
			n.extra += fmt.Sprintf("x %q=%q\n", name, value)
		}
		if dir, err := fs.OpenAttr(ctx, root, ino, false); err == nil {
			entries := list(dir.Ino)
			slices.SortFunc(entries, func(a, b DirEntry) int { return strings.Compare(a.Name, b.Name) })
			for _, de := range entries {
				value, err := readFile(ctx, fs, de.Ino)
				if err != nil {
					t.Fatalf("read the attribute %s of %s: %v", de.Name, path, err)
				}
				n.extra += fmt.Sprintf("n %q=%q\n", de.Name, value)
			}
		}
		nodes[path] = n
		if attr.Type != TypeDirectory {
			return
		}
		for _, de := range list(ino) {
			child := de.Name
			if path != "." {
				child = path + "/" + de.Name
			}
			visit(child, de.Ino)
		}
	}
	visit(".", RootIno)
	return nodes
}

func (e *testEnv) diff(from, to segment.ID) []SnapshotChange {
	e.t.Helper()
	changes, err := DiffSnapshots(e.t.Context(), e.objs, from, to, DiffOptions{FSID: e.opts.FSID, TempDir: e.t.TempDir()})
	if err != nil {
		e.t.Fatalf("DiffSnapshots(%s, %s): %v", from, to, err)
	}
	return changes
}

// checkDiff compares what DiffSnapshots says of two snapshots with the two
// trees, path by path.
func checkDiff(t *testing.T, what string, changes []SnapshotChange, old, new map[string]treeNode) {
	t.Helper()
	want := make(map[string]SnapshotChangeKind)
	for p, n := range new {
		o, ok := old[p]
		switch {
		case !ok:
			want[p] = SnapshotAdded
		case o != n:
			want[p] = SnapshotModified
		}
	}
	for p := range old {
		if _, ok := new[p]; !ok {
			want[p] = SnapshotRemoved
		}
	}
	// The content that each inode of the older snapshot had.
	had := make(map[uint64]treeNode)
	for _, o := range old {
		had[o.attr.Ino] = o
	}
	got := make(map[string]SnapshotChangeKind)
	var last string
	for i, c := range changes {
		if i > 0 && c.Path <= last {
			t.Errorf("%s: %q after %q: not in the order of the paths, or twice", what, c.Path, last)
		}
		last = c.Path
		got[c.Path] = c.Kind
		at := new
		if c.Kind == SnapshotRemoved {
			at = old
		}
		n, ok := at[c.Path]
		if !ok {
			continue
		}
		if c.Ino != n.attr.Ino || c.Type != n.attr.Type {
			t.Errorf("%s: %s %q is inode %d of type %d, the tree has %d of type %d", what, c.Kind, c.Path, c.Ino, c.Type, n.attr.Ino, n.attr.Type)
		}
		if c.Kind == SnapshotModified && c.OldIno != old[c.Path].attr.Ino {
			t.Errorf("%s: %q was inode %d, the diff says %d", what, c.Path, old[c.Path].attr.Ino, c.OldIno)
		}
		if c.Kind == SnapshotRemoved || c.Data || c.Type == TypeDirectory {
			continue
		}
		// Without Data, what the inode had is what the path has.
		o, ok := had[c.Ino]
		if !ok {
			t.Errorf("%s: %s %q has no new data, and the inode %d is new", what, c.Kind, c.Path, c.Ino)
		} else if o.content != n.content || o.attr.Type != n.attr.Type {
			t.Errorf("%s: %s %q has no new data, but its content is not what inode %d had", what, c.Kind, c.Path, c.Ino)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(want)) {
		if got[p] != want[p] {
			t.Errorf("%s: %q is %s, the diff says %q", what, p, want[p], got[p])
		}
	}
	for _, p := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[p]; !ok {
			t.Errorf("%s: the diff says that %q is %s, and the trees have the same there", what, p, got[p])
		}
	}
}

// TestSnapshotDiffIsWhatTheTreesShow changes a tree at random between
// snapshots, and compares the diff of every two snapshots, in both
// directions, with a walk of both.
func TestSnapshotDiffIsWhatTheTreesShow(t *testing.T) {
	for seed := range uint64(6) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			e := newEnv(t)
			ctx := t.Context()
			rng := rand.New(rand.NewPCG(seed, 7))
			// pick returns a path of the tree with its inode and that of
			// its directory, and whether there is one of the kind.
			type picked struct {
				dir, ino uint64
				name     string
			}
			pick := func(want func(Attr) bool) (picked, bool) {
				var all []picked
				var visit func(dir uint64)
				visit = func(dir uint64) {
					for _, name := range e.names(dir) {
						attr := e.lookup(root, dir, name)
						if want(attr) {
							all = append(all, picked{dir, attr.Ino, name})
						}
						if attr.Type == TypeDirectory {
							visit(attr.Ino)
						}
					}
				}
				visit(RootIno)
				if len(all) == 0 {
					return picked{}, false
				}
				return all[rng.IntN(len(all))], true
			}
			any := func(Attr) bool { return true }
			isDir := func(a Attr) bool { return a.Type == TypeDirectory }
			isFile := func(a Attr) bool { return a.Type == TypeRegular }
			dir := func() uint64 {
				if p, ok := pick(isDir); ok && rng.IntN(4) > 0 {
					return p.ino
				}
				return RootIno
			}
			name := func() string { return fmt.Sprintf("n%d", rng.IntN(12)) }
			data := func() []byte {
				// Some stored inline, some in segments.
				b := make([]byte, 1+rng.IntN(1<<rng.IntN(15)))
				for i := range b {
					b[i] = byte(rng.Uint32())
				}
				return b
			}
			// Operations may fail: a name that is taken, a directory
			// moved into itself or not empty.
			step := func() {
				switch rng.IntN(14) {
				case 0, 1:
					if a, created, err := tCreate(e.fs, ctx, root, dir(), name(), 0o644, true); err == nil && created {
						e.write(root, a.Ino, 0, data())
					}
				case 2:
					if p, ok := pick(isFile); ok {
						e.write(root, p.ino, uint64(rng.IntN(5000)), data())
					}
				case 3:
					_, _ = tMkdir(e.fs, ctx, root, dir(), name(), 0o755)
				case 4, 5:
					if p, ok := pick(any); ok {
						_ = tRename(e.fs, ctx, root, p.dir, p.name, dir(), name())
					}
				case 6:
					if p, ok := pick(any); ok {
						if _, err := e.fs.Remove(ctx, root, p.dir, p.name); err != nil {
							_, _ = e.fs.Rmdir(ctx, root, p.dir, p.name)
						}
					}
				case 7:
					if p, ok := pick(isFile); ok {
						_ = tLink(e.fs, ctx, root, p.ino, dir(), name())
					}
				case 8:
					_, _ = tSymlink(e.fs, ctx, root, dir(), name(), fmt.Sprintf("target%d", rng.IntN(3)))
				case 9:
					if p, ok := pick(any); ok {
						// Readable for all: the walk reads as another user.
						mode := uint32(0o644 + 0o111*rng.IntN(2) + 0o020*rng.IntN(2))
						if _, err := e.fs.SetAttr(ctx, root, p.ino, SetAttr{Mode: &mode}); err != nil {
							t.Fatalf("SetAttr: %v", err)
						}
					}
				case 10:
					if p, ok := pick(func(a Attr) bool { return a.Type != TypeSymlink }); ok {
						if _, err := e.fs.SetXattr(ctx, root, p.ino, "user.x", data()[:1], XattrEither); err != nil {
							t.Fatalf("SetXattr: %v", err)
						}
					}
				case 11:
					if p, ok := pick(isFile); ok {
						e.namedAttr(root, p.ino, "stream", data()[:1])
					}
				case 12:
					if p, ok := pick(isFile); ok {
						e.truncate(root, p.ino, uint64(rng.IntN(3000)))
					}
				case 13:
					// Moves data, and changes no file.
					e.gc(GCOptions{RepackThreshold: 0.5, MergeBelow: 1 << 20})
				}
			}
			var ids []segment.ID
			var trees []map[string]treeNode
			for round := range 4 {
				for range 10 + rng.IntN(40) {
					step()
				}
				snap := e.snapshot(fmt.Sprint(round))
				ids = append(ids, snap.ID)
				trees = append(trees, tree(t, e.restored(snap.ID)))
			}
			for i := range ids {
				for j := range ids {
					checkDiff(t, fmt.Sprintf("from %d to %d", i, j), e.diff(ids[i], ids[j]), trees[i], trees[j])
				}
			}
		})
	}
}

// TestSnapshotDiff has the cases by name.
func TestSnapshotDiff(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	big := make([]byte, 20000)
	for i := range big {
		big[i] = byte(i * 7)
	}
	file := func(dir uint64, name string, data []byte) Attr {
		t.Helper()
		a := e.create(root, dir, name, 0o644)
		e.write(root, a.Ino, 0, data)
		e.commit(a.Ino)
		return a
	}
	d := e.mkdir(root, RootIno, "dir", 0o755)
	sub := e.mkdir(root, d.Ino, "sub", 0o755)
	deep := file(sub.Ino, "deep", big)
	kept := file(d.Ino, "kept", []byte("kept"))
	mode := file(RootIno, "mode", big)
	written := file(RootIno, "written", big)
	two := file(RootIno, "two", []byte("two"))
	if err := tLink(e.fs, ctx, root, two.Ino, d.Ino, "two-again"); err != nil {
		t.Fatal(err)
	}
	replaced := file(RootIno, "replaced", []byte("old"))
	mover := file(RootIno, "mover", []byte("moves over replaced"))
	file(RootIno, "same", big)
	top := e.mkdir(root, RootIno, "top", 0o755)
	q := e.mkdir(root, top.Ino, "q", 0o755)
	file(q.Ino, "f", []byte("stays"))
	stream := file(RootIno, "stream", []byte("has a named attribute"))
	e.namedAttr(root, stream.Ino, "attr", []byte("one"))
	before := e.snapshot("before")

	chmod := uint32(0o600)
	if _, err := e.fs.SetAttr(ctx, root, mode.Ino, SetAttr{Mode: &chmod}); err != nil {
		t.Fatal(err)
	}
	e.write(root, written.Ino, 100, []byte("other"))
	e.commit(written.Ino)
	e.write(root, two.Ino, 0, []byte("TWO"))
	e.commit(two.Ino)
	if err := tRename(e.fs, ctx, root, RootIno, "dir", RootIno, "renamed"); err != nil {
		t.Fatal(err)
	}
	if err := tRename(e.fs, ctx, root, RootIno, "mover", RootIno, "replaced"); err != nil {
		t.Fatal(err)
	}
	fresh := file(RootIno, "fresh", []byte("fresh"))
	// top/q/f is the same file at the same path, by other directories
	// above it.
	if err := tRename(e.fs, ctx, root, RootIno, "top", RootIno, "top2"); err != nil {
		t.Fatal(err)
	}
	top1 := e.mkdir(root, RootIno, "top", 0o755)
	if err := tRename(e.fs, ctx, root, top.Ino, "q", top1.Ino, "q"); err != nil {
		t.Fatal(err)
	}
	// A named attribute that is written again is a change of its file.
	e.namedAttr(root, stream.Ino, "attr", []byte("two"))
	after := e.snapshot("after")

	type line struct {
		kind       SnapshotChangeKind
		typ        FileType
		ino, old   uint64
		data, seen bool
	}
	want := map[string]*line{
		".":                 {kind: SnapshotModified, typ: TypeDirectory, ino: RootIno, old: RootIno},
		"mode":              {kind: SnapshotModified, typ: TypeRegular, ino: mode.Ino, old: mode.Ino},
		"written":           {kind: SnapshotModified, typ: TypeRegular, ino: written.Ino, old: written.Ino, data: true},
		"two":               {kind: SnapshotModified, typ: TypeRegular, ino: two.Ino, old: two.Ino, data: true},
		"top":               {kind: SnapshotModified, typ: TypeDirectory, ino: top1.Ino, old: top.Ino},
		"top/q":             {kind: SnapshotModified, typ: TypeDirectory, ino: q.Ino, old: q.Ino},
		"top2":              {kind: SnapshotAdded, typ: TypeDirectory, ino: top.Ino},
		"stream":            {kind: SnapshotModified, typ: TypeRegular, ino: stream.Ino, old: stream.Ino},
		"fresh":             {kind: SnapshotAdded, typ: TypeRegular, ino: fresh.Ino, data: true},
		"replaced":          {kind: SnapshotModified, typ: TypeRegular, ino: mover.Ino, old: replaced.Ino},
		"mover":             {kind: SnapshotRemoved, typ: TypeRegular, ino: mover.Ino},
		"dir":               {kind: SnapshotRemoved, typ: TypeDirectory, ino: d.Ino},
		"dir/kept":          {kind: SnapshotRemoved, typ: TypeRegular, ino: kept.Ino},
		"dir/sub":           {kind: SnapshotRemoved, typ: TypeDirectory, ino: sub.Ino},
		"dir/sub/deep":      {kind: SnapshotRemoved, typ: TypeRegular, ino: deep.Ino},
		"dir/two-again":     {kind: SnapshotRemoved, typ: TypeRegular, ino: two.Ino},
		"renamed":           {kind: SnapshotAdded, typ: TypeDirectory, ino: d.Ino},
		"renamed/kept":      {kind: SnapshotAdded, typ: TypeRegular, ino: kept.Ino},
		"renamed/sub":       {kind: SnapshotAdded, typ: TypeDirectory, ino: sub.Ino},
		"renamed/sub/deep":  {kind: SnapshotAdded, typ: TypeRegular, ino: deep.Ino},
		"renamed/two-again": {kind: SnapshotAdded, typ: TypeRegular, ino: two.Ino, data: true},
	}
	for _, c := range e.diff(before.ID, after.ID) {
		w, ok := want[c.Path]
		if !ok {
			t.Errorf("not expected: %+v", c)
			continue
		}
		w.seen = true
		if c.Kind != w.kind || c.Type != w.typ || c.Ino != w.ino || c.OldIno != w.old || c.Data != w.data {
			t.Errorf("%q: got %+v, want %+v", c.Path, c, *w)
		}
	}
	for p, w := range want {
		if !w.seen {
			t.Errorf("%q is not in the diff", p)
		}
	}

	if changes := e.diff(after.ID, after.ID); len(changes) != 0 {
		t.Errorf("a snapshot differs from itself: %+v", changes)
	}
	var unknown segment.ID
	if _, err := DiffSnapshots(ctx, e.objs, unknown, after.ID, DiffOptions{FSID: e.opts.FSID, TempDir: t.TempDir()}); !errors.Is(err, ErrNoSnapshot) {
		t.Errorf("a snapshot that is not there: %v", err)
	}
	if ctx.Err() != nil {
		t.Fatal(context.Cause(ctx))
	}
}
