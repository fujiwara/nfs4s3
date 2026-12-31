package vfs

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
	"uuid"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/segment"
)

// A snapshot is the file system of one moment. It is two objects:
//
//	<fs-id>/snap/<snapshot ID>/meta      the metadata of that moment
//	<fs-id>/snap/<snapshot ID>/manifest  what the snapshot is, and the segments it needs
//
// It copies no segment: the garbage collection keeps those that a snapshot
// needs, which the metadata says with a record of the snapshot and a hold
// on each of its segments. The manifest is written last, so a snapshot that
// has one is whole.
//
// The steps, their order and what the garbage collection makes of them are
// modelled in models/snapshot.qnt.

var (
	// ErrNoSnapshots is returned when the metadata store cannot show
	// itself as it is at one moment.
	ErrNoSnapshots = errors.New("vfs: the metadata store cannot make snapshots")
	// ErrNoSnapshot is returned for a snapshot that is not there.
	ErrNoSnapshot = errors.New("vfs: no such snapshot")
	// ErrRestoring is returned for a file system whose restore from a
	// snapshot did not finish. Restoring again makes it whole.
	ErrRestoring = errors.New("vfs: the restore of a snapshot did not finish; restore again")
)

// keyRestoring is there while the metadata is replaced by that of a
// snapshot, and holds the ID of the snapshot.
var keyRestoring = []byte{kindConfig, 'r', 'e', 's', 't', 'o', 'r', 'i', 'n', 'g'}

func snapshotKey(id SnapshotID) []byte {
	return append([]byte{kindSnapshot}, id[:]...)
}

func holdPrefix(id SnapshotID) []byte {
	return append([]byte{kindHold}, id[:]...)
}

func holdKey(id SnapshotID, seg segment.ID) []byte {
	return append(holdPrefix(id), seg[:]...)
}

// SnapshotID identifies a snapshot: a UUID of version 7 (RFC 9562), which
// has the time it was made in its first 48 bits and sorts by it.
//
// It is shown as a UUID is, with hyphens, and read in that form or as 32
// hex digits. In the keys of objects and in what is stored it is the 32 hex
// digits (Key). The snapshots of before it was a UUID have IDs with the
// same time and random bits where a UUID has its version: they are shown
// and read the same way.
type SnapshotID segment.ID

// NewSnapshotID returns a new ID for the current time.
func NewSnapshotID() SnapshotID { return SnapshotID(uuid.NewV7()) }

// ParseSnapshotID parses an ID as String or Key return it.
func ParseSnapshotID(s string) (SnapshotID, error) {
	u, err := uuid.Parse(s)
	if err != nil {
		return SnapshotID{}, fmt.Errorf("%q is not the ID of a snapshot", s)
	}
	return SnapshotID(u), nil
}

// parseSnapshotKey parses what Key returns, and nothing else.
func parseSnapshotKey(s string) (SnapshotID, error) {
	id, err := segment.ParseID(s)
	return SnapshotID(id), err
}

// shownSnapshot returns the ID of a snapshot that is stored as a key, as it
// is shown; what is no such key, as it is.
func shownSnapshot(stored []byte) string {
	s := string(stored)
	rest, view := strings.CutPrefix(s, "view ")
	id, err := parseSnapshotKey(rest)
	if err != nil {
		return s
	}
	if view {
		return "view " + id.String()
	}
	return id.String()
}

// String returns the ID as a UUID is written: 8-4-4-4-12 hex digits.
func (id SnapshotID) String() string { return uuid.UUID(id).String() }

// Key returns the ID as it is in the keys of objects and in what is
// stored: 32 hex digits, which sort like the ID itself.
func (id SnapshotID) Key() string { return segment.ID(id).String() }

// Time returns the time recorded in the ID: when the snapshot was begun.
func (id SnapshotID) Time() time.Time { return segment.ID(id).Time() }

