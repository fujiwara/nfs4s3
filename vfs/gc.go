package vfs

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/segment"
)

// GCOptions configure one run of the garbage collection.
type GCOptions struct {
	// Grace is how long a segment that nothing refers to is kept, so
	// that reads that found it referenced can finish.
	Grace time.Duration

	// StrayAge is how old an object that the metadata does not know
	// must be before it is deleted.
	StrayAge time.Duration

	// RepackThreshold is the share of referenced bytes below which a
	// segment is rewritten. Zero or less rewrites none.
	RepackThreshold float64

	// RepackLimit bounds the bytes one run copies into new segments.
	// Zero means no limit.
	RepackLimit int64

	// MergeBelow is the size of referenced data below which a segment
	// is small: small segments are copied together into larger ones,
	// when there is that much to copy. Files that are written one by
	// one leave a segment each, and reading them takes a request each.
	// Zero or less merges none.
	MergeBelow int64
}

// GCStats is what one run of the garbage collection saw and did.
type GCStats struct {
	// Segments counts the segments the metadata knows, and their bytes
	// of data, before the run changed anything.
	Segments     int
	SegmentBytes uint64
	LiveBytes    uint64 // referenced by extents
	// LiveRatio counts the segments by the share of their bytes that
	// is referenced: below 10%, below 20% and so on; the last counts
	// those that are fully referenced.
	LiveRatio [11]int

	// What the scan of the extents saw.
	Extents    uint64
	MaxExtents uint64 // of one file

	// SmallSegments counts the segments with less referenced data than
	// MergeBelow, MergedSegments those of them that this run copied
	// into larger ones, and MergedBytes what it copied.
	SmallSegments  int
	MergedSegments int
	MergedBytes    uint64

	DeletedSegments int // unreferenced for longer than the grace time
	DeletedBytes    uint64
	WaitingSegments int // unreferenced, and waiting for the grace time

	DeletedStrays int // objects unknown to the metadata
	WaitingStrays int

	// HeldSegments counts the segments that snapshots need, which the
	// run leaves as they are, and HeldBytes their data. With
	// SnapshotPending a snapshot was being made, and the run deleted no
	// segment.
	HeldSegments    int
	HeldBytes       uint64
	SnapshotPending bool

	RepackedSegments int
	RepackedBytes    uint64 // copied into new segments
	SkippedBytes     uint64 // copied, but changed meanwhile

	// AccountedBytes are bytes that were neither referenced nor
	// recorded as freed, and are recorded as freed now.
	AccountedBytes uint64
}

// String summarizes the stats in one line.
func (s GCStats) String() string {
	pending := ""
	if s.SnapshotPending {
		pending = "; a snapshot was being made, so no segment was deleted"
	}
	return fmt.Sprintf("%d segments with %d bytes, %d referenced; deleted %d segments (%d bytes) and %d stray objects; "+
		"%d segments and %d stray objects wait; repacked %d segments (%d bytes); merged %d of %d small segments (%d bytes); "+
		"snapshots hold %d segments (%d bytes)%s",
		s.Segments, s.SegmentBytes, s.LiveBytes, s.DeletedSegments, s.DeletedBytes, s.DeletedStrays,
		s.WaitingSegments, s.WaitingStrays, s.RepackedSegments, s.RepackedBytes,
		s.MergedSegments, s.SmallSegments, s.MergedBytes, s.HeldSegments, s.HeldBytes, pending)
}

// flights tells which segments may still gain references.
//
// A segment is uploaded before the metadata that refers to it is committed,
// and a segment can hold the data of several flushes, which commit one by
// one. Until the last of them is through, the references the metadata holds
// are not all there will be, and the GC must leave the segment alone.
//
// Every flush is a flight, numbered in the order they begin. A segment
// remembers the number of the next flight when it was created: only flights
// with a lower number can have data in it. Once all of those have ended,
// the segment is settled.
type flights struct {
	mu     sync.Mutex
	next   uint64
	active map[uint64]struct{}
	born   map[segment.ID]uint64
	// noted are the segments that were created or noted since a run of
	// the GC asked for the unsettled ones; nil when no run reads.
	noted map[segment.ID]struct{}
}

