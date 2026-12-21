package nfs4

import (
	"strings"

	"github.com/fujiwara/nfs4s3/internal/vfs"
)

// Extended attributes of NFSv4.2 (RFC 8276): pairs of a name and a value
// of a file or a directory, in one namespace, that of users. The client of
// Linux shows them as user.<name>.

const xattrAccess = access4Xaread | access4Xawrite | access4Xalist

// The options of SETXATTR.
const (
	setxattrEither  = 0
	setxattrCreate  = 1
	setxattrReplace = 2
)

// decodeXattrName reads the name of an extended attribute.
func (c *compound) decodeXattrName() (string, uint32) {
	name := c.d.String(maxNameBytes)
	switch {
	case c.d.Err() != nil:
		return "", ErrBadxdr
	case name == "" || strings.IndexByte(name, 0) >= 0:
		return "", ErrInval
	case len(name) > vfs.MaxXattrName:
		return "", ErrNametoolong
	}
	return name, OK
}

func (c *compound) opGetxattr() uint32 {
	name, st := c.decodeXattrName()
	if st != OK {
		return st
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	value, err := c.fs.GetXattr(c.ctx, c.cred, c.fh.ino, name)
	if err != nil {
		return c.status(err)
	}
	c.e.Opaque(value)
	return OK
}

func (c *compound) opSetxattr() uint32 {
	option := c.d.Uint32()
	name, st := c.decodeXattrName()
	if st != OK {
		return st
	}
	// More than a value may have, to tell a value that is too large from
	// a request that is malformed.
	value := c.d.Opaque(16 * vfs.MaxXattrValue)
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	var mode vfs.XattrMode
	switch option {
	case setxattrEither:
		mode = vfs.XattrEither
	case setxattrCreate:
		mode = vfs.XattrCreate
	case setxattrReplace:
		mode = vfs.XattrReplace
	default:
		return ErrInval
	}
	cinfo, err := c.fs.SetXattr(c.onceCtx(), c.cred, c.fh.ino, name, value, mode)
	if err != nil {
		return c.status(err)
	}
	encodeChangeInfo(c.e, cinfo)
	return OK
}

func (c *compound) opRemovexattr() uint32 {
	name, st := c.decodeXattrName()
	if st != OK {
		return st
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	cinfo, err := c.fs.RemoveXattr(c.onceCtx(), c.cred, c.fh.ino, name)
	if err != nil {
		return c.status(err)
	}
	encodeChangeInfo(c.e, cinfo)
	return OK
}

// opListxattrs returns the names from a cookie on, as many as fit maxcount,
// which is the size of the result as it is encoded. The cookie is the
// number of names that came before, in the order of the names: a list that
// changes between two requests can lose or repeat a name, like a directory
// that is read while it changes.
func (c *compound) opListxattrs() uint32 {
	cookie := c.d.Uint64()
	maxcount := c.d.Uint32()
	if c.d.Err() != nil {
		return ErrBadxdr
	}
	if !c.fh.set {
		return ErrNofilehandle
	}
	names, err := c.fs.ListXattrs(c.ctx, c.cred, c.fh.ino)
	if err != nil {
		return c.status(err)
	}
	if cookie > uint64(len(names)) {
		return ErrBadCookie
	}
	names = names[cookie:]
	// The cookie, the number of names, and whether these are the last.
	size, n := uint32(8+4+4), 0
	for n < len(names) {
		entry := 4 + uint32(len(names[n])+3)&^3
		if size+entry > maxcount {
			break
		}
		size += entry
		n++
	}
	if size > maxcount || n == 0 && len(names) > 0 {
		return ErrToosmall
	}
	c.e.Uint64(cookie + uint64(n))
	c.e.Uint32(uint32(n))
	for _, name := range names[:n] {
		c.e.String(name)
	}
	c.e.Bool(n == len(names))
	return OK
}
