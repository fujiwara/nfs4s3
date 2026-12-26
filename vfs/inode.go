package vfs

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"time"
)

const (
	inodeVersion  = 4
	direntVersion = 1
)

// inode is the stored form of an inode.
type inode struct {
	Ino        uint64 // from the key, not stored in the value
	Type       FileType
	Mode       uint32
	UID        uint32
	GID        uint32
	Nlink      uint32
	Generation uint32
	Size       uint64
	Rdev       uint64
	Atime      int64 // Unix nanoseconds
	Mtime      int64
	Ctime      int64
	Change     uint64
	Parent     uint64 // of a directory
	// Used is the number of bytes of a regular file that extents hold:
	// its size less its holes.
	Used uint64
	// Xattrs is the number of extended attributes of the inode.
	Xattrs uint32
	// Role says whether the inode is a directory of named attributes or
	// a named attribute. Both have the file they belong to as Parent.
	Role Role
	// AttrDir is the directory of the named attributes of the inode, or
	// zero when it has none.
	AttrDir uint64
	Target  string // of a symbolic link
	// was is what the inode counts for in the quotas as the metadata
	// has it: nothing, for an inode that is not stored yet.
	was charged

	// Verifier is what the client sent with the exclusive create that
	// made the file, or nil. It is how a repeated request is told from
	// one that finds a file in its way, also after a restart.
	Verifier []byte

	// governs is the inode whose owner and mode decide who may do what
	// with this one: the file a named attribute belongs to. It is not
	// stored, and nil for every other inode.
	governs *inode
}

// VerifierSize is the size of the verifier of an exclusive create.
const VerifierSize = 8

const inodeFixedSize = 1 + 1 + 4*5 + 8*8 + 4 + 1 + 8

func (n *inode) encode() []byte {
	b := make([]byte, 0, inodeFixedSize+4+len(n.Target))
	b = append(b, inodeVersion, byte(n.Type))
	b = binary.BigEndian.AppendUint32(b, n.Mode)
	b = binary.BigEndian.AppendUint32(b, n.UID)
	b = binary.BigEndian.AppendUint32(b, n.GID)
	b = binary.BigEndian.AppendUint32(b, n.Nlink)
	b = binary.BigEndian.AppendUint32(b, n.Generation)
	b = binary.BigEndian.AppendUint64(b, n.Size)
	b = binary.BigEndian.AppendUint64(b, n.Rdev)
	b = binary.BigEndian.AppendUint64(b, uint64(n.Atime))
	b = binary.BigEndian.AppendUint64(b, uint64(n.Mtime))
	b = binary.BigEndian.AppendUint64(b, uint64(n.Ctime))
	b = binary.BigEndian.AppendUint64(b, n.Change)
	b = binary.BigEndian.AppendUint64(b, n.Parent)
	b = binary.BigEndian.AppendUint64(b, n.Used)
	b = binary.BigEndian.AppendUint32(b, n.Xattrs)
	b = append(b, byte(n.Role))
	b = binary.BigEndian.AppendUint64(b, n.AttrDir)
	b = binary.BigEndian.AppendUint32(b, uint32(len(n.Target)))
	b = append(b, n.Target...)
	// Optional, at the end.
	b = append(b, n.Verifier...)
	return b
}

func decodeInode(ino uint64, b []byte) (*inode, error) {
	if len(b) < inodeFixedSize+4 || b[0] != inodeVersion {
		return nil, fmt.Errorf("%w: inode %d", ErrCorrupt, ino)
	}
	n := &inode{
		Ino:        ino,
		Type:       FileType(b[1]),
		Mode:       binary.BigEndian.Uint32(b[2:]),
		UID:        binary.BigEndian.Uint32(b[6:]),
		GID:        binary.BigEndian.Uint32(b[10:]),
		Nlink:      binary.BigEndian.Uint32(b[14:]),
		Generation: binary.BigEndian.Uint32(b[18:]),
		Size:       binary.BigEndian.Uint64(b[22:]),
		Rdev:       binary.BigEndian.Uint64(b[30:]),
		Atime:      int64(binary.BigEndian.Uint64(b[38:])),
		Mtime:      int64(binary.BigEndian.Uint64(b[46:])),
		Ctime:      int64(binary.BigEndian.Uint64(b[54:])),
		Change:     binary.BigEndian.Uint64(b[62:]),
		Parent:     binary.BigEndian.Uint64(b[70:]),
		Used:       binary.BigEndian.Uint64(b[78:]),
		Xattrs:     binary.BigEndian.Uint32(b[86:]),
		Role:       Role(b[90]),
		AttrDir:    binary.BigEndian.Uint64(b[91:]),
	}
	targetLen := int(binary.BigEndian.Uint32(b[99:]))
	end := inodeFixedSize + 4 + targetLen
	if !n.Type.valid() || !n.Role.valid(n.Type) || targetLen < 0 || len(b) != end && len(b) != end+VerifierSize {
		return nil, fmt.Errorf("%w: inode %d", ErrCorrupt, ino)
	}
	n.Target = string(b[inodeFixedSize+4 : end])
	if len(b) > end {
		n.Verifier = bytes.Clone(b[end:])
	}
	n.was = n.charge()
	return n, nil
}

// addUsed changes what the file holds by the change of its extents.
func (n *inode) addUsed(delta int64) {
	n.Used = uint64(int64(n.Used) + delta)
}

func (n *inode) attr() Attr {
	used := n.Size
	if n.Type == TypeRegular {
		used = n.Used
	}
	return Attr{
		Used:       used,
		Ino:        n.Ino,
		Type:       n.Type,
		Mode:       n.Mode,
		Nlink:      n.Nlink,
		UID:        n.UID,
		GID:        n.GID,
		Size:       n.Size,
		Rdev:       n.Rdev,
		Atime:      time.Unix(0, n.Atime),
		Mtime:      time.Unix(0, n.Mtime),
		Ctime:      time.Unix(0, n.Ctime),
		Change:     n.Change,
		Generation: n.Generation,
		Role:       n.Role,
	}
}

// dirent is the stored form of a directory entry.
type dirent struct {
	Ino  uint64
	Type FileType
}

func (d dirent) encode() []byte {
	b := make([]byte, 0, 10)
	b = append(b, direntVersion, byte(d.Type))
	return binary.BigEndian.AppendUint64(b, d.Ino)
}

func decodeDirent(b []byte) (dirent, error) {
	if len(b) != 10 || b[0] != direntVersion || !FileType(b[1]).valid() {
		return dirent{}, fmt.Errorf("%w: directory entry", ErrCorrupt)
	}
	return dirent{Type: FileType(b[1]), Ino: binary.BigEndian.Uint64(b[2:])}, nil
}