// SnapshotPrefix is the key prefix of the objects of all snapshots.
func SnapshotPrefix(fsid string) string { return fsid + "/snap/" }

// SnapshotMetaKey is the key of the object with the metadata of a snapshot.
func SnapshotMetaKey(fsid string, id SnapshotID) string {
	return SnapshotPrefix(fsid) + id.Key() + "/meta"
}

// SnapshotManifestKey is the key of the manifest of a snapshot.
func SnapshotManifestKey(fsid string, id SnapshotID) string {
	return SnapshotPrefix(fsid) + id.Key() + "/manifest"
}

// The states of the record of a snapshot.
const (
	// snapshotPending: the snapshot is being made. The garbage
	// collection deletes no segment meanwhile.
	snapshotPending = "pending"
	// snapshotComplete: the manifest is written.
	snapshotComplete = "complete"
	// snapshotDeleting: the snapshot is being deleted.
	snapshotDeleting = "deleting"
)

// snapshotRecord is the value of a P <snapshot ID> key.
type snapshotRecord struct {
	State        string `json:"state"`
	Name         string `json:"name,omitempty"`
	Time         int64  `json:"time"` // Unix nanoseconds
	MetaBytes    int64  `json:"meta_bytes,omitempty"`
	Segments     int    `json:"segments,omitempty"`
	SegmentBytes uint64 `json:"segment_bytes,omitempty"`
}

func (r *snapshotRecord) encode() []byte {
	b, _ := json.Marshal(r)
	return b
}

func decodeSnapshotRecord(key, value []byte) (SnapshotID, *snapshotRecord, error) {
	var id SnapshotID
	if len(key) != 17 {
		return id, nil, fmt.Errorf("%w: snapshot key of %d bytes", ErrCorrupt, len(key))
	}
	copy(id[:], key[1:])
	var r snapshotRecord
	if err := json.Unmarshal(value, &r); err != nil {
		return id, nil, fmt.Errorf("%w: record of snapshot %s", ErrCorrupt, id)
	}
	switch r.State {
	case snapshotPending, snapshotComplete, snapshotDeleting:
	default:
		return id, nil, fmt.Errorf("%w: record of snapshot %s has the state %q", ErrCorrupt, id, r.State)
	}
	return id, &r, nil
}

// Snapshot is a snapshot that the file system has.
type Snapshot struct {
	ID   SnapshotID
	Name string
	// Time is when the metadata was read: the snapshot has what the
	// server had persisted by then.
	Time time.Time
	// MetaBytes is the size of the object with the metadata.
	MetaBytes int64
	// Segments and SegmentBytes are the segments the snapshot needs and
	// the bytes of data in them, which other snapshots and the file
	// system may need as well.
	Segments     int
	SegmentBytes uint64
}

// SnapshotManifest is the manifest of a snapshot: a JSON object.
type SnapshotManifest struct {
	Version int    `json:"version"`
	ID      string `json:"id"`
	FSID    string `json:"fs_id"`
	Name    string `json:"name,omitempty"`
	// Time is when the metadata was read.
	Time time.Time `json:"time"`
	// Meta describes the object with the metadata.
	Meta SnapshotMeta `json:"meta"`
	// Segments are the segments the metadata refers to, in the order of
	// their IDs.
	Segments []SnapshotSegment `json:"segments"`
}

// SnapshotMeta describes the object with the metadata of a snapshot.
type SnapshotMeta struct {
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
	Keys   uint64 `json:"keys"`
}

// SnapshotSegment is a segment that a snapshot needs.
type SnapshotSegment struct {
	ID string `json:"id"`
	// Bytes are the bytes of data in the segment, as its record says.
	Bytes uint64 `json:"bytes"`
	// Origin is the segment that the object is a copy of, if it is one:
	// the object says inside that it is that segment.
	Origin string `json:"origin,omitempty"`
}