func newFlights() *flights {
	return &flights{active: make(map[uint64]struct{}), born: make(map[segment.ID]uint64)}
}

// begin starts a flight and returns the function that ends it.
func (f *flights) begin() func() {
	f.mu.Lock()
	seq := f.next
	f.next++
	f.active[seq] = struct{}{}
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		delete(f.active, seq)
		f.mu.Unlock()
	}
}

// created records a new segment. It must be called before the segment is
// uploaded.
//
// A clone, which is a flight too, calls it for a segment that exists: it is
// about to give a file a reference to it that the file did not have, which
// a run of the GC that is reading the extents may not see (models/gc.qnt).
// It must be called before the commit of that reference.
func (f *flights) created(id segment.ID) {
	f.mu.Lock()
	f.born[id] = f.next
	if f.noted != nil {
		f.noted[id] = struct{}{}
	}
	f.mu.Unlock()
}

// unsettled returns the segments that may still gain references.
func (f *flights) unsettled() map[segment.ID]bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	// From here on the run is told of every segment that is recorded.
	f.noted = make(map[segment.ID]struct{})
	oldest := f.next
	for seq := range f.active {
		oldest = min(oldest, seq)
	}
	out := make(map[segment.ID]bool)
	for id, born := range f.born {
		if oldest < born {
			out[id] = true
		} else {
			delete(f.born, id)
		}
	}
	return out
}

// notedSince returns the segments that were recorded since unsettled was
// called, and ends the recording.
func (f *flights) notedSince() map[segment.ID]struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	noted := f.noted
	f.noted = nil
	return noted
}

// inFlight reports whether one segment may still gain references.
func (f *flights) inFlight(id segment.ID) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	born, ok := f.born[id]
	if !ok {
		return false
	}
	for seq := range f.active {
		if seq < born {
			return true
		}
	}
	return false
}

// gcSegment is what a run of the GC knows about a segment.
type gcSegment struct {
	id    segment.ID
	total uint64
	// live is the sum of the extents that refer to the segment: bytes
	// that several files share count once for each.
	live  uint64
	freed uint64
	// shared are the bytes that clones added references to.
	shared uint64
}

func (s *gcSegment) ratio() float64 {
	if s.total == 0 {
		return 0
	}
	return float64(s.live) / float64(s.total)
}

// GC runs the garbage collection once:
//
//   - It deletes the segments that nothing refers to and that it has seen so
//     for the grace time.
//   - It deletes the objects under the segment prefix that the metadata does
//     not know and that are older than the stray age.
//   - It copies what is still referenced of sparsely used segments into new
//     ones, which leaves the old ones unreferenced for a later run.
//
// It decides by counting the references of the extents, not by the counts
// the segment records keep, which can be too high after a crash; it sets
// those right on the way.
//
// It can run while the file system is in use. Runs do not overlap.
func (fs *FS) GC(ctx context.Context, opts GCOptions) (GCStats, error) {
	if fs.view {
		// It would take the segments that the file system got since
		// the snapshot for strays.
		return GCStats{}, ErrReadOnly
	}
	fs.gcMu.Lock()
	defer fs.gcMu.Unlock()
	stats, err := fs.gc(ctx, opts)
	// What a run did before it failed is done all the same.
	fs.gcTotals.deletedSegments.Add(uint64(stats.DeletedSegments))
	fs.gcTotals.deletedBytes.Add(stats.DeletedBytes)
	fs.gcTotals.deletedStrays.Add(uint64(stats.DeletedStrays))
	fs.gcTotals.repackedSegments.Add(uint64(stats.RepackedSegments))
	fs.gcTotals.repackedBytes.Add(stats.RepackedBytes)
	fs.gcTotals.mergedSegments.Add(uint64(stats.MergedSegments))
	fs.gcTotals.mergedBytes.Add(stats.MergedBytes)
	if err != nil {
		fs.gcTotals.failures.Add(1)
		return stats, storeError(err)
	}
	fs.gcTotals.runs.Add(1)
	fs.gcTotals.lastRun.Store(time.Now().UnixNano())
	fs.gcStats.Store(&stats)
	return stats, nil
}

