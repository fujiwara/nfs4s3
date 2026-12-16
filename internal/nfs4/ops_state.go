package nfs4

import (
	"bytes"

	"github.com/fujiwara/nfs4s3/internal/vfs"
	"github.com/fujiwara/nfs4s3/internal/xdr"
)

func (c *compound) opTestStateid() uint32 {
	n := c.d.Count(4 + stateOtherSz)
	ids := make([]stateid, n)
	for i := range ids {
		ids[i] = decodeStateid(c.d)
	}
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	c.e.Uint32(uint32(n))
	for _, id := range ids {
		st := ErrBadStateid
		// The special stateids name no state, so they are not valid
		// here.
		switch {
		case id.special() || id == currentStateid:
		case c.state.locks[id.other] != nil:
			_, st = c.state.lookupLock(c.client, id)
		default:
			_, st = c.state.lookupOpen(c.client, id)
		}
		c.e.Uint32(st)
	}
	return OK
}

func (c *compound) opFreeStateid() uint32 {
	id := decodeStateid(c.d)
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	if id == currentStateid && c.hasStateid {
		id = c.stateid
	}
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	if o := c.state.opens[id.other]; o != nil && o.client == c.client {
		// The stateid of an open is freed by CLOSE.
		return ErrLocksHeld
	}
	if l := c.state.locks[id.other]; l != nil && l.client == c.client {
		if len(l.ranges) > 0 {
			return ErrLocksHeld
		}
		c.state.removeLock(l)
		return OK
	}
	return ErrBadStateid
}

// verify compares the attributes a client sent with those of the current
// file, and returns whether they are the same.
func (c *compound) verify() (same bool, status uint32) {
	request := decodeBitmap(c.d)
	want := c.d.Opaque(1 << 16)
	if c.d.Err() != nil {
		return false, ErrBadxdr
	}
	if !c.fh.set {
		return false, ErrNofilehandle
	}
	for n := range len(request) * 32 {
		if !request.has(n) {
			continue
		}
		switch {
		case n == attrRdattrError || n == attrTimeAccessSet || n == attrTimeModifySet:
			// Not attributes a file has.
			return false, ErrInval
		case !supportedAttrs.has(n):
			return false, ErrAttrnotsupp
		}
	}
	a, err := c.fs.GetAttr(c.ctx, c.fh.ino)
	if err != nil {
		return false, c.status(err)
	}
	var statfs vfs.StatFS
	if needsStatFS(request) {
		if statfs, err = c.fs.StatFS(c.ctx); err != nil {
			return false, c.status(err)
		}
	}
	e := xdr.NewEncoder(nil)
	c.encodeFattr(e, request, &a, &statfs)
	d := xdr.NewDecoder(e.Bytes())
	decodeBitmap(d)
	return bytes.Equal(d.Opaque(1<<20), want), OK
}

func (c *compound) opVerify() uint32 {
	same, st := c.verify()
	if st == OK && !same {
		return ErrNotSame
	}
	return st
}

func (c *compound) opNverify() uint32 {
	same, st := c.verify()
	if st == OK && same {
		return ErrSame
	}
	return st
}
