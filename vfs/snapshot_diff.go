package vfs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/segment"
)

// What follows says which paths differ between two snapshots, from the
// metadata of the two alone: no file is looked at, and no segment is read.
//
// The metadata of a snapshot is its keys in their order, so two of them are
// read side by side, and only the keys that differ are kept. What that costs
// is the size of the metadata, not the number of files. What is kept in
// memory is the directories of both snapshots, with their names, and what
// differs.

// SnapshotChangeKind is what happened to a path between two snapshots.
type SnapshotChangeKind string

const (
	// SnapshotAdded: the newer snapshot has the path and the older has not.
	SnapshotAdded SnapshotChangeKind = "added"
	// SnapshotModified: both have the path, and what is there differs: its
	// content, its attributes, or what kind of thing it is.
	SnapshotModified SnapshotChangeKind = "modified"
	// SnapshotRemoved: the older snapshot has the path and the newer has not.
	SnapshotRemoved SnapshotChangeKind = "removed"
)

// SnapshotChange is a path that differs between two snapshots.
//
// A path is of the newer snapshot, or for one that was removed of the older.
// A file with several names is a change at each of them. A directory that
// was renamed is every path below its old name removed and every path below
// its new name added; the inode numbers say that they are the same files.
type SnapshotChange struct {
	Kind SnapshotChangeKind
	// Path is relative to the root of the file system, without a slash at
	// its start; the root itself is ".".
	Path string
	// Type is what is at the path: in the newer snapshot, or for a path
	// that was removed in the older.
	Type FileType
	// Ino is the inode at the path, in the same snapshot as Type.
	Ino uint64
	// OldIno is the inode that the path had in the older snapshot, for a
	// path that was modified. It is Ino unless the path got another file.
	OldIno uint64
	// Data is whether the content of the inode Ino may differ from what
	// that inode had in the older snapshot: the bytes of a file, or the
	// target of a symbolic link. It is true for an inode that the older
	// snapshot does not have, and never for a directory, whose content
	// is the other changes. When it is false and the older snapshot had
	// the inode at some path, what was there is what is here.
	Data bool
}

// DiffOptions are the options of DiffSnapshots.
type DiffOptions struct {
	// FSID is the file system ID.
	FSID string
	// TempDir is where the metadata of the two snapshots is kept while
	// they are compared. Default: the directory for temporary files.
	TempDir string
}

// diffEntry is a directory entry of one of the two snapshots.
type diffEntry struct {
	parent uint64
	name   string
	ino    uint64
	typ    FileType
}

func parseDiffEntry(key, value []byte) (diffEntry, error) {
	_, name, ok := parseDirentKey(key)
	if !ok {
		return diffEntry{}, fmt.Errorf("%w: directory entry", ErrCorrupt)
	}
	d, err := decodeDirent(value)
	if err != nil {
		return diffEntry{}, err
	}
	return diffEntry{parent: binary.BigEndian.Uint64(key[1:]), name: name, ino: d.Ino, typ: d.Type}, nil
}

// diffDir is where a directory is: the name it has in its parent.
type diffDir struct {
	parent uint64
	name   string
}

// diffSide is what is kept of one snapshot.
type diffSide struct {
	// dirs has every directory that has a name.
	dirs map[uint64]diffDir
	// entries are the directory entries that the other snapshot does not
	// have as they are.
	entries []diffEntry
	// moved has the directories among entries: what is below them is at
	// paths that the other snapshot may not have.
	moved map[uint64]struct{}

	paths map[uint64]string
	below map[uint64]bool
}

func newDiffSide() *diffSide {
	return &diffSide{
		dirs:  make(map[uint64]diffDir),
		moved: make(map[uint64]struct{}),
		paths: map[uint64]string{RootIno: ""},
		below: make(map[uint64]bool),
	}
}

func (s *diffSide) differs(e diffEntry) {
	s.entries = append(s.entries, e)
	if e.typ == TypeDirectory {
		s.moved[e.ino] = struct{}{}
	}
}

// chain returns the directories from dir up to the root, or false when the
// root is not reached that way: the directory of the named attributes of a
// file has no name.
func (s *diffSide) chain(dir uint64) ([]uint64, bool) {
	var up []uint64
	for dir != RootIno {
		d, ok := s.dirs[dir]
		// A loop is not what a file system has; the length ends one.
		if !ok || len(up) > len(s.dirs) {
			return nil, false
		}
		up = append(up, dir)
		dir = d.parent
	}
	return up, true
}

// path returns the path of a directory, "" for the root.
func (s *diffSide) path(dir uint64) (string, bool) {
	if p, ok := s.paths[dir]; ok {
		return p, true
	}
	up, ok := s.chain(dir)
	if !ok {
		return "", false
	}
	var b strings.Builder
	for _, ino := range slices.Backward(up) {
		if b.Len() > 0 {
			b.WriteByte('/')
		}
		b.WriteString(s.dirs[ino].name)
	}
	p := b.String()
	s.paths[dir] = p
	return p, true
}

