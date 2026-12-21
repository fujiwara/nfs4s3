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
