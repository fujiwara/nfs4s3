package nfs4

import (
	"slices"
	"strconv"
	"time"

	"github.com/fujiwara/nfs4s3/vfs"
	"github.com/fujiwara/nfs4s3/xdr"
)

// bitmap is a bitmap4: bit n of the bitmap is bit n%32 of word n/32.
type bitmap []uint32

func (b bitmap) has(n int) bool {
	return n/32 < len(b) && b[n/32]&(1<<(n%32)) != 0
}

func (b *bitmap) set(n int) {
	for len(*b) <= n/32 {
		*b = append(*b, 0)
	}
	(*b)[n/32] |= 1 << (n % 32)
}

func (b bitmap) empty() bool {
	for _, w := range b {
		if w != 0 {
			return false
		}
	}
	return true
}

func newBitmap(bits ...int) bitmap {
	var b bitmap
	for _, n := range bits {
		b.set(n)
	}
	return b
}

func decodeBitmap(d *xdr.Decoder) bitmap {
	n := d.Count(4)
	if n > maxBitmap {
		d.Fail()
		return nil
	}
	b := make(bitmap, n)
	for i := range b {
		b[i] = d.Uint32()
	}
	return b
}

func encodeBitmap(e *xdr.Encoder, b bitmap) {
	// Trailing zero words carry nothing.
	for len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	e.Uint32(uint32(len(b)))
	for _, w := range b {
		e.Uint32(w)
	}
}

var (
	// supportedAttrs are the attributes GETATTR returns.
	supportedAttrs = newBitmap(
		attrSupportedAttrs, attrType, attrFHExpireType, attrChange, attrSize, attrLinkSupport,
		attrSymlinkSupport, attrNamedAttr, attrFSID, attrUniqueHandles, attrLeaseTime,
		attrRdattrError, attrCansettime, attrCaseInsensitive, attrCasePreserving,
		attrChownRestricted, attrFilehandle, attrFileid, attrFilesAvail, attrFilesFree,
		attrFilesTotal, attrHomogeneous, attrMaxfilesize, attrMaxlink, attrMaxname, attrMaxread,
		attrMaxwrite, attrMode, attrNoTrunc, attrNumlinks, attrOwner, attrOwnerGroup, attrRawdev,
		attrSpaceAvail, attrSpaceFree, attrSpaceTotal, attrSpaceUsed, attrTimeAccess,
		attrTimeAccessSet, attrTimeDelta, attrTimeMetadata, attrTimeModify, attrTimeModifySet,
		attrMountedOnFileid, attrSuppattrExclcreat, attrXattrSupport,
	)
	// settableAttrs are the attributes SETATTR, CREATE and OPEN accept.
	// An exclusive create accepts them all, because the server does not
	// keep the verifier in an attribute.
	settableAttrs = newBitmap(attrSize, attrMode, attrOwner, attrOwnerGroup, attrTimeAccessSet, attrTimeModifySet)
)

func fileType(a *vfs.Attr) uint32 {
	switch a.Role {
	case vfs.RoleAttrDir:
		return nf4Attrdir
	case vfs.RoleNamedAttr:
		return nf4Namedattr
	}
	switch a.Type {
	case vfs.TypeRegular:
		return nf4Reg
	case vfs.TypeDirectory:
		return nf4Dir
	case vfs.TypeSymlink:
		return nf4Lnk
	case vfs.TypeFIFO:
		return nf4Fifo
	case vfs.TypeSocket:
		return nf4Sock
	case vfs.TypeCharDevice:
		return nf4Chr
	case vfs.TypeBlockDevice:
		return nf4Blk
	}
	return 0
}

func encodeTime(e *xdr.Encoder, t time.Time) {
	e.Int64(t.Unix())
	e.Uint32(uint32(t.Nanosecond()))
}

