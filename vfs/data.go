package vfs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/segment"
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

// writeChunks writes data at off into the sorted, non-overlapping chunks,
// which it changes in place, and returns them with the bytes they hold more
// than before. The caller must not use data afterwards.
//
// It looks only at the chunks that the write touches: a file that is
// written at random places has tens of thousands of them between two
// flushes, and every write would pay for all.
func writeChunks(chunks []chunk, off uint64, data []byte) ([]chunk, int64) {
	end := off + uint64(len(data))
	// The chunks from..to are those that the write overlaps.
	from := sort.Search(len(chunks), func(i int) bool { return chunks[i].end() > off })
	to := from + sort.Search(len(chunks)-from, func(i int) bool { return chunks[from+i].off >= end })
	added := int64(len(data))
	var (
		put     [3]chunk
		n       int
		tail    chunk
		hasTail bool
	)
	for _, c := range chunks[from:to] {
		added -= int64(len(c.data))
		if c.off < off {
			// Cap the head so that growing it cannot write into
			// bytes its tail still uses.
			h := off - c.off
			put[n] = chunk{c.off, c.data[:h:h]}
			n++
			added += int64(h)
		}
		if c.end() > end {
			tail, hasTail = chunk{end, c.data[end-c.off:]}, true
			added += int64(len(tail.data))
		}
	}
	// Grow the chunk before when the write continues it, so that
	// sequential writes become few large extents.
	var before *chunk
	switch {
	case n > 0:
		before = &put[n-1]
	case from > 0:
		before = &chunks[from-1]
	}
	if before != nil && before.end() == off && len(before.data)+len(data) <= MaxExtentSize {
		before.data = append(before.data, data...)
	} else {
		put[n] = chunk{off, data}
		n++
	}
	if hasTail {
		put[n] = tail
		n++
	}
	return slices.Replace(chunks, from, to, put[:n]...), added
}

// overlappingChunks returns the part of sorted chunks that has bytes in
// [off, end): a part of the slice, not a copy.
func overlappingChunks(chunks []chunk, off, end uint64) []chunk {
	from := sort.Search(len(chunks), func(i int) bool { return chunks[i].end() > off })
	to := from + sort.Search(len(chunks)-from, func(i int) bool { return chunks[from+i].off >= end })
	return chunks[from:to]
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
	// The bytes that dirty and flushing hold, kept beside them so that
	// nobody has to add them up.
	dirtyBytes, flushingBytes int64

	// For the quotas: whose the file was when the first of the writes
	// was buffered, and how much dirty and flushing may add to what
	// the file holds, which is reserved for its owners until the flush
	// has stored it and it is counted. Never less than they do add:
	// what a write newly buffers, as far as the file has room for more
	// below its end, less what the file has there already.
	counted                 bool
	uid, gid                uint32
	dirtyGrow, flushingGrow int64
	// grant is what is reserved beyond that, for the writes to come.
	// It is given back when nothing is buffered any more, and taken
	// back when another change needs it.
	grant atomic.Int64

	// What the buffered writes do to the attributes of the file once
	// they are flushed.
	wtime    int64  // time of the latest write
	mtime    bool   // the modification time becomes wtime
	ctime    int64  // the change time that a front end gave for the writes; 0: that of wtime
	change   uint64 // change attribute of the latest write
	killPriv bool   // a write by an unprivileged user clears set-ID bits
	// early says that one of the writes was acknowledged as stored
	// before it is (AsyncAll): nobody waits for the flush.
	early bool
}

// SetWriteTime makes t the time of the writes of a file that are buffered:
// the flush that stores them stores it as the modification time, in the
// same commit, and ctime, if given, as the change time. It reports whether
// there are such writes; without them nothing is changed, and the times are
// set as any other attribute is.
//
// It is for a front end whose kernel keeps the times of a write itself and
// sends them apart from the data. They are then no safer than the data they
// belong to, and need no commit of their own.
func (fs *FS) SetWriteTime(ino uint64, t time.Time, ctime *time.Time) bool {
	fs.bufMu.Lock()
	b := fs.bufs[ino]
	if b == nil {
		fs.bufMu.Unlock()
		return false
	}
	b.mu.Lock()
	fs.bufMu.Unlock()
	defer b.mu.Unlock()
	// What is being flushed has taken its time with it.
	if len(b.dirty) == 0 {
		return false
	}
	b.wtime = t.UnixNano()
	b.mtime = true
	if ctime != nil {
		b.ctime = ctime.UnixNano()
	}
	return true
}

