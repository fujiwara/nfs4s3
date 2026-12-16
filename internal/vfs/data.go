package vfs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/segment"
)

// chunk is a run of buffered bytes of a file. Its data is never modified in
// place, so a reader may keep using a chunk it copied out of a buffer.
type chunk struct {
	off  uint64
	data []byte
}

func (c chunk) end() uint64 { return c.off + uint64(len(c.data)) }

func chunksBytes(chunks []chunk) int64 {
	var n int64
	for _, c := range chunks {
		n += int64(len(c.data))
	}
	return n
}

func chunksEnd(chunks []chunk) uint64 {
	if len(chunks) == 0 {
		return 0
	}
	return chunks[len(chunks)-1].end()
}

// writeChunks returns the sorted, non-overlapping chunks with data written
// at off. The caller must not use data afterwards.
func writeChunks(chunks []chunk, off uint64, data []byte) []chunk {
	end := off + uint64(len(data))
	out := make([]chunk, 0, len(chunks)+2)
	placed := false
	place := func() {
		if placed {
			return
		}
		placed = true
		// Grow the previous chunk when the write continues it, so that
		// sequential writes become few large extents.
		if n := len(out); n > 0 && out[n-1].end() == off && len(out[n-1].data)+len(data) <= MaxExtentSize {
			out[n-1].data = append(out[n-1].data, data...)
			return
		}
		out = append(out, chunk{off, data})
	}
	for _, c := range chunks {
		switch {
		case c.end() <= off:
			out = append(out, c)
		case c.off >= end:
			place()
			out = append(out, c)
		default:
			if c.off < off {
				// Cap the head so that growing it cannot write
				// into bytes its tail still uses.
				n := off - c.off
				out = append(out, chunk{c.off, c.data[:n:n]})
			}
			place()
			if c.end() > end {
				out = append(out, chunk{end, c.data[end-c.off:]})
			}
		}
	}
	place()
	return out
}

// truncateChunks drops the buffered bytes from size on.
func truncateChunks(chunks []chunk, size uint64) []chunk {
	out := chunks[:0:0]
	for _, c := range chunks {
		switch {
		case c.end() <= size:
			out = append(out, c)
		case c.off < size:
			n := size - c.off
			out = append(out, chunk{c.off, c.data[:n:n]})
		}
	}
	return out
}

// fileBuf holds the writes to one file that have not been persisted.
type fileBuf struct {
	// flushMu serializes the flushes and truncations of the file. It is
	// taken before the lock of the inode.
	flushMu sync.Mutex

	mu       sync.Mutex
	dirty    []chunk // written since the last flush started
	flushing []chunk // being flushed; dirty lies on top of it

	// What the buffered writes do to the attributes of the file once
	// they are flushed.
	wtime    int64  // time of the latest write
	mtime    bool   // the modification time becomes wtime
	change   uint64 // change attribute of the latest write
	killPriv bool   // a write by an unprivileged user clears set-ID bits
}

// pendingAttr is what a flush applies to the inode besides the data.
type pendingAttr struct {
	wtime    int64
	mtime    bool
	change   uint64
	killPriv bool
}

// lockBuffer returns the buffer of a file with flushMu held, or nil when
// there is none and create is false. Release it with unlockBuffer.
func (fs *FS) lockBuffer(ino uint64, create bool) *fileBuf {
	for {
		fs.bufMu.Lock()
		b := fs.bufs[ino]
		if b == nil {
			if !create {
				fs.bufMu.Unlock()
				return nil
			}
			b = &fileBuf{}
			fs.bufs[ino] = b
		}
		fs.bufMu.Unlock()

		b.flushMu.Lock()
		fs.bufMu.Lock()
		current := fs.bufs[ino] == b
		fs.bufMu.Unlock()
		if current {
			return b
		}
		// The buffer was emptied and forgotten while we waited.
		b.flushMu.Unlock()
	}
}

// unlockBuffer releases a buffer and forgets it when it is empty.
func (fs *FS) unlockBuffer(ino uint64, b *fileBuf) {
	fs.bufMu.Lock()
	b.mu.Lock()
	if len(b.dirty) == 0 && len(b.flushing) == 0 && fs.bufs[ino] == b {
		delete(fs.bufs, ino)
	}
	b.mu.Unlock()
	fs.bufMu.Unlock()
	b.flushMu.Unlock()
}

