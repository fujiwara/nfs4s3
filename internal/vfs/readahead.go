package vfs

import (
	"context"

	"github.com/fujiwara/nfs4s3/internal/segment"
)

const (
	// readAheadSlots bounds the read-aheads that look up extents at a
	// time.
	readAheadSlots = 4

	// maxReadStates bounds the files whose reads are tracked.
	maxReadStates = 4096
)

// readState is where the sequential reads of a file have got to.
type readState struct {
	next  uint64 // end of the furthest read
	ahead uint64 // up to where the cache has been asked to load
}

// noteRead looks at a read of [offset, end) and, when the reads of the file
// run forward, has the cache load what comes next.
func (fs *FS) noteRead(ino, offset, end, size uint64) {
	cache, window := fs.opts.Cache, uint64(max(fs.opts.ReadAhead, 0))
	if cache == nil || window == 0 {
		return
	}
	fs.raMu.Lock()
	st := fs.ra[ino]
	if st == nil {
		if len(fs.ra) >= maxReadStates {
			clear(fs.ra)
		}
		fs.ra[ino] = &readState{next: end}
		fs.raMu.Unlock()
		return
	}
	// Clients send the reads of a sequential stream in parallel, so they
	// arrive a little out of order. A read near the furthest one counts
	// as part of the stream.
	if offset > st.next+window || end+window < st.next {
		*st = readState{next: end}
		fs.raMu.Unlock()
		return
	}
	st.next = max(st.next, end)
	from, to := max(st.next, st.ahead), min(st.next+window, size)
	// Ask again when a quarter of the window has been read: what is on
	// its way stays close to a whole window, in requests large enough
	// for the cache to ask for several blocks at once.
	if from >= to || st.ahead > st.next+window*3/4 {
		fs.raMu.Unlock()
		return
	}
	select {
	case fs.raSlots <- struct{}{}:
	default:
		fs.raMu.Unlock()
		return
	}
	st.ahead = to
	fs.raMu.Unlock()
	started := fs.spawn(func() {
		defer func() { <-fs.raSlots }()
		reached := fs.readAhead(fs.bg, ino, from, to)
		if reached >= to {
			return
		}
		// The cache had no room for all of it. Ask for the rest with the
		// next read, instead of leaving it to the reads themselves.
		fs.raMu.Lock()
		if st := fs.ra[ino]; st != nil && st.ahead == to {
			st.ahead = reached
		}
		fs.raMu.Unlock()
	})
	if !started {
		<-fs.raSlots
	}
}

// readAhead has the cache load the segments behind [from, to) of a file,
// and returns up to where it did. It is a hint: errors are left for the
// read that needs the data.
func (fs *FS) readAhead(ctx context.Context, ino, from, to uint64) uint64 {
	extents, err := func() ([]*extent, error) {
		defer fs.rlock(ino)()
		return fs.extentsFrom(ctx, ino, from, to)
	}()
	if err != nil {
		return to
	}
	// What lies one after the other in a segment, as a file written in
	// order does, is asked for as one range.
	var run struct {
		key            string
		offset, length uint64 // in the segment
		start          uint64 // in the file
	}
	flush := func() (reached uint64, ok bool) {
		if run.length == 0 {
			return 0, true
		}
		got := uint64(fs.opts.Cache.Prefetch(run.key, int64(run.offset), int64(run.length)))
		reached, ok = run.start+got, got >= run.length
		run.length = 0
		return reached, ok
	}
	for _, e := range extents {
		if e.inline() {
			continue
		}
		start, end := max(e.Offset, from), min(e.end(), to)
		if start >= end {
			continue
		}
		key := segment.Key(fs.opts.FSID, e.Segment)
		offset := e.RecordOffset + uint64(e.Skip) + start - e.Offset
		if run.length > 0 && run.key == key && run.offset+run.length == offset {
			run.length += end - start
			continue
		}
		if reached, ok := flush(); !ok {
			return reached
		}
		run.key, run.offset, run.length, run.start = key, offset, end-start, start
	}
	if reached, ok := flush(); !ok {
		return reached
	}
	return to
}
