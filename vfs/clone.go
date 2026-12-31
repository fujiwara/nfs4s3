package vfs

import (
	"context"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/segment"
)

// Clone makes count bytes of the file dst from dstOff on the same as those
// of the file src from srcOff on, at once and without copying data: the
// extents of dst point to the places in the segments that those of src
// point to. A count of 0 stands for all that follows srcOff. Holes are
// cloned as holes, and inline data is copied in the metadata.
//
// What was written to src before the call is in the clone. The clone is
// one commit, under the locks of both files.
//
// The two files then share bytes of segments. Nothing else needs to know:
// a segment lives as long as an extent points to it, and each file frees
// its references as before. The bytes that got a reference more are
// recorded, the opposite of freed bytes, so that the check of the store
// can still account for every reference. For the garbage collection, see
// models/gc.qnt and flights.created.
func (fs *FS) Clone(ctx context.Context, cred Cred, src, srcOff, dst, dstOff, count uint64) error {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return err
	}
	if fs.readOnly(cred) {
		return ErrReadOnly
	}
	if err := fs.checkFile(ctx, cred, src, AccessRead); err != nil {
		return err
	}
	if err := fs.checkFile(ctx, cred, dst, AccessWrite); err != nil {
		return err
	}
	// What is buffered for the source is not in its extents yet.
	if err := fs.commit(ctx, src); err != nil {
		return err
	}
	// The segments gain references that a run of the garbage collection
	// may not see: they are noted, and in flight until this is over.
	defer fs.flights.begin()()

	buf := fs.lockBuffer(dst, false)
	if buf != nil {
		defer fs.unlockBuffer(dst, buf)
	}
	defer fs.lock(src, dst)()
	from, err := fs.getInode(ctx, src)
	if err != nil {
		return err
	}
	if err := checkFileInode(cred, from, AccessRead); err != nil {
		return err
	}
	n := from
	if dst != src {
		if n, err = fs.getInode(ctx, dst); err != nil {
			return err
		}
	}
	if err := checkFileInode(cred, n, AccessWrite); err != nil {
		return err
	}
	if srcOff > from.Size || count > from.Size-srcOff {
		return ErrInvalid
	}
	end := srcOff + count
	if count == 0 {
		end = from.Size
	}
	length := end - srcOff
	if dstOff > MaxFileSize || length > MaxFileSize-dstOff {
		return ErrFileTooBig
	}
	dstEnd := dstOff + length
	if src == dst && srcOff < dstEnd && dstOff < end {
		return ErrInvalid
	}
	if length == 0 {
		return nil
	}

	extents, err := fs.extentsFrom(ctx, src, srcOff, end)
	if err != nil {
		return err
	}
	var added []*extent
	for _, e := range extents {
		a, b := max(e.Offset, srcOff), min(e.end(), end)
		if a >= b {
			continue
		}
		c := &extent{Offset: dstOff + (a - srcOff), Length: uint32(b - a)}
		if e.inline() {
			c.Inline = e.Inline[a-e.Offset : b-e.Offset]
		} else {
			c.Segment = e.Segment
			c.RecordOffset = e.RecordOffset
			c.RecordLength = e.RecordLength
			c.RecordChecksum = e.RecordChecksum
			c.Skip = e.Skip + uint32(a-e.Offset)
		}
		added = append(added, c)
	}
	shared := segmentBytes(added)
	// Before the commit.
	for id := range shared {
		fs.flights.created(id)
	}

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
			return err
		}
	}
	shareID := segment.NewID()
	for id, bytes := range shared {
		b.Put(segmentFreeKey(id, shareID), encodeSegmentShared(bytes))
	}
	n.addUsed(fs.replaceExtents(&b, dst, old, cutExtents(old, []byteRange{{dstOff, dstEnd}}), added...))
	n.Size = max(size, dstEnd)
	// What the range adds to the file may be more than its owners may
	// use.
	release, err := fs.takeFor(ctx, n)
	if err != nil {
		return err
	}
	defer release()
	fs.touchModified(n)
	n.Mode = dropSetID(cred, n)
	fs.putInode(&b, n)
	// As for a copy: not a commit that was given up on after the flight
	// has ended.
	if err := fs.commitLazy(context.WithoutCancel(ctx), cred, &b); err != nil {
		return err
	}
	fs.noteInline(dst, added)
	return nil
}
