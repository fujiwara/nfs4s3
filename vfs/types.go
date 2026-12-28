package vfs

import "slices"

import "time"

// RootIno is the inode number of the root directory.
const RootIno uint64 = 1

// MaxNameLength is the longest name of a directory entry, in bytes.
const MaxNameLength = 255

// MaxFileSize is the largest file size.
const MaxFileSize = 1<<63 - 1

// MaxLinks is the largest link count of an inode.
const MaxLinks = 1<<32 - 1

// FileType is the type of an inode.
type FileType uint8

const (
	TypeRegular FileType = iota + 1
	TypeDirectory
	TypeSymlink
	TypeFIFO
	TypeSocket
	TypeCharDevice
	TypeBlockDevice
)

func (t FileType) valid() bool {
	return t >= TypeRegular && t <= TypeBlockDevice
}

// Role is what an inode is among the named attributes of a file.
type Role uint8

const (
	RolePlain     Role = iota // a file, a directory or another object with a name
	RoleAttrDir               // the directory of the named attributes of an inode
	RoleNamedAttr             // a named attribute
)

func (r Role) valid(t FileType) bool {
	switch r {
	case RolePlain:
		return true
	case RoleAttrDir:
		return t == TypeDirectory
	case RoleNamedAttr:
		return t == TypeRegular
	}
	return false
}

// Permission and mode bits, as in POSIX.
const (
	ModeSetUID uint32 = 0o4000
	ModeSetGID uint32 = 0o2000
	ModeSticky uint32 = 0o1000
	ModePerm   uint32 = 0o777
	modeAll    uint32 = 0o7777
)

// Access mask bits for FS.Access.
const (
	AccessRead    uint32 = 4
	AccessWrite   uint32 = 2
	AccessExecute uint32 = 1
)

// Cred is the identity an operation runs as, as sent in AUTH_SYS.
type Cred struct {
	UID    uint32
	GID    uint32
	Groups []uint32

	// Checked says that whoever calls has checked already what these
	// credentials may do, as the kernel does for a FUSE mount: they then
	// only name the owner of what is created. Only such a caller may
	// give a name to a file that was created without one.
	Checked bool

	// ReadOnly says that whoever calls may change nothing: every call
	// that would fails with ErrReadOnly, whatever the modes allow, and
	// Access grants no writing.
	ReadOnly bool

	// Async says which of the changes of whoever calls are acknowledged
	// before they are in S3, instead of what Options.Async says for
	// everybody. AsyncDefault leaves it at that. A crash takes back the
	// latest of what was acknowledged early, and nothing of what a
	// caller that waits was answered: the changes reach S3 in one order.
	Async Async
}

func (c Cred) isRoot() bool { return c.UID == 0 || c.Checked }

func (c Cred) inGroup(gid uint32) bool {
	if c.GID == gid {
		return true
	}
	return slices.Contains(c.Groups, gid)
}

// Attr is the attributes of an inode.
type Attr struct {
	Ino   uint64
	Type  FileType
	Mode  uint32 // permission bits, set-user-ID, set-group-ID and sticky
	Nlink uint32
	UID   uint32
	GID   uint32
	Size  uint64
	// Used is how many bytes the file takes: for a regular file its size
	// less its holes, with what is written and not yet stored.
	Used       uint64
	Rdev       uint64 // device number of a device file
	Atime      time.Time
	Mtime      time.Time
	Ctime      time.Time
	Change     uint64 // grows whenever the content or the attributes change
	Generation uint32
	Role       Role
}

// SetAttr lists the attributes FS.SetAttr changes. Nil fields are left
// alone.
type SetAttr struct {
	Mode *uint32
	UID  *uint32
	GID  *uint32
	Size *uint64

	// Atime and Mtime set a time explicitly. AtimeNow and MtimeNow set it
	// to the server's clock, which needs less privilege.
	Atime    *time.Time
	Mtime    *time.Time
	AtimeNow bool
	MtimeNow bool

	// Ctime is the change time that the change leaves, instead of the
	// server's clock. It is for a front end whose kernel keeps the change
	// time of a file itself and sends it: what the kernel shows is then
	// what is stored. No client of NFS can set it.
	Ctime *time.Time
}

// ChangeInfo is the change attribute of a directory before and after an
// operation changed it. Both are read under the lock of the directory, so
// nothing else changed it in between.
type ChangeInfo struct {
	Before uint64
	After  uint64
}

// DirEntry is one entry returned by FS.ReadDir.
type DirEntry struct {
	Name string
	Ino  uint64
	Type FileType

	// Cookie resumes the listing after this entry.
	Cookie uint64
}