// truncateBuffer drops the buffered writes of a file from size on. The
// caller holds the buffer.
func (fs *FS) truncateBuffer(b *fileBuf, size uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	before := chunksBytes(b.dirty)
	b.dirty = truncateChunks(b.dirty, size)
	fs.buffered.Add(chunksBytes(b.dirty) - before)
}

// visibleAttr returns the attributes of an inode as clients must see them:
// with the writes that are still buffered applied.
func (fs *FS) visibleAttr(n *inode) Attr {
	attr := n.attr()
	if n.Type != TypeRegular {
		return attr
	}
	fs.bufMu.Lock()
	b := fs.bufs[n.Ino]
	fs.bufMu.Unlock()
	if b == nil {
		return attr
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.dirty) == 0 && len(b.flushing) == 0 {
		return attr
	}
	attr.Size = max(attr.Size, chunksEnd(b.dirty), chunksEnd(b.flushing))
	attr.Change = max(attr.Change, b.change)
	if b.wtime > n.Ctime {
		attr.Ctime = time.Unix(0, b.wtime)
	}
	if b.mtime {
		attr.Mtime = time.Unix(0, b.wtime)
	}
	if b.killPriv {
		attr.Mode = clearSetID(attr.Mode)
	}
	return attr
}

// Write writes data to a file at an offset. With sync false the data is only
// buffered, as for an UNSTABLE write: it is persisted by Commit, by a later
// flush, or lost in a crash. With sync true it is persisted before Write
// returns.
func (fs *FS) Write(ctx context.Context, cred Cred, ino, offset uint64, data []byte, sync bool) error {
	cred = fs.squash(cred)
	if len(data) == 0 {
		return nil
	}
	if offset > MaxFileSize || uint64(len(data)) > MaxFileSize-offset {
		return ErrFileTooBig
	}
	if err := fs.checkFile(ctx, cred, ino, AccessWrite); err != nil {
		return err
	}

	fs.bufMu.Lock()
	b := fs.bufs[ino]
	if b == nil {
		b = &fileBuf{}
		fs.bufs[ino] = b
	}
	// Take the buffer's lock before letting go of the map's, so that the
	// buffer cannot be forgotten as empty in between.
	b.mu.Lock()
	fs.bufMu.Unlock()
	before := chunksBytes(b.dirty)
	b.dirty = writeChunks(b.dirty, offset, slices.Clone(data))
	fs.buffered.Add(chunksBytes(b.dirty) - before)
	b.wtime = fs.now()
	b.mtime = true
	b.change = fs.nextChange()
	b.killPriv = b.killPriv || !cred.isRoot()
	b.mu.Unlock()

	if sync || fs.buffered.Load() > fs.opts.BufferLimit {
		return fs.Commit(ctx, ino)
	}
	return nil
}

// checkFile checks that an inode is a regular file the credentials may read
// or write. The owner always may, as on other NFS servers: a client checks
// permissions when it opens a file, not on every read and write.
func (fs *FS) checkFile(ctx context.Context, cred Cred, ino uint64, mask uint32) error {
	defer fs.rlock(ino)()
	n, err := fs.getInode(ctx, ino)
	if err != nil {
		return err
	}
	return checkFileInode(cred, n, mask)
}

func checkFileInode(cred Cred, n *inode, mask uint32) error {
	switch n.Type {
	case TypeRegular:
	case TypeDirectory:
		return ErrIsDir
	default:
		return ErrInvalid
	}
	if cred.UID == n.UID {
		return nil
	}
	return checkAccess(cred, n, mask)
}

