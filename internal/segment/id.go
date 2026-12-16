package segment

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"time"
)

// ID identifies a segment. It is 128 bits wide and sorts by creation time:
// the first 48 bits are the Unix time in milliseconds and the rest is
// random.
type ID [16]byte

// NewID returns a new ID for the current time.
func NewID() ID {
	return newID(time.Now())
}

func newID(now time.Time) ID {
	var id ID
	var ts [8]byte
	binary.BigEndian.PutUint64(ts[:], uint64(now.UnixMilli()))
	copy(id[:6], ts[2:])
	// crypto/rand.Read never fails.
	_, _ = rand.Read(id[6:])
	return id
}

// ParseID parses the form String returns.
func ParseID(s string) (ID, error) {
	var id ID
	if len(s) != hex.EncodedLen(len(id)) {
		return ID{}, fmt.Errorf("segment: invalid ID %q", s)
	}
	if _, err := hex.Decode(id[:], []byte(s)); err != nil {
		return ID{}, fmt.Errorf("segment: invalid ID %q: %w", s, err)
	}
	return id, nil
}

// String returns the ID as 32 hex digits, which sort like the ID itself.
func (id ID) String() string {
	return hex.EncodeToString(id[:])
}

// Time returns the creation time recorded in the ID.
func (id ID) Time() time.Time {
	var ts [8]byte
	copy(ts[2:], id[:6])
	return time.UnixMilli(int64(binary.BigEndian.Uint64(ts[:])))
}

// Key returns the object key of a segment: <fs-id>/seg/<shard>/<segment-id>.
// The shard is one of 256 values derived from a hash of the ID, so that the
// time-ordered IDs do not pile up under one key prefix.
func Key(fsid string, id ID) string {
	h := fnv.New32a()
	h.Write(id[:])
	return fmt.Sprintf("%s/seg/%02x/%s", fsid, byte(h.Sum32()), id)
}
