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
	// Ask again only when half of what was asked for has been read.
	if from >= to || st.ahead > st.next+window/2 {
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
	fs.wg.Go(func() {
		defer func() { <-fs.raSlots }()
		fs.readAhead(fs.bg, ino, from, to)
	})
}

// readAhead has the cache load the segments behind [from, to) of a file.
// It is a hint: errors are left for the read that needs the data.
func (fs *FS) readAhead(ctx context.Context, ino, from, to uint64) {
	extents, err := func() ([]*extent, error) {
		defer fs.rlock(ino)()
		return fs.extentsFrom(ctx, ino, from, to)
	}()
	if err != nil {
		return
	}
	for _, e := range extents {
		if e.inline() {
			continue
		}
		start, end := max(e.Offset, from), min(e.end(), to)
		if start >= end {
			continue
		}
		offset := e.RecordOffset + uint64(e.Skip) + start - e.Offset
		fs.opts.Cache.Prefetch(segment.Key(fs.opts.FSID, e.Segment), int64(offset), int64(end-start))
	}
}