// setBufferedChangeTime replaces a change time that a front end gave for
// the buffered writes of a file by a later one, so that their flush does
// not put the earlier one back.
func (fs *FS) setBufferedChangeTime(ino uint64, ctime int64) {
	fs.bufMu.Lock()
	b := fs.bufs[ino]
	if b == nil {
		fs.bufMu.Unlock()
		return
	}
	b.mu.Lock()
	fs.bufMu.Unlock()
	if b.ctime != 0 {
		b.ctime = ctime
	}
	b.mu.Unlock()
}

// pendingAttr is what a flush applies to the inode besides the data.
type pendingAttr struct {
	wtime    int64
	mtime    bool
	ctime    int64
	change   uint64
	killPriv bool
	early    bool
}

// lockBuffer returns the buffer of a file with flushMu held, or nil when
// there is none and create is false. Release it with unlockBuffer.
func (fs *FS) lockBuffer(ino uint64, create bool) *fileBuf {
	if fs.opts.ObserveWait != nil {
		defer fs.observeWait("file_flush", time.Now())
	}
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
	if len(b.dirty) == 0 && len(b.flushing) == 0 {
		// The next write finds out again whose the file is.
		fs.releaseGrant(b)
		b.counted = false
	}
	if len(b.dirty) == 0 && len(b.flushing) == 0 && fs.bufs[ino] == b {
		delete(fs.bufs, ino)
	}
	b.mu.Unlock()
	fs.bufMu.Unlock()
	b.flushMu.Unlock()
}

// setDirty replaces the chunks written since the last flush started, which
// hold the given number of bytes. The caller holds the lock of the buffer.
func (fs *FS) setDirty(b *fileBuf, chunks []chunk, bytes int64) {
	fs.buffered.Add(bytes - b.dirtyBytes)
	b.dirty, b.dirtyBytes = chunks, bytes
	if b.dirtyGrow > bytes {
		// Buffered writes were dropped: they add no more than they
		// hold.
		fs.unreserve(b.uid, b.gid, b.dirtyGrow-bytes)
		b.dirtyGrow = bytes
	}
}

// newBytes is how many bytes the chunks would hold more with a write of
// off to end: what writeChunks returns, without the write.
func newBytes(chunks []chunk, off, end uint64) int64 {
	from := sort.Search(len(chunks), func(i int) bool { return chunks[i].end() > off })
	added := int64(end - off)
	for _, c := range chunks[from:] {
		if c.off >= end {
			break
		}
		added -= int64(min(c.end(), end) - max(c.off, off))
	}
	return added
}

// truncateBuffer drops the buffered writes of a file from size on. The
// caller holds the buffer.
func (fs *FS) truncateBuffer(b *fileBuf, size uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	chunks := truncateChunks(b.dirty, size)
	fs.setDirty(b, chunks, chunksBytes(chunks))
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
	// What is buffered may replace what is stored, so this can count
	// bytes twice until the flush; never more than the file is long.
	attr.Used = min(attr.Size, attr.Used+uint64(b.dirtyBytes+b.flushingBytes))
	attr.Change = max(attr.Change, b.change)
	if b.ctime != 0 {
		attr.Ctime = time.Unix(0, b.ctime)
	} else if b.wtime > n.Ctime {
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

// BufferRoom returns a channel that is closed the next time buffered writes
// have been persisted. A caller that got ErrBusy waits for it instead of
// trying again by the clock; it takes the channel before it tries, so that
// room made in between is not missed.
func (fs *FS) BufferRoom() <-chan struct{} { return fs.room.wait() }

// broadcast wakes whoever waits for something that happens again and again.
type broadcast struct {
	mu sync.Mutex
	ch chan struct{}
}

func (b *broadcast) wait() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ch == nil {
		b.ch = make(chan struct{})
	}
	return b.ch
}

func (b *broadcast) signal() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ch != nil {
		close(b.ch)
		b.ch = nil
	}
}

