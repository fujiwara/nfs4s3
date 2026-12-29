package vfs

import (
	"cmp"
	"context"
	"slices"

	"github.com/fujiwara/nfs4s3/segment"
)

const (
	// readAheadSlots bounds the read-aheads that look up extents at a
	// time.
	readAheadSlots = 4

	// readAheadGap is how far behind a piece of a file the next one may
	// lie in a segment and still be asked for with it. What is between
	// them is loaded too, so it is small against a block of the cache.
	readAheadGap = 64 << 10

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
	// What lies close together in a segment is asked for as one range:
	// the cache then asks for several blocks with one request. The pieces
	// of a file are not adjacent there, with the header of a record
	// between two records. And they are not in one segment after the
	// other when the writes did not arrive in order, as those of a client
	// with several connections: what was missing at a flush is in the
	// segment of the next, so the file goes back and forth between two.
	type piece struct {
		offset, length uint64 // in the segment
		start          uint64 // in the file
	}
	var keys []string
	pieces := make(map[string][]piece)
	for _, e := range extents {
		if e.inline() {
			continue
		}
		start, end := max(e.Offset, from), min(e.end(), to)
		if start >= end {
			continue
		}
		key := segment.Key(fs.opts.FSID, e.Segment)
		if _, ok := pieces[key]; !ok {
			keys = append(keys, key)
		}
		pieces[key] = append(pieces[key], piece{e.RecordOffset + uint64(e.Skip) + start - e.Offset, end - start, start})
	}
	// Segments in the order of the file, so that what is read first is
	// asked for first. When the cache takes no more, what it did not take
	// is left to the next read-ahead: reached is where that begins.
	reached, full := to, false
	for _, key := range keys {
		ps := pieces[key]
		slices.SortFunc(ps, func(a, b piece) int { return cmp.Compare(a.offset, b.offset) })
		for len(ps) > 0 {
			n := 1
			for n < len(ps) && ps[n].offset-(ps[n-1].offset+ps[n-1].length) <= readAheadGap {
				n++
			}
			run := ps[:n]
			ps = ps[n:]
			first, last := run[0], run[n-1]
			length := last.offset + last.length - first.offset
			got := uint64(0)
			if !full {
				got = uint64(fs.opts.Cache.Prefetch(key, int64(first.offset), int64(length)))
				full = got < length
			}
			pos := first.offset + got
			for _, p := range run {
				if pos < p.offset+p.length {
					reached = min(reached, p.start+max(pos, p.offset)-p.offset)
				}
			}
		}
	}
	return reached
}