// record returns the value of the record of the segment, for metadata that
// does not know it.
func (s *SnapshotSegment) record(id segment.ID) []byte {
	if s.Origin == "" {
		return encodeSegmentInfo(s.Bytes, id.Time().UnixNano())
	}
	origin, _ := segment.ParseID(s.Origin)
	return encodeSegmentCopyInfo(s.Bytes, id.Time().UnixNano(), origin)
}

const snapshotManifestVersion = 1

// segmentBytes adds up the data of the segments.
func (m *SnapshotManifest) segmentBytes() uint64 {
	var n uint64
	for _, s := range m.Segments {
		n += s.Bytes
	}
	return n
}

func (m *SnapshotManifest) record() *snapshotRecord {
	return &snapshotRecord{
		State: snapshotComplete, Name: m.Name, Time: m.Time.UnixNano(),
		MetaBytes: m.Meta.Bytes, Segments: len(m.Segments), SegmentBytes: m.segmentBytes(),
	}
}

// parseSnapshotManifest reads a manifest and checks that it is the one of
// the snapshot.
func parseSnapshotManifest(b []byte, fsid string, id SnapshotID) (*SnapshotManifest, error) {
	var m SnapshotManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("manifest of snapshot %s: %w", id, err)
	}
	if m.Version != snapshotManifestVersion {
		return nil, fmt.Errorf("manifest of snapshot %s: unsupported version %d", id, m.Version)
	}
	if m.ID != id.Key() || m.FSID != fsid {
		return nil, fmt.Errorf("manifest of snapshot %s says it is snapshot %s of the file system %q", id, m.ID, m.FSID)
	}
	for _, s := range m.Segments {
		if _, err := segment.ParseID(s.ID); err != nil {
			return nil, fmt.Errorf("manifest of snapshot %s: %w", id, err)
		}
		if s.Origin != "" {
			if _, err := segment.ParseID(s.Origin); err != nil {
				return nil, fmt.Errorf("manifest of snapshot %s: %w", id, err)
			}
		}
	}
	return &m, nil
}

// maxSnapshotName is how long the name of a snapshot may be, in bytes.
const maxSnapshotName = 255

func checkSnapshotName(name string) error {
	if len(name) > maxSnapshotName || !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return fmt.Errorf("%w: the name of a snapshot is at most %d bytes of UTF-8 without control characters", ErrInvalid, maxSnapshotName)
	}
	return nil
}

// The metadata of a snapshot is every key and value of the metadata store,
// in the order of the keys, compressed with gzip: for each the length of
// the key, the key, the length of the value and the value, the lengths as
// unsigned varints. A key of the length zero ends it, and is followed by
// the number of keys. It does not depend on what the metadata store is.
//
// Left out is what belongs to the server and not to the file system: its
// clients, the results it keeps of requests, and the snapshots it has.
const dumpMagic = "nfs4s3 snapshot 1\n"

// dumped reports whether a key is part of a snapshot.
func dumped(key []byte) bool {
	switch key[0] {
	case kindClient, kindOnce, kindSnapshot, kindHold:
		return false
	}
	return !bytes.Equal(key, keyRestoring)
}

type dumpWriter struct {
	gz   *gzip.Writer
	buf  []byte
	keys uint64
}

func newDumpWriter(w io.Writer) (*dumpWriter, error) {
	if _, err := io.WriteString(w, dumpMagic); err != nil {
		return nil, err
	}
	// The metadata is read while the server goes on, so the time that
	// counts is the time the view is held, not the size.
	gz, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		return nil, err
	}
	return &dumpWriter{gz: gz}, nil
}

func (w *dumpWriter) put(key, value []byte) error {
	b := binary.AppendUvarint(w.buf[:0], uint64(len(key)))
	b = append(b, key...)
	b = binary.AppendUvarint(b, uint64(len(value)))
	b = append(b, value...)
	w.buf = b
	w.keys++
	_, err := w.gz.Write(b)
	return err
}

