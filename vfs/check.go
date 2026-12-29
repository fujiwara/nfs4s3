package vfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/segment"
)

// CheckOptions configure Check.
type CheckOptions struct {
	// FSID is the file system ID.
	FSID string

	// VerifyData downloads every segment that is referenced and
	// verifies the checksums of its records. Without it, only the
	// existence and the size of the segments are checked.
	VerifyData bool

	// MaxProblems ends the check when that many problems were found.
	// Default 1000.
	MaxProblems int
}

// CheckReport is what Check found.
type CheckReport struct {
	deep bool // the segments were read

	// Problems are the inconsistencies: states that no sequence of
	// operations, crashes and restarts leads to.
	Problems []string

	Directories uint64
	Files       uint64
	Others      uint64 // symbolic links, devices, sockets and FIFOs

	// Unlinked counts the files without a name that wait to be deleted:
	// they were removed while open.
	Unlinked uint64

	Extents       uint64
	InlineBytes   uint64
	MaxExtents    uint64 // of one file
	MaxExtentsIno uint64
	Xattrs        uint64 // extended attributes
	NamedAttrs    uint64 // named attributes, which are not counted as files

	Segments     uint64 // known to the metadata
	SegmentBytes uint64 // data bytes in them
	LiveBytes    uint64 // of those, referenced by extents
	// Snapshots counts the snapshots, HeldSegments the segments that
	// they need, and UnfinishedSnapshots those that are being made or
	// deleted, or were when a server went away.
	Snapshots           uint64
	HeldSegments        uint64
	UnfinishedSnapshots uint64
	// DeadSegments counts the segments nothing refers to, which the GC
	// deletes.
	DeadSegments uint64
	// UnaccountedBytes are neither referenced nor recorded as freed.
	// A server that stops between the upload of a segment and the
	// commits that refer to it leaves such bytes. The GC accounts for
	// them.
	UnaccountedBytes uint64
	// StrayObjects counts the objects under the segment prefix that
	// the metadata does not know, which a stop between an upload and
	// its commit leaves as well. The GC deletes them.
	StrayObjects uint64
	StrayBytes   uint64

	// Counted says that the file system counts what is used, for the
	// quotas, and QuotaSubjects of how many subjects it has counts.
	Counted       bool
	QuotaSubjects uint64
}

// OK reports whether no problem was found.
func (r *CheckReport) OK() bool { return len(r.Problems) == 0 }

// String summarizes the report in a few lines.
func (r *CheckReport) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d directories, %d files, %d other inodes, %d unlinked files waiting to be deleted\n",
		r.Directories, r.Files, r.Others, r.Unlinked)
	fmt.Fprintf(&b, "%d extents, %d bytes inline, at most %d extents in a file (inode %d), %d extended attributes, %d named attributes\n",
		r.Extents, r.InlineBytes, r.MaxExtents, r.MaxExtentsIno, r.Xattrs, r.NamedAttrs)
	fmt.Fprintf(&b, "%d segments with %d bytes, %d of them referenced, %d unaccounted; %d segments are dead\n",
		r.Segments, r.SegmentBytes, r.LiveBytes, r.UnaccountedBytes, r.DeadSegments)
	fmt.Fprintf(&b, "%d objects with %d bytes are unknown to the metadata\n", r.StrayObjects, r.StrayBytes)
	fmt.Fprintf(&b, "%d snapshots, which need %d segments; %d snapshots are unfinished\n", r.Snapshots, r.HeldSegments, r.UnfinishedSnapshots)
	if r.Counted {
		fmt.Fprintf(&b, "what %d subjects of the quotas use is counted\n", r.QuotaSubjects)
	}
	fmt.Fprintf(&b, "%d problems", len(r.Problems))
	return b.String()
}

var errTooManyProblems = errors.New("too many problems")

type checker struct {
	ctx    context.Context
	meta   metastore.Store
	objs   objstore.Store
	opts   CheckOptions
	report *CheckReport
	// counts is what the inodes count for, for the quotas.
	counts map[Subject]Usage
}

