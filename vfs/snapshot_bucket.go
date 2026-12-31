package vfs

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/segment"
)

// What follows reads the snapshots from the objects alone, without the
// metadata of the file system and without a server. So it works on a copy
// of the bucket as well, to which the segments and the snapshots are
// copied, in any order, and where nothing else is.

// BucketSnapshot is a snapshot as the objects of a bucket show it.
type BucketSnapshot struct {
	ID SnapshotID
	// Manifest is nil when the manifest is not there, which is so while
	// the snapshot is being made, or copied.
	Manifest *SnapshotManifest
	// MetaArrived is whether the object with the metadata is there, in
	// the size that the manifest says.
	MetaArrived bool
	// MissingSegments counts the segments of the manifest that are not
	// there.
	MissingSegments int
}

// Complete reports whether everything of the snapshot is there, so that the
// file system can be restored from it.
func (s *BucketSnapshot) Complete() bool {
	return s.Manifest != nil && s.MetaArrived && s.MissingSegments == 0
}

// Time is when the snapshot was made: what the manifest says, or without
// one the time in the ID.
func (s *BucketSnapshot) Time() time.Time {
	if s.Manifest != nil {
		return s.Manifest.Time
	}
	return s.ID.Time()
}

// bucket is what a bucket has of a file system: the snapshots, the oldest
// first, and the segments with the sizes of their objects.
type bucket struct {
	snapshots []*BucketSnapshot
	segments  map[segment.ID]int64
}

func (b *bucket) find(id SnapshotID) *BucketSnapshot {
	for _, s := range b.snapshots {
		if s.ID == id {
			return s
		}
	}
	return nil
}

// readBucket lists the segments and reads the manifests.
func readBucket(ctx context.Context, objs objstore.Store, fsid string) (*bucket, error) {
	b := &bucket{segments: make(map[segment.ID]int64)}
	for info, err := range objs.List(ctx, fsid+"/seg/") {
		if err != nil {
			return nil, err
		}
		id, err := segment.ParseID(info.Key[strings.LastIndexByte(info.Key, '/')+1:])
		if err != nil || segment.Key(fsid, id) != info.Key {
			continue
		}
		b.segments[id] = info.Size
	}
	type files struct {
		manifest bool
		meta     int64
	}
	found := make(map[SnapshotID]*files)
	for info, err := range objs.List(ctx, SnapshotPrefix(fsid)) {
		if err != nil {
			return nil, err
		}
		id, ok := snapshotOfKey(fsid, info.Key)
		if !ok {
			continue
		}
		f := found[id]
		if f == nil {
			f = &files{meta: -1}
			found[id] = f
		}
		if strings.HasSuffix(info.Key, "/manifest") {
			f.manifest = true
		} else {
			f.meta = info.Size
		}
	}
	for id, f := range found {
		s := &BucketSnapshot{ID: id}
		if f.manifest {
			m, err := readSnapshotManifest(ctx, objs, fsid, id)
			switch {
			case errors.Is(err, objstore.ErrNotFound):
				// Deleted since it was listed.
			case err != nil:
				return nil, err
			default:
				s.Manifest = m
				s.MetaArrived = f.meta == m.Meta.Bytes
				for _, seg := range m.Segments {
					sid, _ := segment.ParseID(seg.ID)
					if _, ok := b.segments[sid]; !ok {
						s.MissingSegments++
					}
				}
			}
		}
		b.snapshots = append(b.snapshots, s)
	}
	slices.SortFunc(b.snapshots, func(x, y *BucketSnapshot) int {
		return cmp.Or(x.Time().Compare(y.Time()), bytes.Compare(x.ID[:], y.ID[:]))
	})
	return b, nil
}

func readSnapshotManifest(ctx context.Context, objs objstore.Store, fsid string, id SnapshotID) (*SnapshotManifest, error) {
	rc, _, err := objs.Get(ctx, SnapshotManifestKey(fsid, id))
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		return nil, err
	}
	return parseSnapshotManifest(data, fsid, id)
}

// BucketSnapshots returns the snapshots that the bucket has objects of, the
// oldest first.
func BucketSnapshots(ctx context.Context, objs objstore.Store, fsid string) ([]*BucketSnapshot, error) {
	b, err := readBucket(ctx, objs, fsid)
	if err != nil {
		return nil, err
	}
	return b.snapshots, nil
}

