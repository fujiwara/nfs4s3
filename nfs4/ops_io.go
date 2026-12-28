package nfs4

import (
	"errors"

	"github.com/fujiwara/nfs4s3/vfs"
)

// checkStateid checks that a stateid lets the client read or write a file,
// and that no share reservation of another open forbids it. The special
// stateids stand for no open at all; permissions are checked by the VFS in
// any case.
func (c *compound) checkStateid(id stateid, ino uint64, access uint32) uint32 {
	if id == currentStateid {
		if !c.hasStateid {
			return ErrBadStateid
		}
		id = c.stateid
	}
	c.state.mu.Lock()
	defer c.unlockState()
	if id.special() {
		if c.state.inGrace(c.cfg.Now()) {
			// An open that is not reclaimed yet could deny this.
			return ErrGrace
		}
		if c.state.shareConflict(ino, nil, access, 0) {
			return ErrLocked
		}
		return OK
	}
	var o *openState
	var st uint32
	if l := c.state.locks[id.other]; l != nil {
		// A lock stateid stands for the open it came from.
		if l, st = c.state.lookupLock(c.client, id); st == OK {
			o = l.open
		}
	} else {
		o, st = c.state.lookupOpen(c.client, id)
	}
	if st != OK {
		return st
	}
	if o.ino != ino {
		return ErrBadStateid
	}
	if c.state.shareConflict(ino, o, access, 0) {
		return ErrLocked
	}
	// An open for writing may also read: clients read to fill in the
	// rest of a block they write partially.
	if access == shareAccessWrite && o.access&shareAccessWrite == 0 {
		return ErrOpenmode
	}
	return OK
}