// Write writes data to a file at an offset. With sync false the data is only
// buffered, as for an UNSTABLE write: it is persisted by Commit, by a later
// flush, or lost in a crash. With sync true it is persisted before Write
// returns.
func (fs *FS) Write(ctx context.Context, cred Cred, ino, offset uint64, data []byte, sync bool) error {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, len(data)); err != nil {
		return err
	}
	if fs.readOnly(cred) {
		return ErrReadOnly
	}
	if len(data) == 0 {
		return nil
	}
	if offset > MaxFileSize || uint64(len(data)) > MaxFileSize-offset {
		return ErrFileTooBig
	}
	// Without the lock of the inode, as in checkFile.
	n, err := fs.getInode(ctx, ino)
	if err != nil {
		return err
	}
	if err := checkFileInode(cred, n, AccessWrite); err != nil {
		return err
	}
	early := fs.asyncOf(cred) == AsyncAll
	if early {
		sync = false
	}
	if !sync && fs.buffered.Load() >= fs.opts.BufferLimit {
		// The object store takes the data more slowly than clients
		// send it. Clients keep what they wrote until it is committed,
		// so they can wait and send it again.
		fs.wakeFlush()
		fs.refusedWrites.Add(1)
		return ErrBusy
	}

	// The copy is made before the locks: the writers of a file wait for
	// each other there.
	data = slices.Clone(data)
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
	if fs.quota.enabled {
		// What the write adds to what the file holds is refused here,
		// where the client can still be told, and reserved until the
		// flush has stored it.
		if !b.counted {
			b.counted, b.uid, b.gid = true, n.UID, n.GID
		}
		// The file holds no more than its length, of which it has
		// some already and some is reserved.
		writeEnd := offset + uint64(len(data))
		end := max(writeEnd, n.Size, chunksEnd(b.dirty), chunksEnd(b.flushing))
		room := int64(end) - int64(n.Used) - b.dirtyGrow - b.flushingGrow
		grow := max(min(newBytes(b.dirty, offset, writeEnd), room), 0)
		if grow > 0 && offset < n.Size && n.Used < n.Size {
			// A file with holes: the write may be over what the file
			// has, which only its extents tell. They are read where
			// the answer matters.
			limited, err := fs.limitedBytes(ctx, b.uid, b.gid)
			if err == nil && limited {
				var stored int64
				stored, err = fs.storedIn(ctx, ino, offset, min(writeEnd, n.Size))
				grow = min(grow, int64(len(data))-stored)
			}
			if err != nil {
				b.mu.Unlock()
				return err
			}
		}
		if err := fs.reserveWrite(ctx, b, grow); err != nil {
			b.mu.Unlock()
			return err
		}
		b.dirtyGrow += grow
	}
	chunks, added := writeChunks(b.dirty, offset, data)
	fs.setDirty(b, chunks, b.dirtyBytes+added)
	b.wtime = fs.now()
	b.mtime = true
	// A change time that was given was that of the writes before.
	b.ctime = 0
	b.change = fs.nextChange()
	b.killPriv = b.killPriv || !cred.isRoot()
	b.early = b.early || early
	b.mu.Unlock()

	if sync {
		return fs.commit(ctx, ino)
	}
	if fs.buffered.Load() > fs.opts.BufferLimit/2 {
		fs.wakeFlush()
	}
	return nil
}

// wakeFlush starts a background flush of all buffers, unless one is due
// already.
func (fs *FS) wakeFlush() {
	select {
	case fs.flushNow <- struct{}{}:
	default:
	}
}