// Read reads up to size bytes of a file from an offset. It returns fewer
// bytes at the end of the file, and whether the end was reached.
func (fs *FS) Read(ctx context.Context, cred Cred, ino, offset uint64, size int) ([]byte, bool, error) {
	cred = fs.squash(cred)
	if size < 0 || offset > MaxFileSize {
		return nil, false, ErrInvalid
	}
	end := offset + min(uint64(size), MaxFileSize-offset)

	var (
		buffered [2][]chunk
		n        *inode
		extents  []*extent
	)
	for {
		// Copy the buffered writes before reading the extents. A
		// flush that completes in between then leaves the data in
		// both, not in neither.
		truncations := fs.truncations.Load()
		buffered = [2][]chunk{}
		fs.bufMu.Lock()
		b := fs.bufs[ino]
		fs.bufMu.Unlock()
		if b != nil {
			b.mu.Lock()
			buffered = [2][]chunk{slices.Clone(b.flushing), slices.Clone(b.dirty)}
			b.mu.Unlock()
		}

		var err error
		var truncated bool
		n, extents, err = func() (*inode, []*extent, error) {
			defer fs.rlock(ino)()
			// A truncation in between would leave buffered data
			// from before it over extents from after it. Sizes
			// change under the lock of the inode, so from here on
			// the count stands still for this file.
			if truncated = fs.truncations.Load() != truncations; truncated {
				return nil, nil, nil
			}
			n, err := fs.getInode(ctx, ino)
			if err != nil {
				return nil, nil, err
			}
			if err := checkFileInode(cred, n, AccessRead); err != nil {
				return nil, nil, err
			}
			if offset >= n.Size {
				return n, nil, nil
			}
			extents, err := fs.extentsFrom(ctx, ino, offset, min(end, n.Size))
			return n, extents, err
		}()
		if err != nil {
			return nil, false, err
		}
		if !truncated {
			break
		}
	}

	fileSize := max(n.Size, chunksEnd(buffered[0]), chunksEnd(buffered[1]))
	if offset >= fileSize {
		return nil, true, nil
	}
	end = min(end, fileSize)
	// Ranges that nothing covers are holes and read as zeros.
	out := make([]byte, end-offset)
	for _, e := range extents {
		if e.Offset >= n.Size {
			break
		}
		from, to := max(e.Offset, offset), min(e.end(), end, n.Size)
		if from >= to {
			continue
		}
		data, err := fs.readExtent(ctx, e, from, to)
		if err != nil {
			return nil, false, err
		}
		copy(out[from-offset:], data)
	}
	for _, chunks := range buffered {
		for _, c := range chunks {
			from, to := max(c.off, offset), min(c.end(), end)
			if from < to {
				copy(out[from-offset:], c.data[from-c.off:to-c.off])
			}
		}
	}
	return out, end >= fileSize, nil
}

// readExtent returns the bytes [from, to) of the file out of an extent that
// covers them.
func (fs *FS) readExtent(ctx context.Context, e *extent, from, to uint64) ([]byte, error) {
	if e.inline() {
		return e.Inline[from-e.Offset : to-e.Offset], nil
	}
	key := segment.Key(fs.opts.FSID, e.Segment)
	skip := uint64(e.Skip) + from - e.Offset
	length := to - from
	if skip == 0 && length == uint64(e.RecordLength) {
		// The whole record: its checksum can be verified.
		return segment.ReadRecord(ctx, fs.objs, key, segment.RecordRef{
			SegmentOffset: e.RecordOffset,
			Length:        e.RecordLength,
			Checksum:      e.RecordChecksum,
		})
	}
	return segment.ReadRange(ctx, fs.objs, key, e.RecordOffset+skip, length)
}

// Commit persists the buffered writes of a file.
func (fs *FS) Commit(ctx context.Context, ino uint64) error {
	b := fs.lockBuffer(ino, false)
	if b == nil {
		return nil
	}
	defer fs.unlockBuffer(ino, b)

	b.mu.Lock()
	if len(b.dirty) == 0 {
		b.mu.Unlock()
		return nil
	}
	b.flushing, b.dirty = b.dirty, nil
	chunks := b.flushing
	pending := pendingAttr{wtime: b.wtime, mtime: b.mtime, change: b.change, killPriv: b.killPriv}
	b.mu.Unlock()

	done, err := fs.flush(ctx, ino, chunks, pending)
	b.mu.Lock()
	defer b.mu.Unlock()
	if done {
		fs.buffered.Add(-chunksBytes(b.flushing))
		b.flushing = nil
		if len(b.dirty) == 0 {
			// Nothing was written meanwhile, so the inode now
			// holds all that the buffer said about it.
			b.mtime, b.killPriv = false, false
		}
		return err
	}
	// Put the chunks back below what has been written meanwhile.
	before := chunksBytes(b.flushing) + chunksBytes(b.dirty)
	merged := b.flushing
	for _, c := range b.dirty {
		merged = writeChunks(merged, c.off, c.data)
	}
	b.dirty, b.flushing = merged, nil
	fs.buffered.Add(chunksBytes(merged) - before)
	return err
}