// gcTotals adds up what the runs of the GC did.
type gcTotals struct {
	runs, failures                  atomic.Uint64
	deletedSegments, deletedBytes   atomic.Uint64
	deletedStrays                   atomic.Uint64
	repackedSegments, repackedBytes atomic.Uint64
	mergedSegments, mergedBytes     atomic.Uint64
	lastRun                         atomic.Int64
}

// Stats is the state of the data path and the totals of the garbage
// collection since the file system was opened.
type Stats struct {
	// BufferedBytes is the written data that is not persisted yet, and
	// BufferLimit the most there may be.
	BufferedBytes int64
	BufferLimit   int64
	// RefusedWrites counts the writes that were refused because the
	// buffer was full.
	RefusedWrites uint64
	// RateWaits counts the operations that waited because their caller
	// went faster than its limits allow, and RateWaited is how long
	// they waited together.
	RateWaits  uint64
	RateWaited time.Duration

	GCRuns, GCFailures uint64
	// GCLastRun is when the last run completed, or zero.
	GCLastRun time.Time
	// GCLast is what the last completed run saw.
	GCLast GCStats

	DeletedSegments, DeletedBytes   uint64
	DeletedStrays                   uint64
	RepackedSegments, RepackedBytes uint64
	MergedSegments, MergedBytes     uint64
}

// Stats returns the counts of the file system.
func (fs *FS) Stats() Stats {
	st := Stats{
		BufferedBytes:    fs.buffered.Load(),
		BufferLimit:      fs.opts.BufferLimit,
		RefusedWrites:    fs.refusedWrites.Load(),
		RateWaits:        fs.pacer.waits.Load(),
		RateWaited:       time.Duration(fs.pacer.waited.Load()),
		GCRuns:           fs.gcTotals.runs.Load(),
		GCFailures:       fs.gcTotals.failures.Load(),
		DeletedSegments:  fs.gcTotals.deletedSegments.Load(),
		DeletedBytes:     fs.gcTotals.deletedBytes.Load(),
		DeletedStrays:    fs.gcTotals.deletedStrays.Load(),
		RepackedSegments: fs.gcTotals.repackedSegments.Load(),
		RepackedBytes:    fs.gcTotals.repackedBytes.Load(),
		MergedSegments:   fs.gcTotals.mergedSegments.Load(),
		MergedBytes:      fs.gcTotals.mergedBytes.Load(),
	}
	if ns := fs.gcTotals.lastRun.Load(); ns != 0 {
		st.GCLastRun = time.Unix(0, ns)
	}
	st.GCLast, _ = fs.LastGC()
	return st
}

// LastGC returns the stats of the last run that completed, if any.
func (fs *FS) LastGC() (GCStats, bool) {
	if s := fs.gcStats.Load(); s != nil {
		return *s, true
	}
	return GCStats{}, false
}

