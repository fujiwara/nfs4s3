package vfs

import (
	"context"
	"errors"
	"fmt"

	"github.com/fujiwara/nfs4s3/metastore"
)

// ErrNoData says that a file has no data, or no position at all, from an
// offset on: ENXIO for lseek.
var ErrNoData = errors.New("vfs: no data from this offset on")

// Range is the half-open range [Start, End) of a file.
type Range = byteRange

// punchChunks drops the buffered bytes in [from, to).
func punchChunks(chunks []chunk, from, to uint64) []chunk {
	out := chunks[:0:0]
	for _, c := range chunks {
		if c.end() <= from || c.off >= to {
			out = append(out, c)
			continue
		}
		if c.off < from {
			n := from - c.off
			out = append(out, chunk{c.off, c.data[:n:n]})
		}
		if c.end() > to {
			out = append(out, chunk{to, c.data[to-c.off:]})
		}
	}
	return out
}

// ReadSparse is Read, and also says which ranges of what it read hold
// data. The rest are holes, which the caller need not send.
func (fs *FS) ReadSparse(ctx context.Context, cred Cred, ino, offset uint64, size int) ([]byte, []Range, bool, error) {
	var covered []Range
	data, eof, err := fs.read(ctx, cred, ino, offset, size, &covered)
	fs.paid(ctx, fs.squash(cred), len(data), 0)
	return data, covered, eof, err
}

// Deallocate makes [offset, offset+length) of a file a hole: the range
// reads as zeros and refers to no data any more. The size of the file stays.
func (fs *FS) Deallocate(ctx context.Context, cred Cred, ino, offset, length uint64) error {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return err
	}
	if fs.readOnly(cred) {
		return ErrReadOnly
	}
	if length == 0 {
		return ErrInvalid
	}
	if offset > MaxFileSize {
		return ErrFileTooBig
	}
	end := offset + min(length, MaxFileSize-offset)

	// As for a truncation: no flush of the file meanwhile, so nothing of
	// it is on its way to the metadata.
	buf := fs.lockBuffer(ino, false)
	if buf != nil {
		defer fs.unlockBuffer(ino, buf)
	}
	defer fs.lock(ino)()
	n, err := fs.getInode(ctx, ino)
	if err != nil {
		return err
	}
	if err := checkFileInode(cred, n, AccessWrite); err != nil {
		return err
	}
	// Buffered writes can reach beyond the size of the inode. The file
	// must end where it did, also when its last bytes are dropped here.
	size := n.Size
	if buf != nil {
		buf.mu.Lock()
		size = max(size, chunksEnd(buf.dirty))
		chunks := punchChunks(buf.dirty, offset, end)
		fs.setDirty(buf, chunks, chunksBytes(chunks))
		// The modification time set here is later than the buffered
		// writes, so their flush must leave it alone.
		buf.mtime = false
		buf.mu.Unlock()
	}
	// Reads that copied the buffer before this start over, as after a
	// truncation; see Read and SetAttr.
	fs.truncations.Add(1)

	var b metastore.Batch
	if offset < n.Size {
		old, err := fs.extentsFrom(ctx, ino, offset, min(end, n.Size))
		if err != nil {
			return err
		}
		n.addUsed(fs.replaceExtents(&b, ino, old, cutExtents(old, []byteRange{{offset, end}})))
	}
	n.Size = size
	fs.touchModified(n)
	n.Mode = dropSetID(cred, n)
	fs.putInode(&b, n)
	return fs.commitLazy(ctx, cred, &b)
}

// Allocate makes sure that a file reaches offset+length. Space is not
// reserved: the object store has no limit to reserve against.
func (fs *FS) Allocate(ctx context.Context, cred Cred, ino, offset, length uint64) error {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return err
	}
	if fs.readOnly(cred) {
		return ErrReadOnly
	}
	if length == 0 {
		return ErrInvalid
	}
	if offset > MaxFileSize || length > MaxFileSize-offset {
		return ErrFileTooBig
	}
	end := offset + length

	buf := fs.lockBuffer(ino, false)
	if buf != nil {
		defer fs.unlockBuffer(ino, buf)
	}
	defer fs.lock(ino)()
	n, err := fs.getInode(ctx, ino)
	if err != nil {
		return err
	}
	if err := checkFileInode(cred, n, AccessWrite); err != nil {
		return err
	}
	grows := end > n.Size
	// More than the file system says it has free, or than the owners
	// of the file may still have, cannot be promised, though nothing
	// is reserved for less either.
	if grows {
		if err := fs.mayHold(ctx, n.UID, n.GID, end-n.Size); err != nil {
			return err
		}
	}
	if grows && buf != nil {
		buf.mu.Lock()
		// The buffered writes may reach as far already; their flush
		// then sets the size.
		grows = end > chunksEnd(buf.dirty)
		if grows {
			buf.mtime = false
		}
		buf.mu.Unlock()
	}
	// Like a write, it takes the set-ID bits from a file, also when the
	// file is as long already.
	mode := dropSetID(cred, n)
	if !grows && mode == n.Mode {
		return nil
	}
	n.Mode = mode
	if grows {
		n.Size = end
		fs.touchModified(n)
	} else {
		fs.touch(n)
	}
	var b metastore.Batch
	fs.putInode(&b, n)
	return fs.commitLazy(ctx, cred, &b)
}