// pathOf returns the path of a directory entry.
func (s *diffSide) pathOf(e diffEntry) (string, bool) {
	dir, ok := s.path(e.parent)
	if !ok {
		return "", false
	}
	if dir == "" {
		return e.name, true
	}
	return dir + "/" + e.name, true
}

// isBelow reports whether a directory is one of moved, or below one.
func (s *diffSide) isBelow(dir uint64) bool {
	if len(s.moved) == 0 {
		return false
	}
	if v, ok := s.below[dir]; ok {
		return v
	}
	up, ok := s.chain(dir)
	v := false
	if ok {
		for _, ino := range up {
			if _, ok := s.moved[ino]; ok {
				v = true
				break
			}
		}
	}
	s.below[dir] = v
	return v
}

// diffAt is what a snapshot has at a path.
type diffAt struct {
	ino uint64
	typ FileType
	// named is whether the path may be one that the other snapshot does
	// not have: its entry differs, or it is below a directory whose
	// entry does.
	named bool
}

// inodeContent reports whether two inodes of the same number differ in
// what their content is, as far as the inodes say: the extents say the rest.
func inodeContent(ino uint64, a, b []byte) (bool, error) {
	x, err := decodeInode(ino, a)
	if err != nil {
		return false, err
	}
	y, err := decodeInode(ino, b)
	if err != nil {
		return false, err
	}
	return x.Type != y.Type || x.Size != y.Size || x.Target != y.Target || x.Rdev != y.Rdev, nil
}

// sameValue reports whether both snapshots have a key, with the same value.
func sameValue(old, new []byte) bool {
	return old != nil && new != nil && bytes.Equal(old, new)
}

