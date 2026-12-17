// Package segment implements the immutable data segments that hold file
// contents in the object store.
//
// A segment is laid out as follows. All integers are big-endian and all
// checksums are CRC-32C.
//
//	header:
//	  magic "NFS4S3SG" | version u32 | header length u32 | segment ID [16]
//	  | fs-id length u16 | fs-id | checksum of the header so far u32
//	records, one after another:
//	  inode u64 | file offset u64 | length u32 | checksum of the data u32
//	  | data
//	index:
//	  record count u32, then per record:
//	  inode u64 | file offset u64 | offset of the data in the segment u64
//	  | length u32 | checksum of the data u32
//	footer:
//	  index offset u64 | index length u32 | checksum of the index u32
//	  | magic "NFS4S3SE"
//
// The metadata store keeps a RecordRef for the data it references, so a read
// needs a single range request and no access to the index. The index and the
// headers in front of each record exist for tools such as fsck and for
// compaction.
package segment

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"

	"github.com/fujiwara/nfs4s3/internal/objstore"
)

const (
	// Version is the format version this package writes.
	Version = 1

	// MaxRecordSize is the largest data a single record may hold.
	MaxRecordSize = 64 << 20

	// MaxFSIDLength is the longest file system ID a header may hold.
	MaxFSIDLength = 255

	headerMagic = "NFS4S3SG"
	footerMagic = "NFS4S3SE"

	headerFixedSize  = 8 + 4 + 4 + 16 + 2
	recordHeaderSize = 8 + 8 + 4 + 4
	indexEntrySize   = 8 + 8 + 8 + 4 + 4
	footerSize       = 8 + 4 + 4 + 8
	maxHeaderSize    = headerFixedSize + MaxFSIDLength + 4
)

// ErrCorrupt is returned when a segment fails a checksum or a structural
// check.
var ErrCorrupt = errors.New("segment: corrupt")

var crcTable = crc32.MakeTable(crc32.Castagnoli)

func checksum(data []byte) uint32 {
	return crc32.Checksum(data, crcTable)
}

// Checksum returns the checksum of the data of a record.
func Checksum(data []byte) uint32 {
	return checksum(data)
}

// Header is the leading part of a segment.
type Header struct {
	Version uint32
	ID      ID
	FSID    string
}

// RecordRef locates the data of one record inside a segment.
type RecordRef struct {
	Ino           uint64
	FileOffset    uint64
	SegmentOffset uint64 // where the data starts in the segment
	Length        uint32
	Checksum      uint32
}

// Writer builds a segment in memory.
type Writer struct {
	id   ID
	fsid string
	buf  bytes.Buffer
	refs []RecordRef
}

// NewWriter starts a segment with a new ID.
func NewWriter(fsid string) (*Writer, error) {
	if fsid == "" || len(fsid) > MaxFSIDLength {
		return nil, fmt.Errorf("segment: file system ID must be 1 to %d bytes long", MaxFSIDLength)
	}
	w := &Writer{id: NewID(), fsid: fsid}
	b := make([]byte, 0, headerFixedSize+len(fsid)+4)
	b = append(b, headerMagic...)
	b = binary.BigEndian.AppendUint32(b, Version)
	b = binary.BigEndian.AppendUint32(b, uint32(cap(b)))
	b = append(b, w.id[:]...)
	b = binary.BigEndian.AppendUint16(b, uint16(len(fsid)))
	b = append(b, fsid...)
	b = binary.BigEndian.AppendUint32(b, checksum(b))
	w.buf.Write(b)
	return w, nil
}

// ID returns the ID of the segment.
func (w *Writer) ID() ID { return w.id }

// Key returns the object key the segment is uploaded to.
func (w *Writer) Key() string { return Key(w.fsid, w.id) }

// Size returns the bytes written so far, without the index and the footer.
func (w *Writer) Size() int64 { return int64(w.buf.Len()) }

// Records returns the number of records appended so far.
func (w *Writer) Records() int { return len(w.refs) }

// Append adds the data written to a file at an offset and returns where it
// is stored.
func (w *Writer) Append(ino, fileOffset uint64, data []byte) (RecordRef, error) {
	if len(data) == 0 || len(data) > MaxRecordSize {
		return RecordRef{}, fmt.Errorf("segment: record must hold 1 to %d bytes, got %d", MaxRecordSize, len(data))
	}
	ref := RecordRef{
		Ino:           ino,
		FileOffset:    fileOffset,
		SegmentOffset: uint64(w.buf.Len() + recordHeaderSize),
		Length:        uint32(len(data)),
		Checksum:      checksum(data),
	}
	var hdr [recordHeaderSize]byte
	binary.BigEndian.PutUint64(hdr[0:], ref.Ino)
	binary.BigEndian.PutUint64(hdr[8:], ref.FileOffset)
	binary.BigEndian.PutUint32(hdr[16:], ref.Length)
	binary.BigEndian.PutUint32(hdr[20:], ref.Checksum)
	w.buf.Write(hdr[:])
	w.buf.Write(data)
	w.refs = append(w.refs, ref)
	return ref, nil
}

