package vfs

import (
	"encoding/binary"
	"hash/fnv"

	"github.com/fujiwara/nfs4s3/segment"
)

// Keys of the metadata store. The first byte is the kind, and integers are
// big-endian so that keys sort numerically.
//
//	I <ino>                      inode
//	D <parent ino> <hash> <name> directory entry
//	E <ino> <file offset>        extent
//	S <segment ID>               segment: total bytes and creation time
//	S <segment ID> <free ID>     bytes of the segment that became unreferenced
//	C <name>                     counter or other file system wide value
//	O <ino>                      file without a name that is still open
//	L <hash of a name>           client of the server
//	R <request ID>               result of a request that must not be carried out twice
//	X <ino> <name>               extended attribute
//	P <snapshot ID>              snapshot
//	H <snapshot ID> <segment ID> segment that a snapshot needs
//	Q <what> <subject>           quota: what a subject uses, or its limits
const (
	kindInode    = 'I'
	kindDirent   = 'D'
	kindExtent   = 'E'
	kindSegment  = 'S'
	kindConfig   = 'C'
	kindOrphan   = 'O'
	kindClient   = 'L'
	kindOnce     = 'R'
	kindXattr    = 'X'
	kindSnapshot = 'P'
	kindHold     = 'H'
	kindQuota    = 'Q'
)

var (
	keyNextIno = []byte{kindConfig, 'n', 'e', 'x', 't', '_', 'i', 'n', 'o'}
	keyFormat  = []byte{kindConfig, 'f', 'o', 'r', 'm', 'a', 't'}
	// keyIdentity holds the numeric ID of the file system and the key
	// that authenticates its file handles.
	keyIdentity = []byte{kindConfig, 'i', 'd', 'e', 'n', 't', 'i', 't', 'y'}
)

func xattrPrefix(ino uint64) []byte {
	return binary.BigEndian.AppendUint64([]byte{kindXattr}, ino)
}

func xattrKey(ino uint64, name string) []byte {
	return append(xattrPrefix(ino), name...)
}

func inodeKey(ino uint64) []byte {
	return binary.BigEndian.AppendUint64([]byte{kindInode}, ino)
}

func direntPrefix(parent uint64) []byte {
	return binary.BigEndian.AppendUint64([]byte{kindDirent}, parent)
}

func direntHashPrefix(parent, hash uint64) []byte {
	return binary.BigEndian.AppendUint64(direntPrefix(parent), hash)
}

func direntKey(parent uint64, name string) []byte {
	return append(direntHashPrefix(parent, nameHash(name)), name...)
}

// parseDirentKey splits a directory entry key into the hash and the name.
func parseDirentKey(key []byte) (hash uint64, name string, ok bool) {
	if len(key) <= 17 || key[0] != kindDirent {
		return 0, "", false
	}
	return binary.BigEndian.Uint64(key[9:]), string(key[17:]), true
}

func extentPrefix(ino uint64) []byte {
	return binary.BigEndian.AppendUint64([]byte{kindExtent}, ino)
}

func extentKey(ino, offset uint64) []byte {
	return binary.BigEndian.AppendUint64(extentPrefix(ino), offset)
}

func parseExtentKey(key []byte) (offset uint64, ok bool) {
	if len(key) != 17 || key[0] != kindExtent {
		return 0, false
	}
	return binary.BigEndian.Uint64(key[9:]), true
}

func segmentKey(id segment.ID) []byte {
	return append([]byte{kindSegment}, id[:]...)
}

func segmentFreeKey(id, freeID segment.ID) []byte {
	return append(segmentKey(id), freeID[:]...)
}

// Directory cookies 0 to 2 are reserved by NFSv4, and Linux clients cannot
// handle cookies above 63 bits.
const (
	minNameHash uint64 = 3
	maxNameHash uint64 = 1<<63 - 1
)

// nameHash is the position of a name in its directory, and the READDIR
// cookie of its entry.
var nameHash = fnvNameHash

func fnvNameHash(name string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(name))
	v := h.Sum64() & maxNameHash
	if v < minNameHash {
		v += minNameHash
	}
	return v
}
