package vfs

import (
	"bytes"
	"context"
	"errors"
	"slices"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/segment"
)

// Small writes are stored inline, with the metadata, so that a writer who
// waits for S3 waits for one upload and not for two. That makes the metadata
// store the log of those writes, and a log must be emptied: once a file has
// gathered Options.InlineLimit bytes of them, they are copied to a segment
// in the background and the extents made to point there. A file smaller
// than the limit stays inline for good.

const (
	// outlineSlots bounds the files whose inline data is moved at a time.
	outlineSlots = 2

	// maxInlineRanges is how many ranges of inline writes are remembered
	// for a file before they are moved, whatever their size.
	maxInlineRanges = 1024

	// maxInlineStates bounds the files whose inline writes are counted.
	maxInlineStates = 4096
)

// inlineState is what a file has gathered inline since the last move. It is
// kept in memory only: what a file held inline before a restart stays so
// until the ranges are written again.
type inlineState struct {
	bytes  uint64
	ranges []byteRange
	moving bool
}

// noteInline counts the inline extents that a flush added to a file, and
// starts the move to a segment when there are enough.
func (fs *FS) noteInline(ino uint64, added []*extent) {
	limit := fs.opts.InlineLimit
	if limit <= 0 || fs.bg.Err() != nil {
		return
	}
	fs.inlMu.Lock()
	defer fs.inlMu.Unlock()
	st := fs.inl[ino]
	for _, e := range added {
		if !e.inline() {
			continue
		}
		if st == nil {
			if len(fs.inl) >= maxInlineStates {
				// Forget the files that are not being moved; they
				// start counting again.
				for i, s := range fs.inl {
					if !s.moving {
						delete(fs.inl, i)
					}
				}
			}
			st = &inlineState{}
			fs.inl[ino] = st
		}
		st.bytes += uint64(e.Length)
		// Writes one after the other, as to a log, are one range.
		if n := len(st.ranges); n > 0 && st.ranges[n-1].End == e.Offset {
			st.ranges[n-1].End = e.end()
		} else {
			st.ranges = append(st.ranges, byteRange{e.Offset, e.end()})
		}
	}
	if st == nil || st.moving || st.bytes < uint64(limit) && len(st.ranges) < maxInlineRanges {
		return
	}
	select {
	case fs.outlineSlots <- struct{}{}:
	default:
		// Busy with other files. The next flush of this one asks again.
		return
	}
	ranges := mergeRanges(st.ranges)
	st.bytes, st.ranges, st.moving = 0, nil, true
	started := fs.spawn(func() {
		defer func() { <-fs.outlineSlots }()
		err := fs.outline(fs.bg, ino, ranges)
		fs.inlMu.Lock()
		if st := fs.inl[ino]; st != nil {
			st.moving = false
			if st.bytes == 0 {
				delete(fs.inl, ino)
			}
		}
		fs.inlMu.Unlock()
		if err != nil && fs.bg.Err() == nil {
			// The data stays where it is, which is a valid place.
			fs.opts.Logger.Warn("failed to move inline data to a segment", "inode", ino, "error", err)
		}
	})
	if !started {
		<-fs.outlineSlots
	}
}

// mergeRanges sorts ranges and joins those that touch or overlap.
func mergeRanges(ranges []byteRange) []byteRange {
	slices.SortFunc(ranges, func(a, b byteRange) int {
		switch {
		case a.Start < b.Start:
			return -1
		case a.Start > b.Start:
			return 1
		}
		return 0
	})
	out := ranges[:0]
	for _, r := range ranges {
		if n := len(out); n > 0 && r.Start <= out[n-1].End {
			out[n-1].End = max(out[n-1].End, r.End)
			continue
		}
		out = append(out, r)
	}
	return out
}

// outlinePiece is inline extents that lie one after the other, and that
// become one record of a segment.
type outlinePiece struct {
	extents []*extent
	data    []byte
}

