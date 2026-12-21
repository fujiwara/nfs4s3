package nfs4

import (
	"bytes"
	"testing"

	"github.com/fujiwara/nfs4s3/internal/xdr"
)

func rangeOp(num uint32, id stateid, offset, length uint64) op {
	return op{num: num, args: func(e *xdr.Encoder) { encodeStateid(e, id); e.Uint64(offset); e.Uint64(length) }}
}

func seek(id stateid, offset uint64, what uint32, pos *uint64, eof *bool) op {
	return op{num: opSeek,
		args: func(e *xdr.Encoder) { encodeStateid(e, id); e.Uint64(offset); e.Uint32(what) },
		res:  func(d *xdr.Decoder) { *eof = d.Bool(); *pos = d.Uint64() },
	}
}

// plusSegment is one read_plus_content: data, or a hole of a length.
type plusSegment struct {
	offset uint64
	data   []byte
	hole   uint64
}

func readPlus(id stateid, offset uint64, count uint32, segments *[]plusSegment, eof *bool) op {
	return op{num: opReadPlus,
		args: func(e *xdr.Encoder) { encodeStateid(e, id); e.Uint64(offset); e.Uint32(count) },
		res: func(d *xdr.Decoder) {
			*eof = d.Bool()
			*segments = nil
			for range d.Count(4) {
				switch d.Uint32() {
				case contentData:
					*segments = append(*segments, plusSegment{offset: d.Uint64(), data: d.Opaque(8 << 20)})
				case contentHole:
					*segments = append(*segments, plusSegment{offset: d.Uint64(), hole: d.Uint64()})
				default:
					d.Fail()
				}
			}
		},
	}
}

func TestSparseOperations(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	c.minor = 2
	var res openResult
	var fh []byte
	var w writeResult
	c.ok(putrootfh(), open(openArgs{access: shareAccessBoth, create: true, name: "f", attrs: modeAttr(0o644)}, &res), getfh(&fh))
	id := res.stateid

	// Data at 0 and at 1 MiB, the file ends at 2 MiB.
	block := bytes.Repeat([]byte("x"), 8192)
	size := uint64(2 << 20)
	c.ok(putfh(fh), write(id, 0, fileSync4, block, &w))
	c.ok(putfh(fh), write(id, 1<<20, fileSync4, block, &w))
	c.ok(putfh(fh), rangeOp(opAllocate, id, 0, size))
	var a attrs
	c.ok(putfh(fh), c.getattr(&a))
	if a.size != size {
		t.Fatalf("size after ALLOCATE = %d, want %d", a.size, size)
	}
	// ALLOCATE inside the file changes nothing.
	c.ok(putfh(fh), rangeOp(opAllocate, id, 0, 100), c.getattr(&a))
	if a.size != size {
		t.Errorf("size = %d, want %d", a.size, size)
	}

	var pos uint64
	var eof bool
	for _, tc := range []struct {
		offset uint64
		what   uint32
		want   uint64
		eof    bool
	}{
		{0, contentData, 0, false},
		{0, contentHole, 8192, false},
		{8192, contentData, 1 << 20, false},
		{1 << 20, contentHole, 1<<20 + 8192, false},
		{100, contentData, 100, false},
	} {
		c.ok(putfh(fh), seek(id, tc.offset, tc.what, &pos, &eof))
		if pos != tc.want || eof != tc.eof {
			t.Errorf("SEEK(%d, %d) = %d, eof %v, want %d, eof %v", tc.offset, tc.what, pos, eof, tc.want, tc.eof)
		}
	}
	// No data after the last, and no position at the end of the file.
	c.fail(ErrNxio, putfh(fh), seek(id, 1<<20+8192, contentData, &pos, &eof))
	c.fail(ErrNxio, putfh(fh), seek(id, size, contentHole, &pos, &eof))
	c.fail(ErrUnionNotsupp, putfh(fh), seek(id, 0, 7, &pos, &eof))

	// READ_PLUS names the holes instead of sending their zeros.
	var segments []plusSegment
	c.ok(putfh(fh), readPlus(id, 0, 1<<20, &segments, &eof))
	if len(segments) != 2 || !bytes.Equal(segments[0].data, block) || segments[0].offset != 0 ||
		segments[1].offset != 8192 || segments[1].hole != 1<<20-8192 || eof {
		t.Errorf("READ_PLUS of the first MiB: %d segments, eof %v", len(segments), eof)
	}
	// A hole shorter than a page comes as zeros with the data.
	c.ok(putfh(fh), readPlus(id, 1<<20-100, 100+8192, &segments, &eof))
	if len(segments) != 1 || segments[0].offset != 1<<20-100 || len(segments[0].data) != 100+8192 ||
		!bytes.Equal(segments[0].data[100:], block) || !bytes.Equal(segments[0].data[:100], make([]byte, 100)) || eof {
		t.Errorf("READ_PLUS over a short hole: %d segments, eof %v", len(segments), eof)
	}
	c.ok(putfh(fh), readPlus(id, 1<<20, 1<<20, &segments, &eof))
	if len(segments) != 2 || !bytes.Equal(segments[0].data, block) || segments[1].hole != 1<<20-8192 || !eof {
		t.Errorf("READ_PLUS up to the end: %d segments, eof %v", len(segments), eof)
	}
	c.ok(putfh(fh), readPlus(id, size, 100, &segments, &eof))
	if len(segments) != 0 || !eof {
		t.Errorf("READ_PLUS at the end: %d segments, eof %v", len(segments), eof)
	}

	// DEALLOCATE makes a hole and keeps the size.
	c.ok(putfh(fh), rangeOp(opDeallocate, id, 0, 4096), c.getattr(&a))
	if a.size != size {
		t.Errorf("size after DEALLOCATE = %d, want %d", a.size, size)
	}
	c.ok(putfh(fh), seek(id, 0, contentData, &pos, &eof))
	if pos != 4096 {
		t.Errorf("data starts at %d after DEALLOCATE, want 4096", pos)
	}
	var data []byte
	c.ok(putfh(fh), read(id, 0, 8192, &data, &eof))
	if !bytes.Equal(data[:4096], make([]byte, 4096)) || !bytes.Equal(data[4096:], block[4096:]) {
		t.Error("content after DEALLOCATE")
	}

	// They need what a write and a read need.
	c.fail(ErrInval, putfh(fh), rangeOp(opDeallocate, id, 0, 0))
	c.fail(ErrInval, putfh(fh), rangeOp(opAllocate, id, 0, 0))
	c.fail(ErrNofilehandle, rangeOp(opDeallocate, id, 0, 1))
	c.fail(ErrBadStateid, putfh(fh), rangeOp(opDeallocate, stateid{seqid: 1, other: stateOther{9}}, 0, 1))
	reader := s.connect(t, alice)
	reader.minor = 2
	var ro openResult
	reader.ok(putrootfh(), open(openArgs{access: shareAccessRead, name: "f"}, &ro))
	reader.fail(ErrOpenmode, putfh(fh), rangeOp(opDeallocate, ro.stateid, 0, 1))
	reader.fail(ErrOpenmode, putfh(fh), rangeOp(opAllocate, ro.stateid, 0, 1))
	reader.ok(putfh(fh), seek(ro.stateid, 0, contentHole, &pos, &eof))
	c.fail(ErrIsdir, putrootfh(), rangeOp(opAllocate, anonymousStateid, 0, 1))
}