func (w *dumpWriter) close() error {
	b := binary.AppendUvarint(w.buf[:0], 0)
	b = binary.AppendUvarint(b, w.keys)
	if _, err := w.gz.Write(b); err != nil {
		return err
	}
	return w.gz.Close()
}

// maxDumpItem bounds a key or a value of a dump, so that a damaged length
// does not ask for all the memory there is.
const maxDumpItem = 1 << 30

// dumpReader reads the metadata of a snapshot, a key at a time.
type dumpReader struct {
	zr   *bufio.Reader
	keys uint64
}

func corruptDump(err error) error {
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return fmt.Errorf("%w: metadata of a snapshot: %w", ErrCorrupt, err)
}

func newDumpReader(r io.Reader) (*dumpReader, error) {
	br := bufio.NewReaderSize(r, 1<<20)
	magic := make([]byte, len(dumpMagic))
	if _, err := io.ReadFull(br, magic); err != nil || string(magic) != dumpMagic {
		return nil, fmt.Errorf("%w: not the metadata of a snapshot", ErrCorrupt)
	}
	gz, err := gzip.NewReader(br)
	if err != nil {
		return nil, fmt.Errorf("%w: metadata of a snapshot: %w", ErrCorrupt, err)
	}
	return &dumpReader{zr: bufio.NewReaderSize(gz, 1<<20)}, nil
}

func (d *dumpReader) item(n uint64) ([]byte, error) {
	if n > maxDumpItem {
		return nil, fmt.Errorf("an item of %d bytes", n)
	}
	b := make([]byte, n)
	_, err := io.ReadFull(d.zr, b)
	return b, err
}

// next returns the next key and its value, which are the caller's to keep,
// or io.EOF after the last, when the end was what it must be.
func (d *dumpReader) next() (key, value []byte, err error) {
	n, err := binary.ReadUvarint(d.zr)
	if err != nil {
		return nil, nil, corruptDump(err)
	}
	if n == 0 {
		want, err := binary.ReadUvarint(d.zr)
		if err != nil {
			return nil, nil, corruptDump(err)
		}
		if want != d.keys {
			return nil, nil, corruptDump(fmt.Errorf("%d keys, but it says %d", d.keys, want))
		}
		// The checksum of gzip is verified at its end.
		if _, err := d.zr.ReadByte(); !errors.Is(err, io.EOF) {
			if err == nil {
				err = errors.New("data after the end")
			}
			return nil, nil, corruptDump(err)
		}
		return nil, nil, io.EOF
	}
	if key, err = d.item(n); err != nil {
		return nil, nil, corruptDump(err)
	}
	if n, err = binary.ReadUvarint(d.zr); err != nil {
		return nil, nil, corruptDump(err)
	}
	if value, err = d.item(n); err != nil {
		return nil, nil, corruptDump(err)
	}
	d.keys++
	return key, value, nil
}

// readDump calls fn with every key and value of the metadata of a snapshot
// and returns their number. The slices are fn's to keep.
func readDump(r io.Reader, fn func(key, value []byte) error) (uint64, error) {
	d, err := newDumpReader(r)
	if err != nil {
		return 0, err
	}
	for {
		key, value, err := d.next()
		if errors.Is(err, io.EOF) {
			return d.keys, nil
		}
		if err != nil {
			return d.keys, err
		}
		if err := fn(key, value); err != nil {
			return d.keys, err
		}
	}
}

// holdBatch is how many holds one commit sets or removes.
const holdBatch = 4096