// outline copies the inline extents of a file that overlap the ranges to a
// segment, and replaces them by extents that point there.
func (fs *FS) outline(ctx context.Context, ino uint64, ranges []byteRange) error {
	// The GC leaves the segment alone until this is over.
	defer fs.flights.begin()()
	extents, err := func() ([]*extent, error) {
		defer fs.rlock(ino)()
		return fs.extentsUnder(ctx, ino, ranges)
	}()
	if err != nil {
		return err
	}
	var pieces []*outlinePiece
	for _, e := range extents {
		if !e.inline() {
			continue
		}
		if n := len(pieces); n > 0 {
			p := pieces[n-1]
			if last := p.extents[len(p.extents)-1]; last.end() == e.Offset && len(p.data)+len(e.Inline) <= MaxExtentSize {
				p.extents = append(p.extents, e)
				p.data = append(p.data, e.Inline...)
				continue
			}
		}
		pieces = append(pieces, &outlinePiece{extents: []*extent{e}, data: slices.Clone(e.Inline)})
	}
	if len(pieces) == 0 {
		return nil
	}
	records := make([]record, len(pieces))
	for i, p := range pieces {
		records[i] = record{ino, p.extents[0].Offset, p.data}
	}
	// As in a flush: the data is in the object store before any metadata
	// refers to it.
	stored, err := fs.packer.pack(ctx, records)
	if err != nil {
		return storeError(err)
	}
	applied, err := fs.commitOutline(ctx, ino, ranges, pieces, stored)
	if applied {
		return fs.persisted(context.WithoutCancel(ctx))
	}
	return err
}

// commitOutline makes the extents of a file point to the records that hold
// what the pieces held inline. The file may have changed since the pieces
// were read: a piece is replaced only if all its extents are still there as
// they were. What was stored for the others is unreferenced from the start.
func (fs *FS) commitOutline(ctx context.Context, ino uint64, ranges []byteRange, pieces []*outlinePiece, stored []packed) (applied bool, err error) {
	commitCtx := context.WithoutCancel(ctx)
	defer fs.lock(ino)()
	var b metastore.Batch
	now := fs.now()
	unused := make(map[segment.ID]uint64)
	for _, s := range stored {
		b.Put(segmentKey(s.segment), encodeSegmentInfo(s.total, now))
	}
	current := make(map[uint64]*extent)
	n, err := fs.getInode(ctx, ino)
	switch {
	case errors.Is(err, ErrStale) || err == nil && n.Type != TypeRegular:
		// The file was removed, and nothing is replaced.
	case err != nil:
		return false, err
	default:
		extents, err := fs.extentsUnder(ctx, ino, ranges)
		if err != nil {
			return false, err
		}
		for _, e := range extents {
			if e.inline() {
				current[e.Offset] = e
			}
		}
	}
	var old, added []*extent
	for i, p := range pieces {
		s := stored[i]
		same := true
		for _, e := range p.extents {
			if c := current[e.Offset]; c == nil || c.Length != e.Length || !bytes.Equal(c.Inline, e.Inline) {
				same = false
				break
			}
		}
		if !same {
			unused[s.segment] += uint64(s.ref.Length)
			continue
		}
		for _, e := range p.extents {
			old = append(old, current[e.Offset])
		}
		added = append(added, &extent{
			Offset:         p.extents[0].Offset,
			Length:         s.ref.Length,
			Segment:        s.segment,
			RecordOffset:   s.ref.SegmentOffset,
			RecordLength:   s.ref.Length,
			RecordChecksum: s.ref.Checksum,
		})
	}
	// As many bytes as before: the inode stays as it is.
	fs.replaceExtents(&b, ino, old, nil, added...)
	freeID := segment.NewID()
	for id, bytes := range unused {
		b.Put(segmentFreeKey(id, freeID), encodeSegmentFree(bytes))
	}
	// The content of the file is as it was, so the inode is too.
	if fs.opts.Async == AsyncAll {
		if err := fs.lazy.CommitLazy(commitCtx, &b); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, fs.meta.Commit(commitCtx, &b)
}