// DiffSnapshots returns the paths that differ between two snapshots of a
// file system, in the order of the paths. It reads the metadata of the two
// from the bucket and nothing else: it needs no server, changes nothing,
// and works on a copy of the bucket.
//
// What it returns is what a comparison of the two trees, path by path,
// would find: every path that only one of them has, and every path at
// which they differ. Named attributes and extended attributes count as
// attributes of their file.
func DiffSnapshots(ctx context.Context, objs objstore.Store, from, to segment.ID, opts DiffOptions) ([]SnapshotChange, error) {
	if opts.FSID == "" {
		return nil, errors.New("vfs: file system ID is required")
	}
	b, err := readBucket(ctx, objs, opts.FSID)
	if err != nil {
		return nil, err
	}
	var files [2]*os.File
	defer func() {
		for _, f := range files {
			if f != nil {
				f.Close()
				os.Remove(f.Name())
			}
		}
	}()
	for i, id := range []segment.ID{from, to} {
		snap := b.find(id)
		switch {
		case snap == nil || snap.Manifest == nil:
			return nil, fmt.Errorf("%w: %s", ErrNoSnapshot, id)
		case !snap.MetaArrived:
			return nil, fmt.Errorf("the metadata of snapshot %s is not there", id)
		}
		if files[i], err = fetchSnapshotMeta(ctx, objs, opts.FSID, snap, opts.TempDir); err != nil {
			return nil, err
		}
	}

	sides := [2]*diffSide{newDiffSide(), newDiffSide()}
	// changed has the inodes that both snapshots have and that differ,
	// with whether the inode says that its content does; added has those
	// that only the newer has; extents has those whose extents differ.
	changed := make(map[uint64]bool)
	added := make(map[uint64]struct{})
	extents := make(map[uint64]struct{})
	// touch notes that an inode differs in something that is not in it.
	touch := func(ino uint64) {
		if _, ok := changed[ino]; !ok {
			changed[ino] = false
		}
	}
	// owner is the file that an inode is a named attribute of, or the
	// directory of the named attributes of, or zero.
	owner := func(ino uint64, value []byte) (uint64, error) {
		n, err := decodeInode(ino, value)
		if err != nil {
			return 0, err
		}
		if n.Role == RolePlain {
			return 0, nil
		}
		return n.Parent, nil
	}
	err = mergeDumps(ctx, files[0], files[1], 0, func(key, old, new []byte) error {
		switch key[0] {
		case kindDirent:
			for i, value := range [][]byte{old, new} {
				if value == nil {
					continue
				}
				e, err := parseDiffEntry(key, value)
				if err != nil {
					return err
				}
				if e.typ == TypeDirectory {
					sides[i].dirs[e.ino] = diffDir{parent: e.parent, name: e.name}
				}
				if !sameValue(old, new) {
					sides[i].differs(e)
				}
			}
		case kindExtent:
			// An extended attribute is not looked at: the inode counts
			// them, and changes with each.
			if len(key) < 9 || sameValue(old, new) {
				return nil
			}
			extents[binary.BigEndian.Uint64(key[1:])] = struct{}{}
		case kindInode:
			if len(key) != 9 {
				return fmt.Errorf("%w: inode key", ErrCorrupt)
			}
			if sameValue(old, new) {
				return nil
			}
			ino := binary.BigEndian.Uint64(key[1:])
			for _, value := range [][]byte{old, new} {
				if value == nil {
					continue
				}
				of, err := owner(ino, value)
				if err != nil {
					return err
				}
				if of != 0 {
					touch(of)
				}
			}
			switch {
			case old == nil:
				added[ino] = struct{}{}
			case new != nil:
				content, err := inodeContent(ino, old, new)
				if err != nil {
					return err
				}
				changed[ino] = changed[ino] || content
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	differs := func(ino uint64) bool {
		if _, ok := added[ino]; ok {
			return true
		}
		_, ok := changed[ino]
		return ok
	}
	data := func(ino uint64, typ FileType) bool {
		if typ == TypeDirectory {
			return false
		}
		if _, ok := added[ino]; ok {
			return true
		}
		// Extents that differ are other data, or the same data somewhere
		// else. The garbage collection does not move what a snapshot
		// holds, so between two snapshots it is other data.
		if _, ok := extents[ino]; ok {
			return true
		}
		return changed[ino]
	}

	// What each snapshot has at the paths that may differ. The entries
	// that differ are known; those below a directory that moved, and
	// those of the inodes that differ, are found by reading the entries
	// again, which are at the start of the metadata.
	var at [2]map[string]diffAt
	for i, s := range sides {
		at[i] = make(map[string]diffAt)
		for _, e := range s.entries {
			if p, ok := s.pathOf(e); ok {
				at[i][p] = diffAt{ino: e.ino, typ: e.typ, named: true}
			}
		}
	}
	for _, f := range files {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
	}
	err = mergeDumps(ctx, files[0], files[1], kindDirent, func(key, old, new []byte) error {
		if key[0] != kindDirent {
			return nil
		}
		for i, value := range [][]byte{old, new} {
			if value == nil {
				continue
			}
			e, err := parseDiffEntry(key, value)
			if err != nil {
				return err
			}
			s := sides[i]
			below := s.isBelow(e.parent)
			if !below && (i == 0 || !differs(e.ino)) {
				continue
			}
			p, ok := s.pathOf(e)
			if !ok {
				continue
			}
			if _, ok := at[i][p]; !ok {
				at[i][p] = diffAt{ino: e.ino, typ: e.typ, named: below}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	var changes []SnapshotChange
	for p, n := range at[1] {
		o, had := at[0][p]
		c := SnapshotChange{Kind: SnapshotModified, Path: p, Type: n.typ, Ino: n.ino, OldIno: n.ino, Data: data(n.ino, n.typ)}
		switch {
		case had && o.ino == n.ino && o.typ == n.typ && !differs(n.ino):
			// The same at the same path, by other entries.
			continue
		case had:
			c.OldIno = o.ino
		case n.named:
			c.Kind, c.OldIno = SnapshotAdded, 0
		}
		changes = append(changes, c)
	}
	for p, o := range at[0] {
		if _, ok := at[1][p]; !ok {
			changes = append(changes, SnapshotChange{Kind: SnapshotRemoved, Path: p, Type: o.typ, Ino: o.ino})
		}
	}
	if differs(RootIno) {
		changes = append(changes, SnapshotChange{Kind: SnapshotModified, Path: ".", Type: TypeDirectory, Ino: RootIno, OldIno: RootIno})
	}
	slices.SortFunc(changes, func(a, b SnapshotChange) int { return strings.Compare(a.Path, b.Path) })
	return changes, nil
}

// mergeDumps reads the metadata of two snapshots side by side and calls fn
// for every key that either has, in the order of the keys, with the value
// of each, nil where it has not got the key. With last, it ends after the
// keys of that kind.
func mergeDumps(ctx context.Context, a, b io.Reader, last byte, fn func(key, old, new []byte) error) error {
	var (
		readers [2]*dumpReader
		keys    [2][]byte
		values  [2][]byte
		done    [2]bool
		err     error
	)
	advance := func(i int) error {
		key, value, err := readers[i].next()
		if errors.Is(err, io.EOF) || err == nil && last != 0 && key[0] > last {
			keys[i], values[i], done[i] = nil, nil, true
			return nil
		}
		if err != nil {
			return err
		}
		if len(key) == 0 || keys[i] != nil && bytes.Compare(key, keys[i]) <= 0 {
			return fmt.Errorf("%w: metadata of a snapshot: keys out of order", ErrCorrupt)
		}
		keys[i], values[i] = key, value
		return nil
	}
	for i, r := range []io.Reader{a, b} {
		if readers[i], err = newDumpReader(r); err != nil {
			return err
		}
		if err := advance(i); err != nil {
			return err
		}
	}
	for n := 0; !done[0] || !done[1]; n++ {
		if n%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		order := 0
		switch {
		case done[0]:
			order = 1
		case done[1]:
			order = -1
		default:
			order = bytes.Compare(keys[0], keys[1])
		}
		var key, old, new []byte
		if order <= 0 {
			key, old = keys[0], values[0]
		}
		if order >= 0 {
			key, new = keys[1], values[1]
		}
		if err := fn(key, old, new); err != nil {
			return err
		}
		if order <= 0 {
			if err := advance(0); err != nil {
				return err
			}
		}
		if order >= 0 {
			if err := advance(1); err != nil {
				return err
			}
		}
	}
	return nil
}
