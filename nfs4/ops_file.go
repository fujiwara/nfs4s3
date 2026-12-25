package nfs4

import (
	"errors"
	"strings"

	"github.com/fujiwara/nfs4s3/vfs"
	"github.com/fujiwara/nfs4s3/xdr"
)

func (c *compound) setFH(a *vfs.Attr) {
	c.fh = fileHandle{ino: a.Ino, generation: a.Generation, set: true}
	c.hasStateid = false
}

// decodeName reads the name of a directory entry.
func (c *compound) decodeName() (string, uint32) {
	name := c.d.String(maxNameBytes)
	switch {
	case c.d.Err() != nil:
		return "", ErrBadxdr
	case name == "":
		return "", ErrInval
	case name == "." || name == ".." || strings.ContainsAny(name, "/\x00"):
		return "", ErrBadname
	case len(name) > vfs.MaxNameLength:
		return "", ErrNametoolong
	}
	return name, OK
}

func encodeChangeInfo(e *xdr.Encoder, ci vfs.ChangeInfo) {
	e.Bool(true) // atomic
	e.Uint64(ci.Before)
	e.Uint64(ci.After)
}

func (c *compound) opPutrootfh() uint32 {
	a, err := c.fs.GetAttr(c.ctx, c.export.root)
	if err != nil {
		return c.status(err)
	}
	c.setFH(&a)
	return OK
}

func (c *compound) opPutfh() uint32 {
	fh := c.d.Opaque(maxFHSize)
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	ino, generation, err := c.export.handles.Decode(fh)
	if err != nil {
		return ErrBadhandle
	}
	// Whether the file still exists shows when it is used. Inode
	// numbers are not reused, so the handle cannot name another file.
	c.fh = fileHandle{ino: ino, generation: generation, set: true}
	c.hasStateid = false
	return OK
}

func (c *compound) opGetfh() uint32 {
	if !c.fh.set {
		return ErrNofilehandle
	}
	c.e.Opaque(c.export.handles.Encode(c.fh.ino, c.fh.generation))
	return OK
}

func (c *compound) opSavefh() uint32 {
	if !c.fh.set {
		return ErrNofilehandle
	}
	c.savedFH = c.fh
	c.savedStateid, c.savedHasStateid = c.stateid, c.hasStateid
	return OK
}

func (c *compound) opRestorefh() uint32 {
	if !c.savedFH.set {
		return ErrRestorefh
	}
	c.fh = c.savedFH
	c.stateid, c.hasStateid = c.savedStateid, c.savedHasStateid
	return OK
}

// notDir returns the status for an operation that needs a directory and
// got something else.
func (c *compound) notDir(ino uint64) uint32 {
	a, err := c.fs.GetAttr(c.ctx, ino)
	if err != nil {
		return c.status(err)
	}
	if a.Type == vfs.TypeSymlink {
		return ErrSymlink
	}
	return ErrNotdir
}