// dropSetID returns the mode of a file without the set-ID bits that a
// change of its content by this user takes away: none for root; for others
// the set-user-ID bit, and the set-group-ID bit if the file is executable
// for its group or the user is not in that group.
func dropSetID(cred Cred, n *inode) uint32 {
	if cred.isRoot() {
		return n.Mode
	}
	mode := n.Mode &^ ModeSetUID
	if mode&0o010 != 0 || !cred.inGroup(n.GID) {
		mode &^= ModeSetGID
	}
	return mode
}

// seekWindow is how much of a file Seek asks the extents of at a time
// while it follows data to its end.
const seekWindow = 64 << 20

// Seek returns the next position at or after offset where a file has data,
// or with hole where it has none; the end of the file is a hole. It also
// says whether that position is the end of the file. It returns ErrNoData
// when offset is at or beyond the end, or when no data follows it.
func (fs *FS) Seek(ctx context.Context, cred Cred, ino, offset uint64, hole bool) (uint64, bool, error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return 0, false, err
	}
	for {
		// The buffered writes first, then the extents, as in Read.
		truncations := fs.truncations.Load()
		var buffered []Range
		fs.bufMu.Lock()
		b := fs.bufs[ino]
		fs.bufMu.Unlock()
		if b != nil {
			b.mu.Lock()
			for _, chunks := range [2][]chunk{b.flushing, b.dirty} {
				for _, c := range chunks {
					buffered = append(buffered, Range{c.off, c.end()})
				}
			}
			b.mu.Unlock()
			buffered = mergeRanges(buffered)
		}
		pos, eof, truncated, err := fs.seek(ctx, cred, ino, offset, hole, buffered, truncations)
		if err != nil || !truncated {
			return pos, eof, err
		}
	}
}

func (fs *FS) seek(ctx context.Context, cred Cred, ino, offset uint64, hole bool, buffered []Range, truncations uint64) (pos uint64, eof, truncated bool, err error) {
	defer fs.rlock(ino)()
	if fs.truncations.Load() != truncations {
		return 0, false, true, nil
	}
	n, err := fs.getInode(ctx, ino)
	if err != nil {
		return 0, false, false, err
	}
	if err := checkFileInode(cred, n, AccessRead); err != nil {
		return 0, false, false, err
	}
	size := n.Size
	if len(buffered) > 0 {
		size = max(size, buffered[len(buffered)-1].End)
	}
	if offset >= size {
		return 0, false, false, ErrNoData
	}

	if !hole {
		found := false
		if offset < n.Size {
			e, err := fs.nextExtent(ctx, ino, offset)
			if err != nil {
				return 0, false, false, err
			}
			if e != nil && e.Offset < n.Size {
				pos, found = max(e.Offset, offset), true
			}
		}
		for _, r := range buffered {
			if r.End > offset {
				if at := max(r.Start, offset); !found || at < pos {
					pos, found = at, true
				}
				break
			}
		}
		if !found {
			return 0, false, false, ErrNoData
		}
		return pos, false, false, nil
	}

	pos = offset
	for pos < size {
		at := pos
		if pos < n.Size {
			extents, err := fs.extentsFrom(ctx, ino, pos, min(pos+seekWindow, n.Size))
			if err != nil {
				return 0, false, false, err
			}
			for _, e := range extents {
				if e.Offset > pos {
					break
				}
				pos = max(pos, min(e.end(), n.Size))
			}
		}
		for _, r := range buffered {
			if r.Start <= pos && pos < r.End {
				pos = r.End
			}
		}
		if pos == at {
			break
		}
	}
	pos = min(pos, size)
	return pos, pos == size, false, nil
}

// nextExtent returns the first extent of a file that ends after offset, or
// nil.
func (fs *FS) nextExtent(ctx context.Context, ino, offset uint64) (*extent, error) {
	var from uint64
	if offset >= MaxExtentSize {
		from = offset - MaxExtentSize + 1
	}
	var next *extent
	err := fs.scanPaged(ctx, extentPrefix(ino), extentKey(ino, from), extentScanPage, func(kv metastore.KV) (bool, error) {
		at, ok := parseExtentKey(kv.Key)
		if !ok {
			return false, fmt.Errorf("%w: extent key", ErrCorrupt)
		}
		e, err := decodeExtent(at, kv.Value)
		if err != nil {
			return false, err
		}
		if e.end() > offset {
			next = e
			return false, nil
		}
		return true, nil
	})
	return next, err
}
