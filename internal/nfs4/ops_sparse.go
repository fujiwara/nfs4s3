package nfs4

import "github.com/fujiwara/nfs4s3/internal/vfs"

// The operations of NFSv4.2 for sparse files (RFC 7862).

// minHole is the shortest hole READ_PLUS names. A shorter one costs less
// as zeros than as a segment of its own.
const minHole = 4096

// rangeArgs reads the arguments that ALLOCATE and DEALLOCATE share, and
// checks the stateid for writing.
func (c *compound) rangeArgs() (offset, length uint64, status uint32) {
	id := decodeStateid(c.d)
	offset = c.d.Uint64()
	length = c.d.Uint64()
	if c.d.Err() != nil {
		return 0, 0, ErrBadxdr
	}
	if !c.fh.set {
		return 0, 0, ErrNofilehandle
	}
	if st := c.checkStateid(id, c.fh.ino, shareAccessWrite); st != OK {
		return 0, 0, st
	}
	if length == 0 {
		return 0, 0, ErrInval
	}
	return offset, length, OK
}

func (c *compound) opAllocate() uint32 {
	offset, length, st := c.rangeArgs()
	if st != OK {
		return st
	}
	return c.status(c.fs.Allocate(c.ctx, c.cred, c.fh.ino, offset, length))
}

func (c *compound) opDeallocate() uint32 {
	offset, length, st := c.rangeArgs()
	if st != OK {
		return st
	}
	return c.status(c.fs.Deallocate(c.ctx, c.cred, c.fh.ino, offset, length))
}

func (c *compound) opSeek() uint32 {
	id := decodeStateid(c.d)
	offset := c.d.Uint64()
	what := c.d.Uint32()
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	if what != contentData && what != contentHole {
		return ErrUnionNotsupp
	}
	if st := c.checkStateid(id, c.fh.ino, shareAccessRead); st != OK {
		return st
	}
	pos, eof, err := c.fs.Seek(c.ctx, c.cred, c.fh.ino, offset, what == contentHole)
	if err != nil {
		return c.status(err)
	}
	c.e.Bool(eof)
	c.e.Uint64(pos)
	return OK
}

func (c *compound) opReadPlus() uint32 {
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
	data, covered, eof, err := c.fs.ReadSparse(c.ctx, c.cred, c.fh.ino, offset, int(min(count, c.cfg.MaxRead)))
	if err != nil {
		return c.status(err)
	}
	c.e.Bool(eof)
	countAt := c.e.Len()
	c.e.Uint32(0)
	segments := uint32(0)
	end := offset + uint64(len(data))
	put := func(from, to uint64, hole bool) {
		if from >= to {
			return
		}
		segments++
		if hole {
			c.e.Uint32(contentHole)
			c.e.Uint64(from)
			c.e.Uint64(to - from)
			return
		}
		c.e.Uint32(contentData)
		c.e.Uint64(from)
		c.e.Opaque(data[from-offset : to-offset])
	}
	// Data from pos on, up to the next hole that is long enough to name.
	pos := offset
	for i, r := range covered {
		gapEnd := end
		if i+1 < len(covered) {
			gapEnd = covered[i+1].Start
		}
		if i == 0 && r.Start-offset >= minHole {
			put(offset, r.Start, true)
			pos = r.Start
		}
		if gapEnd-r.End >= minHole {
			put(pos, r.End, false)
			put(r.End, gapEnd, true)
			pos = gapEnd
		}
	}
	if len(covered) == 0 {
		put(offset, end, true)
	} else {
		put(pos, end, false)
	}
	c.e.SetUint32(countAt, segments)
	return OK
}

// opCopy copies a range of the saved file handle's file to the current
// one's, in the server (RFC 7862, section 15.2). The copy is made before
// the reply, in the order of the file, whatever the client asks for: both
// are allowed to a server. A reply can be for fewer bytes than were asked
// for, and the client asks for the rest.
func (c *compound) opCopy() uint32 {
	srcID := decodeStateid(c.d)
	dstID := decodeStateid(c.d)
	srcOff := c.d.Uint64()
	dstOff := c.d.Uint64()
	count := c.d.Uint64()
	c.d.Bool() // consecutive
	c.d.Bool() // synchronous
	servers := c.d.Uint32()
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	if !c.fh.set || !c.savedFH.set {
		return ErrNofilehandle
	}
	if servers != 0 {
		// From another server.
		return ErrNotsupp
	}
	if st := c.checkStateid(srcID, c.savedFH.ino, shareAccessRead); st != OK {
		return st
	}
	if st := c.checkStateid(dstID, c.fh.ino, shareAccessWrite); st != OK {
		return st
	}
	n, err := c.fs.Copy(c.ctx, c.cred, c.savedFH.ino, srcOff, c.fh.ino, dstOff, count)
	if err != nil {
		return c.status(err)
	}
	c.e.Uint32(0) // no callback: the copy is done
	c.e.Uint64(n)
	c.e.Uint32(fileSync4)
	c.e.Fixed(c.writeVerifier[:])
	c.e.Bool(true) // consecutive
	c.e.Bool(true) // synchronous
	return OK
}

// opClone makes a range of the current file handle's file the same as a
// range of the saved one's, at once (RFC 7862, section 15.13). The server
// has no block size that the ranges must be aligned to.
func (c *compound) opClone() uint32 {
	srcID := decodeStateid(c.d)
	dstID := decodeStateid(c.d)
	srcOff := c.d.Uint64()
	dstOff := c.d.Uint64()
	count := c.d.Uint64()
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	if !c.fh.set || !c.savedFH.set {
		return ErrNofilehandle
	}
	if st := c.checkStateid(srcID, c.savedFH.ino, shareAccessRead); st != OK {
		return st
	}
	if st := c.checkStateid(dstID, c.fh.ino, shareAccessWrite); st != OK {
		return st
	}
	return c.status(c.fs.Clone(c.ctx, c.cred, c.savedFH.ino, srcOff, c.fh.ino, dstOff, count))
}