func (c *compound) opOpen() uint32 {
	d := c.d
	d.Uint32() // seqid, unused with sessions
	access := d.Uint32()
	deny := d.Uint32()
	d.Uint64() // client ID of the owner, which the session implies
	owner := string(d.Opaque(maxOpaque))
	openType := d.Uint32()
	var (
		createMode uint32
		attrs      newAttrs
		attrStatus = OK
		verf       verifier
	)
	switch openType {
	case openNoCreate:
	case openCreate:
		createMode = d.Uint32()
		switch createMode {
		case createUnchecked, createGuarded:
			attrs, attrStatus = decodeFattr(d)
		case createExclusive:
			verf = decodeVerifier(d)
		case createExclusive1:
			verf = decodeVerifier(d)
			attrs, attrStatus = decodeFattr(d)
		default:
			d.Fail()
		}
	default:
		d.Fail()
	}
	if d.Err() != nil {
		return ErrBadxdr
	}
	claim := d.Uint32()
	var name string
	nameStatus := OK
	switch claim {
	case claimNull:
		name, nameStatus = c.decodeName()
	case claimFH, claimDelegPrevFH:
	case claimPrevious:
		d.Uint32()
	case claimDelegateCur:
		decodeStateid(d)
		d.Opaque(maxNameBytes)
	case claimDelegatePrev:
		d.Opaque(maxNameBytes)
	case claimDelegCurFH:
		decodeStateid(d)
	default:
		d.Fail()
	}
	if d.Err() != nil {
		return ErrBadxdr
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	const wantBits = shareAccessWantMask | 0x30000
	share := access &^ wantBits
	if share == 0 || share > shareAccessBoth || deny > shareAccessBoth {
		return ErrInval
	}
	if c.cred.ReadOnly && (share&shareAccessWrite != 0 || openType == openCreate) {
		// Said here, and not as a lack of permission on the file.
		return ErrRofs
	}
	switch claim {
	case claimNull, claimFH, claimPrevious:
		c.state.mu.Lock()
		st := c.state.mayAcquire(c.client, claim == claimPrevious, c.cfg.Now())
		c.unlockState()
		if st != OK {
			return st
		}
	default:
		// Claims of delegations, which the server never grants.
		return ErrNotsupp
	}
	if attrStatus != OK {
		return attrStatus
	}

	var (
		a        vfs.Attr
		cinfo    vfs.ChangeInfo
		created  bool
		attrset  bitmap
		truncate bool
		err      error
	)
	dir := c.fh.ino
	switch {
	case claim == claimFH || claim == claimPrevious:
		if openType == openCreate {
			return ErrInval
		}
		a, err = c.fs.GetAttr(c.ctx, c.fh.ino)
	case nameStatus != OK:
		return nameStatus
	case openType == openNoCreate:
		var da vfs.Attr
		if da, err = c.fs.GetAttr(c.ctx, dir); err != nil {
			break
		}
		cinfo = vfs.ChangeInfo{Before: da.Change, After: da.Change}
		a, err = c.fs.Lookup(c.ctx, c.cred, dir, name)
	default:
		var mode uint32
		if attrs.Mode != nil {
			mode = *attrs.Mode
		}
		switch createMode {
		case createExclusive, createExclusive1:
			// The verifier is stored with the file, so a request
			// that is repeated, on another session or after a
			// restart of the server, finds its own file. It then
			// sets the attributes again, in case the first try
			// did not get that far.
			a, cinfo, err = c.fs.CreateExclusive(c.ctx, c.cred, dir, name, mode, verf)
			created = err == nil
		default:
			a, created, cinfo, err = c.fs.Create(c.ctx, c.cred, dir, name, mode, createMode == createGuarded)
		}
		if err == nil && created {
			if st := c.applyAttrs(a.Ino, &attrs); st != OK {
				return st
			}
			attrset = attrs.set
		}
	}
	if errors.Is(err, vfs.ErrNotDir) && claim == claimNull {
		return c.notDir(dir)
	}
	if err != nil {
		return c.status(err)
	}
	switch a.Type {
	case vfs.TypeRegular:
	case vfs.TypeDirectory:
		return ErrIsdir
	case vfs.TypeSymlink:
		return ErrSymlink
	default:
		return ErrWrongType
	}
	if !created && claim != claimPrevious {
		// The creator of a file may open it whatever its mode, also
		// when it asks again, and a reclaim is of an open that was
		// allowed before; anyone else needs the permissions for
		// what they ask.
		var need uint32
		if share&shareAccessRead != 0 {
			need |= vfs.AccessRead
		}
		if share&shareAccessWrite != 0 {
			need |= vfs.AccessWrite
		}
		perm, err := c.fs.Access(c.ctx, c.cred, a.Ino, need|vfs.AccessExecute)
		if err != nil {
			return c.status(err)
		}
		// A client reads a program to run it, so whoever may execute
		// a file may read it, as with other NFS servers.
		if perm&vfs.AccessExecute != 0 {
			perm |= vfs.AccessRead
		}
		if perm&need != need {
			return ErrAccess
		}
		// Truncation waits until the share reservations allow the
		// open.
		truncate = openType == openCreate && createMode == createUnchecked && attrs.Size != nil && *attrs.Size == 0
	}

	// The file must outlive its names for as long as it is open.
	if err := c.fs.Hold(c.ctx, a.Ino); err != nil {
		return c.status(err)
	}
	c.state.mu.Lock()
	o, isNew := c.state.open(c.client, owner, a.Ino, share, deny)
	var id stateid
	if o != nil {
		id = o.id
	}
	if o == nil || !isNew {
		// One hold per open state: this one was not needed.
		c.state.released = append(c.state.released, a.Ino)
	}
	if o != nil && claim == claimPrevious {
		c.state.reclaimedOpens++
		c.client.reclaimed = true
	}
	c.unlockState()
	if o == nil {
		return ErrShareDenied
	}
	if truncate {
		// O_TRUNC on an existing file.
		if _, err := c.fs.SetAttr(c.ctx, c.cred, a.Ino, vfs.SetAttr{Size: attrs.Size}); err != nil {
			return c.status(err)
		}
		attrset = newBitmap(attrSize)
	}
	c.setFH(&a)
	c.stateid, c.hasStateid = id, true

	e := c.e
	encodeStateid(e, id)
	encodeChangeInfo(e, cinfo)
	e.Uint32(openResultLocktypePosix)
	encodeBitmap(e, attrset)
	// The server grants no delegations. A client that said what it
	// wants is told why it gets none.
	switch want := access & shareAccessWantMask; want {
	case 0:
		e.Uint32(openDelegateNone)
	case shareAccessWantNoDeleg:
		e.Uint32(openDelegateNoneExt)
		e.Uint32(whyNoDelegNotWanted)
	default:
		e.Uint32(openDelegateNoneExt)
		e.Uint32(whyNoDelegResource)
		e.Bool(false) // the server will not signal when one is available
	}
	return OK
}

// lookupStateid finds the open state of a stateid on the current file.
// The caller holds the lock of the state table.
func (c *compound) lookupStateid(id stateid) (*openState, uint32) {
	if id == currentStateid && c.hasStateid {
		id = c.stateid
	}
	o, st := c.state.lookupOpen(c.client, id)
	if st != OK {
		return nil, st
	}
	if o.ino != c.fh.ino {
		return nil, ErrBadStateid
	}
	return o, OK
}

func (c *compound) opOpenDowngrade() uint32 {
	id := decodeStateid(c.d)
	c.d.Uint32() // seqid
	access := c.d.Uint32() &^ (shareAccessWantMask | 0x30000)
	deny := c.d.Uint32()
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	o, st := c.lookupStateid(id)
	if st != OK {
		return st
	}
	// The new access and deny must be some of what the open has, and
	// values the owner has opened the file with before.
	if access == 0 || access > shareAccessBoth || deny > shareDenyBoth ||
		access&^o.access != 0 || deny&^o.deny != 0 ||
		o.accessSeen&(1<<access) == 0 || o.denySeen&(1<<deny) == 0 {
		return ErrInval
	}
	o.access, o.deny = access, deny
	o.id.seqid++
	c.stateid, c.hasStateid = o.id, true
	encodeStateid(c.e, o.id)
	return OK
}

func (c *compound) opClose() uint32 {
	c.d.Uint32() // seqid
	id := decodeStateid(c.d)
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	c.state.mu.Lock()
	defer c.unlockState()
	o, st := c.lookupStateid(id)
	if st != OK {
		return st
	}
	if o.holdsLocks() {
		return ErrLocksHeld
	}
	c.state.removeOpen(o)
	c.hasStateid = false
	encodeStateid(c.e, closedStateid)
	return OK
}

func (c *compound) opRead() uint32 {
	id := decodeStateid(c.d)
	offset := c.d.Uint64()
	count := c.d.Uint32()
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	if st := c.checkStateid(id, c.fh.ino, shareAccessRead); st != OK {
		return st
	}
	if offset > vfs.MaxFileSize {
		// Beyond any file: nothing to read.
		c.e.Bool(true)
		c.e.Uint32(0)
		return OK
	}
	data, eof, err := c.fs.Read(c.ctx, c.cred, c.fh.ino, offset, int(min(count, c.cfg.MaxRead)))
	if err != nil {
		return c.status(err)
	}
	c.e.Bool(eof)
	c.e.Opaque(data)
	return OK
}

// stableNames are the values of stable_how4 as the metrics name them.
var stableNames = [...]string{unstable4: "unstable", dataSync4: "data_sync", fileSync4: "file_sync"}

func (c *compound) opWrite() uint32 {
	id := decodeStateid(c.d)
	offset := c.d.Uint64()
	stable := c.d.Uint32()
	data := c.d.Opaque(int(c.cfg.MaxWrite))
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	if stable > fileSync4 {
		return ErrInval
	}
	c.detail = stableNames[stable]
	if st := c.checkStateid(id, c.fh.ino, shareAccessWrite); st != OK {
		return st
	}
	sync := stable != unstable4
	if err := c.fs.Write(c.ctx, c.cred, c.fh.ino, offset, data, sync); err != nil {
		return c.status(err)
	}
	c.e.Uint32(uint32(len(data)))
	if sync {
		// A synchronous write persists data and metadata together.
		c.e.Uint32(fileSync4)
	} else {
		c.e.Uint32(unstable4)
	}
	c.e.Fixed(c.writeVerifier[:])
	return OK
}

func (c *compound) opCommit() uint32 {
	c.d.Uint64() // offset and count: the whole file is committed
	c.d.Uint32()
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
	switch a.Type {
	case vfs.TypeRegular:
	case vfs.TypeDirectory:
		return ErrIsdir
	default:
		return ErrWrongType
	}
	if err := c.fs.Commit(c.ctx, c.cred, c.fh.ino); err != nil {
		return c.status(err)
	}
	c.e.Fixed(c.writeVerifier[:])
	return OK
}
