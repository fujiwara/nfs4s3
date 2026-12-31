package vfs

import (
	"context"
	"errors"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/segment"
)

const (
	// copyLimit is the most one call of Copy copies. The caller asks
	// again for the rest.
	copyLimit = 1 << 30

	// copyRequests is how many objects are copied, and how many pieces
	// are read, at a time.
	copyRequests = 16
)

// Copy copies up to count bytes of the file src from srcOff on to the file
// dst at dstOff, and returns how many it copied, which can be fewer. A
// count of 0 stands for all that follows srcOff. Holes are copied as
// holes.
//
// The data does not pass through the server where it can be helped: a
// segment that the range fills by half or more is copied as an object by
// the object store, and the new file points into the copy. The rest is
// read and written like a write. It is a copy of models/gc.qnt.
//
// A range that reaches beyond the end of src is cut there, as the server of
// Linux does, though RFC 7862 would have it refused.
//
// The copy is of what src held when it was read. It is not atomic: the
// range of dst changes in one commit, but writes to src in the meantime
// may or may not be in it.
func (fs *FS) Copy(ctx context.Context, cred Cred, src, srcOff, dst, dstOff, count uint64) (uint64, error) {
	done, err := fs.copyRange(ctx, cred, src, srcOff, dst, dstOff, count)
	// What was copied was read and written, for the rates of the caller.
	fs.paid(ctx, fs.squash(cred), int(done), int(done))
	return done, err
}

func (fs *FS) copyRange(ctx context.Context, cred Cred, src, srcOff, dst, dstOff, count uint64) (uint64, error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, 0, 0); err != nil {
		return 0, err
	}
	if fs.readOnly(cred) {
		return 0, ErrReadOnly
	}
	for _, check := range []struct {
		ino  uint64
		mask uint32
	}{{src, AccessRead}, {dst, AccessWrite}} {
		if err := fs.checkFile(ctx, cred, check.ino, check.mask); err != nil {
			return 0, err
		}
	}
	// What is buffered for the source is not in its extents yet.
	if err := fs.commit(ctx, src); err != nil {
		return 0, err
	}
	// The garbage collection leaves the new segments alone until this
	// is over: they exist before anything points to them.
	defer fs.flights.begin()()
	for attempt := 0; ; attempt++ {
		n, err := fs.copyOnce(ctx, cred, src, srcOff, dst, dstOff, count)
		if errors.Is(err, objstore.ErrNotFound) && attempt < readRetries {
			// The garbage collection moved the data since the extents
			// were read; they say where it is now.
			continue
		}
		return n, err
	}
}

// copyPiece is a part of an extent of the source that lies in the range.
type copyPiece struct {
	ext      *extent
	from, to uint64 // in the source
}