// checkFile checks that an inode is a regular file the credentials may read
// or write. The owner always may, as on other NFS servers: a client checks
// permissions when it opens a file, not on every read and write.
func (fs *FS) checkFile(ctx context.Context, cred Cred, ino uint64, mask uint32) error {
	// Without the lock of the inode: a flush holds it while it commits,
	// which takes a quarter of a second for a file that was written at
	// tens of thousands of places, and every write of the file would
	// wait for it. The inode is read in one piece. One that a change
	// under way has written already is the one that a check a moment
	// later would have found; nothing is stored by a check.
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
	if n.governs == nil && cred.UID == n.UID {
		return nil
	}
	// A client reads a program to run it, and the server cannot tell
	// that from another read: whoever may execute a file may read it.
	if mask == AccessRead && permits(cred, n, AccessExecute) != 0 {
		return nil
	}
	return checkAccess(cred, n, mask)
}

// Read reads up to size bytes of a file from an offset. It returns fewer
// bytes at the end of the file, and whether the end was reached.
func (fs *FS) Read(ctx context.Context, cred Cred, ino, offset uint64, size int) ([]byte, bool, error) {
	data, eof, err := fs.read(ctx, cred, ino, offset, size, nil)
	fs.paid(ctx, fs.squash(cred), len(data), 0)
	return data, eof, err
}

// read is Read. With covered it also says which ranges of the file hold
// data, in order: the rest of what it returns is holes.
func (fs *FS) read(ctx context.Context, cred Cred, ino, offset uint64, size int, covered *[]Range) ([]byte, bool, error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, 0, notDrawn); err != nil {
		return nil, false, err
	}
	if size < 0 || offset > MaxFileSize {
		return nil, false, ErrInvalid
	}
	end := offset + min(uint64(size), MaxFileSize-offset)

attempts:
	for attempt := 0; ; attempt++ {
		var (
			buffered [2][]chunk
			// bufferedEnd is where the buffered writes end.
			bufferedEnd uint64
			n           *inode
			extents     []*extent
		)
		for {
			// Copy the buffered writes before reading the extents. A
			// flush that completes in between then leaves the data in
			// both, not in neither.
			truncations := fs.truncations.Load()
			buffered, bufferedEnd = [2][]chunk{}, 0
			fs.bufMu.Lock()
			b := fs.bufs[ino]
			fs.bufMu.Unlock()
			if b != nil {
				// Those that the read touches: a file that is
				// written at random has tens of thousands.
				b.mu.Lock()
				buffered = [2][]chunk{slices.Clone(overlappingChunks(b.flushing, offset, end)), slices.Clone(overlappingChunks(b.dirty, offset, end))}
				bufferedEnd = max(chunksEnd(b.flushing), chunksEnd(b.dirty))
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

		fileSize := max(n.Size, bufferedEnd)
		if offset >= fileSize {
			return nil, true, nil
		}
		end := min(end, fileSize)
		// Ranges that nothing covers are holes and read as zeros.
		out := make([]byte, end-offset)
		var ranges []Range
		for _, e := range extents {
			if e.Offset >= n.Size {
				break
			}
			from, to := max(e.Offset, offset), min(e.end(), end, n.Size)
			if from >= to {
				continue
			}
			data, err := fs.readExtent(ctx, e, from, to)
			if errors.Is(err, objstore.ErrNotFound) && attempt < readRetries {
				// The extents were read under the lock, the data is
				// not. In between, the GC may have moved the data
				// and deleted the segment, though it waits a grace
				// time to make that rare. The extents say where the
				// data is now.
				continue attempts
			}
			if err != nil {
				return nil, false, err
			}
			copy(out[from-offset:], data)
			ranges = append(ranges, Range{from, to})
		}
		for _, chunks := range buffered {
			for _, c := range chunks {
				from, to := max(c.off, offset), min(c.end(), end)
				if from < to {
					copy(out[from-offset:], c.data[from-c.off:to-c.off])
					ranges = append(ranges, Range{from, to})
				}
			}
		}
		if covered != nil {
			*covered = mergeRanges(ranges)
		}
		fs.noteRead(ino, offset, end, n.Size)
		return out, end >= fileSize, nil
	}
}

// readRetries is how often a read starts over when a segment its extents
// name is gone.
const readRetries = 2

// readExtent returns the bytes [from, to) of the file out of an extent that
// covers them.
func (fs *FS) readExtent(ctx context.Context, e *extent, from, to uint64) ([]byte, error) {
	if e.inline() {
		return e.Inline[from-e.Offset : to-e.Offset], nil
	}
	key := segment.Key(fs.opts.FSID, e.Segment)
	skip := uint64(e.Skip) + from - e.Offset
	length := to - from
	data, err := fs.readSegment(ctx, key, e.RecordOffset+skip, length)
	if err != nil {
		return nil, err
	}
	// Only the checksum of a whole record can be verified.
	if skip == 0 && length == uint64(e.RecordLength) && segment.Checksum(data) != e.RecordChecksum {
		return nil, fmt.Errorf("%w: %s: checksum mismatch of the record at %d", segment.ErrCorrupt, key, e.RecordOffset)
	}
	return data, nil
}

func (fs *FS) readSegment(ctx context.Context, key string, offset, length uint64) (data []byte, err error) {
	if fs.opts.Cache != nil {
		data, err = fs.opts.Cache.ReadAt(ctx, key, int64(offset), int64(length))
	} else {
		data, err = segment.ReadRange(ctx, fs.objs, key, offset, length)
	}
	if err != nil {
		return nil, storeError(err)
	}
	return data, nil
}

// storeError marks a failure of the object store as one that may pass,
// unless it says that data is missing.
func storeError(err error) error {
	if errors.Is(err, objstore.ErrNotFound) || errors.Is(err, segment.ErrCorrupt) || errors.Is(err, context.Canceled) || errors.Is(err, errPackerClosed) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrUnavailable, err)
}