// PruneOptions say what PruneBucket keeps.
type PruneOptions struct {
	// Keep is how many of the newest complete snapshots are kept. At
	// least 1.
	Keep int
	// Margin is how much older than the newest complete snapshot a
	// segment must be before it is deleted, and a snapshot that is not
	// complete before it is given up. It stands for the time that a
	// segment takes from its creation until the metadata refers to it,
	// and for how late and out of order the objects arrive.
	Margin time.Duration
	// DryRun only counts.
	DryRun bool
}

// PruneStats is what PruneBucket did, or with DryRun would do.
type PruneStats struct {
	KeptSnapshots    int
	DeletedSnapshots int
	KeptSegments     int
	DeletedSegments  int
	DeletedBytes     int64
}

func (s PruneStats) String() string {
	return fmt.Sprintf("kept %d snapshots and %d segments; deleted %d snapshots and %d segments (%d bytes)",
		s.KeptSnapshots, s.KeptSegments, s.DeletedSnapshots, s.DeletedSegments, s.DeletedBytes)
}

// ErrNoCompleteSnapshot is returned by PruneBucket when the bucket has no
// snapshot that is complete: there is nothing to keep, so nothing is
// deleted.
var ErrNoCompleteSnapshot = errors.New("vfs: the bucket has no complete snapshot")

// PruneBucket deletes, in a copy of the bucket, the snapshots beyond those
// to keep and the segments that no snapshot that is kept needs.
//
// It must not run on the bucket of the file system itself: there the files
// need segments that no snapshot names, and snapshots are deleted by the
// server. The caller sees to that.
//
// A segment that the newest complete snapshot does not name was either
// given up before that snapshot, and then nothing later names it, or it was
// uploaded and not yet referred to, and then a later snapshot names it. So
// only those are deleted that are older than that snapshot by the margin
// (models/snapshot.qnt, Margin).
func PruneBucket(ctx context.Context, objs objstore.Store, fsid string, opts PruneOptions) (PruneStats, error) {
	var stats PruneStats
	if opts.Keep < 1 || opts.Margin < 0 {
		return stats, fmt.Errorf("%w: at least one snapshot is kept, and the margin is not negative", ErrInvalid)
	}
	b, err := readBucket(ctx, objs, fsid)
	if err != nil {
		return stats, err
	}
	var complete []*BucketSnapshot
	for _, s := range b.snapshots {
		if s.Complete() {
			complete = append(complete, s)
		}
	}
	if len(complete) == 0 {
		return stats, ErrNoCompleteSnapshot
	}
	newest := complete[len(complete)-1]
	cutoff := newest.Time().Add(-opts.Margin)
	keep := make(map[SnapshotID]bool)
	for _, s := range complete[max(0, len(complete)-opts.Keep):] {
		keep[s.ID] = true
	}
	named := make(map[segment.ID]struct{})
	var drop []*BucketSnapshot
	for _, s := range b.snapshots {
		// One that is not complete may still become so, unless it is
		// older than the margin allows for.
		if keep[s.ID] || !s.Complete() && !s.Time().Before(cutoff) {
			stats.KeptSnapshots++
			if s.Manifest != nil {
				for _, seg := range s.Manifest.Segments {
					id, _ := segment.ParseID(seg.ID)
					named[id] = struct{}{}
				}
			}
			continue
		}
		drop = append(drop, s)
	}
	stats.DeletedSnapshots = len(drop)
	var dead []segment.ID
	for id, size := range b.segments {
		if _, ok := named[id]; ok || !id.Time().Before(cutoff) {
			stats.KeptSegments++
			continue
		}
		dead = append(dead, id)
		stats.DeletedSegments++
		stats.DeletedBytes += size
	}
	if opts.DryRun {
		return stats, nil
	}
	// The manifest first: what can be seen of a snapshot is whole.
	for _, s := range drop {
		if err := objs.Delete(ctx, SnapshotManifestKey(fsid, s.ID)); err != nil {
			return stats, err
		}
		if err := objs.Delete(ctx, SnapshotMetaKey(fsid, s.ID)); err != nil {
			return stats, err
		}
	}
	// Several at a time: each is a request, and there can be many.
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(gcDeleters)
	for _, id := range dead {
		g.Go(func() error { return objs.Delete(ctx, segment.Key(fsid, id)) })
	}
	return stats, g.Wait()
}