func (fs *FS) copyOnce(ctx context.Context, cred Cred, src, srcOff, dst, dstOff, count uint64) (uint64, error) {
	extents, end, err := func() ([]*extent, uint64, error) {
		defer fs.rlock(src)()
		n, err := fs.getInode(ctx, src)
		if err != nil {
			return nil, 0, err
		}
		if err := checkFileInode(cred, n, AccessRead); err != nil {
			return nil, 0, err
		}
		if srcOff >= n.Size {
			return nil, 0, ErrInvalid
		}
		end := n.Size
		if count != 0 && count < end-srcOff {
			end = srcOff + count
		}
		end = min(end, srcOff+copyLimit)
		extents, err := fs.extentsFrom(ctx, src, srcOff, end)
		return extents, end, err
	}()
	if err != nil {
		return 0, err
	}
	length := end - srcOff
	if dstOff > MaxFileSize || length > MaxFileSize-dstOff {
		return 0, ErrFileTooBig
	}
	if src == dst && srcOff < dstOff+length && dstOff < end {
		return 0, ErrInvalid
	}

	var pieces []copyPiece
	inSegment := make(map[segment.ID]uint64)
	for _, e := range extents {
		from, to := max(e.Offset, srcOff), min(e.end(), end)
		if from >= to {
			continue
		}
		pieces = append(pieces, copyPiece{e, from, to})
		if !e.inline() {
			inSegment[e.Segment] += to - from
		}
	}

	// The segments that the object store copies: those of which the
	// range needs half or more. Of a segment that is copied for less,
	// the garbage collection would at once rewrite what is needed.
	type copied struct {
		id, origin segment.ID
		total      uint64
	}
	copies := make(map[segment.ID]copied)
	for id, bytes := range inSegment {
		v, err := fs.meta.Get(ctx, segmentKey(id))
		if err != nil {
			return 0, err
		}
		if v == nil {
			continue
		}
		total, origin, isCopy, ok := decodeSegmentInfo(v)
		if !ok || bytes*2 < total {
			continue
		}
		if !isCopy {
			origin = id
		}
		c := copied{id: segment.NewID(), origin: origin, total: total}
		// Before the object exists, as for an upload.
		fs.flights.created(c.id)
		copies[id] = c
	}
	var (
		g      errgroup.Group
		mu     sync.Mutex
		failed []segment.ID
		reason error
	)
	g.SetLimit(copyRequests)
	for id, c := range copies {
		g.Go(func() error {
			err := fs.objs.Copy(ctx, segment.Key(fs.opts.FSID, id), segment.Key(fs.opts.FSID, c.id))
			if err == nil || errors.Is(err, objstore.ErrNotFound) || ctx.Err() != nil {
				return err
			}
			// A store that cannot copy, or not now: the segment is
			// read and written with the rest.
			mu.Lock()
			failed = append(failed, id)
			reason = err
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return 0, storeError(err)
	}
	if len(failed) > 0 {
		fs.opts.Logger.Warn("the object store did not copy segments; their data is read and written", "segments", len(failed), "error", reason)
	}
	for _, id := range failed {
		delete(copies, id)
	}

	// The extents of the copy, in the order of the pieces.
	added := make([]*extent, len(pieces))
	segTotal := make(map[segment.ID][]byte)
	now := fs.now()
	var rest []int
	for i, p := range pieces {
		at := dstOff + (p.from - srcOff)
		e := p.ext
		switch c, ok := copies[e.Segment]; {
		case e.inline():
			added[i] = &extent{Offset: at, Length: uint32(p.to - p.from), Inline: e.Inline[p.from-e.Offset : p.to-e.Offset]}
		case ok:
			added[i] = &extent{
				Offset:         at,
				Length:         uint32(p.to - p.from),
				Segment:        c.id,
				RecordOffset:   e.RecordOffset,
				RecordLength:   e.RecordLength,
				RecordChecksum: e.RecordChecksum,
				Skip:           e.Skip + uint32(p.from-e.Offset),
			}
			segTotal[c.id] = encodeSegmentCopyInfo(c.total, now, c.origin)
		default:
			rest = append(rest, i)
		}
	}
	// The rest is read and written, a batch at a time: a batch is in
	// memory as a whole.
	for len(rest) > 0 {
		var size uint64
		n := 0
		for n < len(rest) && size < uint64(2*fs.opts.SegmentTargetSize) {
			size += pieces[rest[n]].to - pieces[rest[n]].from
			n++
		}
		batch := rest[:n]
		rest = rest[n:]
		data := make([][]byte, len(batch))
		var g errgroup.Group
		g.SetLimit(copyRequests)
		for j, i := range batch {
			g.Go(func() error {
				p := pieces[i]
				var err error
				data[j], err = fs.readExtent(ctx, p.ext, p.from, p.to)
				return err
			})
		}
		if err := g.Wait(); err != nil {
			return 0, storeError(err)
		}
		var (
			records  []record
			packedAt []int
		)
		early := fs.asyncOf(cred) == AsyncAll
		for j, i := range batch {
			at := dstOff + (pieces[i].from - srcOff)
			if fs.storedInline(at, len(data[j]), early) {
				added[i] = &extent{Offset: at, Length: uint32(len(data[j])), Inline: data[j]}
				continue
			}
			records = append(records, record{dst, at, data[j]})
			packedAt = append(packedAt, i)
		}
		stored, err := fs.packer.pack(ctx, records)
		if err != nil {
			return 0, storeError(err)
		}
		for k, s := range stored {
			added[packedAt[k]] = &extent{
				Offset:         records[k].off,
				Length:         s.ref.Length,
				Segment:        s.segment,
				RecordOffset:   s.ref.SegmentOffset,
				RecordLength:   s.ref.Length,
				RecordChecksum: s.ref.Checksum,
			}
			segTotal[s.segment] = encodeSegmentInfo(s.total, now)
		}
	}

	// The commit, like that of a flush that replaces the whole range,
	// and like a hole for what is buffered there.
	buf := fs.lockBuffer(dst, false)
	if buf != nil {
		defer fs.unlockBuffer(dst, buf)
	}
	defer fs.lock(dst)()
	n, err := fs.getInode(ctx, dst)
	if err != nil {
		return 0, err
	}
	if err := checkFileInode(cred, n, AccessWrite); err != nil {
		return 0, err
	}
	dstEnd := dstOff + length
	size := n.Size
	if buf != nil {
		buf.mu.Lock()
		size = max(size, chunksEnd(buf.dirty))
		chunks := punchChunks(buf.dirty, dstOff, dstEnd)
		fs.setDirty(buf, chunks, chunksBytes(chunks))
		buf.mtime = false
		buf.mu.Unlock()
	}
	fs.truncations.Add(1)

	var b metastore.Batch
	var old []*extent
	if dstOff < n.Size {
		if old, err = fs.extentsFrom(ctx, dst, dstOff, min(dstEnd, n.Size)); err != nil {
			return 0, err
		}
	}
	for id, v := range segTotal {
		b.Put(segmentKey(id), v)
	}
	// Of a copied object, what the range does not need is not referenced
	// from the start.
	used := segmentBytes(added)
	freeID := segment.NewID()
	for _, c := range copies {
		if free := c.total - used[c.id]; free > 0 {
			b.Put(segmentFreeKey(c.id, freeID), encodeSegmentFree(free))
		}
	}
	n.addUsed(fs.replaceExtents(&b, dst, old, cutExtents(old, []byteRange{{dstOff, dstEnd}}), added...))
	n.Size = max(size, dstEnd)
	// What the range adds to the file may be more than its owners may
	// use.
	release, err := fs.takeFor(ctx, n)
	if err != nil {
		return 0, err
	}
	defer release()
	fs.touchModified(n)
	n.Mode = dropSetID(cred, n)
	fs.putInode(&b, n)
	// The caller may have given up; a commit that happens after the
	// flight has ended must not be one that was given up on.
	if err := fs.commitLazy(context.WithoutCancel(ctx), cred, &b); err != nil {
		return 0, err
	}
	fs.noteInline(dst, added)
	return length, nil
}
