package vfs

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/fujiwara/nfs4s3/segment"
)

func TestReadDirWithHashCollisions(t *testing.T) {
	// Hash names by their length, so that many of them collide.
	nameHash = func(name string) uint64 { return minNameHash + uint64(len(name)) }
	t.Cleanup(func() { nameHash = fnvNameHash })

	env := newEnv(t)
	ctx := t.Context()
	d := env.mkdir(alice, RootIno, "d", 0o755)
	var want []string
	for length := 1; length <= 4; length++ {
		for i := range 5 {
			name := fmt.Sprintf("%c%0*d", 'a'+i, length-1, 0)[:length]
			env.create(alice, d.Ino, name, 0o644)
			want = append(want, name)
		}
	}
	slices.Sort(want)
	// The colliding names are distinct entries.
	for _, name := range want {
		if a := env.lookup(alice, d.Ino, name); a.Type != TypeRegular {
			t.Errorf("Lookup(%q) = %+v", name, a)
		}
	}
	for _, limit := range []int{1, 3, 5, 7, 12, 100} {
		var got []string
		var cookie uint64
		for {
			entries, eof, err := env.fs.ReadDir(ctx, alice, d.Ino, cookie, limit)
			if err != nil {
				t.Fatal(err)
			}
			// Names that share a cookie come in the same reply, even
			// if that exceeds the limit.
			if len(entries)%5 != 0 || len(entries) == 0 {
				t.Fatalf("limit %d: %d entries after cookie %d", limit, len(entries), cookie)
			}
			if limit >= 5 && len(entries) > limit {
				t.Fatalf("limit %d: %d entries", limit, len(entries))
			}
			for _, de := range entries {
				got = append(got, de.Name)
				cookie = de.Cookie
			}
			if eof {
				break
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("limit %d: listed %v, want %v", limit, got, want)
		}
	}
	// Removing one of the colliding names leaves the others.
	if err := tRemove(env.fs, ctx, alice, d.Ino, "a00"); err != nil {
		t.Fatal(err)
	}
	if a := env.lookup(alice, d.Ino, "b00"); a.Type != TypeRegular {
		t.Errorf("Lookup = %+v", a)
	}
	if n := len(env.names(d.Ino)); n != len(want)-1 {
		t.Errorf("%d entries, want %d", n, len(want)-1)
	}
}

func TestNameHash(t *testing.T) {
	for _, name := range []string{"a", "b", "file.txt", "日本語", string(make([]byte, 255))} {
		h := nameHash(name)
		if h < minNameHash || h > maxNameHash {
			t.Errorf("nameHash(%q) = %d", name, h)
		}
		parent := uint64(42)
		hash, got, ok := parseDirentKey(direntKey(parent, name))
		if !ok || got != name || hash != h {
			t.Errorf("parseDirentKey(direntKey(%q)) = %d, %q, %v", name, hash, got, ok)
		}
		if !bytes.HasPrefix(direntKey(parent, name), direntPrefix(parent)) {
			t.Errorf("key of %q lacks the prefix of its directory", name)
		}
	}
	if _, _, ok := parseDirentKey([]byte("D123")); ok {
		t.Error("a short key was parsed")
	}
}

func TestKeyOrder(t *testing.T) {
	// Extent keys sort by offset, which the overlap scan relies on.
	offsets := []uint64{0, 1, 255, 256, 65_536, 1 << 32, 1 << 40, MaxFileSize}
	for i := 1; i < len(offsets); i++ {
		if bytes.Compare(extentKey(7, offsets[i-1]), extentKey(7, offsets[i])) >= 0 {
			t.Errorf("extent key of offset %d does not sort before that of %d", offsets[i-1], offsets[i])
		}
	}
	for _, off := range offsets {
		got, ok := parseExtentKey(extentKey(7, off))
		if !ok || got != off {
			t.Errorf("parseExtentKey = %d, %v, want %d", got, ok, off)
		}
	}
	// Keys of one inode are not a prefix of those of another.
	if bytes.HasPrefix(extentKey(0x0101, 0), extentPrefix(0x01)) {
		t.Error("extent prefixes of different inodes overlap")
	}
}

func TestInodeEncoding(t *testing.T) {
	n := &inode{
		Ino: 42, Type: TypeSymlink, Mode: 0o4755, UID: 1000, GID: 2000, Nlink: 3,
		Generation: 0xdeadbeef, Size: 1 << 40, Rdev: 0x0801,
		Atime: 1, Mtime: -2, Ctime: 3_000_000_000_000_000_000, Change: 1<<64 - 1,
		Parent: 7, Target: "target/of/the/link",
	}
	// What an inode that was read counts for in the quotas.
	n.was = n.charge()
	got, err := decodeInode(42, n.encode())
	if err != nil || !reflect.DeepEqual(got, n) {
		t.Errorf("decodeInode = %+v, %v, want %+v", got, err, n)
	}
	// With the verifier of an exclusive create, which is optional.
	n.Verifier = []byte{1, 2, 3, 4, 5, 6, 7, 8}
	got, err = decodeInode(42, n.encode())
	if err != nil || !reflect.DeepEqual(got, n) {
		t.Errorf("decodeInode with a verifier = %+v, %v, want %+v", got, err, n)
	}
	if _, err := decodeInode(42, append(n.encode(), 9)); err == nil {
		t.Error("decodeInode with a byte too many: expected an error")
	}
	n.Verifier = nil
	enc := n.encode()
	for _, bad := range [][]byte{nil, {}, {99}, enc[:10], enc[:len(enc)-len(n.Target)-1]} {
		if _, err := decodeInode(42, bad); err == nil {
			t.Errorf("decodeInode(%d bytes): expected an error", len(bad))
		}
	}
	d := dirent{Ino: 99, Type: TypeDirectory}
	if got, err := decodeDirent(d.encode()); err != nil || got != d {
		t.Errorf("decodeDirent = %+v, %v", got, err)
	}
	if _, err := decodeDirent([]byte{1, 2}); err == nil {
		t.Error("decodeDirent of a short value: expected an error")
	}
}

func TestExtentEncoding(t *testing.T) {
	id := segment.NewID()
	for _, e := range []*extent{
		{Offset: 100, Length: 3, Inline: []byte("abc")},
		{Offset: 1 << 40, Length: 500, Segment: id, RecordOffset: 4096, RecordLength: 1000, RecordChecksum: 0xcafe, Skip: 500},
	} {
		got, err := decodeExtent(e.Offset, e.encode())
		if err != nil {
			t.Fatal(err)
		}
		if got.Offset != e.Offset || got.Length != e.Length || !bytes.Equal(got.Inline, e.Inline) ||
			got.Segment != e.Segment || got.RecordOffset != e.RecordOffset || got.RecordLength != e.RecordLength ||
			got.RecordChecksum != e.RecordChecksum || got.Skip != e.Skip {
			t.Errorf("decodeExtent = %+v, want %+v", got, e)
		}
	}
	outside := &extent{Length: 10, Segment: id, RecordLength: 15, Skip: 6}
	for _, bad := range [][]byte{nil, {1}, {1, extentInline}, {1, extentSegment, 0}, {2, extentInline, 'x'}, {1, 9, 'x'}, outside.encode()} {
		if _, err := decodeExtent(0, bad); err == nil {
			t.Errorf("decodeExtent(%v): expected an error", bad)
		}
	}
}

func TestCutExtents(t *testing.T) {
	var id segment.ID
	id[0] = 1
	seg := func(off uint64, length uint32) *extent {
		return &extent{Offset: off, Length: length, Segment: id, RecordOffset: 1000 + off, RecordLength: length}
	}
	inline := func(off uint64, data string) *extent {
		return &extent{Offset: off, Length: uint32(len(data)), Inline: []byte(data)}
	}
	type piece struct {
		off, end uint64
		skip     uint32
		inline   string
	}
	for _, tc := range []struct {
		name    string
		extents []*extent
		cuts    []byteRange
		want    []piece
	}{
		{"no cut", []*extent{seg(0, 100)}, nil, []piece{{0, 100, 0, ""}}},
		{"untouched", []*extent{seg(0, 100)}, []byteRange{{100, 200}}, []piece{{0, 100, 0, ""}}},
		{"all", []*extent{seg(10, 100)}, []byteRange{{0, 200}}, nil},
		{"exact", []*extent{seg(10, 100)}, []byteRange{{10, 110}}, nil},
		{"head", []*extent{seg(10, 100)}, []byteRange{{0, 50}}, []piece{{50, 110, 40, ""}}},
		{"tail", []*extent{seg(10, 100)}, []byteRange{{50, 500}}, []piece{{10, 50, 0, ""}}},
		{"middle", []*extent{seg(10, 100)}, []byteRange{{50, 60}}, []piece{{10, 50, 0, ""}, {60, 110, 50, ""}}},
		{"two cuts", []*extent{seg(0, 100)}, []byteRange{{10, 20}, {30, 40}}, []piece{{0, 10, 0, ""}, {20, 30, 20, ""}, {40, 100, 40, ""}}},
		{"adjacent cuts", []*extent{seg(0, 100)}, []byteRange{{10, 20}, {20, 100}}, []piece{{0, 10, 0, ""}}},
		{"across extents", []*extent{seg(0, 100), seg(100, 100), seg(300, 100)}, []byteRange{{50, 350}}, []piece{{0, 50, 0, ""}, {350, 400, 50, ""}}},
		{"inline", []*extent{inline(5, "abcdefgh")}, []byteRange{{7, 9}}, []piece{{5, 7, 0, "ab"}, {9, 13, 0, "efgh"}}},
	} {
		got := cutExtents(tc.extents, tc.cuts)
		if len(got) != len(tc.want) {
			t.Errorf("%s: %d pieces, want %d", tc.name, len(got), len(tc.want))
			continue
		}
		for i, e := range got {
			w := tc.want[i]
			if e.Offset != w.off || e.end() != w.end || e.Skip != w.skip || string(e.Inline) != w.inline {
				t.Errorf("%s: piece %d = [%d, %d) skip %d %q, want %+v", tc.name, i, e.Offset, e.end(), e.Skip, e.Inline, w)
			}
			if !e.inline() && (e.RecordLength != tc.extents[0].RecordLength || e.Segment != id) {
				t.Errorf("%s: piece %d lost the reference to its record", tc.name, i)
			}
		}
	}
	// Cutting leaves the extents that were passed in as they were.
	e := seg(0, 100)
	cutExtents([]*extent{e}, []byteRange{{10, 20}})
	if e.Offset != 0 || e.Length != 100 || e.Skip != 0 {
		t.Errorf("the cut extent was modified: %+v", e)
	}
}

func TestWriteChunks(t *testing.T) {
	apply := func(model []byte, chunks []chunk) []byte {
		for _, c := range chunks {
			copy(model[c.off:], c.data)
		}
		return model
	}
	var chunks []chunk
	want := make([]byte, 100)
	covered := make([]bool, 100)
	write := func(off int, data string) {
		t.Helper()
		// Keep a copy of the chunks, as a reader would, to check that
		// writes do not change data that was handed out.
		before := slices.Clone(chunks)
		snapshot := apply(make([]byte, 100), before)
		chunks, _ = writeChunks(chunks, uint64(off), []byte(data))
		copy(want[off:], data)
		for i := range data {
			covered[off+i] = true
		}
		if got := apply(make([]byte, 100), before); !bytes.Equal(got, snapshot) {
			t.Errorf("write of %q at %d changed chunks that were handed out", data, off)
		}
		var total int
		for i, c := range chunks {
			if len(c.data) == 0 || (i > 0 && c.off < chunks[i-1].end()) {
				t.Fatalf("chunks out of order after the write at %d: %d at %d", off, len(c.data), c.off)
			}
			total += len(c.data)
		}
		var wantTotal int
		for _, c := range covered {
			if c {
				wantTotal++
			}
		}
		if total != wantTotal {
			t.Errorf("chunks hold %d bytes after the write at %d, want %d", total, off, wantTotal)
		}
		if got := apply(make([]byte, 100), chunks); !bytes.Equal(got, want) {
			t.Errorf("after the write of %q at %d: %q, want %q", data, off, got, want)
		}
	}
	write(10, "aaaaa")
	write(15, "bbbbb") // continues the first chunk
	if len(chunks) != 1 {
		t.Errorf("%d chunks after sequential writes, want 1", len(chunks))
	}
	write(40, "ccccc")
	write(12, "dd")           // inside a chunk
	write(14, "eeeeeeee")     // over the tail of the head that the split left
	write(22, "ffff")         // continues a chunk whose tail was split off
	write(5, "gggggggg")      // over the head of a chunk
	write(0, "hh")            // in front of everything
	write(38, "iiiiiiiiiiii") // covering a chunk
	write(2, "jjj")           // filling a gap exactly
	write(0, string(bytes.Repeat([]byte("k"), 100)))
	if len(chunks) != 1 {
		t.Errorf("%d chunks after a write over everything, want 1", len(chunks))
	}

	chunks = truncateChunks([]chunk{{0, []byte("aaaa")}, {10, []byte("bbbb")}, {20, []byte("cccc")}}, 12)
	if len(chunks) != 2 || chunksEnd(chunks) != 12 || chunksBytes(chunks) != 6 {
		t.Errorf("truncateChunks = %v", chunks)
	}
	// A write that continues a truncated chunk must not show through in
	// the chunk it was cut from.
	orig := []chunk{{0, []byte("aaaabbbb")}}
	cut := truncateChunks(orig, 4)
	writeChunks(cut, 4, []byte("XXXX"))
	if string(orig[0].data) != "aaaabbbb" {
		t.Errorf("the original chunk became %q", orig[0].data)
	}
}

func TestHandleCodec(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	c, err := NewHandleCodec(1, key)
	if err != nil {
		t.Fatal(err)
	}
	h := c.Encode(42, 0xabcd)
	if len(h) > 128 {
		t.Errorf("handle is %d bytes long, above the NFSv4 limit of 128", len(h))
	}
	ino, gen, err := c.Decode(h)
	if err != nil || ino != 42 || gen != 0xabcd {
		t.Errorf("Decode = %d, %#x, %v", ino, gen, err)
	}
	if !bytes.Equal(h, c.Encode(42, 0xabcd)) {
		t.Error("handles of the same file differ")
	}
	// Any change to a handle invalidates it.
	for i := range h {
		bad := slices.Clone(h)
		bad[i] ^= 1
		if _, _, err := c.Decode(bad); err == nil {
			t.Errorf("a handle with byte %d changed was accepted", i)
		}
	}
	for _, bad := range [][]byte{nil, h[:len(h)-1], append(slices.Clone(h), 0)} {
		_, _, err := c.Decode(bad)
		wantErr(t, err, ErrBadHandle)
	}
	// So does another key or another file system.
	for _, other := range []struct {
		fsid uint64
		key  []byte
	}{{1, bytes.Repeat([]byte{8}, 32)}, {2, key}} {
		oc, err := NewHandleCodec(other.fsid, other.key)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := oc.Decode(h); err == nil {
			t.Errorf("a handle of another file system or key was accepted")
		}
	}
	if _, err := NewHandleCodec(1, []byte("short")); err == nil {
		t.Error("a short key was accepted")
	}
}