func (fs *FS) gc(ctx context.Context, opts GCOptions) (GCStats, error) {
	var stats GCStats

	// What a server left of a snapshot that it did not finish.
	if err := fs.cleanSnapshots(ctx); err != nil {
		return stats, err
	}
	if fs.gcBeforeScan != nil {
		fs.gcBeforeScan()
	}
	segments := make(map[segment.ID]*gcSegment)
	err := fs.scan(ctx, []byte{kindSegment}, nil, func(kv metastore.KV) (bool, error) {
		if len(kv.Key) != 17 {
			return true, nil
		}
		var id segment.ID
		copy(id[:], kv.Key[1:])
		total, _, _, ok := decodeSegmentInfo(kv.Value)
		if !ok {
			return false, fmt.Errorf("%w: record of segment %s", ErrCorrupt, id)
		}
		segments[id] = &gcSegment{id: id, total: total}
		return true, nil
	})
	if err != nil {
		return stats, err
	}
	// The segments to judge are those of them that are settled now.
	// Whatever refers to them is committed, so the scan of the extents
	// below cannot miss a reference: references to a settled segment
	// only go away.
	//
	// This must be asked after the records were read, not before. A
	// segment that was created in between would be unknown to the
	// answer and yet be among the records, as soon as the first of its
	// flushes has committed, and be judged while another flush has yet
	// to commit its reference (models/gc.qnt).
	for id := range fs.flights.unsettled() {
		delete(segments, id)
	}

	// Whatever happens, the flights stop recording for this run.
	defer fs.flights.notedSince()

	var curIno, curExtents uint64
	err = fs.scan(ctx, []byte{kindExtent}, nil, func(kv metastore.KV) (bool, error) {
		off, ok := parseExtentKey(kv.Key)
		if !ok {
			return false, fmt.Errorf("%w: extent key", ErrCorrupt)
		}
		e, err := decodeExtent(off, kv.Value)
		if err != nil {
			return false, err
		}
		stats.Extents++
		if ino := binary.BigEndian.Uint64(kv.Key[1:]); ino != curIno {
			curIno, curExtents = ino, 0
			if fs.gcDuringScan != nil {
				fs.gcDuringScan(ino)
			}
		}
		curExtents++
		stats.MaxExtents = max(stats.MaxExtents, curExtents)
		if !e.inline() {
			if s := segments[e.Segment]; s != nil {
				s.live += uint64(e.Length)
			}
		}
		return true, nil
	})
	if err != nil {
		return stats, err
	}

	// The freed bytes are read after the extents. A byte that was freed
	// in between is then counted as referenced and as freed, which errs
	// on the side of accounting for too little.
	err = fs.scan(ctx, []byte{kindSegment}, nil, func(kv metastore.KV) (bool, error) {
		if len(kv.Key) != 33 {
			return true, nil
		}
		var id segment.ID
		copy(id[:], kv.Key[1:17])
		freed, shared, ok := decodeSegmentFree(kv.Value)
		if !ok {
			return false, fmt.Errorf("%w: free record of segment %s", ErrCorrupt, id)
		}
		if s := segments[id]; s != nil {
			s.freed += freed
			s.shared += shared
		}
		return true, nil
	})
	if err != nil {
		return stats, err
	}

	// A clone gives a file a reference to a segment that another file
	// holds, and that file may lose its own right after: the scan of the
	// extents can have passed the one before the clone and the other
	// after. Such a segment was noted meanwhile, and is not judged by
	// this run (models/gc.qnt). Asked after the freed bytes were read, so
	// that those are not judged either against extents that were not
	// seen.
	for id := range fs.flights.notedSince() {
		delete(segments, id)
	}

	// What the snapshots need is asked now, after the extents were read
	// and before anything is decided: asked earlier, a snapshot that was
	// made in between would hold what this run takes for garbage
	// (models/snapshot.qnt).
	pending, held, err := fs.snapshotHolds(ctx)
	if err != nil {
		return stats, err
	}
	stats.SnapshotPending = pending

	ordered := make([]*gcSegment, 0, len(segments))
	for _, s := range segments {
		ordered = append(ordered, s)
	}
	slices.SortFunc(ordered, func(a, b *gcSegment) int { return bytes.Compare(a.id[:], b.id[:]) })

	now := fs.opts.Now()
	var sparse, small, dead []*gcSegment
	seenDead := make(map[segment.ID]time.Time)
	for _, s := range ordered {
		stats.Segments++
		stats.SegmentBytes += s.total
		stats.LiveBytes += s.live
		stats.LiveRatio[min(int(s.ratio()*10), 10)]++

		// A segment that a snapshot needs stays as it is, whatever the
		// files still refer to: it is neither deleted nor rewritten,
		// which would only make a second copy of its data.
		if _, ok := held[s.id]; ok {
			stats.HeldSegments++
			stats.HeldBytes += s.total
			continue
		}
		if s.live == 0 {
			since, ok := fs.gcDead[s.id]
			if !ok {
				since = now
			}
			// While a snapshot is being made nothing is deleted: its
			// view may refer to what the files have lost since, and
			// its holds are not there yet.
			if pending || now.Sub(since) < opts.Grace {
				seenDead[s.id] = since
				stats.WaitingSegments++
				continue
			}
			dead = append(dead, s)
			continue
		}
		if unaccounted := int64(s.total) + int64(s.shared) - int64(s.live) - int64(s.freed); unaccounted > 0 {
			var b metastore.Batch
			b.Put(segmentFreeKey(s.id, segment.NewID()), encodeSegmentFree(uint64(unaccounted)))
			if err := fs.meta.Commit(ctx, &b); err != nil {
				return stats, err
			}
			stats.AccountedBytes += uint64(unaccounted)
		}
		switch {
		case opts.MergeBelow > 0 && s.live < uint64(opts.MergeBelow):
			// Rewritten alone it would be a small segment again.
			small = append(small, s)
			stats.SmallSegments++
		case s.ratio() < opts.RepackThreshold:
			sparse = append(sparse, s)
		}
	}
	// Segments that are gone, or referenced after all, drop out here.
	// Those that could not be deleted are due again in the next run.
	for _, s := range dead {
		seenDead[s.id] = fs.gcDead[s.id]
	}
	fs.gcDead = seenDead
	if err := fs.deleteSegments(ctx, dead, &stats); err != nil {
		return stats, err
	}

	if err := fs.deleteStrays(ctx, opts, &stats); err != nil {
		return stats, err
	}
	if err := fs.deleteSnapshotStrays(ctx, opts, &stats); err != nil {
		return stats, err
	}
	if len(sparse) > 0 {
		if err := fs.repack(ctx, opts, sparse, &stats); err != nil {
			return stats, err
		}
	}
	if err := fs.merge(ctx, opts, small, &stats); err != nil {
		return stats, err
	}
	return stats, nil
}