// flush persists chunks of a file: it uploads the data as segments, then
// commits the extents that point to them together with the new size and
// times of the inode. It reports whether the chunks are dealt with; if not,
// they must stay buffered.
func (fs *FS) flush(ctx context.Context, ino uint64, chunks []chunk, pending pendingAttr) (done bool, err error) {
	var (
		added    []*extent
		cuts     []byteRange
		writers  []*segment.Writer
		segBytes = make(map[segment.ID]uint64)
	)
	for _, c := range chunks {
		for pos := 0; pos < len(c.data); {
			data := c.data[pos:min(pos+MaxExtentSize, len(c.data))]
			off := c.off + uint64(pos)
			pos += len(data)
			cuts = append(cuts, byteRange{off, off + uint64(len(data))})
			if len(data) <= fs.opts.InlineThreshold {
				added = append(added, &extent{Offset: off, Length: uint32(len(data)), Inline: data})
				continue
			}
			if len(writers) == 0 || writers[len(writers)-1].Size() >= fs.opts.SegmentTargetSize {
				w, err := segment.NewWriter(fs.opts.FSID)
				if err != nil {
					return false, err
				}
				writers = append(writers, w)
			}
			w := writers[len(writers)-1]
			ref, err := w.Append(ino, off, data)
			if err != nil {
				return false, err
			}
			segBytes[w.ID()] += uint64(ref.Length)
			added = append(added, &extent{
				Offset:         off,
				Length:         ref.Length,
				Segment:        w.ID(),
				RecordOffset:   ref.SegmentOffset,
				RecordLength:   ref.Length,
				RecordChecksum: ref.Checksum,
			})
		}
	}
	// The data must be in the object store before any metadata refers to
	// it. A segment that ends up unreferenced is left for the GC.
	for _, w := range writers {
		if _, err := w.Upload(ctx, fs.objs); err != nil {
			return false, err
		}
	}

	defer fs.lock(ino)()
	n, err := fs.getInode(ctx, ino)
	if errors.Is(err, ErrStale) {
		// The file was removed; its buffered writes go with it.
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if n.Type != TypeRegular {
		return true, fmt.Errorf("%w: buffered writes for inode %d, which is not a regular file", ErrCorrupt, ino)
	}
	lo, hi := cuts[0].Start, cuts[len(cuts)-1].End
	old, err := fs.extentsFrom(ctx, ino, lo, hi)
	if err != nil {
		return false, err
	}
	var b metastore.Batch
	fs.replaceExtents(&b, ino, old, cutExtents(old, cuts), added...)
	now := fs.now()
	for id, total := range segBytes {
		b.Put(segmentKey(id), encodeSegmentInfo(total, now))
	}
	n.Size = max(n.Size, hi)
	// The times and the change attribute are those of the write, which
	// clients have already been shown.
	n.Ctime = max(n.Ctime, pending.wtime)
	if pending.mtime {
		n.Mtime = pending.wtime
	}
	n.Change = max(n.Change+1, pending.change)
	if pending.killPriv {
		n.Mode = clearSetID(n.Mode)
	}
	putInode(&b, n)
	if err := fs.meta.Commit(ctx, &b); err != nil {
		return false, err
	}
	return true, nil
}

// Sync persists the buffered writes of all files.
func (fs *FS) Sync(ctx context.Context) error {
	fs.bufMu.Lock()
	inos := make([]uint64, 0, len(fs.bufs))
	for ino := range fs.bufs {
		inos = append(inos, ino)
	}
	fs.bufMu.Unlock()
	var errs []error
	for _, ino := range inos {
		if err := fs.Commit(ctx, ino); err != nil {
			errs = append(errs, fmt.Errorf("flush inode %d: %w", ino, err))
		}
	}
	return errors.Join(errs...)
}

// flushLoop bounds how long a write stays only in the buffer.
func (fs *FS) flushLoop(ctx context.Context) {
	ticker := time.NewTicker(fs.opts.FlushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if err := fs.Sync(ctx); err != nil && ctx.Err() == nil {
			fs.opts.Logger.Error("background flush failed", "error", err)
		}
	}
}