// Bytes returns the complete segment, including the index and the footer.
// The writer can still take more records afterwards.
func (w *Writer) Bytes() []byte {
	index := make([]byte, 0, 4+len(w.refs)*indexEntrySize)
	index = binary.BigEndian.AppendUint32(index, uint32(len(w.refs)))
	for _, ref := range w.refs {
		index = binary.BigEndian.AppendUint64(index, ref.Ino)
		index = binary.BigEndian.AppendUint64(index, ref.FileOffset)
		index = binary.BigEndian.AppendUint64(index, ref.SegmentOffset)
		index = binary.BigEndian.AppendUint32(index, ref.Length)
		index = binary.BigEndian.AppendUint32(index, ref.Checksum)
	}
	out := make([]byte, 0, w.buf.Len()+len(index)+footerSize)
	out = append(out, w.buf.Bytes()...)
	out = append(out, index...)
	out = binary.BigEndian.AppendUint64(out, uint64(w.buf.Len()))
	out = binary.BigEndian.AppendUint32(out, uint32(len(index)))
	out = binary.BigEndian.AppendUint32(out, checksum(index))
	out = append(out, footerMagic...)
	return out
}

// Upload writes the segment to the store and returns its key. A segment is
// never overwritten.
func (w *Writer) Upload(ctx context.Context, store objstore.Store) (string, error) {
	if len(w.refs) == 0 {
		return "", errors.New("segment: nothing to upload")
	}
	key := w.Key()
	if _, err := store.Put(ctx, key, bytes.NewReader(w.Bytes()), objstore.PutOptions{IfNoneMatch: true}); err != nil {
		return "", fmt.Errorf("segment: upload: %w", err)
	}
	return key, nil
}

// ReadRecord fetches the data of one record with a range request and
// verifies its checksum.
func ReadRecord(ctx context.Context, store objstore.Store, key string, ref RecordRef) ([]byte, error) {
	data, err := readRange(ctx, store, key, int64(ref.SegmentOffset), int64(ref.Length))
	if err != nil {
		return nil, err
	}
	if checksum(data) != ref.Checksum {
		return nil, fmt.Errorf("%w: %s: checksum mismatch of the record at %d", ErrCorrupt, key, ref.SegmentOffset)
	}
	return data, nil
}

// ReadRange fetches part of a segment without verifying anything. It serves
// reads of a slice of a record, whose checksum covers the whole record.
func ReadRange(ctx context.Context, store objstore.Store, key string, offset, length uint64) ([]byte, error) {
	return readRange(ctx, store, key, int64(offset), int64(length))
}

// ReadIndex fetches the header and the record index of a segment without
// reading the data.
func ReadIndex(ctx context.Context, store objstore.Store, key string) (Header, []RecordRef, error) {
	info, err := store.Head(ctx, key)
	if err != nil {
		return Header{}, nil, fmt.Errorf("segment: %w", err)
	}
	if info.Size < headerFixedSize+4+4+footerSize {
		return Header{}, nil, fmt.Errorf("%w: %s: too short (%d bytes)", ErrCorrupt, key, info.Size)
	}
	head, err := readRange(ctx, store, key, 0, min(info.Size, maxHeaderSize))
	if err != nil {
		return Header{}, nil, err
	}
	hdr, _, err := parseHeader(head)
	if err != nil {
		return Header{}, nil, fmt.Errorf("%w: %s", err, key)
	}
	footer, err := readRange(ctx, store, key, info.Size-footerSize, footerSize)
	if err != nil {
		return Header{}, nil, err
	}
	indexOffset, indexLength, indexSum, err := parseFooter(footer, info.Size)
	if err != nil {
		return Header{}, nil, fmt.Errorf("%w: %s", err, key)
	}
	index, err := readRange(ctx, store, key, indexOffset, indexLength)
	if err != nil {
		return Header{}, nil, err
	}
	refs, err := parseIndex(index, indexSum, indexOffset)
	if err != nil {
		return Header{}, nil, fmt.Errorf("%w: %s", err, key)
	}
	return hdr, refs, nil
}