// gcDeleters is how many segments are deleted at a time. Each deletion is a
// request to the object store and a commit, and concurrent commits share an
// upload of the metadata; one at a time, a busy file system produces dead
// segments faster than they go.
const gcDeleters = 16

// deleteSegments deletes segments that nothing refers to, several at a
// time, and stops at the first failure.
func (fs *FS) deleteSegments(ctx context.Context, dead []*gcSegment, stats *GCStats) error {
	var g errgroup.Group
	g.SetLimit(gcDeleters)
	var deleted, deletedBytes atomic.Uint64
	var failed atomic.Bool
	for _, s := range dead {
		if failed.Load() {
			break
		}
		g.Go(func() error {
			if failed.Load() {
				return nil
			}
			if err := fs.deleteSegment(ctx, s.id); err != nil {
				failed.Store(true)
				return err
			}
			deleted.Add(1)
			deletedBytes.Add(s.total)
			return nil
		})
	}
	err := g.Wait()
	stats.DeletedSegments += int(deleted.Load())
	stats.DeletedBytes += deletedBytes.Load()
	return err
}

// deleteSegment deletes a segment that nothing refers to: first the object,
// then its records. A stop in between leaves records of a segment without
// references, which the next run deletes again.
func (fs *FS) deleteSegment(ctx context.Context, id segment.ID) error {
	// What makes the segment garbage must be in S3 before the segment
	// goes: a crash would bring back the files that point into it. The
	// run read the metadata without the locks of those who change it,
	// so it has seen changes whose upload is still on its way, in every
	// mode.
	if err := fs.durable(ctx); err != nil {
		return err
	}
	if err := fs.objs.Delete(ctx, segment.Key(fs.opts.FSID, id)); err != nil {
		return err
	}
	var b metastore.Batch
	err := fs.scan(ctx, segmentKey(id), nil, func(kv metastore.KV) (bool, error) {
		b.Delete(kv.Key)
		return true, nil
	})
	if err != nil {
		return err
	}
	return fs.meta.Commit(ctx, &b)
}