// Commit persists the buffered writes of a file, whoever wrote them, and
// what was changed before it was called. For a caller with AsyncAll it does
// nothing: the background flush persists them.
func (fs *FS) Commit(ctx context.Context, cred Cred, ino uint64) error {
	if fs.asyncOf(cred) == AsyncAll {
		return nil
	}
	return fs.commit(ctx, ino)
}

// commit persists the buffered writes of a file, and with them every change
// that was acknowledged early.
func (fs *FS) commit(ctx context.Context, ino uint64) error {
	return fs.flushFile(ctx, ino, true)
}

// flushFile flushes the buffered writes of a file: what the buffer holds
// when it is called, and what a flush under way has taken. With wait it
// returns when they are in S3, and with them every change that was
// acknowledged early. Without, it may return when the commit of the flush is
// applied: that is for a caller whose own commit comes after it, since the
// commits reach S3 in their order (models/save.qnt).
func (fs *FS) flushFile(ctx context.Context, ino uint64, wait bool) error {
	persisted := func() error {
		if !wait {
			return nil
		}
		return fs.persisted(ctx)
	}
	b := fs.lockBuffer(ino, false)
	if b == nil {
		return persisted()
	}
	defer fs.unlockBuffer(ino, b)

	b.mu.Lock()
	if len(b.dirty) == 0 {
		b.mu.Unlock()
		// The creation of the file may still be on its way.
		return persisted()
	}
	b.flushing, b.dirty = b.dirty, nil
	b.flushingBytes, b.dirtyBytes = b.dirtyBytes, 0
	b.flushingGrow, b.dirtyGrow = b.dirtyGrow, 0
	chunks := b.flushing
	pending := pendingAttr{wtime: b.wtime, mtime: b.mtime, ctime: b.ctime, change: b.change, killPriv: b.killPriv,
		early: b.early || fs.opts.Async == AsyncAll}
	b.mu.Unlock()

	done, err := fs.flush(ctx, ino, chunks, pending, wait)
	b.mu.Lock()
	defer b.mu.Unlock()
	if done {
		fs.buffered.Add(-b.flushingBytes)
		fs.room.signal()
		// Stored, and counted from now on, or discarded.
		fs.unreserve(b.uid, b.gid, b.flushingGrow)
		b.flushingGrow = 0
		b.flushing, b.flushingBytes = nil, 0
		if len(b.dirty) == 0 {
			// Nothing was written meanwhile, so the inode now
			// holds all that the buffer said about it.
			b.mtime, b.killPriv, b.ctime, b.early = false, false, 0, false
		}
		return err
	}
	// Put the chunks back below what has been written meanwhile.
	merged, bytes := b.flushing, b.flushingBytes
	for _, c := range b.dirty {
		var added int64
		merged, added = writeChunks(merged, c.off, c.data)
		bytes += added
	}
	// What the two held together is counted as buffered already.
	b.dirtyBytes += b.flushingBytes
	b.dirtyGrow += b.flushingGrow
	b.flushingGrow = 0
	b.flushing, b.flushingBytes = nil, 0
	fs.setDirty(b, merged, bytes)
	return err
}