type copyResult struct {
	count                    uint64
	committed                uint32
	callbacks                int
	consecutive, synchronous bool
}

func copyOp(src, dst stateid, srcOff, dstOff, count uint64, servers uint32, r *copyResult) op {
	return op{num: opCopy,
		args: func(e *xdr.Encoder) {
			encodeStateid(e, src)
			encodeStateid(e, dst)
			e.Uint64(srcOff)
			e.Uint64(dstOff)
			e.Uint64(count)
			e.Bool(true)
			e.Bool(false) // the client would take a copy in the background
			e.Uint32(servers)
		},
		res: func(d *xdr.Decoder) {
			r.callbacks = d.Count(16)
			r.count = d.Uint64()
			r.committed = d.Uint32()
			decodeVerifier(d)
			r.consecutive = d.Bool()
			r.synchronous = d.Bool()
		},
	}
}

func TestCopyOperation(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	c.minor = 2
	var src, dst openResult
	var srcFH, dstFH []byte
	var w writeResult
	c.ok(putrootfh(), open(openArgs{access: shareAccessBoth, create: true, name: "src", attrs: modeAttr(0o644)}, &src), getfh(&srcFH))
	c.ok(putrootfh(), open(openArgs{access: shareAccessBoth, create: true, name: "dst", attrs: modeAttr(0o644)}, &dst), getfh(&dstFH))
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB
	c.ok(putfh(srcFH), write(src.stateid, 0, unstable4, data, &w))

	// The whole file, with what the client has not committed.
	var r copyResult
	c.ok(putfh(srcFH), savefh(), putfh(dstFH), copyOp(src.stateid, dst.stateid, 0, 0, 0, 0, &r))
	if r.count != uint64(len(data)) || r.committed != fileSync4 || r.callbacks != 0 || !r.consecutive || !r.synchronous {
		t.Errorf("COPY = %+v", r)
	}
	var got []byte
	var eof bool
	c.ok(putfh(dstFH), read(dst.stateid, 0, 1<<20, &got, &eof))
	if !bytes.Equal(got, data) || !eof {
		t.Errorf("the copy has %d bytes, eof %v", len(got), eof)
	}
	// A part, to a place further on.
	c.ok(putfh(srcFH), savefh(), putfh(dstFH), copyOp(src.stateid, dst.stateid, 16, 2<<20, 100, 0, &r))
	c.ok(putfh(dstFH), read(dst.stateid, 2<<20, 1000, &got, &eof))
	if r.count != 100 || !bytes.Equal(got, data[16:116]) || !eof {
		t.Errorf("COPY of a part: %+v, %d bytes read", r, len(got))
	}

	// What it needs: both file handles, a stateid to read the one and to
	// write the other, and a source in this server.
	c.fail(ErrNofilehandle, putfh(dstFH), copyOp(src.stateid, dst.stateid, 0, 0, 0, 0, &r))
	c.fail(ErrNotsupp, putfh(srcFH), savefh(), putfh(dstFH), copyOp(src.stateid, dst.stateid, 0, 0, 0, 1, &r))
	c.fail(ErrInval, putfh(srcFH), savefh(), putfh(dstFH), copyOp(src.stateid, dst.stateid, uint64(len(data)), 0, 0, 0, &r))
	c.fail(ErrInval, putfh(srcFH), savefh(), copyOp(src.stateid, src.stateid, 0, 10, 100, 0, &r))
	c.fail(ErrBadStateid, putfh(srcFH), savefh(), putfh(dstFH), copyOp(src.stateid, stateid{seqid: 1, other: stateOther{9}}, 0, 0, 0, 0, &r))
	reader := s.connect(t, alice)
	reader.minor = 2
	var ro openResult
	reader.ok(putrootfh(), open(openArgs{access: shareAccessRead, name: "dst"}, &ro))
	reader.fail(ErrOpenmode, putfh(srcFH), savefh(), putfh(dstFH), copyOp(anonymousStateid, ro.stateid, 0, 0, 0, 0, &r))
	reader.ok(putfh(dstFH), savefh(), putfh(srcFH), copyOp(ro.stateid, anonymousStateid, 0, 4<<20, 10, 0, &r))
	// In a request of 4.1 there is no COPY.
	c.minor = 1
	c.fail(ErrOpIllegal, putfh(srcFH), savefh(), putfh(dstFH), copyOp(src.stateid, dst.stateid, 0, 0, 0, 0, &r))
}