// deleteStrays deletes the objects that no segment record knows: what an
// upload leaves behind when its commit never happens.
func (fs *FS) deleteStrays(ctx context.Context, opts GCOptions, stats *GCStats) error {
	now := fs.opts.Now()
	for info, err := range fs.objs.List(ctx, fs.opts.FSID+"/seg/") {
		if err != nil {
			return err
		}
		id, err := segment.ParseID(info.Key[strings.LastIndexByte(info.Key, '/')+1:])
		if err != nil || segment.Key(fs.opts.FSID, id) != info.Key {
			// Not ours to judge.
			continue
		}
		// A segment is recorded before its flight ends, so one that
		// is in no flight and has no record will never get one.
		if fs.flights.inFlight(id) {
			continue
		}
		v, err := fs.meta.Get(ctx, segmentKey(id))
		if err != nil {
			return err
		}
		if v != nil {
			continue
		}
		// The age guards against what this process cannot know:
		// an upload of a server that has been taken over.
		if now.Sub(info.LastModified) < opts.StrayAge {
			stats.WaitingStrays++
			continue
		}
		if err := fs.objs.Delete(ctx, info.Key); err != nil {
			return err
		}
		stats.DeletedStrays++
	}
	return nil
}

// repackExtent is an extent that is to move into a new segment.
type repackExtent struct {
	ino uint64
	ext *extent
}

// repack copies what is still referenced of the sparse segments into new
// segments and points the extents there.
func (fs *FS) repack(ctx context.Context, opts GCOptions, sparse []*gcSegment, stats *GCStats) error {
	// The emptiest first: they free the most for the least copying.
	slices.SortStableFunc(sparse, func(a, b *gcSegment) int { return cmp.Compare(a.ratio(), b.ratio()) })
	chosen := make(map[segment.ID][]repackExtent)
	var budget int64
	for _, s := range sparse {
		if opts.RepackLimit > 0 && budget+int64(s.live) > opts.RepackLimit && len(chosen) > 0 {
			break
		}
		budget += int64(s.live)
		chosen[s.id] = nil
	}
	err := fs.extentsOf(ctx, func(x repackExtent) {
		if _, ok := chosen[x.ext.Segment]; ok {
			chosen[x.ext.Segment] = append(chosen[x.ext.Segment], x)
		}
	})
	if err != nil {
		return err
	}
	for _, s := range sparse {
		extents, ok := chosen[s.id]
		if !ok || len(extents) == 0 {
			continue
		}
		moved, skipped, err := fs.repackExtents(ctx, extents)
		stats.RepackedBytes += moved
		stats.SkippedBytes += skipped
		if err != nil {
			return err
		}
		stats.RepackedSegments++
	}
	return nil
}

// extentsOf calls fn with every extent that points into a segment, in the
// order of the files and of their offsets.
func (fs *FS) extentsOf(ctx context.Context, fn func(repackExtent)) error {
	return fs.scan(ctx, []byte{kindExtent}, nil, func(kv metastore.KV) (bool, error) {
		off, ok := parseExtentKey(kv.Key)
		if !ok {
			return false, fmt.Errorf("%w: extent key", ErrCorrupt)
		}
		e, err := decodeExtent(off, kv.Value)
		if err != nil {
			return false, err
		}
		if !e.inline() {
			fn(repackExtent{binary.BigEndian.Uint64(kv.Key[1:]), e})
		}
		return true, nil
	})
}

