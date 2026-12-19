package nfs4

import (
	"github.com/fujiwara/nfs4s3/internal/vfs"
	"github.com/fujiwara/nfs4s3/internal/xdr"
)

// maxOwner is the longest name of an open-owner or lock-owner.
const maxOwner = 1024

// lockTarget checks that the current filehandle is a file that can be
// locked.
func (c *compound) lockTarget() uint32 {
	if !c.fh.set {
		return ErrNofilehandle
	}
	a, err := c.fs.GetAttr(c.ctx, c.fh.ino)
	if err != nil {
		return c.status(err)
	}
	switch a.Type {
	case vfs.TypeRegular:
		return OK
	case vfs.TypeDirectory:
		return ErrIsdir
	}
	return ErrInval
}

// deny records who holds the lock that a LOCK or LOCKT ran into.
func (c *compound) deny(l *lockState, r lockRange) uint32 {
	e := xdr.NewEncoder(nil)
	e.Uint64(r.first)
	e.Uint64(r.length())
	if r.write {
		e.Uint32(lockWrite)
	} else {
		e.Uint32(lockRead)
	}
	e.Uint64(l.client.id)
	e.String(l.owner)
	c.denied = e.Bytes()
	return ErrDenied
}

func (c *compound) opLock() uint32 {
	d := c.d
	typ := d.Uint32()
	reclaim := d.Bool()
	offset := d.Uint64()
	length := d.Uint64()
	newOwner := d.Bool()
	var openID, lockID stateid
	var owner string
	if newOwner {
		d.Uint32() // seqid of the open, unused with sessions
		openID = decodeStateid(d)
		d.Uint32() // seqid of the lock
		d.Uint64() // client ID: the session says who the client is
		owner = string(d.Opaque(maxOwner))
	} else {
		lockID = decodeStateid(d)
		d.Uint32()
	}
	if d.Err() != nil {
		return ErrBadxdr
	}
	if typ < lockRead || typ > lockWriteW {
		return ErrInval
	}
	// The waiting kinds are the same to the server: the client polls.
	write := typ == lockWrite || typ == lockWriteW
	r, st := newLockRange(offset, length, write)
	if st != OK {
		return st
	}
	if st := c.lockTarget(); st != OK {
		return st
	}

	t := c.state
	t.mu.Lock()
	defer c.unlockState()
	if st := t.mayAcquire(c.client, reclaim, c.cfg.Now()); st != OK {
		return st
	}
	var o *openState
	var l *lockState
	if newOwner {
		if o, st = c.lookupStateid(openID); st != OK {
			return st
		}
		// A client may say "new" for an owner that it has used on
		// the file already.
		l = t.locksByKey[lockKey{c.client.id, owner, o.ino}]
	} else {
		if lockID == currentStateid && c.hasStateid {
			lockID = c.stateid
		}
		if l, st = t.lookupLock(c.client, lockID); st != OK {
			return st
		}
		if l.open.ino != c.fh.ino {
			return ErrBadStateid
		}
		o, owner = l.open, l.owner
	}
	// A lock needs the file open for what it protects.
	if write && o.access&shareAccessWrite == 0 || !write && o.access&shareAccessRead == 0 {
		return ErrOpenmode
	}
	if other, held, ok := t.lockConflict(o.ino, c.client, owner, r); ok {
		return c.deny(other, held)
	}
	if l == nil {
		l = t.newLock(o, owner)
	}
	if reclaim {
		t.reclaimedLocks++
		c.client.reclaimed = true
	}
	l.ranges = setRange(l.ranges, r, true)
	l.id.seqid++
	c.stateid, c.hasStateid = l.id, true
	encodeStateid(c.e, l.id)
	return OK
}

func (c *compound) opLockt() uint32 {
	d := c.d
	typ := d.Uint32()
	offset := d.Uint64()
	length := d.Uint64()
	d.Uint64() // client ID
	owner := string(d.Opaque(maxOwner))
	if d.Err() != nil {
		return ErrBadxdr
	}
	if typ < lockRead || typ > lockWriteW {
		return ErrInval
	}
	r, st := newLockRange(offset, length, typ == lockWrite || typ == lockWriteW)
	if st != OK {
		return st
	}
	if st := c.lockTarget(); st != OK {
		return st
	}
	t := c.state
	t.mu.Lock()
	defer c.unlockState()
	if t.inGrace(c.cfg.Now()) {
		// Locks that are not reclaimed yet could be in the way.
		return ErrGrace
	}
	if other, held, ok := t.lockConflict(c.fh.ino, c.client, owner, r); ok {
		return c.deny(other, held)
	}
	return OK
}

func (c *compound) opLocku() uint32 {
	d := c.d
	typ := d.Uint32()
	d.Uint32() // seqid
	id := decodeStateid(d)
	offset := d.Uint64()
	length := d.Uint64()
	if d.Err() != nil {
		return ErrBadxdr
	}
	if typ < lockRead || typ > lockWriteW {
		return ErrInval
	}
	r, st := newLockRange(offset, length, false)
	if st != OK {
		return st
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	t := c.state
	t.mu.Lock()
	defer c.unlockState()
	if id == currentStateid && c.hasStateid {
		id = c.stateid
	}
	l, st := t.lookupLock(c.client, id)
	if st != OK {
		return st
	}
	if l.open.ino != c.fh.ino {
		return ErrBadStateid
	}
	// Unlocking what is not locked is not an error.
	l.ranges = setRange(l.ranges, r, false)
	l.id.seqid++
	c.stateid, c.hasStateid = l.id, true
	encodeStateid(c.e, l.id)
	return OK
}