func (c *checker) problemf(format string, args ...any) error {
	c.report.Problems = append(c.report.Problems, fmt.Sprintf(format, args...))
	if len(c.report.Problems) >= c.opts.MaxProblems {
		return errTooManyProblems
	}
	return nil
}

func (c *checker) scan(prefix []byte, fn func(kv metastore.KV) error) error {
	var start []byte
	for {
		kvs, err := c.meta.Scan(c.ctx, prefix, start, scanPageSize)
		if err != nil {
			return err
		}
		for _, kv := range kvs {
			if err := fn(kv); err != nil {
				return err
			}
		}
		if len(kvs) < scanPageSize {
			return nil
		}
		start = append(slices.Clone(kvs[len(kvs)-1].Key), 0)
	}
}

// checkInode is what the check keeps of every inode.
type checkInode struct {
	typ     FileType
	nlink   uint32
	size    uint64
	parent  uint64
	names   uint32
	subdirs uint32
	extents uint64
	// used is what the inode says its extents hold, and held what they do.
	used, held uint64
	// xattrs is how many extended attributes the inode says it has, and
	// xattrKeys how many there are.
	xattrs, xattrKeys uint32
	// role and attrDir are those of the inode: see Role.
	role    Role
	attrDir uint64
}

// segmentUse is what the check learns about a segment.
type segmentUse struct {
	known bool   // has an S record
	total uint64 // from the S record
	freed uint64 // sum of the free records
	// shared is the sum of the records of clones: the bytes that got
	// one more reference.
	shared uint64
	live   uint64 // referenced by extents
	held   bool   // needed by a snapshot
	// header is the segment ID that the object must hold: its own, or
	// for a copy the one it was copied from.
	header segment.ID
	// The records that extents refer to: where their data starts, and
	// its length and checksum.
	records map[uint64][2]uint32
}

// Check reads the whole file system and reports what is inconsistent in it:
// the fsck of nfs4s3. It changes nothing.
//
// The metadata must not change while it runs. Run it on a store that
// nothing else writes to, or on a snapshot.
func Check(ctx context.Context, meta metastore.Store, objs objstore.Store, opts CheckOptions) (*CheckReport, error) {
	if opts.FSID == "" {
		return nil, errors.New("vfs: file system ID is required")
	}
	if opts.MaxProblems <= 0 {
		opts.MaxProblems = 1000
	}
	c := &checker{ctx: ctx, meta: meta, objs: objs, opts: opts, report: &CheckReport{deep: opts.VerifyData}}
	err := c.run()
	if errors.Is(err, errTooManyProblems) {
		err = nil
	}
	return c.report, err
}

func (c *checker) run() error {
	if v, err := c.meta.Get(c.ctx, keyRestoring); err != nil {
		return err
	} else if v != nil {
		if err := c.problemf("the restore of snapshot %s did not finish", shownSnapshot(v)); err != nil {
			return err
		}
	}
	v, err := c.meta.Get(c.ctx, keyFormat)
	if err != nil {
		return err
	}
	if v == nil {
		return ErrNotFormatted
	}
	if len(v) != 1 || v[0] != formatVersion {
		return fmt.Errorf("vfs: unsupported format version %v", v)
	}
	if identity, err := c.meta.Get(c.ctx, keyIdentity); err != nil {
		return err
	} else if len(identity) != identitySize {
		if err := c.problemf("the identity of the file system is missing or damaged"); err != nil {
			return err
		}
	}

	inodes, err := c.checkInodes()
	if err != nil {
		return err
	}
	if err := c.checkDirents(inodes); err != nil {
		return err
	}
	orphans, err := c.checkOrphans(inodes)
	if err != nil {
		return err
	}
	if err := c.checkLinks(inodes, orphans); err != nil {
		return err
	}
	if err := c.checkXattrs(inodes); err != nil {
		return err
	}
	segments, err := c.checkExtents(inodes)
	if err != nil {
		return err
	}
	if err := c.checkSnapshots(segments); err != nil {
		return err
	}
	if err := c.checkQuota(); err != nil {
		return err
	}
	return c.checkSegments(segments)
}