// fetchSnapshotMeta reads the metadata of a snapshot into a temporary file,
// which is the caller's to close and remove, and checks it against the
// manifest. The file is at its start.
func fetchSnapshotMeta(ctx context.Context, objs objstore.Store, fsid string, snap *BucketSnapshot, tempDir string) (*os.File, error) {
	f, err := os.CreateTemp(tempDir, "nfs4s3-snapshot-*")
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*os.File, error) {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	rc, _, err := objs.Get(ctx, SnapshotMetaKey(fsid, snap.ID))
	if err != nil {
		return fail(err)
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, sum), rc)
	rc.Close()
	if err != nil {
		return fail(err)
	}
	if n != snap.Manifest.Meta.Bytes || hex.EncodeToString(sum.Sum(nil)) != snap.Manifest.Meta.SHA256 {
		return fail(fmt.Errorf("%w: the metadata of snapshot %s is not what its manifest says", ErrCorrupt, snap.ID))
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fail(err)
	}
	return f, nil
}

// RestoreOptions are the options of RestoreSnapshot.
type RestoreOptions struct {
	// FSID is the file system ID.
	FSID string
	// Replace allows to replace a file system that the metadata store
	// holds. Without it only an empty store is restored to.
	Replace bool
	// TempDir is where the metadata of the snapshot is kept while it is
	// loaded. Default: the directory for temporary files of the system.
	TempDir string
}

// RestoreStats is what RestoreSnapshot did.
type RestoreStats struct {
	Keys      uint64 // of the metadata
	Segments  int    // that the snapshot needs
	Snapshots int    // that the file system has afterwards
}

// restoreBatch bounds what one commit of a restore carries.
const (
	restoreBatchKeys  = 4096
	restoreBatchBytes = 4 << 20
)

// RestoreSnapshot makes the metadata store hold the file system as a
// snapshot has it. No server may have the file system meanwhile: the caller
// has opened the store as its writer.
//
// It copies no segment: the snapshot is restored where its segments are,
// in the bucket of the file system, which this puts back to the snapshot,
// or in a copy of the bucket, where it makes the file system anew.
//
// What belongs to a server is not restored: the clients it knew have to
// begin again. The file system keeps the snapshots whose objects are all
// in the bucket; what is left of others goes with the garbage collection.
//
// A restore that is interrupted leaves a file system that cannot be opened
// (ErrRestoring) until it is restored again.
func RestoreSnapshot(ctx context.Context, meta metastore.Store, objs objstore.Store, id SnapshotID, opts RestoreOptions) (RestoreStats, error) {
	return restoreSnapshot(ctx, meta, objs, id, opts, false)
}