// storedInline says whether a piece of a file is stored with the metadata
// instead of in a segment. It is, up to Options.InlineThreshold, where that
// saves someone a wait:
//
//   - at the head of the file, so that a small file is one commit and is
//     read without a request for a segment;
//   - anywhere, when the writer waits for S3: its sync is then one upload
//     and not two.
//
// With AsyncAll no writer waits (early), and small writes all over a large
// file would only fill the metadata: thousands a second, which a start then
// has to restore.
func (fs *FS) storedInline(off uint64, length int, early bool) bool {
	t := fs.opts.InlineThreshold
	if length > t {
		return false
	}
	return off+uint64(length) <= uint64(t) || !early
}

// flush persists chunks of a file: it uploads the data in segments, then
// commits the extents that point to them together with the new size and
// times of the inode. It reports whether the chunks are dealt with; if not,
// they must stay buffered.
func (fs *FS) flush(ctx context.Context, ino uint64, chunks []chunk, pending pendingAttr, wait bool) (done bool, err error) {
	// The GC leaves the segments of this flush alone until it is over.
	defer fs.flights.begin()()
	// A commit that the caller gave up on could still happen, after the
	// flight has ended. So it is not given up on.
	commitCtx := context.WithoutCancel(ctx)
	var (
		inline  []*extent
		cuts    []byteRange
		records []record
	)
	for _, c := range chunks {
		for pos := 0; pos < len(c.data); {
			data := c.data[pos:min(pos+MaxExtentSize, len(c.data))]
			off := c.off + uint64(pos)
			pos += len(data)
			cuts = append(cuts, byteRange{off, off + uint64(len(data))})
			if fs.storedInline(off, len(data), pending.early) {
				inline = append(inline, &extent{Offset: off, Length: uint32(len(data)), Inline: data})
				continue
			}
			records = append(records, record{ino, off, data})
		}
	}
	// The data must be in the object store before any metadata refers to
	// it. A segment that ends up unreferenced is left for the GC.
	stored, err := fs.packer.pack(ctx, records)
	if err != nil {
		return false, storeError(err)
	}
	added := inline
	segTotal := make(map[segment.ID]uint64)
	for i, s := range stored {
		segTotal[s.segment] = s.total
		added = append(added, &extent{
			Offset:         records[i].off,
			Length:         s.ref.Length,
			Segment:        s.segment,
			RecordOffset:   s.ref.SegmentOffset,
			RecordLength:   s.ref.Length,
			RecordChecksum: s.ref.Checksum,
		})
	}

	done, applied, err := fs.commitFlush(ctx, commitCtx, ino, cuts, added, segTotal, pending)
	if applied && wait {
		// The change is in the metadata store and will reach S3 in its
		// turn. Wait for that without the lock of the inode: readers
		// see buffered writes anyway, and writers need not wait for S3
		// behind a flush.
		if err := fs.persisted(commitCtx); err != nil {
			return false, err
		}
	}
	return done, err
}