// merge copies what the small segments hold into segments of the usual
// size. That is worth it when together they make more than a small segment;
// those that are also sparse are rewritten in any case, to free their
// space.
func (fs *FS) merge(ctx context.Context, opts GCOptions, small []*gcSegment, stats *GCStats) error {
	var live uint64
	for _, s := range small {
		live += s.live
	}
	all := len(small) > 1 && live >= uint64(opts.MergeBelow)
	chosen := make(map[segment.ID]bool)
	var budget int64
	for _, s := range small {
		if !all && s.ratio() >= opts.RepackThreshold {
			continue
		}
		if opts.RepackLimit > 0 && budget+int64(s.live) > opts.RepackLimit && len(chosen) > 0 {
			break
		}
		budget += int64(s.live)
		chosen[s.id] = true
	}
	if len(chosen) == 0 {
		return nil
	}
	// In the order of the files, so that what is read together lies
	// together.
	var extents []repackExtent
	err := fs.extentsOf(ctx, func(x repackExtent) {
		if chosen[x.ext.Segment] {
			extents = append(extents, x)
		}
	})
	if err != nil {
		return err
	}
	for len(extents) > 0 {
		n := repackBatch(extents, fs.opts.SegmentTargetSize)
		moved, skipped, err := fs.repackExtents(ctx, extents[:n])
		stats.MergedBytes += moved
		stats.SkippedBytes += skipped
		if err != nil {
			return err
		}
		extents = extents[n:]
	}
	stats.MergedSegments += len(chosen)
	return nil
}

// repackBatch returns how many of the extents, which are in the order of
// their files, move together: one segment's worth, cut between files where
// that does not take more than a second one. A batch is in memory as a
// whole, so a file of many small pieces must not make it as long as the
// file.
func repackBatch(extents []repackExtent, target int64) int {
	var size int64
	n := 0
	for n < len(extents) && (size < target || size < 2*target && extents[n].ino == extents[n-1].ino) {
		size += int64(extents[n].ext.Length)
		n++
	}
	return n
}

// repackReaders is how many extents are read at a time for a move, and
// repackCommits how many files are pointed to their copies at a time.
const (
	repackReaders = 16
	repackCommits = 64
)