// restoreSnapshot restores a snapshot, or loads a view of it: the metadata
// alone, in a store of its own, with another identity (LoadSnapshotView).
// For a view that the store has already it returns no keys.
func restoreSnapshot(ctx context.Context, meta metastore.Store, objs objstore.Store, id SnapshotID, opts RestoreOptions, view bool) (RestoreStats, error) {
	var stats RestoreStats
	if opts.FSID == "" {
		return stats, errors.New("vfs: file system ID is required")
	}
	format, err := meta.Get(ctx, keyFormat)
	if err != nil {
		return stats, err
	}
	restoring, err := meta.Get(ctx, keyRestoring)
	if err != nil {
		return stats, err
	}
	marker := []byte(id.Key())
	if view {
		marker = viewRestoring(id)
		held, err := meta.Get(ctx, keyView)
		if err != nil {
			return stats, err
		}
		switch {
		case restoring != nil && !bytes.HasPrefix(restoring, []byte("view ")):
			// Not a store of a view: loading would destroy what a
			// restore can still make whole.
			return stats, fmt.Errorf("%w: the metadata store is that of a file system, and not one for a view", ErrExist)
		case restoring != nil:
		case string(held) == id.Key():
			return stats, nil
		case held != nil:
			return stats, fmt.Errorf("%w: the metadata store is the view of snapshot %s", ErrExist, shownSnapshot(held))
		case format != nil:
			return stats, fmt.Errorf("%w: the metadata store is that of a file system, and not one for a view", ErrExist)
		}
	} else if format != nil && restoring == nil && !opts.Replace {
		return stats, fmt.Errorf("%w: the metadata store already holds a file system", ErrExist)
	}

	b, err := readBucket(ctx, objs, opts.FSID)
	if err != nil {
		return stats, err
	}
	snap := b.find(id)
	switch {
	case snap == nil || snap.Manifest == nil:
		return stats, fmt.Errorf("%w: %s", ErrNoSnapshot, id)
	case !snap.Complete():
		return stats, fmt.Errorf("snapshot %s is not complete: %d of its %d segments are missing (metadata there: %t)",
			id, snap.MissingSegments, len(snap.Manifest.Segments), snap.MetaArrived)
	}

	// The metadata, checked before anything is changed.
	f, err := fetchSnapshotMeta(ctx, objs, opts.FSID, snap, opts.TempDir)
	if err != nil {
		return stats, err
	}
	defer func() {
		f.Close()
		os.Remove(f.Name())
	}()
	recorded := make(map[segment.ID]struct{})
	var formatted, identified bool
	keys, err := readDump(f, func(key, value []byte) error {
		switch {
		case len(key) == 0 || !dumped(key):
			return fmt.Errorf("%w: the metadata of snapshot %s has a key that does not belong there", ErrCorrupt, id)
		case bytes.Equal(key, keyFormat):
			if len(value) != 1 || value[0] != formatVersion {
				return fmt.Errorf("vfs: snapshot %s has the unsupported format version %v", id, value)
			}
			formatted = true
		case bytes.Equal(key, keyIdentity):
			identified = len(value) == identitySize
		case key[0] == kindSegment && len(key) == 17:
			var seg segment.ID
			copy(seg[:], key[1:])
			recorded[seg] = struct{}{}
		}
		return nil
	})
	if err != nil {
		return stats, err
	}
	if !formatted || !identified || keys != snap.Manifest.Meta.Keys {
		return stats, fmt.Errorf("%w: the metadata of snapshot %s is not that of a file system", ErrCorrupt, id)
	}

	// From here on the store holds no file system until the end.
	var batch metastore.Batch
	batch.Put(keyRestoring, marker)
	if err := meta.Commit(ctx, &batch); err != nil {
		return stats, err
	}
	var start []byte
	for {
		kvs, err := meta.Scan(ctx, nil, start, restoreBatchKeys)
		if err != nil {
			return stats, err
		}
		batch = metastore.Batch{}
		for _, kv := range kvs {
			if !bytes.Equal(kv.Key, keyRestoring) {
				batch.Delete(kv.Key)
			}
		}
		if err := meta.Commit(ctx, &batch); err != nil {
			return stats, err
		}
		if len(kvs) < restoreBatchKeys {
			break
		}
		start = append(slices.Clone(kvs[len(kvs)-1].Key), 0)
	}

	batch = metastore.Batch{}
	var size int
	flush := func(force bool) error {
		if batch.Len() == 0 || !force && batch.Len() < restoreBatchKeys && size < restoreBatchBytes {
			return nil
		}
		err := meta.Commit(ctx, &batch)
		batch, size = metastore.Batch{}, 0
		return err
	}
	put := func(key, value []byte) error {
		if view && bytes.Equal(key, keyIdentity) {
			// The view is another file system to its clients, with
			// file handles of its own: one client can have both.
			value = make([]byte, identitySize)
			// crypto/rand.Read never fails.
			_, _ = rand.Read(value)
		}
		batch.Put(key, value)
		size += len(key) + len(value)
		return flush(false)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return stats, err
	}
	if _, err := readDump(f, put); err != nil {
		return stats, err
	}
	stats.Keys = keys
	stats.Segments = len(snap.Manifest.Segments)

	// The snapshots that are whole in this bucket are those of the file
	// system from now on, with their holds. A segment that only a later
	// snapshot needs is one the restored metadata does not know: it
	// gets a record, or the garbage collection would take its object
	// for a stray.
	if view {
		if err := put(keyView, []byte(id.Key())); err != nil {
			return stats, err
		}
	}
	for _, s := range b.snapshots {
		if view || !s.Complete() {
			continue
		}
		stats.Snapshots++
		if err := put(snapshotKey(s.ID), s.Manifest.record().encode()); err != nil {
			return stats, err
		}
		for _, seg := range s.Manifest.Segments {
			sid, _ := segment.ParseID(seg.ID)
			if err := put(holdKey(s.ID, sid), []byte{1}); err != nil {
				return stats, err
			}
			if _, ok := recorded[sid]; ok {
				continue
			}
			recorded[sid] = struct{}{}
			if err := put(segmentKey(sid), seg.record(sid)); err != nil {
				return stats, err
			}
		}
	}
	batch.Delete(keyRestoring)
	if err := flush(true); err != nil {
		return stats, err
	}
	if syncer, ok := meta.(metastore.Syncer); ok {
		if err := syncer.Sync(ctx); err != nil {
			return stats, err
		}
	}
	return stats, nil
}