// commitFlush commits what a flush changes in the metadata, under the lock
// of the inode. When one of the writes was acknowledged early (AsyncAll) it
// returns when the change is applied and says so; the caller waits for S3.
func (fs *FS) commitFlush(ctx, commitCtx context.Context, ino uint64, cuts []byteRange, added []*extent, segTotal map[segment.ID]uint64, pending pendingAttr) (done, applied bool, err error) {
	defer fs.lock(ino)()
	var b metastore.Batch
	now := fs.now()
	// Every flush with data in a segment records the size of the whole
	// segment; they all write the same.
	for id, total := range segTotal {
		b.Put(segmentKey(id), encodeSegmentInfo(total, now))
	}
	n, err := fs.getInode(ctx, ino)
	if errors.Is(err, ErrStale) || err == nil && n.Type != TypeRegular {
		// The file was removed; its buffered writes go with it. What
		// was uploaded for it is unreferenced from the start.
		if err == nil {
			err = fmt.Errorf("%w: buffered writes for inode %d, which is not a regular file", ErrCorrupt, ino)
		} else {
			err = nil
		}
		freeID := segment.NewID()
		for id, bytes := range segmentBytes(added) {
			b.Put(segmentFreeKey(id, freeID), encodeSegmentFree(bytes))
		}
		if pending.early {
			// As the flush of a file that is there: the caller
			// waits for S3 without the lock, which other inodes
			// share.
			if cerr := fs.commitEarly(commitCtx, &b); cerr != nil {
				return false, false, errors.Join(err, cerr)
			}
			return true, true, err
		}
		return true, false, errors.Join(err, fs.meta.Commit(commitCtx, &b))
	}
	if err != nil {
		return false, false, err
	}
	old, err := fs.extentsUnder(ctx, ino, cuts)
	if err != nil {
		return false, false, err
	}
	n.addUsed(fs.replaceExtents(&b, ino, old, cutExtents(old, cuts), added...))
	n.Size = max(n.Size, cuts[len(cuts)-1].End)
	// The times and the change attribute are those of the write, which
	// clients have already been shown.
	if pending.ctime != 0 {
		n.Ctime = pending.ctime
	} else {
		n.Ctime = max(n.Ctime, pending.wtime)
	}
	if pending.mtime {
		n.Mtime = pending.wtime
	}
	n.Change = max(n.Change+1, pending.change)
	if pending.killPriv {
		n.Mode = clearSetID(n.Mode)
	}
	fs.putInode(&b, n)
	if pending.early {
		if err := fs.commitEarly(commitCtx, &b); err != nil {
			return false, false, err
		}
		fs.noteInline(ino, added)
		return true, true, nil
	}
	if err := fs.meta.Commit(commitCtx, &b); err != nil {
		return false, false, err
	}
	fs.noteInline(ino, added)
	return true, false, nil
}

// Sync persists the buffered writes of all files.
func (fs *FS) Sync(ctx context.Context) error {
	fs.bufMu.Lock()
	inos := make([]uint64, 0, len(fs.bufs))
	for ino := range fs.bufs {
		inos = append(inos, ino)
	}
	fs.bufMu.Unlock()
	// Flush the files together, so that their data shares segments and
	// their metadata shares commits.
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		errs  []error
		slots = make(chan struct{}, syncConcurrency)
	)
	for _, ino := range inos {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if err := fs.commit(ctx, ino); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("flush inode %d: %w", ino, err))
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// syncConcurrency is how many files Sync flushes at a time.
const syncConcurrency = 64

// flushLoop bounds how long a write stays only in the buffer, and how much
// the buffers hold.
func (fs *FS) flushLoop(ctx context.Context) {
	var tick <-chan time.Time
	if fs.opts.FlushInterval > 0 {
		ticker := time.NewTicker(fs.opts.FlushInterval)
		defer ticker.Stop()
		tick = ticker.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
		case <-fs.flushNow:
		}
		if err := fs.Sync(ctx); err != nil && ctx.Err() == nil {
			fs.opts.Logger.Error("background flush failed", "error", err)
			// Do not spin while the object store is failing and
			// writers keep asking for room.
			select {
			case <-ctx.Done():
				return
			case <-time.After(flushRetryDelay):
			}
		}
	}
}

const flushRetryDelay = 200 * time.Millisecond
