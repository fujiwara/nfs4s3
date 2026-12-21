package vfs

import (
	"encoding/binary"
	"fmt"

	"github.com/fujiwara/nfs4s3/internal/segment"
)

const (
	extentVersion = 1

	extentInline  = 1
	extentSegment = 2

	// MaxExtentSize is the longest extent. Because no extent is longer,
	// the extents that overlap a range can be found by scanning from this
	// far in front of it.
	MaxExtentSize = 4 << 20
)

// extent maps a range of a file to its data: either bytes stored inline in
// the metadata store, or a slice of a record in a segment.
//
// An overwrite can leave only part of a record referenced. The extent then
// keeps the location and checksum of the whole record, plus where its own
// slice starts inside it.
type extent struct {
	Offset uint64 // in the file; from the key, not stored in the value
	Length uint32

	Inline []byte // the data of an inline extent, nil otherwise

	Segment        segment.ID
	RecordOffset   uint64 // where the data of the record starts in the segment
	RecordLength   uint32
	RecordChecksum uint32
	Skip           uint32 // where this extent starts inside the record
}

func (e *extent) end() uint64 { return e.Offset + uint64(e.Length) }

func (e *extent) inline() bool { return e.Inline != nil }

func (e *extent) encode() []byte {
	if e.inline() {
		b := make([]byte, 0, 2+len(e.Inline))
		b = append(b, extentVersion, extentInline)
		return append(b, e.Inline...)
	}
	b := make([]byte, 0, 2+16+8+4+4+4+4)
	b = append(b, extentVersion, extentSegment)
	b = append(b, e.Segment[:]...)
	b = binary.BigEndian.AppendUint64(b, e.RecordOffset)
	b = binary.BigEndian.AppendUint32(b, e.RecordLength)
	b = binary.BigEndian.AppendUint32(b, e.RecordChecksum)
	b = binary.BigEndian.AppendUint32(b, e.Skip)
	b = binary.BigEndian.AppendUint32(b, e.Length)
	return b
}

func decodeExtent(offset uint64, b []byte) (*extent, error) {
	if len(b) < 2 || b[0] != extentVersion {
		return nil, fmt.Errorf("%w: extent at %d", ErrCorrupt, offset)
	}
	e := &extent{Offset: offset}
	switch b[1] {
	case extentInline:
		if len(b) == 2 || len(b)-2 > MaxExtentSize {
			return nil, fmt.Errorf("%w: extent at %d", ErrCorrupt, offset)
		}
		e.Inline = b[2:]
		e.Length = uint32(len(e.Inline))
	case extentSegment:
		if len(b) != 2+16+8+4+4+4+4 {
			return nil, fmt.Errorf("%w: extent at %d", ErrCorrupt, offset)
		}
		copy(e.Segment[:], b[2:18])
		e.RecordOffset = binary.BigEndian.Uint64(b[18:])
		e.RecordLength = binary.BigEndian.Uint32(b[26:])
		e.RecordChecksum = binary.BigEndian.Uint32(b[30:])
		e.Skip = binary.BigEndian.Uint32(b[34:])
		e.Length = binary.BigEndian.Uint32(b[38:])
		if e.Length == 0 || e.Length > MaxExtentSize || uint64(e.Skip)+uint64(e.Length) > uint64(e.RecordLength) {
			return nil, fmt.Errorf("%w: extent at %d", ErrCorrupt, offset)
		}
	default:
		return nil, fmt.Errorf("%w: extent at %d", ErrCorrupt, offset)
	}
	return e, nil
}

// slice returns the part of the extent that covers [from, to) of the file,
// which must lie inside the extent.
func (e *extent) slice(from, to uint64) *extent {
	s := *e
	s.Offset = from
	s.Length = uint32(to - from)
	skip := uint32(from - e.Offset)
	if e.inline() {
		s.Inline = e.Inline[skip : skip+s.Length]
	} else {
		s.Skip = e.Skip + skip
	}
	return &s
}

// byteRange is the half-open range [Start, End) of a file.
type byteRange struct {
	Start, End uint64
}

// cutExtents removes the ranges from the extents and returns what is left of
// them. Both extents and cuts must be sorted and free of overlaps.
func cutExtents(extents []*extent, cuts []byteRange) []*extent {
	var kept []*extent
	for _, e := range extents {
		// The cuts before this extent are before all that follow.
		for len(cuts) > 0 && cuts[0].End <= e.Offset {
			cuts = cuts[1:]
		}
		pos := e.Offset
		for _, c := range cuts {
			if c.End <= pos {
				continue
			}
			if c.Start >= e.end() {
				break
			}
			if c.Start > pos {
				kept = append(kept, e.slice(pos, c.Start))
			}
			pos = min(c.End, e.end())
		}
		if pos < e.end() {
			if pos == e.Offset {
				kept = append(kept, e)
			} else {
				kept = append(kept, e.slice(pos, e.end()))
			}
		}
	}
	return kept
}

// segmentBytes sums the bytes the extents reference in each segment.
func segmentBytes(extents []*extent) map[segment.ID]uint64 {
	m := make(map[segment.ID]uint64)
	for _, e := range extents {
		if !e.inline() {
			m[e.Segment] += uint64(e.Length)
		}
	}
	return m
}

// Value of an S <segment ID> key.
func encodeSegmentInfo(totalBytes uint64, createdUnixNano int64) []byte {
	b := make([]byte, 0, 17)
	b = append(b, 1)
	b = binary.BigEndian.AppendUint64(b, totalBytes)
	return binary.BigEndian.AppendUint64(b, uint64(createdUnixNano))
}

// Value of the S key of a segment whose object is a copy of the object of
// another segment: the header inside the object names that one.
func encodeSegmentCopyInfo(totalBytes uint64, createdUnixNano int64, origin segment.ID) []byte {
	return append(encodeSegmentInfo(totalBytes, createdUnixNano), origin[:]...)
}

// decodeSegmentInfo returns the data bytes of a segment from its S record,
// and the segment its object is a copy of, if it is one.
func decodeSegmentInfo(v []byte) (total uint64, origin segment.ID, copied, ok bool) {
	if len(v) != 17 && len(v) != 33 || v[0] != 1 {
		return 0, origin, false, false
	}
	if len(v) == 33 {
		copy(origin[:], v[17:])
		copied = true
	}
	return binary.BigEndian.Uint64(v[1:]), origin, copied, true
}

// Value of an S <segment ID> <free ID> key.
func encodeSegmentFree(bytes uint64) []byte {
	return binary.BigEndian.AppendUint64([]byte{1}, bytes)
}

// Value of an S <segment ID> <free ID> key of a clone: the bytes of the
// segment that it added references to, the opposite of freed ones.
func encodeSegmentShared(bytes uint64) []byte {
	return binary.BigEndian.AppendUint64([]byte{2}, bytes)
}

func decodeSegmentFree(v []byte) (freed, shared uint64, ok bool) {
	if len(v) != 9 {
		return 0, 0, false
	}
	switch n := binary.BigEndian.Uint64(v[1:]); v[0] {
	case 1:
		return n, 0, true
	case 2:
		return 0, n, true
	}
	return 0, 0, false
}