func (c *compound) opLookup() uint32 {
	name, st := c.decodeName()
	if st != OK {
		return st
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	a, err := c.fs.Lookup(c.ctx, c.cred, c.fh.ino, name)
	if errors.Is(err, vfs.ErrNotDir) {
		return c.notDir(c.fh.ino)
	}
	if err != nil {
		return c.status(err)
	}
	c.setFH(&a)
	return OK
}

func (c *compound) opLookupp() uint32 {
	if !c.fh.set {
		return ErrNofilehandle
	}
	if c.fh.ino == c.export.root {
		return ErrNoent
	}
	var a vfs.Attr
	var err error
	if c.export.root == vfs.RootIno {
		a, err = c.fs.LookupParent(c.ctx, c.cred, c.fh.ino)
	} else {
		// Nothing above the root: also not from a directory that
		// was moved out of it.
		a, err = c.fs.LookupParentWithin(c.ctx, c.cred, c.fh.ino, c.export.root)
	}
	if errors.Is(err, vfs.ErrNotDir) {
		return c.notDir(c.fh.ino)
	}
	if err != nil {
		return c.status(err)
	}
	c.setFH(&a)
	return OK
}

// opOpenattr makes the directory of the named attributes of the current
// file the current file. The attributes in it are files, which the other
// operations look up, list, open, read, write and remove.
func (c *compound) opOpenattr() uint32 {
	create := c.d.Bool()
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	a, err := c.fs.OpenAttr(c.ctx, c.cred, c.fh.ino, create)
	if err != nil {
		return c.status(err)
	}
	c.setFH(&a)
	return OK
}

func (c *compound) opGetattr() uint32 {
	request := decodeBitmap(c.d)
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	a, err := c.fs.GetAttr(c.ctx, c.fh.ino)
	if err != nil {
		return c.status(err)
	}
	var statfs vfs.StatFS
	if needsStatFS(request) {
		if statfs, err = c.fs.StatFS(c.ctx); err != nil {
			return c.status(err)
		}
	}
	c.encodeFattr(c.e, request, &a, &statfs)
	return OK
}

func (c *compound) opAccess() uint32 {
	request := c.d.Uint32()
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	a, err := c.fs.GetAttr(c.ctx, c.fh.ino)
	if err != nil {
		return c.status(err)
	}
	perm, err := c.fs.Access(c.ctx, c.cred, c.fh.ino, vfs.AccessRead|vfs.AccessWrite|vfs.AccessExecute)
	if err != nil {
		return c.status(err)
	}
	var supported, granted uint32
	if a.Type == vfs.TypeDirectory {
		supported = access4Read | access4Lookup | access4Modify | access4Extend | access4Delete | xattrAccess
		if perm&vfs.AccessRead != 0 {
			granted |= access4Read
		}
		if perm&vfs.AccessExecute != 0 {
			granted |= access4Lookup
		}
		if perm&vfs.AccessWrite != 0 {
			granted |= access4Modify | access4Extend | access4Delete
		}
	} else {
		// Whether a file may be deleted depends on its directory.
		supported = access4Read | access4Modify | access4Extend | access4Execute
		if a.Type == vfs.TypeRegular {
			supported |= xattrAccess
		}
		if perm&vfs.AccessRead != 0 {
			granted |= access4Read
		}
		if perm&vfs.AccessWrite != 0 {
			granted |= access4Modify | access4Extend
		}
		if perm&vfs.AccessExecute != 0 {
			granted |= access4Execute
		}
	}
	// Extended attributes are read with the right to read and changed
	// with the right to write.
	if perm&vfs.AccessRead != 0 {
		granted |= access4Xaread | access4Xalist
	}
	if perm&vfs.AccessWrite != 0 {
		granted |= access4Xawrite
	}
	granted &= supported
	c.e.Uint32(supported & request)
	c.e.Uint32(granted & request)
	return OK
}

// encodeSecinfo writes the security flavors the server accepts, which are
// the same for every file.
func (c *compound) encodeSecinfo() {
	c.e.Uint32(2)
	c.e.Uint32(1) // AUTH_SYS
	c.e.Uint32(0) // AUTH_NONE
	// SECINFO consumes the current filehandle.
	c.fh = fileHandle{}
	c.hasStateid = false
}

func (c *compound) opSecinfo() uint32 {
	name, st := c.decodeName()
	if st != OK {
		return st
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	if _, err := c.fs.Lookup(c.ctx, c.cred, c.fh.ino, name); err != nil {
		return c.status(err)
	}
	c.encodeSecinfo()
	return OK
}

func (c *compound) opSecinfoNoName() uint32 {
	style := c.d.Uint32()
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	if style > 1 {
		return ErrInval
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	if style == 1 && c.fh.ino == c.export.root {
		// The parent of the root.
		return ErrNoent
	}
	c.encodeSecinfo()
	return OK
}

// applyAttrs sets what is left in attrs on a new file, and returns the
// status. The mode is expected to have been applied by the create.
func (c *compound) applyAttrs(ino uint64, attrs *newAttrs) uint32 {
	rest := attrs.SetAttr
	rest.Mode = nil
	if rest.Size != nil && *rest.Size == 0 {
		rest.Size = nil
	}
	if (&newAttrs{SetAttr: rest}).empty() {
		return OK
	}
	_, err := c.fs.SetAttr(c.ctx, c.cred, ino, rest)
	return c.status(err)
}

func (c *compound) opCreate() uint32 {
	d := c.d
	typ := d.Uint32()
	var target string
	var rdev uint64
	switch typ {
	case nf4Lnk:
		target = d.String(maxPath)
	case nf4Blk, nf4Chr:
		rdev = uint64(d.Uint32())<<32 | uint64(d.Uint32())
	}
	name, nameStatus := c.decodeName()
	if d.Err() != nil {
		return ErrBadxdr
	}
	attrs, st := decodeFattr(d)
	if d.Err() != nil {
		return ErrBadxdr
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	var vtype vfs.FileType
	switch typ {
	case nf4Dir, nf4Lnk:
	case nf4Blk:
		vtype = vfs.TypeBlockDevice
	case nf4Chr:
		vtype = vfs.TypeCharDevice
	case nf4Sock:
		vtype = vfs.TypeSocket
	case nf4Fifo:
		vtype = vfs.TypeFIFO
	default:
		// Regular files are created with OPEN.
		return ErrBadtype
	}
	if nameStatus != OK {
		return nameStatus
	}
	if st != OK {
		return st
	}
	mode := uint32(0)
	if attrs.Mode != nil {
		mode = *attrs.Mode
	}
	var (
		a     vfs.Attr
		cinfo vfs.ChangeInfo
		err   error
	)
	switch typ {
	case nf4Dir:
		a, cinfo, err = c.fs.Mkdir(c.onceCtx(), c.cred, c.fh.ino, name, mode)
	case nf4Lnk:
		if target == "" {
			return ErrInval
		}
		a, cinfo, err = c.fs.Symlink(c.onceCtx(), c.cred, c.fh.ino, name, target)
	default:
		a, cinfo, err = c.fs.Mknod(c.onceCtx(), c.cred, c.fh.ino, name, vtype, mode, rdev)
	}
	if errors.Is(err, vfs.ErrNotDir) {
		return c.notDir(c.fh.ino)
	}
	if err != nil {
		return c.status(err)
	}
	if typ == nf4Lnk {
		// The mode of a symbolic link means nothing.
		attrs.Mode = nil
	}
	// In a replay, what the request made may be gone again.
	if st := c.applyAttrs(a.Ino, &attrs); st != OK && !(c.replaying && st == ErrStale) {
		return st
	}
	c.setFH(&a)
	encodeChangeInfo(c.e, cinfo)
	encodeBitmap(c.e, attrs.set)
	return OK
}

func (c *compound) opRemove() uint32 {
	name, st := c.decodeName()
	if st != OK {
		return st
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	cinfo, err := c.fs.Remove(c.onceCtx(), c.cred, c.fh.ino, name)
	if errors.Is(err, vfs.ErrNotDir) {
		return c.notDir(c.fh.ino)
	}
	if err != nil {
		return c.status(err)
	}
	encodeChangeInfo(c.e, cinfo)
	return OK
}

func (c *compound) opRename() uint32 {
	oldName, oldStatus := c.decodeName()
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	newName, newStatus := c.decodeName()
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	if !c.fh.set || !c.savedFH.set {
		return ErrNofilehandle
	}
	if oldStatus != OK {
		return oldStatus
	}
	if newStatus != OK {
		return newStatus
	}
	src, dst, err := c.fs.Rename(c.onceCtx(), c.cred, c.savedFH.ino, oldName, c.fh.ino, newName)
	if err != nil {
		return c.status(err)
	}
	encodeChangeInfo(c.e, src)
	encodeChangeInfo(c.e, dst)
	return OK
}

func (c *compound) opLink() uint32 {
	name, st := c.decodeName()
	if st != OK {
		return st
	}
	if !c.fh.set || !c.savedFH.set {
		return ErrNofilehandle
	}
	cinfo, err := c.fs.Link(c.onceCtx(), c.cred, c.savedFH.ino, c.fh.ino, name)
	if errors.Is(err, vfs.ErrPerm) {
		// The only thing Link refuses this way is a directory.
		if a, aerr := c.fs.GetAttr(c.ctx, c.savedFH.ino); aerr == nil && a.Type == vfs.TypeDirectory {
			return ErrIsdir
		}
	}
	if err != nil {
		return c.status(err)
	}
	encodeChangeInfo(c.e, cinfo)
	return OK
}

func (c *compound) opReadlink() uint32 {
	if !c.fh.set {
		return ErrNofilehandle
	}
	target, err := c.fs.ReadLink(c.ctx, c.fh.ino)
	if err != nil {
		return c.status(err)
	}
	c.e.String(target)
	return OK
}

func (c *compound) opReaddir() uint32 {
	d := c.d
	cookie := d.Uint64()
	d.Fixed(verifierSize) // the listing needs no verifier: cookies never expire
	d.Uint32()            // dircount, a hint
	maxCount := d.Uint32()
	request := decodeBitmap(d)
	if d.Err() != nil {
		return ErrBadxdr
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	if cookie == 1 || cookie == 2 {
		// Reserved, and never handed out.
		return ErrBadCookie
	}
	maxCount = min(maxCount, c.cfg.MaxRead)
	// The reply holds the verifier, the entries, and two booleans that
	// end the list.
	const fixed = verifierSize + 4 + 4
	if maxCount < fixed {
		return ErrToosmall
	}
	// An entry takes at least 28 bytes without attributes.
	limit := min(int(maxCount)/28+1, 1024)
	entries, eof, err := c.fs.ReadDir(c.ctx, c.cred, c.fh.ino, cookie, limit)
	if err != nil {
		return c.status(err)
	}
	var statfs vfs.StatFS
	if needsStatFS(request) {
		if statfs, err = c.fs.StatFS(c.ctx); err != nil {
			return c.status(err)
		}
	}

	e := c.e
	start := e.Len()
	e.Fixed(make([]byte, verifierSize))
	// groupStart is where the entries with the cookie of the current one
	// begin. Entries that share a cookie cannot be told apart when the
	// listing resumes, so a reply never ends inside such a group.
	groupStart, groupCookie := e.Len(), uint64(0)
	for i := range entries {
		de := &entries[i]
		a, err := c.fs.GetAttr(c.ctx, de.Ino)
		if errors.Is(err, vfs.ErrStale) {
			// Removed since the directory was read.
			continue
		}
		if err != nil {
			return c.status(err)
		}
		entryStart := e.Len()
		if de.Cookie != groupCookie {
			groupStart, groupCookie = entryStart, de.Cookie
		}
		e.Bool(true)
		e.Uint64(de.Cookie)
		e.String(de.Name)
		c.encodeFattr(e, request, &a, &statfs)
		if e.Len()-start+8 > int(maxCount) {
			e.Truncate(groupStart)
			eof = false
			if groupStart == start+verifierSize {
				// Not even the first group of entries fits.
				return ErrToosmall
			}
			break
		}
	}
	e.Bool(false) // no more entries in this reply
	e.Bool(eof)
	return OK
}

func (c *compound) opSetattr() uint32 {
	id := decodeStateid(c.d)
	attrs, st := decodeFattr(c.d)
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	if st != OK {
		return st
	}
	if attrs.Size != nil {
		// A change of size is a write, and needs an open for writing
		// unless the client uses a special stateid.
		if st := c.checkStateid(id, c.fh.ino, shareAccessWrite); st != OK {
			return st
		}
	}
	if !attrs.empty() {
		if _, err := c.fs.SetAttr(c.ctx, c.cred, c.fh.ino, attrs.SetAttr); err != nil {
			return c.status(err)
		}
	}
	encodeBitmap(c.e, attrs.set)
	return OK
}