// CreateSnapshot makes a snapshot of the file system as it is now: with
// everything that was written to the server before the call. What a client
// has not sent yet is not in it.
//
// The file system goes on meanwhile. One snapshot is made at a time.
func (fs *FS) CreateSnapshot(ctx context.Context, name string) (snap Snapshot, err error) {
	if fs.view {
		return snap, ErrReadOnly
	}
	viewer, ok := fs.meta.(metastore.Viewer)
	if !ok {
		return snap, ErrNoSnapshots
	}
	if err := checkSnapshotName(name); err != nil {
		return snap, err
	}
	fs.snapMu.Lock()
	defer fs.snapMu.Unlock()
	defer func() {
		if err != nil && !errors.Is(err, ErrQuota) {
			err = storeError(err)
		}
	}()
	if fs.quota.enabled {
		// As many snapshots as the file system may have.
		limits, err := fs.quota.limiter.Limits(ctx, Subject{Kind: SubjectFS})
		if err != nil {
			return snap, err
		}
		if limits.Snapshots != 0 {
			snaps, err := fs.Snapshots(ctx)
			if err != nil {
				return snap, err
			}
			if len(snaps) >= int(limits.Snapshots) {
				return snap, fmt.Errorf("%w: the file system has %d snapshots, and may have %d", ErrQuota, len(snaps), limits.Snapshots)
			}
		}
	}

	// What the server has buffered belongs to the snapshot.
	if err := fs.Sync(ctx); err != nil {
		return snap, err
	}

	// 1. The record, as pending: from here on the garbage collection
	// deletes no segment, whatever the files lose meanwhile.
	id := NewSnapshotID()
	rec := &snapshotRecord{State: snapshotPending, Name: name, Time: fs.opts.Now().UnixNano()}
	var b metastore.Batch
	b.Put(snapshotKey(id), rec.encode())
	if err := fs.meta.Commit(ctx, &b); err != nil {
		return snap, err
	}
	defer func() {
		if err == nil || fs.snapshotCrash {
			return
		}
		// What is left is taken away at the next start otherwise.
		if e := fs.dropSnapshot(context.WithoutCancel(ctx), id); e != nil {
			fs.opts.Logger.Warn("a snapshot that failed is left behind until the next garbage collection", "snapshot", id.String(), "error", e)
		}
	}()
	if err := fs.snapshotAt("pending"); err != nil {
		return snap, err
	}

	// 2. The metadata of one moment, which is after the record.
	f, err := os.CreateTemp(fs.opts.TempDir, "nfs4s3-snapshot-*")
	if err != nil {
		return snap, err
	}
	defer func() {
		f.Close()
		os.Remove(f.Name())
	}()
	m, err := fs.dumpSnapshot(ctx, viewer, f)
	if err != nil {
		return snap, err
	}
	m.ID, m.FSID, m.Name = id.Key(), fs.opts.FSID, name
	if err := fs.snapshotAt("view"); err != nil {
		return snap, err
	}

	// 3. The holds. They are in S3 before the manifest is written, and
	// with them everything the view saw: a restart cannot bring back a
	// file that refers to something the view did not see, which the
	// holds would not keep (models/snapshot.qnt, HoldFirst).
	for chunk := range slices.Chunk(m.Segments, holdBatch) {
		var b metastore.Batch
		for _, s := range chunk {
			seg, _ := segment.ParseID(s.ID)
			b.Put(holdKey(id, seg), []byte{1})
		}
		if err := fs.meta.Commit(ctx, &b); err != nil {
			return snap, err
		}
	}
	if err := fs.durable(ctx); err != nil {
		return snap, err
	}
	if err := fs.snapshotAt("holds"); err != nil {
		return snap, err
	}

	// 4. The objects, the manifest last.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return snap, err
	}
	if _, err := fs.objs.Put(ctx, SnapshotMetaKey(fs.opts.FSID, id), f, objstore.PutOptions{}); err != nil {
		return snap, err
	}
	if err := fs.snapshotAt("meta"); err != nil {
		return snap, err
	}
	manifest, err := json.Marshal(m)
	if err != nil {
		return snap, err
	}
	if _, err := fs.objs.Put(ctx, SnapshotManifestKey(fs.opts.FSID, id), bytes.NewReader(manifest), objstore.PutOptions{}); err != nil {
		return snap, err
	}
	if err := fs.snapshotAt("manifest"); err != nil {
		return snap, err
	}

	// 5. The record, as complete.
	rec = m.record()
	b = metastore.Batch{}
	b.Put(snapshotKey(id), rec.encode())
	if err := fs.meta.Commit(ctx, &b); err != nil {
		return snap, err
	}
	if err := fs.durable(ctx); err != nil {
		return snap, err
	}
	return rec.snapshot(id), nil
}

