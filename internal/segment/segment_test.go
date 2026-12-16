package segment_test

import (
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/objstore"
	"github.com/fujiwara/nfs4s3/internal/segment"
)

type record struct {
	ino, offset uint64
	data        []byte
}

func testRecords() []record {
	rng := rand.New(rand.NewPCG(1, 2))
	sizes := []int{1, 4096, 100_000, 1 << 20, 7}
	recs := make([]record, len(sizes))
	for i, size := range sizes {
		data := make([]byte, size)
		for j := range data {
			data[j] = byte(rng.Uint32())
		}
		recs[i] = record{ino: uint64(100 + i), offset: uint64(i) << 32, data: data}
	}
	return recs
}

func buildSegment(t *testing.T, recs []record) (*segment.Writer, []segment.RecordRef) {
	t.Helper()
	w, err := segment.NewWriter("fs-1")
	if err != nil {
		t.Fatal(err)
	}
	refs := make([]segment.RecordRef, len(recs))
	for i, r := range recs {
		if refs[i], err = w.Append(r.ino, r.offset, r.data); err != nil {
			t.Fatal(err)
		}
	}
	return w, refs
}

func TestRoundTrip(t *testing.T) {
	ctx := t.Context()
	store := objstore.NewMemory()
	recs := testRecords()
	w, refs := buildSegment(t, recs)
	if w.Records() != len(recs) {
		t.Errorf("Records() = %d, want %d", w.Records(), len(recs))
	}
	key, err := w.Upload(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if key != segment.Key("fs-1", w.ID()) {
		t.Errorf("key = %s", key)
	}

	for i, ref := range refs {
		if ref.Ino != recs[i].ino || ref.FileOffset != recs[i].offset || int(ref.Length) != len(recs[i].data) {
			t.Errorf("record %d: ref = %+v", i, ref)
		}
		data, err := segment.ReadRecord(ctx, store, key, ref)
		if err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
		if !bytes.Equal(data, recs[i].data) {
			t.Errorf("record %d: data mismatch", i)
		}
	}

	hdr, indexRefs, err := segment.ReadIndex(ctx, store, key)
	if err != nil {
		t.Fatal(err)
	}
	if hdr.Version != segment.Version || hdr.ID != w.ID() || hdr.FSID != "fs-1" {
		t.Errorf("header = %+v", hdr)
	}
	if !slices.Equal(indexRefs, refs) {
		t.Errorf("index = %+v, want %+v", indexRefs, refs)
	}

	hdr2, parsedRefs, err := segment.Parse(w.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if hdr2 != hdr || !slices.Equal(parsedRefs, refs) {
		t.Errorf("Parse = %+v, %+v", hdr2, parsedRefs)
	}
}

func TestUploadNeverOverwrites(t *testing.T) {
	ctx := t.Context()
	store := objstore.NewMemory()
	w, _ := buildSegment(t, testRecords()[:1])
	if _, err := w.Upload(ctx, store); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Upload(ctx, store); !errors.Is(err, objstore.ErrPreconditionFailed) {
		t.Errorf("second upload: got %v, want ErrPreconditionFailed", err)
	}
}

func TestWriterRejectsBadInput(t *testing.T) {
	if _, err := segment.NewWriter(""); err == nil {
		t.Error("empty file system ID: expected an error")
	}
	if _, err := segment.NewWriter(strings.Repeat("x", segment.MaxFSIDLength+1)); err == nil {
		t.Error("long file system ID: expected an error")
	}
	w, err := segment.NewWriter(strings.Repeat("x", segment.MaxFSIDLength))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Append(1, 0, nil); err == nil {
		t.Error("empty record: expected an error")
	}
	if _, err := w.Upload(t.Context(), objstore.NewMemory()); err == nil {
		t.Error("upload of an empty segment: expected an error")
	}
	// The longest file system ID still round-trips.
	if _, err := w.Append(1, 0, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if hdr, _, err := segment.Parse(w.Bytes()); err != nil || len(hdr.FSID) != segment.MaxFSIDLength {
		t.Errorf("Parse = %+v, %v", hdr, err)
	}
}

// TestCorruption flips every byte of a small segment in turn. Each flip must
// be caught by Parse, and by ReadIndex and ReadRecord for the parts they
// read.
func TestCorruption(t *testing.T) {
	ctx := t.Context()
	recs := []record{
		{ino: 1, offset: 0, data: []byte("hello, segment")},
		{ino: 2, offset: 4096, data: []byte("second record")},
	}
	w, refs := buildSegment(t, recs)
	good := w.Bytes()
	indexStart := int(refs[1].SegmentOffset) + int(refs[1].Length)
	headerEnd := int(refs[0].SegmentOffset) - 24

	for i := range good {
		bad := bytes.Clone(good)
		bad[i] ^= 0x01
		if _, _, err := segment.Parse(bad); err == nil {
			t.Errorf("Parse accepted a flip at byte %d", i)
		}

		store := objstore.NewMemory()
		if _, err := store.Put(ctx, "seg", bytes.NewReader(bad), objstore.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		if i < headerEnd || i >= indexStart {
			if _, _, err := segment.ReadIndex(ctx, store, "seg"); err == nil {
				t.Errorf("ReadIndex accepted a flip at byte %d", i)
			}
		}
		for j, ref := range refs {
			inData := i >= int(ref.SegmentOffset) && i < int(ref.SegmentOffset)+int(ref.Length)
			_, err := segment.ReadRecord(ctx, store, "seg", ref)
			if inData && !errors.Is(err, segment.ErrCorrupt) {
				t.Errorf("ReadRecord(%d) with a flip at byte %d: got %v, want ErrCorrupt", j, i, err)
			}
			if !inData && err != nil {
				t.Errorf("ReadRecord(%d) with a flip at byte %d outside its data: %v", j, i, err)
			}
		}
	}

	for _, n := range []int{0, 10, len(good) - 1} {
		if _, _, err := segment.Parse(good[:n]); err == nil {
			t.Errorf("Parse accepted a segment truncated to %d bytes", n)
		}
	}
}

func TestReadMissingSegment(t *testing.T) {
	ctx := t.Context()
	store := objstore.NewMemory()
	if _, _, err := segment.ReadIndex(ctx, store, "missing"); !errors.Is(err, objstore.ErrNotFound) {
		t.Errorf("ReadIndex: got %v, want ErrNotFound", err)
	}
	if _, err := segment.ReadRecord(ctx, store, "missing", segment.RecordRef{Length: 1}); !errors.Is(err, objstore.ErrNotFound) {
		t.Errorf("ReadRecord: got %v, want ErrNotFound", err)
	}
	// A record that runs past the end of the segment is an error, not a
	// short read.
	w, refs := buildSegment(t, testRecords()[:1])
	key, err := w.Upload(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	ref := refs[0]
	ref.Length = uint32(len(w.Bytes()))
	if _, err := segment.ReadRecord(ctx, store, key, ref); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("ReadRecord past the end: got %v, want ErrUnexpectedEOF", err)
	}
}

func TestID(t *testing.T) {
	before := time.Now().Truncate(time.Millisecond)
	id := segment.NewID()
	after := time.Now()
	if ts := id.Time(); ts.Before(before) || ts.After(after) {
		t.Errorf("Time() = %v, want between %v and %v", ts, before, after)
	}
	s := id.String()
	if len(s) != 32 {
		t.Errorf("String() = %q", s)
	}
	parsed, err := segment.ParseID(s)
	if err != nil || parsed != id {
		t.Errorf("ParseID(%q) = %v, %v", s, parsed, err)
	}
	for _, bad := range []string{"", "xyz", s[:31], s + "0", strings.Repeat("g", 32)} {
		if _, err := segment.ParseID(bad); err == nil {
			t.Errorf("ParseID(%q): expected an error", bad)
		}
	}

	// IDs created later sort later, as strings too.
	time.Sleep(2 * time.Millisecond)
	later := segment.NewID()
	if bytes.Compare(id[:], later[:]) >= 0 || id.String() >= later.String() {
		t.Errorf("%s does not sort before %s", id, later)
	}
}

func TestKey(t *testing.T) {
	shards := map[string]bool{}
	for range 4096 {
		id := segment.NewID()
		key := segment.Key("fs-1", id)
		parts := strings.Split(key, "/")
		if len(parts) != 4 || parts[0] != "fs-1" || parts[1] != "seg" || len(parts[2]) != 2 || parts[3] != id.String() {
			t.Fatalf("key = %s", key)
		}
		if key != segment.Key("fs-1", id) {
			t.Fatalf("key of %s is not stable", id)
		}
		shards[parts[2]] = true
	}
	if len(shards) != 256 {
		t.Errorf("4096 IDs used %d shards, want 256", len(shards))
	}
}