// repackExtents copies extents into new segments and points the files
// there. The extents are in the order of their files. It is a move of
// models/gc.qnt.
func (fs *FS) repackExtents(ctx context.Context, extents []repackExtent) (moved, skipped uint64, err error) {
	defer fs.flights.begin()()
	records := make([]record, len(extents))
	var g errgroup.Group
	g.SetLimit(repackReaders)
	for i, x := range extents {
		g.Go(func() error {
			e := x.ext
			key := segment.Key(fs.opts.FSID, e.Segment)
			// Not through the cache: this data is on its way out.
			data, err := segment.ReadRange(ctx, fs.objs, key, e.RecordOffset+uint64(e.Skip), uint64(e.Length))
			if err != nil {
				return err
			}
			if e.Skip == 0 && e.Length == e.RecordLength && segment.Checksum(data) != e.RecordChecksum {
				return fmt.Errorf("%w: %s: checksum mismatch of the record at %d", segment.ErrCorrupt, key, e.RecordOffset)
			}
			records[i] = record{x.ino, e.Offset, data}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return 0, 0, err
	}
	stored, err := fs.packer.pack(ctx, records)
	if err != nil {
		return 0, 0, err
	}

	// One commit per file, under the lock of the file, like a flush. They
	// are made at the same time, so that they share uploads of the
	// metadata: one after the other, each waits for S3 by itself, and a
	// merge of thousands of small files takes that many round trips.
	var (
		commits errgroup.Group
		mu      sync.Mutex
	)
	commits.SetLimit(repackCommits)
	for start := 0; start < len(extents); {
		end := start
		for end < len(extents) && extents[end].ino == extents[start].ino {
			end++
		}
		file, copies := extents[start:end], stored[start:end]
		commits.Go(func() error {
			m, s, err := fs.repackFile(ctx, file, copies)
			mu.Lock()
			defer mu.Unlock()
			moved += m
			skipped += s
			return err
		})
		start = end
	}
	// The copies of the files whose commit failed are never referenced.
	// The next run accounts for them.
	if err := commits.Wait(); err != nil {
		return moved, skipped, err
	}
	return moved, skipped, nil
}

func (fs *FS) repackFile(ctx context.Context, extents []repackExtent, stored []packed) (moved, skipped uint64, err error) {
	ino := extents[0].ino
	defer fs.lock(ino)()
	var b metastore.Batch
	now := fs.now()
	unused := make(map[segment.ID]uint64)
	// left is what moves away, by the segment it was in.
	left := make(map[segment.ID]uint64)
	seen := make(map[segment.ID]bool)
	for i, x := range extents {
		s := stored[i]
		if !seen[s.segment] {
			seen[s.segment] = true
			b.Put(segmentKey(s.segment), encodeSegmentInfo(s.total, now))
		}
		// The extent may have been overwritten, cut or removed since
		// it was read. Only one that is exactly as it was moves.
		v, err := fs.meta.Get(ctx, extentKey(ino, x.ext.Offset))
		if err != nil {
			return 0, 0, err
		}
		if !bytes.Equal(v, x.ext.encode()) {
			unused[s.segment] += uint64(s.ref.Length)
			skipped += uint64(s.ref.Length)
			continue
		}
		b.Put(extentKey(ino, x.ext.Offset), (&extent{
			Offset:         x.ext.Offset,
			Length:         s.ref.Length,
			Segment:        s.segment,
			RecordOffset:   s.ref.SegmentOffset,
			RecordLength:   s.ref.Length,
			RecordChecksum: s.ref.Checksum,
		}).encode())
		moved += uint64(s.ref.Length)
		left[x.ext.Segment] += uint64(s.ref.Length)
	}
	freeID := segment.NewID()
	for seg, n := range left {
		b.Put(segmentFreeKey(seg, freeID), encodeSegmentFree(n))
	}
	for seg, n := range unused {
		b.Put(segmentFreeKey(seg, freeID), encodeSegmentFree(n))
	}
	// A commit that was given up on could still happen, after the
	// flight has ended.
	if err := fs.meta.Commit(context.WithoutCancel(ctx), &b); err != nil {
		return 0, 0, err
	}
	return moved, skipped, nil
}

// gcLoop runs the garbage collection from time to time.
func (fs *FS) gcLoop(ctx context.Context) {
	ticker := time.NewTicker(fs.opts.GCInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		stats, err := fs.GC(ctx, fs.opts.GC)
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, metastore.ErrFenced), errors.Is(err, metastore.ErrClosed):
			return
		case err != nil:
			fs.opts.Logger.Warn("garbage collection failed", "error", err)
		default:
			// A pass that changed nothing is for someone who debugs.
			level := slog.LevelDebug
			if stats.DeletedSegments+stats.DeletedStrays+stats.RepackedSegments+stats.MergedSegments > 0 {
				level = slog.LevelInfo
			}
			fs.opts.Logger.Log(ctx, level, "garbage collection", "segments", stats.Segments, "bytes", stats.SegmentBytes,
				"live_bytes", stats.LiveBytes, "deleted_segments", stats.DeletedSegments, "deleted_bytes", stats.DeletedBytes,
				"deleted_strays", stats.DeletedStrays, "repacked_segments", stats.RepackedSegments, "repacked_bytes", stats.RepackedBytes,
				"small_segments", stats.SmallSegments, "merged_segments", stats.MergedSegments, "merged_bytes", stats.MergedBytes)
		}
	}
}