func cloneOp(src, dst stateid, srcOff, dstOff, count uint64) op {
	return op{num: opClone,
		args: func(e *xdr.Encoder) {
			encodeStateid(e, src)
			encodeStateid(e, dst)
			e.Uint64(srcOff)
			e.Uint64(dstOff)
			e.Uint64(count)
		},
	}
}

func TestCloneOperation(t *testing.T) {
	s := newTestServer(t)
	c := s.connect(t, alice)
	c.minor = 2
	var src, dst openResult
	var srcFH, dstFH []byte
	var w writeResult
	c.ok(putrootfh(), open(openArgs{access: shareAccessBoth, create: true, name: "src", attrs: modeAttr(0o644)}, &src), getfh(&srcFH))
	c.ok(putrootfh(), open(openArgs{access: shareAccessBoth, create: true, name: "dst", attrs: modeAttr(0o644)}, &dst), getfh(&dstFH))
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB
	c.ok(putfh(srcFH), write(src.stateid, 0, unstable4, data, &w))

	// The whole file, with what the client has not committed.
	c.ok(putfh(srcFH), savefh(), putfh(dstFH), cloneOp(src.stateid, dst.stateid, 0, 0, 0))
	var got []byte
	var eof bool
	c.ok(putfh(dstFH), read(dst.stateid, 0, 1<<20, &got, &eof))
	if !bytes.Equal(got, data) || !eof {
		t.Errorf("the clone has %d bytes, eof %v", len(got), eof)
	}
	// A part, to a place further on, at offsets of no block.
	c.ok(putfh(srcFH), savefh(), putfh(dstFH), cloneOp(src.stateid, dst.stateid, 17, 2<<20+3, 100))
	c.ok(putfh(dstFH), read(dst.stateid, 2<<20+3, 1000, &got, &eof))
	if !bytes.Equal(got, data[17:117]) || !eof {
		t.Errorf("a clone of a part: %d bytes read", len(got))
	}
	// A write to the clone is not in the source.
	c.ok(putfh(dstFH), write(dst.stateid, 0, fileSync4, []byte("changed"), &w))
	c.ok(putfh(srcFH), read(src.stateid, 0, 16, &got, &eof))
	if !bytes.Equal(got, data[:16]) {
		t.Errorf("the source after a write to its clone: %q", got)
	}

	c.fail(ErrNofilehandle, putfh(dstFH), cloneOp(src.stateid, dst.stateid, 0, 0, 0))
	// A range that the source does not have.
	c.fail(ErrInval, putfh(srcFH), savefh(), putfh(dstFH), cloneOp(src.stateid, dst.stateid, 1<<20-10, 0, 11))
	c.fail(ErrInval, putfh(srcFH), savefh(), cloneOp(src.stateid, src.stateid, 0, 10, 100))
	c.fail(ErrBadStateid, putfh(srcFH), savefh(), putfh(dstFH), cloneOp(src.stateid, stateid{seqid: 1, other: stateOther{9}}, 0, 0, 0))
	reader := s.connect(t, alice)
	reader.minor = 2
	var ro openResult
	reader.ok(putrootfh(), open(openArgs{access: shareAccessRead, name: "dst"}, &ro))
	reader.fail(ErrOpenmode, putfh(srcFH), savefh(), putfh(dstFH), cloneOp(anonymousStateid, ro.stateid, 0, 0, 0))
	c.minor = 1
	c.fail(ErrOpIllegal, putfh(srcFH), savefh(), putfh(dstFH), cloneOp(src.stateid, dst.stateid, 0, 0, 0))
}