// snapshotAt tells a test how far the making of a snapshot is.
func (fs *FS) snapshotAt(step string) error {
	if fs.snapshotStep == nil {
		return nil
	}
	return fs.snapshotStep(step)
}

func (r *snapshotRecord) snapshot(id SnapshotID) Snapshot {
	return Snapshot{
		ID: id, Name: r.Name, Time: time.Unix(0, r.Time),
		MetaBytes: r.MetaBytes, Segments: r.Segments, SegmentBytes: r.SegmentBytes,
	}
}

// countingWriter counts what is written through it.
type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// dumpSnapshot writes the metadata as it is at one moment to the file, and
// returns the manifest of it: the time, what was written and the segments
// that the extents refer to.
//
// The view is held while the metadata is read and no longer: the metadata
// store keeps what the view needs until it is closed. So this writes to a
// local file, and the upload is the caller's.
func (fs *FS) dumpSnapshot(ctx context.Context, viewer metastore.Viewer, f *os.File) (*SnapshotManifest, error) {
	view, err := viewer.View(ctx)
	if err != nil {
		return nil, err
	}
	defer view.Close()
	m := &SnapshotManifest{Version: snapshotManifestVersion, Time: fs.opts.Now().UTC()}

	sum := sha256.New()
	counter := &countingWriter{w: io.MultiWriter(f, sum)}
	bw := bufio.NewWriterSize(counter, 1<<20)
	w, err := newDumpWriter(bw)
	if err != nil {
		return nil, err
	}
	records := make(map[segment.ID]SnapshotSegment)
	used := make(map[segment.ID]struct{})
	var start []byte
	for page := 0; ; page++ {
		kvs, err := view.Scan(ctx, nil, start, fs.scanPageSize)
		if err != nil {
			return nil, err
		}
		if page == 0 {
			if err := fs.snapshotAt("scan"); err != nil {
				return nil, err
			}
		}
		for _, kv := range kvs {
			if len(kv.Key) == 0 {
				return nil, fmt.Errorf("%w: empty key", ErrCorrupt)
			}
			if !dumped(kv.Key) {
				continue
			}
			switch kv.Key[0] {
			case kindExtent:
				off, ok := parseExtentKey(kv.Key)
				if !ok {
					return nil, fmt.Errorf("%w: extent key", ErrCorrupt)
				}
				e, err := decodeExtent(off, kv.Value)
				if err != nil {
					return nil, err
				}
				if !e.inline() {
					used[e.Segment] = struct{}{}
				}
			case kindSegment:
				if len(kv.Key) == 17 {
					var id segment.ID
					copy(id[:], kv.Key[1:])
					total, origin, copied, ok := decodeSegmentInfo(kv.Value)
					if !ok {
						return nil, fmt.Errorf("%w: record of segment %s", ErrCorrupt, id)
					}
					rec := SnapshotSegment{ID: id.String(), Bytes: total}
					if copied {
						rec.Origin = origin.String()
					}
					records[id] = rec
				}
			}
			if err := w.put(kv.Key, kv.Value); err != nil {
				return nil, err
			}
		}
		if len(kvs) < fs.scanPageSize {
			break
		}
		start = append(slices.Clone(kvs[len(kvs)-1].Key), 0)
	}
	if err := w.close(); err != nil {
		return nil, err
	}
	if err := bw.Flush(); err != nil {
		return nil, err
	}
	m.Meta = SnapshotMeta{Bytes: counter.n, SHA256: hex.EncodeToString(sum.Sum(nil)), Keys: w.keys}

	ids := make([]segment.ID, 0, len(used))
	for id := range used {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b segment.ID) int { return bytes.Compare(a[:], b[:]) })
	m.Segments = make([]SnapshotSegment, 0, len(ids))
	for _, id := range ids {
		rec, ok := records[id]
		if !ok {
			return nil, fmt.Errorf("%w: extents refer to segment %s, which has no record", ErrCorrupt, id)
		}
		m.Segments = append(m.Segments, rec)
	}
	return m, nil
}