// checkQuota checks that the counts of the quotas are what the inodes add
// up to.
func (c *checker) checkQuota() error {
	v, err := c.meta.Get(c.ctx, keyQuota)
	if err != nil {
		return err
	}
	c.report.Counted = v != nil
	stored := make(map[Subject]Usage)
	err = c.scan([]byte{kindQuota}, func(kv metastore.KV) error {
		what, s, ok := parseQuotaKey(kv.Key)
		if !ok || s.Kind != SubjectFS && s.Kind != SubjectUser && s.Kind != SubjectGroup || s.Kind == SubjectFS && s.ID != 0 {
			return c.problemf("key of a quota that names no subject: %x", kv.Key)
		}
		u := stored[s]
		var derr error
		switch what {
		case quotaBytes:
			u.Bytes, derr = metastore.DecodeCounter(kv.Value)
		case quotaInodes:
			u.Inodes, derr = metastore.DecodeCounter(kv.Value)
		case quotaLimits:
			_, derr = decodeLimits(kv.Value)
			if derr == nil {
				return nil
			}
		default:
			return c.problemf("key of a quota of an unknown kind: %x", kv.Key)
		}
		if derr != nil {
			return c.problemf("the quota of %s cannot be decoded", s)
		}
		stored[s] = u
		return nil
	})
	if err != nil {
		return err
	}
	if !c.report.Counted {
		if len(stored) > 0 {
			return c.problemf("%d subjects have counts of what they use, in a file system that does not count", len(stored))
		}
		return nil
	}
	c.report.QuotaSubjects = uint64(len(c.counts))
	for s, counted := range c.counts {
		if got := stored[s]; got != counted {
			if err := c.problemf("%s is counted with %d bytes and %d inodes, and has %d bytes and %d inodes",
				s, got.Bytes, got.Inodes, counted.Bytes, counted.Inodes); err != nil {
				return err
			}
		}
	}
	for s, got := range stored {
		if _, ok := c.counts[s]; !ok && got != (Usage{}) {
			if err := c.problemf("%s is counted with %d bytes and %d inodes, and has nothing", s, got.Bytes, got.Inodes); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkSnapshots checks that every snapshot has its objects, and holds the
// segments that its manifest names: what the garbage collection goes by is
// what a restore needs.
func (c *checker) checkSnapshots(segments map[segment.ID]*segmentUse) error {
	states := make(map[SnapshotID]string)
	err := c.scan([]byte{kindSnapshot}, func(kv metastore.KV) error {
		id, rec, err := decodeSnapshotRecord(kv.Key, kv.Value)
		if err != nil {
			return c.problemf("%v", err)
		}
		states[id] = rec.State
		if rec.State == snapshotComplete {
			c.report.Snapshots++
		} else {
			c.report.UnfinishedSnapshots++
		}
		return nil
	})
	if err != nil {
		return err
	}
	holds := make(map[SnapshotID]map[segment.ID]struct{})
	orphaned := make(map[SnapshotID]bool)
	err = c.scan([]byte{kindHold}, func(kv metastore.KV) error {
		if len(kv.Key) != 33 {
			return c.problemf("hold key of %d bytes", len(kv.Key))
		}
		var id SnapshotID
		var seg segment.ID
		copy(id[:], kv.Key[1:17])
		copy(seg[:], kv.Key[17:])
		if _, ok := states[id]; !ok {
			if orphaned[id] {
				return nil
			}
			orphaned[id] = true
			return c.problemf("segments are held for snapshot %s, which has no record", id)
		}
		if holds[id] == nil {
			holds[id] = make(map[segment.ID]struct{})
		}
		holds[id][seg] = struct{}{}
		use := segments[seg]
		if use == nil {
			use = &segmentUse{header: seg}
			segments[seg] = use
		}
		if !use.held {
			use.held = true
			c.report.HeldSegments++
		}
		return nil
	})
	if err != nil || c.objs == nil {
		return err
	}
	ids := make([]SnapshotID, 0, len(states))
	for id, state := range states {
		if state == snapshotComplete {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b SnapshotID) int { return bytes.Compare(a[:], b[:]) })
	for _, id := range ids {
		m, err := readSnapshotManifest(c.ctx, c.objs, c.opts.FSID, id)
		if errors.Is(err, objstore.ErrNotFound) {
			err = c.problemf("snapshot %s has no manifest", id)
		} else if err != nil && c.ctx.Err() == nil {
			err = c.problemf("%v", err)
		}
		if err != nil {
			return err
		}
		if m == nil {
			continue
		}
		missing := 0
		for _, s := range m.Segments {
			seg, _ := segment.ParseID(s.ID)
			if _, ok := holds[id][seg]; !ok {
				missing++
			}
		}
		if missing > 0 || len(holds[id]) != len(m.Segments) {
			if err := c.problemf("snapshot %s holds %d segments, its manifest names %d, of which %d are not held", id, len(holds[id]), len(m.Segments), missing); err != nil {
				return err
			}
		}
		if err := c.checkSnapshotMeta(id, m); err != nil {
			return err
		}
	}
	return nil
}

// checkSnapshotMeta compares the object with the metadata of a snapshot
// with what the manifest says about it.
func (c *checker) checkSnapshotMeta(id SnapshotID, m *SnapshotManifest) error {
	key := SnapshotMetaKey(c.opts.FSID, id)
	if !c.opts.VerifyData {
		info, err := c.objs.Head(c.ctx, key)
		if errors.Is(err, objstore.ErrNotFound) {
			return c.problemf("snapshot %s has no metadata: the object %s does not exist", id, key)
		}
		if err != nil {
			return err
		}
		if info.Size != m.Meta.Bytes {
			return c.problemf("the metadata of snapshot %s has %d bytes, its manifest says %d", id, info.Size, m.Meta.Bytes)
		}
		return nil
	}
	rc, _, err := c.objs.Get(c.ctx, key)
	if errors.Is(err, objstore.ErrNotFound) {
		return c.problemf("snapshot %s has no metadata: the object %s does not exist", id, key)
	}
	if err != nil {
		return err
	}
	defer rc.Close()
	sum := sha256.New()
	keys, err := readDump(io.TeeReader(rc, sum), func(key, value []byte) error { return nil })
	if errors.Is(err, ErrCorrupt) {
		return c.problemf("snapshot %s: %v", id, err)
	}
	if err != nil {
		return err
	}
	if keys != m.Meta.Keys || hex.EncodeToString(sum.Sum(nil)) != m.Meta.SHA256 {
		return c.problemf("the metadata of snapshot %s is not what its manifest says", id)
	}
	return nil
}

// checkXattrs checks that every extended attribute belongs to an inode
// that can have one, and that the inodes count theirs right: an inode that
// counts none is deleted without a look for them.
func (c *checker) checkXattrs(inodes map[uint64]*checkInode) error {
	err := c.scan([]byte{kindXattr}, func(kv metastore.KV) error {
		if len(kv.Key) <= 9 {
			return c.problemf("extended attribute key of %d bytes", len(kv.Key))
		}
		ino := binary.BigEndian.Uint64(kv.Key[1:])
		name := kv.Key[9:]
		c.report.Xattrs++
		n := inodes[ino]
		switch {
		case n == nil:
			return c.problemf("extended attribute %q of inode %d, which does not exist", name, ino)
		case n.typ != TypeRegular && n.typ != TypeDirectory || n.role != RolePlain:
			return c.problemf("extended attribute %q of inode %d, which is neither a file nor a directory", name, ino)
		case len(name) > MaxXattrName || len(kv.Value) < 1 || kv.Value[0] != xattrVersion || len(kv.Value) > 1+MaxXattrValue:
			return c.problemf("extended attribute %q of inode %d cannot be decoded", name, ino)
		}
		n.xattrKeys++
		return nil
	})
	if err != nil {
		return err
	}
	for ino, n := range inodes {
		if n.xattrs != n.xattrKeys {
			if err := c.problemf("inode %d counts %d extended attributes and has %d", ino, n.xattrs, n.xattrKeys); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *checker) checkInodes() (map[uint64]*checkInode, error) {
	inodes := make(map[uint64]*checkInode)
	c.counts = make(map[Subject]Usage)
	var maxIno uint64
	err := c.scan([]byte{kindInode}, func(kv metastore.KV) error {
		if len(kv.Key) != 9 {
			return c.problemf("inode key of %d bytes", len(kv.Key))
		}
		ino := binary.BigEndian.Uint64(kv.Key[1:])
		n, err := decodeInode(ino, kv.Value)
		if err != nil {
			return c.problemf("inode %d cannot be decoded", ino)
		}
		charge := n.charge()
		for _, s := range subjectsOf(charge.uid, charge.gid) {
			u := c.counts[s]
			u.Bytes += int64(charge.bytes)
			u.Inodes++
			c.counts[s] = u
		}
		inodes[ino] = &checkInode{typ: n.Type, nlink: n.Nlink, size: n.Size, parent: n.Parent, used: n.Used, xattrs: n.Xattrs, role: n.Role, attrDir: n.AttrDir}
		maxIno = max(maxIno, ino)
		switch {
		case n.Role == RoleAttrDir:
		case n.Role == RoleNamedAttr:
			c.report.NamedAttrs++
		case n.Type == TypeDirectory:
			c.report.Directories++
		case n.Type == TypeRegular:
			c.report.Files++
		default:
			c.report.Others++
		}
		if n.Size > MaxFileSize {
			return c.problemf("inode %d has size %d, above the maximum", ino, n.Size)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if root := inodes[RootIno]; root == nil || root.typ != TypeDirectory {
		if err := c.problemf("the root directory is missing"); err != nil {
			return nil, err
		}
	}
	v, err := c.meta.Get(c.ctx, keyNextIno)
	if err != nil {
		return nil, err
	}
	if len(v) != 8 {
		err = c.problemf("the inode counter is missing or damaged")
	} else if next := binary.BigEndian.Uint64(v); next <= maxIno {
		err = c.problemf("the inode counter is at %d, but inode %d exists", next, maxIno)
	}
	return inodes, err
}

func (c *checker) checkDirents(inodes map[uint64]*checkInode) error {
	return c.scan([]byte{kindDirent}, func(kv metastore.KV) error {
		hash, name, ok := parseDirentKey(kv.Key)
		if !ok {
			return c.problemf("directory entry key of %d bytes", len(kv.Key))
		}
		parent := binary.BigEndian.Uint64(kv.Key[1:])
		d, err := decodeDirent(kv.Value)
		if err != nil {
			return c.problemf("entry %q in inode %d cannot be decoded", name, parent)
		}
		if hash != nameHash(name) {
			if err := c.problemf("entry %q in inode %d is stored under the wrong hash", name, parent); err != nil {
				return err
			}
		}
		dir, child := inodes[parent], inodes[d.Ino]
		switch {
		case dir == nil || dir.typ != TypeDirectory:
			err = c.problemf("entry %q is in inode %d, which is not a directory", name, parent)
		case child == nil:
			err = c.problemf("entry %q in inode %d names inode %d, which does not exist", name, parent, d.Ino)
		case child.typ != d.Type:
			err = c.problemf("entry %q in inode %d says type %d, but inode %d has type %d", name, parent, d.Type, d.Ino, child.typ)
		case child.typ == TypeDirectory && child.parent != parent:
			err = c.problemf("directory %q (inode %d) is in inode %d, but says its parent is %d", name, d.Ino, parent, child.parent)
		case dir.role == RolePlain && child.role != RolePlain:
			err = c.problemf("entry %q in inode %d names inode %d, which belongs to named attributes", name, parent, d.Ino)
		case dir.role == RoleAttrDir && child.role != RoleNamedAttr:
			err = c.problemf("entry %q in the attribute directory %d names inode %d, which is not a named attribute", name, parent, d.Ino)
		case dir.role == RoleAttrDir && child.parent != dir.parent:
			err = c.problemf("named attribute %q (inode %d) of inode %d says it belongs to inode %d", name, d.Ino, dir.parent, child.parent)
		}
		if err != nil {
			return err
		}
		if child != nil {
			child.names++
			if child.typ == TypeDirectory && dir != nil {
				dir.subdirs++
			}
		}
		return nil
	})
}

func (c *checker) checkOrphans(inodes map[uint64]*checkInode) (map[uint64]bool, error) {
	orphans := make(map[uint64]bool)
	err := c.scan([]byte{kindOrphan}, func(kv metastore.KV) error {
		if len(kv.Key) != 9 {
			return c.problemf("orphan key of %d bytes", len(kv.Key))
		}
		ino := binary.BigEndian.Uint64(kv.Key[1:])
		orphans[ino] = true
		switch n := inodes[ino]; {
		case n == nil:
			return c.problemf("inode %d is marked as removed while open, but does not exist", ino)
		case n.nlink != 0:
			return c.problemf("inode %d is marked as removed while open, but has link count %d", ino, n.nlink)
		}
		c.report.Unlinked++
		return nil
	})
	return orphans, err
}

func (c *checker) checkLinks(inodes map[uint64]*checkInode, orphans map[uint64]bool) error {
	for ino, n := range inodes {
		if n.attrDir != 0 {
			if d := inodes[n.attrDir]; d == nil || d.role != RoleAttrDir || d.parent != ino {
				if err := c.problemf("inode %d names inode %d as its attribute directory, which is not that", ino, n.attrDir); err != nil {
					return err
				}
			}
		}
		want := n.names
		if n.role == RoleAttrDir {
			// It has no name: the inode it belongs to names it.
			owner := inodes[n.parent]
			switch {
			case owner == nil || owner.attrDir != ino || owner.role != RolePlain:
				err := c.problemf("attribute directory %d belongs to inode %d, which does not name it", ino, n.parent)
				if err != nil {
					return err
				}
				continue
			case n.names != 0 || n.subdirs != 0:
				if err := c.problemf("attribute directory %d has %d names and %d directories in it", ino, n.names, n.subdirs); err != nil {
					return err
				}
				continue
			}
			want = 2
		} else if n.role == RoleNamedAttr && n.names != 1 {
			// It is deleted with its name, also while it is open.
			if err := c.problemf("named attribute %d has %d names", ino, n.names); err != nil {
				return err
			}
			continue
		} else if n.typ == TypeDirectory {
			want = 2 + n.subdirs
			if ino != RootIno && n.names != 1 {
				if err := c.problemf("directory inode %d has %d names", ino, n.names); err != nil {
					return err
				}
				continue
			}
			if ino == RootIno && n.names != 0 {
				if err := c.problemf("the root directory has %d names", n.names); err != nil {
					return err
				}
			}
		} else if n.names == 0 && !orphans[ino] {
			if err := c.problemf("inode %d has no name and is not marked as removed while open", ino); err != nil {
				return err
			}
			continue
		}
		if n.nlink != want {
			if err := c.problemf("inode %d has link count %d, want %d", ino, n.nlink, want); err != nil {
				return err
			}
		}
	}
	// Every directory must hang below the root. A directory with one
	// name and the right parent can still be part of a loop.
	state := make(map[uint64]bool) // true: reaches the root
	state[RootIno] = true
	for ino, n := range inodes {
		if n.typ != TypeDirectory || n.role == RoleAttrDir {
			continue
		}
		var path []uint64
		reached := false
		for cur := ino; ; {
			if ok, seen := state[cur]; seen {
				reached = ok
				break
			}
			d := inodes[cur]
			if d == nil || d.typ != TypeDirectory || slices.Contains(path, cur) {
				break
			}
			path = append(path, cur)
			cur = d.parent
		}
		for _, p := range path {
			state[p] = reached
		}
		if !reached {
			if err := c.problemf("directory inode %d cannot be reached from the root", ino); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *checker) checkExtents(inodes map[uint64]*checkInode) (map[segment.ID]*segmentUse, error) {
	segments := make(map[segment.ID]*segmentUse)
	var prevIno, prevEnd uint64
	err := c.scan([]byte{kindExtent}, func(kv metastore.KV) error {
		off, ok := parseExtentKey(kv.Key)
		if !ok {
			return c.problemf("extent key of %d bytes", len(kv.Key))
		}
		ino := binary.BigEndian.Uint64(kv.Key[1:])
		e, err := decodeExtent(off, kv.Value)
		if err != nil {
			return c.problemf("extent at %d of inode %d cannot be decoded", off, ino)
		}
		c.report.Extents++
		n := inodes[ino]
		switch {
		case n == nil:
			err = c.problemf("extent at %d belongs to inode %d, which does not exist", off, ino)
		case n.typ != TypeRegular:
			err = c.problemf("extent at %d belongs to inode %d, which is not a regular file", off, ino)
		case e.end() > n.size:
			err = c.problemf("extent [%d, %d) of inode %d exceeds its size %d", off, e.end(), ino, n.size)
		}
		if err != nil {
			return err
		}
		if ino == prevIno && off < prevEnd {
			if err := c.problemf("extent at %d of inode %d overlaps the one that ends at %d", off, ino, prevEnd); err != nil {
				return err
			}
		}
		prevIno, prevEnd = ino, e.end()
		if n != nil {
			n.held += uint64(e.Length)
			n.extents++
			if n.extents > c.report.MaxExtents {
				c.report.MaxExtents, c.report.MaxExtentsIno = n.extents, ino
			}
		}
		if e.inline() {
			c.report.InlineBytes += uint64(e.Length)
			return nil
		}
		use := segments[e.Segment]
		if use == nil {
			use = &segmentUse{header: e.Segment, records: make(map[uint64][2]uint32)}
			segments[e.Segment] = use
		}
		use.live += uint64(e.Length)
		rec := [2]uint32{e.RecordLength, e.RecordChecksum}
		if prev, ok := use.records[e.RecordOffset]; ok && prev != rec {
			return c.problemf("extents of segment %s disagree about the record at %d", e.Segment, e.RecordOffset)
		}
		use.records[e.RecordOffset] = rec
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, ino := range slices.Sorted(maps.Keys(inodes)) {
		if n := inodes[ino]; n.used != n.held {
			if err := c.problemf("inode %d says it holds %d bytes, its extents hold %d", ino, n.used, n.held); err != nil {
				return nil, err
			}
		}
	}
	return segments, nil
}

func (c *checker) checkSegments(segments map[segment.ID]*segmentUse) error {
	err := c.scan([]byte{kindSegment}, func(kv metastore.KV) error {
		if len(kv.Key) != 17 && len(kv.Key) != 33 {
			return c.problemf("segment key of %d bytes", len(kv.Key))
		}
		var id segment.ID
		copy(id[:], kv.Key[1:17])
		use := segments[id]
		if use == nil {
			use = &segmentUse{header: id}
			segments[id] = use
		}
		if len(kv.Key) == 17 {
			total, origin, copied, ok := decodeSegmentInfo(kv.Value)
			if !ok {
				return c.problemf("the record of segment %s cannot be decoded", id)
			}
			use.known = true
			use.total = total
			// The object of a copy says it is the segment it was
			// copied from.
			if copied {
				use.header = origin
			}
			return nil
		}
		freed, shared, ok := decodeSegmentFree(kv.Value)
		if !ok {
			return c.problemf("a free record of segment %s cannot be decoded", id)
		}
		use.freed += freed
		use.shared += shared
		return nil
	})
	if err != nil {
		return err
	}
	ids := make([]segment.ID, 0, len(segments))
	for id := range segments {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b segment.ID) int { return bytes.Compare(a[:], b[:]) })
	for _, id := range ids {
		use := segments[id]
		if !use.known {
			if use.live > 0 {
				err = c.problemf("extents refer to segment %s, which has no record", id)
			} else if use.held {
				err = c.problemf("a snapshot needs segment %s, which has no record", id)
			} else {
				err = c.problemf("segment %s has free records, but no record of its own", id)
			}
			if err != nil {
				return err
			}
			continue
		}
		c.report.Segments++
		c.report.SegmentBytes += use.total
		c.report.LiveBytes += use.live
		// Every reference is to bytes of the segment or to bytes that a
		// clone shared, and is counted until it is freed.
		if use.live+use.freed > use.total+use.shared {
			if err := c.problemf("segment %s: %d referenced + %d freed bytes exceed its %d bytes and the %d that are shared", id, use.live, use.freed, use.total, use.shared); err != nil {
				return err
			}
		} else {
			c.report.UnaccountedBytes += use.total + use.shared - use.live - use.freed
		}
		if use.live == 0 && !use.held {
			// The GC may have deleted the object already.
			c.report.DeadSegments++
			continue
		}
		if c.objs == nil {
			continue
		}
		if err := c.checkObject(id, use); err != nil {
			return err
		}
	}
	if c.objs == nil {
		return nil
	}
	for info, err := range c.objs.List(c.ctx, c.opts.FSID+"/seg/") {
		if err != nil {
			return err
		}
		id, err := segment.ParseID(info.Key[strings.LastIndexByte(info.Key, '/')+1:])
		if err != nil || segment.Key(c.opts.FSID, id) != info.Key {
			if err := c.problemf("object %s is not a segment", info.Key); err != nil {
				return err
			}
			continue
		}
		if use := segments[id]; use == nil || !use.known {
			c.report.StrayObjects++
			c.report.StrayBytes += uint64(info.Size)
		}
	}
	return nil
}

// checkObject compares what extents say about a segment with its object.
func (c *checker) checkObject(id segment.ID, use *segmentUse) error {
	key := segment.Key(c.opts.FSID, id)
	if !c.opts.VerifyData {
		info, err := c.objs.Head(c.ctx, key)
		if errors.Is(err, objstore.ErrNotFound) {
			return c.problemf("segment %s is needed, but its object %s does not exist", id, key)
		}
		if err != nil {
			return err
		}
		for off, rec := range use.records {
			if off+uint64(rec[0]) > uint64(info.Size) {
				return c.problemf("segment %s: a record at %d of %d bytes is referenced, but the object has %d bytes", id, off, rec[0], info.Size)
			}
		}
		return nil
	}
	rc, _, err := c.objs.Get(c.ctx, key)
	if errors.Is(err, objstore.ErrNotFound) {
		return c.problemf("segment %s is needed, but its object %s does not exist", id, key)
	}
	if err != nil {
		return err
	}
	data, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		return err
	}
	// Parse verifies the checksum of every record.
	hdr, refs, err := segment.Parse(data)
	if err != nil {
		return c.problemf("segment %s is damaged: %v", id, err)
	}
	if hdr.ID != use.header || hdr.FSID != c.opts.FSID {
		if err := c.problemf("object %s says it is segment %s of file system %q", key, hdr.ID, hdr.FSID); err != nil {
			return err
		}
	}
	stored := make(map[uint64][2]uint32, len(refs))
	var total uint64
	for _, ref := range refs {
		stored[ref.SegmentOffset] = [2]uint32{ref.Length, ref.Checksum}
		total += uint64(ref.Length)
	}
	if total != use.total {
		if err := c.problemf("segment %s holds %d bytes of data, but its record says %d", id, total, use.total); err != nil {
			return err
		}
	}
	for off, rec := range use.records {
		if stored[off] != rec {
			if err := c.problemf("segment %s: extents refer to a record at %d (%d bytes, checksum %08x), which it does not hold", id, off, rec[0], rec[1]); err != nil {
				return err
			}
		}
	}
	return nil
}