// Parse verifies a complete segment: the header, the index, the header in
// front of each record and the checksum of each record's data.
func Parse(data []byte) (Header, []RecordRef, error) {
	size := int64(len(data))
	if size < headerFixedSize+4+4+footerSize {
		return Header{}, nil, fmt.Errorf("%w: too short (%d bytes)", ErrCorrupt, size)
	}
	hdr, headerLength, err := parseHeader(data)
	if err != nil {
		return Header{}, nil, err
	}
	indexOffset, indexLength, indexSum, err := parseFooter(data[size-footerSize:], size)
	if err != nil {
		return Header{}, nil, err
	}
	refs, err := parseIndex(data[indexOffset:indexOffset+indexLength], indexSum, indexOffset)
	if err != nil {
		return Header{}, nil, err
	}
	pos := uint64(headerLength)
	for i, ref := range refs {
		if ref.SegmentOffset != pos+recordHeaderSize {
			return Header{}, nil, fmt.Errorf("%w: record %d is at %d, want %d", ErrCorrupt, i, ref.SegmentOffset, pos+recordHeaderSize)
		}
		rh := data[pos : pos+recordHeaderSize]
		if binary.BigEndian.Uint64(rh[0:]) != ref.Ino ||
			binary.BigEndian.Uint64(rh[8:]) != ref.FileOffset ||
			binary.BigEndian.Uint32(rh[16:]) != ref.Length ||
			binary.BigEndian.Uint32(rh[20:]) != ref.Checksum {
			return Header{}, nil, fmt.Errorf("%w: header of record %d disagrees with the index", ErrCorrupt, i)
		}
		end := ref.SegmentOffset + uint64(ref.Length)
		if checksum(data[ref.SegmentOffset:end]) != ref.Checksum {
			return Header{}, nil, fmt.Errorf("%w: checksum mismatch of record %d", ErrCorrupt, i)
		}
		pos = end
	}
	if pos != uint64(indexOffset) {
		return Header{}, nil, fmt.Errorf("%w: %d stray bytes before the index", ErrCorrupt, uint64(indexOffset)-pos)
	}
	return hdr, refs, nil
}

func parseHeader(b []byte) (Header, int, error) {
	if len(b) < headerFixedSize+4 || string(b[:8]) != headerMagic {
		return Header{}, 0, fmt.Errorf("%w: bad header magic", ErrCorrupt)
	}
	hdr := Header{Version: binary.BigEndian.Uint32(b[8:])}
	if hdr.Version != Version {
		return Header{}, 0, fmt.Errorf("segment: unsupported format version %d", hdr.Version)
	}
	length := int(binary.BigEndian.Uint32(b[12:]))
	copy(hdr.ID[:], b[16:32])
	fsidLength := int(binary.BigEndian.Uint16(b[32:]))
	if length != headerFixedSize+fsidLength+4 || length > len(b) {
		return Header{}, 0, fmt.Errorf("%w: bad header length %d", ErrCorrupt, length)
	}
	hdr.FSID = string(b[headerFixedSize : headerFixedSize+fsidLength])
	if checksum(b[:length-4]) != binary.BigEndian.Uint32(b[length-4:]) {
		return Header{}, 0, fmt.Errorf("%w: header checksum mismatch", ErrCorrupt)
	}
	return hdr, length, nil
}

func parseFooter(b []byte, size int64) (indexOffset, indexLength int64, indexSum uint32, err error) {
	if len(b) != footerSize || string(b[16:]) != footerMagic {
		return 0, 0, 0, fmt.Errorf("%w: bad footer magic", ErrCorrupt)
	}
	offset := binary.BigEndian.Uint64(b[0:])
	length := binary.BigEndian.Uint32(b[8:])
	if length < 4 || offset > uint64(size) || offset+uint64(length) != uint64(size-footerSize) {
		return 0, 0, 0, fmt.Errorf("%w: index at %d+%d does not end at the footer", ErrCorrupt, offset, length)
	}
	return int64(offset), int64(length), binary.BigEndian.Uint32(b[12:]), nil
}

func parseIndex(b []byte, sum uint32, indexOffset int64) ([]RecordRef, error) {
	if checksum(b) != sum {
		return nil, fmt.Errorf("%w: index checksum mismatch", ErrCorrupt)
	}
	count := int(binary.BigEndian.Uint32(b))
	if len(b) != 4+count*indexEntrySize {
		return nil, fmt.Errorf("%w: index of %d bytes cannot hold %d records", ErrCorrupt, len(b), count)
	}
	refs := make([]RecordRef, count)
	for i := range refs {
		e := b[4+i*indexEntrySize:]
		refs[i] = RecordRef{
			Ino:           binary.BigEndian.Uint64(e[0:]),
			FileOffset:    binary.BigEndian.Uint64(e[8:]),
			SegmentOffset: binary.BigEndian.Uint64(e[16:]),
			Length:        binary.BigEndian.Uint32(e[24:]),
			Checksum:      binary.BigEndian.Uint32(e[28:]),
		}
		if refs[i].SegmentOffset+uint64(refs[i].Length) > uint64(indexOffset) {
			return nil, fmt.Errorf("%w: record %d runs into the index", ErrCorrupt, i)
		}
	}
	return refs, nil
}

func readRange(ctx context.Context, store objstore.Store, key string, offset, length int64) ([]byte, error) {
	rc, err := store.GetRange(ctx, key, offset, length)
	if err != nil {
		return nil, fmt.Errorf("segment: %w", err)
	}
	defer rc.Close()
	data := make([]byte, length)
	if _, err := io.ReadFull(rc, data); err != nil {
		return nil, fmt.Errorf("segment: read %s at %d+%d: %w", key, offset, length, err)
	}
	return data, nil
}