// Snapshots returns the snapshots of the file system, the oldest first.
// One that is being made or deleted is not among them.
func (fs *FS) Snapshots(ctx context.Context) ([]Snapshot, error) {
	var snaps []Snapshot
	err := fs.scan(ctx, []byte{kindSnapshot}, nil, func(kv metastore.KV) (bool, error) {
		id, rec, err := decodeSnapshotRecord(kv.Key, kv.Value)
		if err != nil {
			return false, err
		}
		if rec.State == snapshotComplete {
			snaps = append(snaps, rec.snapshot(id))
		}
		return true, nil
	})
	if err != nil {
		return nil, storeError(err)
	}
	return snaps, nil
}

// DeleteSnapshot deletes a snapshot. The segments that only it needed go
// with the next runs of the garbage collection.
func (fs *FS) DeleteSnapshot(ctx context.Context, id SnapshotID) error {
	if fs.view {
		return ErrReadOnly
	}
	fs.snapMu.Lock()
	defer fs.snapMu.Unlock()
	v, err := fs.meta.Get(ctx, snapshotKey(id))
	if err != nil {
		return storeError(err)
	}
	if v == nil {
		return ErrNoSnapshot
	}
	if err := fs.dropSnapshot(ctx, id); err != nil {
		return storeError(err)
	}
	return nil
}

// dropSnapshot takes a snapshot away, whatever there is of it: the manifest
// first, so that what can be seen of a snapshot is whole, then the record
// with the holds, then the metadata. The caller holds snapMu.
//
// The record says that the snapshot is being deleted before anything goes:
// a server that starts finds it and goes on.
func (fs *FS) dropSnapshot(ctx context.Context, id SnapshotID) error {
	v, err := fs.meta.Get(ctx, snapshotKey(id))
	if err != nil {
		return err
	}
	if v != nil {
		_, rec, err := decodeSnapshotRecord(snapshotKey(id), v)
		if err != nil {
			return err
		}
		if rec.State == snapshotComplete {
			rec.State = snapshotDeleting
			var b metastore.Batch
			b.Put(snapshotKey(id), rec.encode())
			if err := fs.meta.Commit(ctx, &b); err != nil {
				return err
			}
			if err := fs.durable(ctx); err != nil {
				return err
			}
		}
	}
	if err := fs.objs.Delete(ctx, SnapshotManifestKey(fs.opts.FSID, id)); err != nil {
		return err
	}
	if err := fs.snapshotAt("deleted manifest"); err != nil {
		return err
	}
	// The holds first: a record without holds is taken away again, holds
	// without a record would stay.
	for {
		kvs, err := fs.meta.Scan(ctx, holdPrefix(id), nil, holdBatch)
		if err != nil {
			return err
		}
		var b metastore.Batch
		for _, kv := range kvs {
			b.Delete(kv.Key)
		}
		if len(kvs) < holdBatch {
			b.Delete(snapshotKey(id))
		}
		if err := fs.meta.Commit(ctx, &b); err != nil {
			return err
		}
		if len(kvs) < holdBatch {
			break
		}
	}
	if err := fs.durable(ctx); err != nil {
		return err
	}
	return fs.objs.Delete(ctx, SnapshotMetaKey(fs.opts.FSID, id))
}

