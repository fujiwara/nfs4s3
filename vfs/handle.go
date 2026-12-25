package vfs

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
)

const (
	handleVersion = 1
	handleMACSize = 16

	// HandleSize is the length of an encoded file handle.
	HandleSize = 1 + 8 + 8 + 4 + handleMACSize
)

// HandleCodec makes and verifies NFS file handles. A handle names an inode
// and its generation, and is authenticated with an HMAC so that clients
// cannot forge handles to inodes they were never given.
type HandleCodec struct {
	fsid uint64
	key  []byte
	// root is the directory the handles are bound to, 0 for none.
	root uint64
}

// NewHandleCodec returns a codec for one file system. The key must stay the
// same for the lifetime of the file system, or every handle that clients
// hold becomes invalid.
func NewHandleCodec(fsid uint64, key []byte) (*HandleCodec, error) {
	if len(key) < 16 {
		return nil, errors.New("vfs: file handle key must be at least 16 bytes long")
	}
	return &HandleCodec{fsid: fsid, key: key}, nil
}

// Bound returns a codec whose handles are those of the clients that see
// the directory root as the root of the file system. A handle of one root
// is not one of another, nor of the file system as a whole: a client cannot
// use a handle that it was not given under its own root. The handles of the
// root of the file system itself are the ones of the codec.
func (c *HandleCodec) Bound(root uint64) *HandleCodec {
	if root == RootIno {
		root = 0
	}
	return &HandleCodec{fsid: c.fsid, key: c.key, root: root}
}

func (c *HandleCodec) mac(b []byte) []byte {
	h := hmac.New(sha256.New, c.key)
	h.Write(b)
	if c.root != 0 {
		// After the body, which has a fixed length.
		h.Write(binary.BigEndian.AppendUint64(nil, c.root))
	}
	return h.Sum(nil)[:handleMACSize]
}

// Encode returns the handle of an inode.
func (c *HandleCodec) Encode(ino uint64, generation uint32) []byte {
	b := make([]byte, 0, HandleSize)
	b = append(b, handleVersion)
	b = binary.BigEndian.AppendUint64(b, c.fsid)
	b = binary.BigEndian.AppendUint64(b, ino)
	b = binary.BigEndian.AppendUint32(b, generation)
	return append(b, c.mac(b)...)
}

// Decode verifies a handle and returns the inode and generation it names.
// It returns ErrBadHandle for a handle this codec did not make.
func (c *HandleCodec) Decode(handle []byte) (ino uint64, generation uint32, err error) {
	if len(handle) != HandleSize || handle[0] != handleVersion {
		return 0, 0, ErrBadHandle
	}
	body, mac := handle[:HandleSize-handleMACSize], handle[HandleSize-handleMACSize:]
	if !hmac.Equal(mac, c.mac(body)) || binary.BigEndian.Uint64(body[1:]) != c.fsid {
		return 0, 0, ErrBadHandle
	}
	return binary.BigEndian.Uint64(body[9:]), binary.BigEndian.Uint32(body[17:]), nil
}