// encodeFattr writes the attributes of the request that the server
// supports, as a fattr4.
func (c *compound) encodeFattr(e *xdr.Encoder, request bitmap, a *vfs.Attr, statfs *vfs.StatFS) {
	s := c.Server
	var returned bitmap
	for n := range len(request) * 32 {
		if request.has(n) && supportedAttrs.has(n) && n != attrTimeAccessSet && n != attrTimeModifySet {
			returned.set(n)
		}
	}
	encodeBitmap(e, returned)
	lenAt := e.Len()
	e.Uint32(0)
	for n := range len(returned) * 32 {
		if !returned.has(n) {
			continue
		}
		switch n {
		case attrSupportedAttrs:
			encodeBitmap(e, supportedAttrs)
		case attrType:
			e.Uint32(fileType(a))
		case attrFHExpireType:
			e.Uint32(0) // FH4_PERSISTENT
		case attrChange:
			e.Uint64(a.Change)
		case attrSize:
			e.Uint64(a.Size)
		case attrSpaceUsed:
			e.Uint64(a.Used)
		case attrLinkSupport, attrSymlinkSupport, attrUniqueHandles, attrCansettime,
			attrCasePreserving, attrChownRestricted, attrHomogeneous, attrNoTrunc:
			e.Bool(true)
		case attrNamedAttr:
			// "It may have": true for everything that can have named
			// attributes, whether it has any. The client of macOS
			// keeps a "no" for up to a minute and answers from it
			// that there is no attribute, also right after it set the
			// first one. With "yes" it asks, and finds none.
			e.Bool(a.Role == vfs.RolePlain)
		case attrCaseInsensitive:
			e.Bool(false)
		case attrFSID:
			e.Uint64(s.fs.ID())
			e.Uint64(0)
		case attrLeaseTime:
			e.Uint32(uint32(s.cfg.LeaseTime / time.Second))
		case attrRdattrError:
			e.Uint32(OK)
		case attrFilehandle:
			e.Opaque(c.export.handles.Encode(a.Ino, a.Generation))
		case attrFileid, attrMountedOnFileid:
			e.Uint64(a.Ino)
		case attrFilesAvail, attrFilesFree:
			e.Uint64(statfs.FilesFree)
		case attrFilesTotal:
			e.Uint64(statfs.FilesTotal)
		case attrMaxfilesize:
			e.Uint64(vfs.MaxFileSize)
		case attrMaxlink:
			e.Uint32(vfs.MaxLinks)
		case attrMaxname:
			e.Uint32(vfs.MaxNameLength)
		case attrMaxread:
			e.Uint64(uint64(s.cfg.MaxRead))
		case attrMaxwrite:
			e.Uint64(uint64(s.cfg.MaxWrite))
		case attrMode:
			e.Uint32(a.Mode)
		case attrNumlinks:
			e.Uint32(a.Nlink)
		case attrOwner:
			e.String(strconv.FormatUint(uint64(a.UID), 10))
		case attrOwnerGroup:
			e.String(strconv.FormatUint(uint64(a.GID), 10))
		case attrRawdev:
			e.Uint32(uint32(a.Rdev >> 32))
			e.Uint32(uint32(a.Rdev))
		case attrSpaceAvail, attrSpaceFree:
			e.Uint64(statfs.BytesFree)
		case attrSpaceTotal:
			e.Uint64(statfs.BytesTotal)
		case attrTimeAccess:
			encodeTime(e, a.Atime)
		case attrTimeDelta:
			e.Int64(0)
			e.Uint32(1)
		case attrTimeMetadata:
			encodeTime(e, a.Ctime)
		case attrTimeModify:
			encodeTime(e, a.Mtime)
		case attrSuppattrExclcreat:
			encodeBitmap(e, settableAttrs)
		case attrXattrSupport:
			e.Bool(true)
		}
	}
	e.SetUint32(lenAt, uint32(e.Len()-lenAt-4))
}

// needsStatFS reports whether a request asks for attributes of the file
// system.
func needsStatFS(request bitmap) bool {
	return slices.ContainsFunc([]int{attrFilesAvail, attrFilesFree, attrFilesTotal, attrSpaceAvail, attrSpaceFree, attrSpaceTotal}, request.has)
}

// statFS returns what the file system has in all and free, for a request
// that asks. A client whose export says who it is sees what the quotas of
// that user and group leave.
func (c *compound) statFS() (vfs.StatFS, error) {
	return c.fs.StatFSFor(c.ctx, c.export.cred)
}

// newAttrs is the attributes a client sets with SETATTR, CREATE or OPEN.
type newAttrs struct {
	vfs.SetAttr
	set bitmap // the attributes that are present
}

// empty reports whether nothing is left to set.
func (a *newAttrs) empty() bool {
	return a.Mode == nil && a.UID == nil && a.GID == nil && a.Size == nil &&
		a.Atime == nil && a.Mtime == nil && !a.AtimeNow && !a.MtimeNow
}

// decodeFattr reads a fattr4 with attributes to set. It returns a status
// other than OK for attributes that cannot be set; the decoder fails for
// malformed data.
func decodeFattr(d *xdr.Decoder) (newAttrs, uint32) {
	var a newAttrs
	a.set = decodeBitmap(d)
	vals := xdr.NewDecoder(d.Opaque(1 << 16))
	if d.Err() != nil {
		return a, ErrBadxdr
	}
	for n := range len(a.set) * 32 {
		if !a.set.has(n) {
			continue
		}
		switch n {
		case attrSize:
			a.Size = new(vals.Uint64())
		case attrMode:
			mode := vals.Uint32()
			// The client of macOS sends the bits of the file type
			// with the mode, as stat gives it. Those are dropped, as
			// the Linux server does; other bits are refused.
			mode &^= 0o170000
			if mode&^0o7777 != 0 {
				return a, ErrInval
			}
			a.Mode = &mode
		case attrOwner, attrOwnerGroup:
			id, err := strconv.ParseUint(vals.String(maxOpaque), 10, 32)
			if vals.Err() != nil {
				break
			}
			if err != nil {
				return a, ErrBadowner
			}
			if n == attrOwner {
				a.UID = new(uint32(id))
			} else {
				a.GID = new(uint32(id))
			}
		case attrTimeAccessSet, attrTimeModifySet:
			var t *time.Time
			now := false
			switch vals.Uint32() {
			case 0: // SET_TO_SERVER_TIME4
				now = true
			case 1: // SET_TO_CLIENT_TIME4
				sec, nsec := vals.Int64(), vals.Uint32()
				if nsec >= 1_000_000_000 {
					return a, ErrInval
				}
				t = new(time.Unix(sec, int64(nsec)))
			default:
				vals.Fail()
			}
			if n == attrTimeAccessSet {
				a.Atime, a.AtimeNow = t, now
			} else {
				a.Mtime, a.MtimeNow = t, now
			}
		default:
			if supportedAttrs.has(n) {
				// Read-only.
				return a, ErrInval
			}
			return a, ErrAttrnotsupp
		}
		if vals.Err() != nil {
			d.Fail()
			return a, ErrBadxdr
		}
	}
	if len(vals.Remaining()) != 0 {
		d.Fail()
		return a, ErrBadxdr
	}
	return a, OK
}