// cleanSnapshots takes away the snapshots that a server left half made or
// half deleted. It does nothing while this server makes or deletes one.
func (fs *FS) cleanSnapshots(ctx context.Context) error {
	if !fs.snapMu.TryLock() {
		return nil
	}
	defer fs.snapMu.Unlock()
	var ids []SnapshotID
	err := fs.scan(ctx, []byte{kindSnapshot}, nil, func(kv metastore.KV) (bool, error) {
		id, rec, err := decodeSnapshotRecord(kv.Key, kv.Value)
		if err != nil {
			return false, err
		}
		if rec.State != snapshotComplete {
			ids = append(ids, id)
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := fs.dropSnapshot(ctx, id); err != nil {
			return err
		}
		fs.opts.Logger.Info("took away a snapshot that was left unfinished", "snapshot", id.String())
	}
	return nil
}

// snapshotHolds tells the garbage collection what the snapshots ask of it:
// whether one is being made, and the segments that are held.
//
// A run asks after it has read the extents, when it decides (ReadLate in
// models/snapshot.qnt). A segment that the run found without references then
// never gets one again, so a snapshot that begins later cannot need it; one
// that began earlier is pending or has its holds.
func (fs *FS) snapshotHolds(ctx context.Context) (pending bool, held map[segment.ID]struct{}, err error) {
	err = fs.scan(ctx, []byte{kindSnapshot}, nil, func(kv metastore.KV) (bool, error) {
		_, rec, err := decodeSnapshotRecord(kv.Key, kv.Value)
		if err != nil {
			return false, err
		}
		if rec.State == snapshotPending {
			pending = true
		}
		return true, nil
	})
	if err != nil {
		return false, nil, err
	}
	held = make(map[segment.ID]struct{})
	err = fs.scan(ctx, []byte{kindHold}, nil, func(kv metastore.KV) (bool, error) {
		if len(kv.Key) != 33 {
			return false, fmt.Errorf("%w: hold key of %d bytes", ErrCorrupt, len(kv.Key))
		}
		var seg segment.ID
		copy(seg[:], kv.Key[17:])
		held[seg] = struct{}{}
		return true, nil
	})
	return pending, held, err
}

// snapshotOfKey returns the snapshot that an object below the prefix of the
// snapshots belongs to.
func snapshotOfKey(fsid, key string) (SnapshotID, bool) {
	rest, ok := strings.CutPrefix(key, SnapshotPrefix(fsid))
	if !ok {
		return SnapshotID{}, false
	}
	name, file, ok := strings.Cut(rest, "/")
	if !ok || file != "meta" && file != "manifest" {
		return SnapshotID{}, false
	}
	id, err := parseSnapshotKey(name)
	return id, err == nil
}

// deleteSnapshotStrays deletes the objects of snapshots that the metadata
// does not know: what is left of one that was never finished, or of one
// that was made after the snapshot the file system was put back to and
// could not be kept. The manifest sorts before the metadata, and so goes
// first.
func (fs *FS) deleteSnapshotStrays(ctx context.Context, opts GCOptions, stats *GCStats) error {
	now := fs.opts.Now()
	for info, err := range fs.objs.List(ctx, SnapshotPrefix(fs.opts.FSID)) {
		if err != nil {
			return err
		}
		id, ok := snapshotOfKey(fs.opts.FSID, info.Key)
		if !ok {
			// Not ours to judge.
			continue
		}
		v, err := fs.meta.Get(ctx, snapshotKey(id))
		if err != nil {
			return err
		}
		if v != nil {
			continue
		}
		if now.Sub(info.LastModified) < opts.StrayAge {
			stats.WaitingStrays++
			continue
		}
		if err := fs.objs.Delete(ctx, info.Key); err != nil {
			return err
		}
		stats.DeletedStrays++
	}
	return nil
}
