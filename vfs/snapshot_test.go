package vfs

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/metastore/memstore"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/segment"
)

func (e *testEnv) snapshot(name string) Snapshot {
	e.t.Helper()
	snap, err := e.fs.CreateSnapshot(e.t.Context(), name)
	if err != nil {
		e.t.Fatalf("CreateSnapshot: %v", err)
	}
	return snap
}

func (e *testEnv) snapshots() []Snapshot {
	e.t.Helper()
	snaps, err := e.fs.Snapshots(e.t.Context())
	if err != nil {
		e.t.Fatalf("Snapshots: %v", err)
	}
	return snaps
}

// snapshotObjects returns the keys of the objects of the snapshots.
func (e *testEnv) snapshotObjects() []string {
	e.t.Helper()
	return listKeys(e.t, e.objs, SnapshotPrefix(e.opts.FSID))
}

func listKeys(t *testing.T, objs objstore.Store, prefix string) []string {
	t.Helper()
	var keys []string
	for info, err := range objs.List(t.Context(), prefix) {
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, info.Key)
	}
	return keys
}

// segmentsOf returns the segments that the extents of a file refer to.
func (e *testEnv) segmentsOf(ino uint64) []segment.ID {
	e.t.Helper()
	var ids []segment.ID
	for _, kv := range e.scanAll(extentPrefix(ino)) {
		off, _ := parseExtentKey(kv.Key)
		ext, err := decodeExtent(off, kv.Value)
		if err != nil {
			e.t.Fatal(err)
		}
		if !ext.inline() && !slices.Contains(ids, ext.Segment) {
			ids = append(ids, ext.Segment)
		}
	}
	if len(ids) == 0 {
		e.t.Fatalf("inode %d has no data in a segment", ino)
	}
	return ids
}

func (e *testEnv) hasSegment(id segment.ID) bool {
	e.t.Helper()
	_, err := e.objs.Head(e.t.Context(), segment.Key(e.opts.FSID, id))
	if err != nil && !errors.Is(err, objstore.ErrNotFound) {
		e.t.Fatal(err)
	}
	return err == nil
}

// file writes a file of the root directory and persists it.
func (e *testEnv) file(name string, data []byte) Attr {
	e.t.Helper()
	attr := e.create(alice, RootIno, name, 0o644)
	e.write(alice, attr.Ino, 0, data)
	e.commit(attr.Ino)
	return attr
}

func (e *testEnv) remove(name string) {
	e.t.Helper()
	if err := tRemove(e.fs, e.t.Context(), alice, RootIno, name); err != nil {
		e.t.Fatalf("Remove(%q): %v", name, err)
	}
}

// restored restores a snapshot into a metadata store of its own, on the
// objects of the file system, checks what that gives and opens it. Nothing
// may be written through the file system that is returned: it shares the
// segments with the one of the test.
func (e *testEnv) restored(id SnapshotID) *FS {
	e.t.Helper()
	meta := memstore.Open(memstore.NewDisk())
	if _, err := RestoreSnapshot(e.t.Context(), meta, e.objs, id, RestoreOptions{FSID: e.opts.FSID, TempDir: e.t.TempDir()}); err != nil {
		e.t.Fatalf("RestoreSnapshot(%s): %v", id, err)
	}
	report, err := Check(e.t.Context(), meta, e.objs, CheckOptions{FSID: e.opts.FSID, VerifyData: true})
	if err != nil {
		e.t.Fatalf("check of the restored snapshot %s: %v", id, err)
	}
	for _, p := range report.Problems {
		e.t.Errorf("check of the restored snapshot %s: %s", id, p)
	}
	fs, err := Open(e.t.Context(), meta, e.objs, e.opts)
	if err != nil {
		e.t.Fatalf("open the restored snapshot %s: %v", id, err)
	}
	e.t.Cleanup(func() { _ = fs.Close(context.Background()) })
	return fs
}

// contentOf reads a file of the root directory of a file system.
func contentOf(t *testing.T, fs *FS, name string) []byte {
	t.Helper()
	attr, err := fs.Lookup(t.Context(), root, RootIno, name)
	if err != nil {
		t.Fatalf("Lookup(%q): %v", name, err)
	}
	data, err := readFile(t.Context(), fs, attr.Ino)
	if err != nil {
		t.Fatalf("read %q: %v", name, err)
	}
	return data
}

func TestSnapshotCreateListDelete(t *testing.T) {
	env := newEnv(t)
	a := env.file("a", pattern(30_000, 1))
	env.file("small", []byte("inline"))
	seg := env.segmentsOf(a.Ino)

	if got := env.snapshots(); len(got) != 0 {
		t.Fatalf("snapshots of a new file system: %+v", got)
	}
	snap := env.snapshot("first")
	if snap.Name != "first" || snap.Segments != len(seg) || snap.MetaBytes == 0 || snap.SegmentBytes != 30_000 {
		t.Errorf("snapshot: %+v", snap)
	}
	if got := env.snapshots(); len(got) != 1 || got[0] != snap {
		t.Errorf("snapshots: %+v, want %+v", got, snap)
	}
	want := []string{SnapshotManifestKey(env.opts.FSID, snap.ID), SnapshotMetaKey(env.opts.FSID, snap.ID)}
	if got := env.snapshotObjects(); !slices.Equal(got, want) {
		t.Errorf("objects of the snapshot: %q, want %q", got, want)
	}
	m, err := readSnapshotManifest(t.Context(), env.objs, env.opts.FSID, snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Segments) != 1 || m.Segments[0].ID != seg[0].String() || m.Segments[0].Bytes != 30_000 || m.Name != "first" || m.Meta.Bytes != snap.MetaBytes {
		t.Errorf("manifest: %+v", m)
	}
	if got := env.scanAll(holdPrefix(snap.ID)); len(got) != 1 || !bytes.Equal(got[0].Key, holdKey(snap.ID, seg[0])) {
		t.Errorf("holds: %v", got)
	}
	if r := env.checkStore(true); r.Snapshots != 1 || r.HeldSegments != 1 || r.UnfinishedSnapshots != 0 {
		t.Errorf("check: %d snapshots, %d held segments, %d unfinished", r.Snapshots, r.HeldSegments, r.UnfinishedSnapshots)
	}

	// The file system of the snapshot is the one that was there.
	fs := env.restored(snap.ID)
	wantContent(t, contentOf(t, fs, "a"), pattern(30_000, 1))
	wantContent(t, contentOf(t, fs, "small"), []byte("inline"))

	if err := env.fs.DeleteSnapshot(t.Context(), snap.ID); err != nil {
		t.Fatal(err)
	}
	if err := env.fs.DeleteSnapshot(t.Context(), snap.ID); !errors.Is(err, ErrNoSnapshot) {
		t.Errorf("deleting a snapshot that is gone: %v", err)
	}
	if got := env.snapshots(); len(got) != 0 {
		t.Errorf("snapshots after the deletion: %+v", got)
	}
	if got := env.snapshotObjects(); len(got) != 0 {
		t.Errorf("objects after the deletion: %q", got)
	}
	if got := len(env.scanAll([]byte{kindSnapshot})) + len(env.scanAll([]byte{kindHold})); got != 0 {
		t.Errorf("%d records and holds after the deletion", got)
	}
	env.checkStore(true)

	if _, err := env.fs.CreateSnapshot(t.Context(), "bad\nname"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a name with a control character: %v", err)
	}
}

// A snapshot has what was written to the server, persisted or not.
func TestSnapshotHasBufferedWrites(t *testing.T) {
	env := newEnv(t)
	a := env.create(alice, RootIno, "a", 0o644)
	env.write(alice, a.Ino, 0, pattern(30_000, 5))
	snap := env.snapshot("")
	wantContent(t, contentOf(t, env.restored(snap.ID), "a"), pattern(30_000, 5))
}

// The garbage collection keeps what a snapshot needs, for as long as the
// snapshot is there, and does not rewrite it.
func TestGCKeepsHeldSegments(t *testing.T) {
	env := newEnv(t)
	a := env.file("a", pattern(30_000, 1))
	// A segment of which most is unreferenced, which the run would
	// rewrite.
	b := env.file("b", pattern(30_000, 2))
	env.truncate(alice, b.Ino, 1000)
	held := append(env.segmentsOf(a.Ino), env.segmentsOf(b.Ino)...)
	snap := env.snapshot("")
	env.remove("a")

	for range 2 {
		s := env.gc(eager)
		if s.DeletedSegments != 0 || s.RepackedSegments != 0 || s.HeldSegments != 2 || s.HeldBytes != 60_000 || s.SnapshotPending {
			t.Errorf("a run with a snapshot: %+v", s)
		}
	}
	for _, id := range held {
		if !env.hasSegment(id) {
			t.Errorf("segment %s, which the snapshot needs, is gone", id)
		}
	}
	fs := env.restored(snap.ID)
	wantContent(t, contentOf(t, fs, "a"), pattern(30_000, 1))
	wantContent(t, contentOf(t, fs, "b"), pattern(1000, 2))

	// Without the snapshot they are what they would have been.
	if err := env.fs.DeleteSnapshot(t.Context(), snap.ID); err != nil {
		t.Fatal(err)
	}
	if s := env.gc(eager); s.DeletedSegments != 1 || s.RepackedSegments != 1 || s.HeldSegments != 0 {
		t.Errorf("the run after the deletion: %+v", s)
	}
	if env.hasSegment(held[0]) {
		t.Errorf("segment %s is still there", held[0])
	}
	wantContent(t, env.readAll(alice, b.Ino), pattern(1000, 2))
	env.gc(eager)
	env.checkStore(false)
}

// While a snapshot is being made, its view refers to segments that it does
// not hold yet. A file that is removed then leaves a segment without any
// reference and without a hold, which a run must not delete
// (snapshot_pending_fails of models/snapshot.qnt).
func TestGCDeletesNothingWhileASnapshotIsMade(t *testing.T) {
	env := newEnv(t)
	a := env.file("a", pattern(30_000, 1))
	seg := env.segmentsOf(a.Ino)[0]
	var ran bool
	env.fs.snapshotStep = func(step string) error {
		if step != "view" {
			return nil
		}
		ran = true
		env.remove("a")
		for range 2 {
			if s := env.gc(eager); s.DeletedSegments != 0 || !s.SnapshotPending {
				t.Errorf("a run while a snapshot is made: %+v", s)
			}
		}
		if !env.hasSegment(seg) {
			t.Errorf("segment %s, which the view refers to, is gone", seg)
		}
		return nil
	}
	snap := env.snapshot("")
	if !ran {
		t.Fatal("the step was not reached")
	}
	env.gc(eager)
	wantContent(t, contentOf(t, env.restored(snap.ID), "a"), pattern(30_000, 1))
}

// A run asks what the snapshots need after it has read the extents. A
// snapshot that is made after the run began, of a file that is removed
// right after, holds a segment that the run finds without references
// (snapshot_early_fails of models/snapshot.qnt).
func TestGCAsksForSnapshotsLate(t *testing.T) {
	env := newEnv(t)
	a := env.file("a", pattern(30_000, 1))
	seg := env.segmentsOf(a.Ino)[0]
	var snap Snapshot
	env.fs.gcBeforeScan = func() {
		env.fs.gcBeforeScan = nil
		snap = env.snapshot("")
		env.remove("a")
	}
	if s := env.gc(eager); s.DeletedSegments != 0 || s.HeldSegments != 1 {
		t.Errorf("the run: %+v", s)
	}
	if !env.hasSegment(seg) {
		t.Fatalf("segment %s, which the snapshot needs, is gone", seg)
	}
	wantContent(t, contentOf(t, env.restored(snap.ID), "a"), pattern(30_000, 1))
}

// The holds are committed before the manifest is written, and the manifest
// is the last object (snapshot_manifest_fails of models/snapshot.qnt).
func TestSnapshotOrder(t *testing.T) {
	env := newEnv(t)
	env.file("a", pattern(30_000, 1))
	var steps []string
	env.fs.snapshotStep = func(step string) error {
		steps = append(steps, step)
		states := env.scanAll([]byte{kindSnapshot})
		if len(states) != 1 {
			t.Fatalf("at %q: %d records", step, len(states))
		}
		_, rec, err := decodeSnapshotRecord(states[0].Key, states[0].Value)
		if err != nil {
			t.Fatal(err)
		}
		holds := len(env.scanAll([]byte{kindHold}))
		objects := len(env.snapshotObjects())
		want := map[string][2]int{"pending": {0, 0}, "scan": {0, 0}, "view": {0, 0}, "holds": {1, 0}, "meta": {1, 1}, "manifest": {1, 2}}[step]
		if rec.State != snapshotPending || holds != want[0] || objects != want[1] {
			t.Errorf("at %q: the record is %s, with %d holds and %d objects, want pending, %d and %d", step, rec.State, holds, objects, want[0], want[1])
		}
		if step == "meta" && env.snapshotObjects()[0] != SnapshotMetaKey(env.opts.FSID, SnapshotID(states[0].Key[1:])) {
			t.Errorf("at %q: the object is %q", step, env.snapshotObjects())
		}
		return nil
	}
	env.snapshot("")
	if want := []string{"pending", "scan", "view", "holds", "meta", "manifest"}; !slices.Equal(steps, want) {
		t.Errorf("steps: %q, want %q", steps, want)
	}
}

// A server that goes away while it makes a snapshot leaves a record, holds
// and objects. The next one takes them away, and its garbage collection
// deletes again.
func TestSnapshotCrash(t *testing.T) {
	for _, step := range []string{"pending", "scan", "view", "holds", "meta", "manifest"} {
		for _, crash := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/crash=%t", step, crash), func(t *testing.T) {
				env := newEnv(t)
				a := env.file("a", pattern(30_000, 1))
				seg := env.segmentsOf(a.Ino)[0]
				env.fs.snapshotCrash = crash
				env.fs.snapshotStep = func(s string) error {
					if s == step {
						return errInjected
					}
					return nil
				}
				if _, err := env.fs.CreateSnapshot(t.Context(), "x"); !errors.Is(err, errInjected) {
					t.Fatalf("CreateSnapshot: %v", err)
				}
				if crash {
					if got := len(env.scanAll([]byte{kindSnapshot})); got != 1 {
						t.Fatalf("%d records after the crash, want the pending one", got)
					}
					env.crash()
				}
				if got := len(env.scanAll([]byte{kindSnapshot})) + len(env.scanAll([]byte{kindHold})); got != 0 {
					t.Errorf("%d records and holds are left", got)
				}
				if got := env.snapshotObjects(); len(got) != 0 {
					t.Errorf("objects are left: %q", got)
				}
				if got := env.snapshots(); len(got) != 0 {
					t.Errorf("snapshots: %+v", got)
				}
				env.remove("a")
				if s := env.gc(eager); s.DeletedSegments != 1 || s.SnapshotPending {
					t.Errorf("the run afterwards: %+v", s)
				}
				if env.hasSegment(seg) {
					t.Errorf("segment %s is still there", seg)
				}
				env.checkStore(true)
			})
		}
	}
}

// A snapshot whose objects cannot be written is not there, and leaves
// nothing.
func TestSnapshotUploadFails(t *testing.T) {
	env := newEnv(t)
	env.file("a", pattern(30_000, 1))
	env.failPuts(true)
	if _, err := env.fs.CreateSnapshot(t.Context(), ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("CreateSnapshot: %v", err)
	}
	env.failPuts(false)
	if got := len(env.scanAll([]byte{kindSnapshot})) + len(env.scanAll([]byte{kindHold})) + len(env.snapshotObjects()); got != 0 {
		t.Errorf("%d records, holds and objects are left", got)
	}
	env.snapshot("")
	env.checkStore(true)
}

// A server that goes away while it deletes a snapshot leaves the record:
// the next one goes on, and until then the holds hold.
func TestSnapshotDeleteInterrupted(t *testing.T) {
	env := newEnv(t)
	a := env.file("a", pattern(30_000, 1))
	seg := env.segmentsOf(a.Ino)[0]
	snap := env.snapshot("")
	env.remove("a")
	env.fs.snapshotCrash = true
	env.fs.snapshotStep = func(step string) error {
		if step == "deleted manifest" {
			return errInjected
		}
		return nil
	}
	if err := env.fs.DeleteSnapshot(t.Context(), snap.ID); !errors.Is(err, errInjected) {
		t.Fatalf("DeleteSnapshot: %v", err)
	}
	if got := env.snapshots(); len(got) != 0 {
		t.Errorf("a snapshot that is being deleted is listed: %+v", got)
	}
	if r := env.checkStore(true); r.Snapshots != 0 || r.UnfinishedSnapshots != 1 {
		t.Errorf("check: %d snapshots, %d unfinished", r.Snapshots, r.UnfinishedSnapshots)
	}
	env.crash()
	if got := len(env.scanAll([]byte{kindSnapshot})) + len(env.scanAll([]byte{kindHold})) + len(env.snapshotObjects()); got != 0 {
		t.Errorf("%d records, holds and objects are left", got)
	}
	if s := env.gc(eager); s.DeletedSegments != 1 {
		t.Errorf("the run afterwards: %+v", s)
	}
	if env.hasSegment(seg) {
		t.Errorf("segment %s is still there", seg)
	}
}

// Objects of a snapshot that the metadata does not know are deleted when
// they are old enough; others are left alone.
func TestGCSnapshotStrays(t *testing.T) {
	clock := newTestClock()
	env := newEnv(t, func(o *Options) { o.Now = clock.Now })
	env.file("a", pattern(30_000, 1))
	snap := env.snapshot("")
	stray := NewSnapshotID()
	put := func(key string) {
		if _, err := env.objs.Put(t.Context(), key, strings.NewReader("x"), objstore.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	put(SnapshotMetaKey(env.opts.FSID, stray))
	put(SnapshotManifestKey(env.opts.FSID, stray))
	junk := SnapshotPrefix(env.opts.FSID) + "README"
	put(junk)

	opts := GCOptions{StrayAge: 24 * time.Hour}
	if s := env.gc(opts); s.WaitingStrays != 2 || s.DeletedStrays != 0 {
		t.Errorf("fresh objects: %+v", s)
	}
	clock.advance(25 * time.Hour)
	if s := env.gc(opts); s.WaitingStrays != 0 || s.DeletedStrays != 2 {
		t.Errorf("old objects: %+v", s)
	}
	want := []string{SnapshotManifestKey(env.opts.FSID, snap.ID), SnapshotMetaKey(env.opts.FSID, snap.ID), junk}
	slices.Sort(want)
	if got := env.snapshotObjects(); !slices.Equal(got, want) {
		t.Errorf("objects left: %q, want %q", got, want)
	}
}

// The file system is put back to a snapshot. It keeps the snapshots that
// were made later, and what they need.
func TestSnapshotRestoreInPlace(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	env.file("a", pattern(30_000, 1))
	env.file("b", pattern(30_000, 2))
	// What belongs to a server.
	var b metastore.Batch
	b.Put([]byte{kindClient, 1}, []byte("client"))
	b.Put([]byte{kindOnce, 1}, []byte("result"))
	if err := env.meta.Commit(ctx, &b); err != nil {
		t.Fatal(err)
	}
	identity, err := env.meta.Get(ctx, keyIdentity)
	if err != nil {
		t.Fatal(err)
	}
	first := env.snapshot("first")

	env.remove("a")
	bAttr := env.lookup(alice, RootIno, "b")
	env.write(alice, bAttr.Ino, 0, pattern(30_000, 3))
	env.commit(bAttr.Ino)
	c := env.file("c", pattern(30_000, 4))
	later := env.segmentsOf(c.Ino)[0]
	second := env.snapshot("second")
	// Written after the last snapshot: nothing will need it.
	d := env.file("d", pattern(30_000, 5))
	lost := env.segmentsOf(d.Ino)[0]
	env.gc(eager)

	if err := env.fs.Close(ctx); err != nil {
		t.Fatal(err)
	}
	opts := RestoreOptions{FSID: env.opts.FSID, TempDir: t.TempDir()}
	if _, err := RestoreSnapshot(ctx, env.meta, env.objs, first.ID, opts); !errors.Is(err, ErrExist) {
		t.Fatalf("a restore over a file system, without being told to replace it: %v", err)
	}
	opts.Replace = true
	if _, err := RestoreSnapshot(ctx, env.meta, env.objs, NewSnapshotID(), opts); !errors.Is(err, ErrNoSnapshot) {
		t.Fatalf("a restore of a snapshot that is not there: %v", err)
	}
	stats, err := RestoreSnapshot(ctx, env.meta, env.objs, first.ID, opts)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Segments != 2 || stats.Snapshots != 2 || stats.Keys == 0 {
		t.Errorf("restore: %+v", stats)
	}
	env.open()

	if got := env.names(RootIno); !slices.Equal(got, []string{"a", "b"}) && !slices.Equal(got, []string{"b", "a"}) {
		t.Errorf("names: %q", got)
	}
	wantContent(t, contentOf(t, env.fs, "a"), pattern(30_000, 1))
	wantContent(t, contentOf(t, env.fs, "b"), pattern(30_000, 2))
	if got := len(env.scanAll([]byte{kindClient})) + len(env.scanAll([]byte{kindOnce})); got != 0 {
		t.Errorf("%d records of the server were restored", got)
	}
	if got, err := env.meta.Get(ctx, keyIdentity); err != nil || !bytes.Equal(got, identity) {
		t.Errorf("the identity of the file system changed: %v", err)
	}
	if got := env.snapshots(); len(got) != 2 || got[0] != first || got[1] != second {
		t.Errorf("snapshots: %+v", got)
	}
	env.checkStore(false)

	// What the later snapshot needs is kept, what nothing needs goes.
	for range 2 {
		env.gc(eager)
	}
	if !env.hasSegment(later) {
		t.Fatalf("segment %s, which the later snapshot needs, is gone", later)
	}
	if env.hasSegment(lost) {
		t.Errorf("segment %s, which nothing needs, is still there", lost)
	}
	fs := env.restored(second.ID)
	wantContent(t, contentOf(t, fs, "b"), pattern(30_000, 3))
	wantContent(t, contentOf(t, fs, "c"), pattern(30_000, 4))

	// The file system goes on from where it was put back to.
	env.file("e", pattern(30_000, 6))
	if err := env.fs.DeleteSnapshot(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		env.gc(eager)
	}
	if env.hasSegment(later) {
		t.Errorf("segment %s is still there after its snapshot was deleted", later)
	}
	wantContent(t, contentOf(t, env.fs, "e"), pattern(30_000, 6))
	env.checkStore(false)
}

// A restore that is interrupted leaves a file system that cannot be opened
// until it is restored again.
func TestSnapshotRestoreInterrupted(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	env.file("a", pattern(30_000, 1))
	snap := env.snapshot("")
	env.file("b", pattern(30_000, 2))
	if err := env.fs.Close(ctx); err != nil {
		t.Fatal(err)
	}
	// The mark, the removal of what is there, and then the load.
	for _, failAt := range []int{2, 3} {
		var commits int
		env.disk.SetHook(func(*metastore.Batch) error {
			if commits++; commits == failAt {
				return errInjected
			}
			return nil
		})
		opts := RestoreOptions{FSID: env.opts.FSID, Replace: true, TempDir: t.TempDir()}
		if _, err := RestoreSnapshot(ctx, env.meta, env.objs, snap.ID, opts); !errors.Is(err, errInjected) {
			t.Fatalf("RestoreSnapshot that fails at commit %d: %v", failAt, err)
		}
		env.disk.SetHook(nil)
		if _, err := Open(ctx, env.meta, env.objs, env.opts); !errors.Is(err, ErrRestoring) {
			t.Errorf("Open after a restore that failed at commit %d: %v", failAt, err)
		}
		if err := Mkfs(ctx, env.meta, MkfsOptions{}); !errors.Is(err, ErrRestoring) {
			t.Errorf("Mkfs after a restore that failed at commit %d: %v", failAt, err)
		}
		report, err := Check(ctx, env.meta, env.objs, CheckOptions{FSID: env.opts.FSID})
		if errors.Is(err, ErrNotFormatted) {
			continue
		}
		if err != nil || report.OK() {
			t.Errorf("check after a restore that failed at commit %d: %v, %v", failAt, err, report.Problems)
		}
	}
	// Restoring again needs no leave: nothing is there to replace.
	if _, err := RestoreSnapshot(ctx, env.meta, env.objs, snap.ID, RestoreOptions{FSID: env.opts.FSID, TempDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	env.open()
	if got := env.names(RootIno); !slices.Equal(got, []string{"a"}) {
		t.Errorf("names: %q", got)
	}
	wantContent(t, contentOf(t, env.fs, "a"), pattern(30_000, 1))
	env.checkStore(false)
}

// copyObjects copies the objects with a prefix to another store, except
// those that skip names.
func copyObjects(t *testing.T, src, dst objstore.Store, prefix string, skip func(key string) bool) {
	t.Helper()
	for info, err := range src.List(t.Context(), prefix) {
		if err != nil {
			t.Fatal(err)
		}
		if skip != nil && skip(info.Key) {
			continue
		}
		rc, _, err := src.Get(t.Context(), info.Key)
		if err != nil {
			t.Fatal(err)
		}
		_, err = dst.Put(t.Context(), info.Key, rc, objstore.PutOptions{})
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
}

// A copy of the bucket has the segments and the snapshots, and no metadata.
// A snapshot is restored there once all of it has arrived.
func TestSnapshotRestoreInACopy(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	a := env.file("a", pattern(30_000, 1))
	env.file("b", pattern(30_000, 2))
	seg := env.segmentsOf(a.Ino)[0]
	snap := env.snapshot("nightly")
	fsid := env.opts.FSID
	ropts := RestoreOptions{FSID: fsid, TempDir: t.TempDir()}

	list := func(dst objstore.Store) *BucketSnapshot {
		t.Helper()
		snaps, err := BucketSnapshots(ctx, dst, fsid)
		if err != nil {
			t.Fatal(err)
		}
		if len(snaps) != 1 || snaps[0].ID != snap.ID {
			t.Fatalf("snapshots of the copy: %+v", snaps)
		}
		return snaps[0]
	}
	notRestored := func(dst objstore.Store) {
		t.Helper()
		meta := memstore.Open(memstore.NewDisk())
		if _, err := RestoreSnapshot(ctx, meta, dst, snap.ID, ropts); err == nil {
			t.Error("a snapshot that is not complete was restored")
		}
		if v, err := meta.Get(ctx, keyRestoring); err != nil || v != nil {
			t.Errorf("the restore that was refused changed the store: %q, %v", v, err)
		}
	}

	// A segment has not arrived yet.
	dst := objstore.NewMemory()
	copyObjects(t, env.objs, dst, fsid+"/seg/", func(key string) bool { return key == segment.Key(fsid, seg) })
	copyObjects(t, env.objs, dst, SnapshotPrefix(fsid), nil)
	if s := list(dst); s.Complete() || s.MissingSegments != 1 || !s.MetaArrived || s.Manifest == nil {
		t.Errorf("without a segment: %+v", s)
	}
	notRestored(dst)

	// The metadata has not arrived yet.
	dst = objstore.NewMemory()
	copyObjects(t, env.objs, dst, fsid+"/seg/", nil)
	copyObjects(t, env.objs, dst, SnapshotPrefix(fsid), func(key string) bool { return strings.HasSuffix(key, "/meta") })
	if s := list(dst); s.Complete() || s.MissingSegments != 0 || s.MetaArrived {
		t.Errorf("without the metadata: %+v", s)
	}
	notRestored(dst)

	// The manifest has not arrived yet.
	dst = objstore.NewMemory()
	copyObjects(t, env.objs, dst, fsid+"/seg/", nil)
	copyObjects(t, env.objs, dst, SnapshotPrefix(fsid), func(key string) bool { return strings.HasSuffix(key, "/manifest") })
	if s := list(dst); s.Complete() || s.Manifest != nil {
		t.Errorf("without the manifest: %+v", s)
	}
	notRestored(dst)

	// All of it.
	copyObjects(t, env.objs, dst, SnapshotPrefix(fsid), nil)
	if s := list(dst); !s.Complete() || s.Manifest.Name != "nightly" || !s.Time().Equal(snap.Time) {
		t.Errorf("with everything: %+v", s)
	}
	meta := memstore.Open(memstore.NewDisk())
	if _, err := RestoreSnapshot(ctx, meta, dst, snap.ID, ropts); err != nil {
		t.Fatal(err)
	}
	fs, err := Open(ctx, meta, dst, env.opts)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Close(context.Background())
	wantContent(t, contentOf(t, fs, "a"), pattern(30_000, 1))
	wantContent(t, contentOf(t, fs, "b"), pattern(30_000, 2))
	// It is a file system of its own from here on.
	if snaps, err := fs.Snapshots(ctx); err != nil || len(snaps) != 1 || snaps[0] != snap {
		t.Errorf("snapshots of the restored file system: %+v, %v", snaps, err)
	}
	if _, err := fs.GC(ctx, eager); err != nil {
		t.Fatal(err)
	}
	report, err := Check(ctx, meta, dst, CheckOptions{FSID: fsid, VerifyData: true})
	if err != nil || !report.OK() {
		t.Errorf("check of the restored copy: %v, %v", err, report.Problems)
	}

	// Metadata that is that of a file system, and not what the manifest
	// says: one value differs.
	rc, _, err := dst.Get(ctx, SnapshotMetaKey(fsid, snap.ID))
	if err != nil {
		t.Fatal(err)
	}
	var other bytes.Buffer
	w, err := newDumpWriter(&other)
	if err != nil {
		t.Fatal(err)
	}
	_, err = readDump(rc, func(key, value []byte) error {
		if bytes.Equal(key, keyNextIno) {
			value[len(value)-1]++
		}
		return w.put(key, value)
	})
	rc.Close()
	if err := errors.Join(err, w.close()); err != nil {
		t.Fatal(err)
	}
	// Of whatever size it is now: the manifest says the same, and only
	// the checksum tells.
	m, err := readSnapshotManifest(ctx, dst, fsid, snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	m.Meta.Bytes = int64(other.Len())
	manifest, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dst.Put(ctx, SnapshotManifestKey(fsid, snap.ID), bytes.NewReader(manifest), objstore.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := dst.Put(ctx, SnapshotMetaKey(fsid, snap.ID), &other, objstore.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreSnapshot(ctx, memstore.Open(memstore.NewDisk()), dst, snap.ID, ropts); !errors.Is(err, ErrCorrupt) {
		t.Errorf("a restore of metadata that was changed: %v", err)
	}
}

// idAt returns the ID of a segment or a snapshot that was made at a time.
func idAt(at time.Time, n byte) segment.ID {
	var id segment.ID
	var ts [8]byte
	binary.BigEndian.PutUint64(ts[:], uint64(at.UnixMilli()))
	copy(id[:6], ts[2:])
	id[15] = n
	return id
}

// copyOf makes what a copy of a bucket holds: segments, and snapshots that
// name some of them.
type copyOf struct {
	t    *testing.T
	objs *objstore.Memory
	fsid string
}

func (c *copyOf) put(key string, data []byte) {
	c.t.Helper()
	if _, err := c.objs.Put(c.t.Context(), key, bytes.NewReader(data), objstore.PutOptions{}); err != nil {
		c.t.Fatal(err)
	}
}

func (c *copyOf) segment(id segment.ID) { c.put(segment.Key(c.fsid, id), make([]byte, 100)) }

// snapshot puts the objects of a snapshot that names the segments: all of
// them, or only the manifest, or only the metadata.
func (c *copyOf) snapshot(at time.Time, n byte, manifest, meta bool, segs ...segment.ID) SnapshotID {
	c.t.Helper()
	id := SnapshotID(idAt(at, n))
	m := SnapshotManifest{Version: snapshotManifestVersion, ID: id.Key(), FSID: c.fsid, Time: at, Meta: SnapshotMeta{Bytes: 10}}
	for _, s := range segs {
		m.Segments = append(m.Segments, SnapshotSegment{ID: s.String(), Bytes: 100})
	}
	if manifest {
		data, err := json.Marshal(m)
		if err != nil {
			c.t.Fatal(err)
		}
		c.put(SnapshotManifestKey(c.fsid, id), data)
	}
	if meta {
		c.put(SnapshotMetaKey(c.fsid, id), make([]byte, 10))
	}
	return id
}

func (c *copyOf) has(key string) bool {
	c.t.Helper()
	_, err := c.objs.Head(c.t.Context(), key)
	if err != nil && !errors.Is(err, objstore.ErrNotFound) {
		c.t.Fatal(err)
	}
	return err == nil
}

func TestPruneBucket(t *testing.T) {
	ctx := t.Context()
	c := &copyOf{t: t, objs: objstore.NewMemory(), fsid: "fs-test"}
	day := 24 * time.Hour
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	t1, t2, t3 := t0.Add(10*day), t0.Add(20*day), t0.Add(30*day)

	only1 := idAt(t0, 1)          // of the first snapshot only
	shared := idAt(t0, 2)         // of all snapshots
	only2 := idAt(t1.Add(day), 3) // of the second only
	only3 := idAt(t2.Add(day), 4) // of the third only
	// Of no snapshot: written and removed between two of them.
	between := idAt(t2.Add(day), 5)
	// Of no snapshot yet: uploaded a minute before the third snapshot
	// read the metadata, and referred to after. The fourth names it
	// (snapshot_margin_fails of models/snapshot.qnt).
	inFlight := idAt(t3.Add(-time.Minute), 6)
	// The same, of a snapshot whose manifest has not arrived: nothing
	// that is there names it.
	unnamed := idAt(t3.Add(-time.Minute), 9)
	after := idAt(t3.Add(time.Hour), 7)   // written after the third
	missing := idAt(t3.Add(time.Hour), 8) // has not arrived
	for _, id := range []segment.ID{only1, shared, only2, only3, between, inFlight, unnamed, after} {
		c.segment(id)
	}
	s1 := c.snapshot(t1, 1, true, true, only1, shared)
	s2 := c.snapshot(t2, 2, true, true, shared, only2)
	s3 := c.snapshot(t3, 3, true, true, shared, only3)
	// The fourth is not complete: a segment of it has not arrived.
	s4 := c.snapshot(t3.Add(2*time.Hour), 4, true, true, shared, inFlight, after, missing)
	// One that never became complete, long ago, and one that has only
	// its metadata yet.
	old := c.snapshot(t1.Add(day), 5, true, false, shared)
	arriving := c.snapshot(t3.Add(3*time.Hour), 6, false, true)

	if _, err := PruneBucket(ctx, c.objs, c.fsid, PruneOptions{Keep: 0, Margin: day}); !errors.Is(err, ErrInvalid) {
		t.Errorf("keeping no snapshot: %v", err)
	}
	want := PruneStats{KeptSnapshots: 4, DeletedSnapshots: 2, KeptSegments: 6, DeletedSegments: 2, DeletedBytes: 200}
	dry, err := PruneBucket(ctx, c.objs, c.fsid, PruneOptions{Keep: 2, Margin: day, DryRun: true})
	if err != nil || dry != want {
		t.Errorf("a dry run: %+v, %v, want %+v", dry, err, want)
	}
	if !c.has(SnapshotManifestKey(c.fsid, s1)) || !c.has(segment.Key(c.fsid, only1)) {
		t.Fatal("the dry run deleted")
	}
	got, err := PruneBucket(ctx, c.objs, c.fsid, PruneOptions{Keep: 2, Margin: day})
	if err != nil || got != want {
		t.Errorf("keeping two: %+v, %v, want %+v", got, err, want)
	}
	for _, tc := range []struct {
		what string
		key  string
		want bool
	}{
		{"the manifest of the first snapshot", SnapshotManifestKey(c.fsid, s1), false},
		{"the metadata of the first snapshot", SnapshotMetaKey(c.fsid, s1), false},
		{"the manifest of the old snapshot that is not complete", SnapshotManifestKey(c.fsid, old), false},
		{"the second snapshot", SnapshotManifestKey(c.fsid, s2), true},
		{"the third snapshot", SnapshotManifestKey(c.fsid, s3), true},
		{"the fourth snapshot, which is not complete", SnapshotManifestKey(c.fsid, s4), true},
		{"the snapshot that is arriving", SnapshotMetaKey(c.fsid, arriving), true},
		{"the segment of the first snapshot only", segment.Key(c.fsid, only1), false},
		{"the segment of all snapshots", segment.Key(c.fsid, shared), true},
		{"the segment of the second snapshot", segment.Key(c.fsid, only2), true},
		{"the segment of the third snapshot", segment.Key(c.fsid, only3), true},
		{"the old segment of no snapshot", segment.Key(c.fsid, between), false},
		{"the segment that was in flight", segment.Key(c.fsid, inFlight), true},
		{"the segment that was in flight and that nothing names yet", segment.Key(c.fsid, unnamed), true},
		{"the segment that is newer than the snapshots", segment.Key(c.fsid, after), true},
	} {
		if c.has(tc.key) != tc.want {
			t.Errorf("%s is there: %t, want %t", tc.what, !tc.want, tc.want)
		}
	}

	// The fourth becomes complete, and is the only one to keep. What
	// was in flight when the third was made is named by it.
	c.segment(missing)
	want = PruneStats{KeptSnapshots: 2, DeletedSnapshots: 2, KeptSegments: 5, DeletedSegments: 2, DeletedBytes: 200}
	if got, err := PruneBucket(ctx, c.objs, c.fsid, PruneOptions{Keep: 1, Margin: day}); err != nil || got != want {
		t.Errorf("keeping one: %+v, %v, want %+v", got, err, want)
	}
	snaps, err := BucketSnapshots(ctx, c.objs, c.fsid)
	if err != nil {
		t.Fatal(err)
	}
	if len(snaps) != 2 || snaps[0].ID != s4 || !snaps[0].Complete() || snaps[1].ID != arriving {
		t.Errorf("snapshots left: %+v", snaps)
	}
	for _, id := range []segment.ID{shared, inFlight, unnamed, after, missing} {
		if !c.has(segment.Key(c.fsid, id)) {
			t.Errorf("segment %s, which the snapshot that is kept needs, is gone", id)
		}
	}

	// Without a complete snapshot nothing is deleted.
	empty := &copyOf{t: t, objs: objstore.NewMemory(), fsid: "fs-test"}
	empty.segment(only1)
	empty.snapshot(t1, 1, true, true, only1, shared)
	if _, err := PruneBucket(ctx, empty.objs, empty.fsid, PruneOptions{Keep: 1}); !errors.Is(err, ErrNoCompleteSnapshot) {
		t.Errorf("pruning without a complete snapshot: %v", err)
	}
	if !empty.has(segment.Key(empty.fsid, only1)) {
		t.Error("pruning without a complete snapshot deleted a segment")
	}
}

func TestSnapshotDump(t *testing.T) {
	var buf bytes.Buffer
	w, err := newDumpWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	type kv struct{ k, v string }
	want := []kv{{"Ia", "1"}, {"Ib", ""}, {"Ic", strings.Repeat("x", 100_000)}}
	for _, e := range want {
		if err := w.put([]byte(e.k), []byte(e.v)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	var got []kv
	n, err := readDump(bytes.NewReader(buf.Bytes()), func(k, v []byte) error {
		got = append(got, kv{string(k), string(v)})
		return nil
	})
	if err != nil || n != 3 || !slices.Equal(got, want) {
		t.Errorf("read %d keys: %v", n, err)
	}
	none := func(k, v []byte) error { return nil }
	data := buf.Bytes()
	for _, cut := range []int{0, 5, len(dumpMagic), len(data) / 2, len(data) - 1} {
		if _, err := readDump(bytes.NewReader(data[:cut]), none); !errors.Is(err, ErrCorrupt) {
			t.Errorf("a dump cut at %d of %d bytes: %v", cut, len(data), err)
		}
	}
	damaged := slices.Clone(data)
	damaged[len(damaged)/2] ^= 0x40
	if _, err := readDump(bytes.NewReader(damaged), none); !errors.Is(err, ErrCorrupt) {
		t.Errorf("a damaged dump: %v", err)
	}
	if _, err := readDump(io.MultiReader(bytes.NewReader(data), strings.NewReader("x")), none); !errors.Is(err, ErrCorrupt) {
		t.Errorf("a dump with data after its end: %v", err)
	}
}

// The check finds a snapshot that cannot be restored.
func TestCheckSnapshots(t *testing.T) {
	problems := func(env *testEnv) string {
		t.Helper()
		report, err := Check(t.Context(), env.meta, env.objs, CheckOptions{FSID: env.opts.FSID, VerifyData: true})
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(report.Problems, "\n")
	}
	setup := func(t *testing.T) (*testEnv, Snapshot, segment.ID) {
		env := newEnv(t)
		a := env.file("a", pattern(30_000, 1))
		seg := env.segmentsOf(a.Ino)[0]
		snap := env.snapshot("")
		env.remove("a")
		if p := problems(env); p != "" {
			t.Fatalf("problems before anything was damaged: %s", p)
		}
		return env, snap, seg
	}
	commit := func(env *testEnv, fn func(b *metastore.Batch)) {
		t.Helper()
		var b metastore.Batch
		fn(&b)
		if err := env.meta.Commit(t.Context(), &b); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name   string
		damage func(env *testEnv, snap Snapshot, seg segment.ID)
		want   string
	}{
		{"segment", func(env *testEnv, snap Snapshot, seg segment.ID) {
			if err := env.objs.Delete(t.Context(), segment.Key(env.opts.FSID, seg)); err != nil {
				t.Fatal(err)
			}
		}, "is needed, but its object"},
		{"record of the segment", func(env *testEnv, snap Snapshot, seg segment.ID) {
			commit(env, func(b *metastore.Batch) {
				for _, kv := range env.scanAll(segmentKey(seg)) {
					b.Delete(kv.Key)
				}
			})
		}, "a snapshot needs segment"},
		{"hold", func(env *testEnv, snap Snapshot, seg segment.ID) {
			commit(env, func(b *metastore.Batch) { b.Delete(holdKey(snap.ID, seg)) })
		}, "holds 0 segments, its manifest names 1"},
		{"record of the snapshot", func(env *testEnv, snap Snapshot, seg segment.ID) {
			commit(env, func(b *metastore.Batch) { b.Delete(snapshotKey(snap.ID)) })
		}, "which has no record"},
		{"manifest", func(env *testEnv, snap Snapshot, seg segment.ID) {
			if err := env.objs.Delete(t.Context(), SnapshotManifestKey(env.opts.FSID, snap.ID)); err != nil {
				t.Fatal(err)
			}
		}, "has no manifest"},
		{"metadata", func(env *testEnv, snap Snapshot, seg segment.ID) {
			if err := env.objs.Delete(t.Context(), SnapshotMetaKey(env.opts.FSID, snap.ID)); err != nil {
				t.Fatal(err)
			}
		}, "has no metadata"},
		{"content of the metadata", func(env *testEnv, snap Snapshot, seg segment.ID) {
			key := SnapshotMetaKey(env.opts.FSID, snap.ID)
			rc, _, err := env.objs.Get(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			data, _ := io.ReadAll(rc)
			rc.Close()
			data[len(data)/2] ^= 1
			if _, err := env.objs.Put(t.Context(), key, bytes.NewReader(data), objstore.PutOptions{}); err != nil {
				t.Fatal(err)
			}
		}, "snapshot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, snap, seg := setup(t)
			tc.damage(env, snap, seg)
			if p := problems(env); !strings.Contains(p, tc.want) {
				t.Errorf("problems: %q, want one with %q", p, tc.want)
			}
		})
	}
}

// Snapshots of a file system that is written to, with the garbage
// collection at work: each is a consistent file system with all its data,
// whatever happened while it was made and since.
func TestSnapshotsUnderLoad(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	const writers = 4
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var changes atomic.Int64
	// A file holds one pattern, from its first byte to its last, in a
	// version that it names: a snapshot must never show a mix.
	for w := range writers {
		wg.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				name := fmt.Sprintf("w%d-%d", w, i%3)
				attr, created, err := tCreate(env.fs, ctx, alice, RootIno, name, 0o644, false)
				if err != nil {
					t.Errorf("create %s: %v", name, err)
					return
				}
				if !created && i%5 == 0 {
					if err := tRemove(env.fs, ctx, alice, RootIno, name); err != nil {
						t.Errorf("remove %s: %v", name, err)
						return
					}
					changes.Add(1)
					continue
				}
				data := pattern(20_000+w*1000, byte(i))
				if err := env.fs.Write(ctx, alice, attr.Ino, 0, data, false); err != nil {
					t.Errorf("write %s: %v", name, err)
					return
				}
				if err := env.fs.Commit(ctx, Cred{}, attr.Ino); err != nil {
					t.Errorf("commit %s: %v", name, err)
					return
				}
				changes.Add(1)
			}
		})
	}
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := env.fs.GC(ctx, eager); err != nil {
				t.Errorf("GC: %v", err)
				return
			}
		}
	})
	// Each snapshot is made after the files changed some more.
	var snaps []Snapshot
	var seen int64
	for range 6 {
		deadline := time.Now().Add(time.Minute)
		for changes.Load() < seen+20 && time.Now().Before(deadline) && !t.Failed() {
			time.Sleep(time.Millisecond)
		}
		if got := changes.Load(); got < seen+20 {
			close(stop)
			wg.Wait()
			t.Fatalf("the writers made %d changes since the last snapshot", got-seen)
		}
		seen = changes.Load()
		snaps = append(snaps, env.snapshot(""))
		// The oldest goes while the others stay.
		if len(snaps) == 4 {
			if err := env.fs.DeleteSnapshot(ctx, snaps[0].ID); err != nil {
				t.Errorf("DeleteSnapshot: %v", err)
			}
			snaps = snaps[1:]
		}
	}
	close(stop)
	wg.Wait()
	for range 2 {
		env.gc(eager)
	}
	if got := env.snapshots(); !slices.Equal(got, snaps) {
		t.Errorf("snapshots: %+v, want %+v", got, snaps)
	}
	for _, snap := range snaps {
		// restored checks the file system, with the data of every
		// extent.
		fs := env.restored(snap.ID)
		entries, _, err := fs.ReadDir(ctx, root, RootIno, 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		for _, de := range entries {
			data := contentOf(t, fs, de.Name)
			if len(data) == 0 {
				// Created, and not written yet.
				continue
			}
			var w int
			fmt.Sscanf(de.Name, "w%d-", &w)
			wantContent(t, data, pattern(20_000+w*1000, data[0]))
		}
	}
	env.checkStore(false)
	for _, snap := range snaps {
		if err := env.fs.DeleteSnapshot(ctx, snap.ID); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		env.gc(eager)
	}
	if r := env.checkStore(false); r.Snapshots != 0 || r.HeldSegments != 0 {
		t.Errorf("check after all snapshots were deleted: %d snapshots, %d held segments", r.Snapshots, r.HeldSegments)
	}
}

// A snapshot is the file system of one moment, whatever is written while
// the metadata is read: in memory, and in SQLite, where the view is a read
// transaction beside the writer.
func TestSnapshotIsOfOneMoment(t *testing.T) {
	t.Run("memory", func(t *testing.T) { testSnapshotIsOfOneMoment(t, newEnv(t)) })
	t.Run("sqlite", func(t *testing.T) { testSnapshotIsOfOneMoment(t, newFaultyEnv(t)) })
}

func testSnapshotIsOfOneMoment(t *testing.T, env *testEnv) {
	env.file("a", pattern(30_000, 1))
	// The metadata is read a key at a time, and all of the file system
	// changes after the first.
	env.fs.scanPageSize = 1
	var snap Snapshot
	env.fs.snapshotStep = func(step string) error {
		if step == "scan" {
			a := env.lookup(alice, RootIno, "a")
			env.write(alice, a.Ino, 0, pattern(30_000, 2))
			env.commit(a.Ino)
			env.file("b", pattern(30_000, 3))
		}
		return nil
	}
	snap = env.snapshot("moment")
	env.fs.scanPageSize = scanPageSize
	fs := env.restored(snap.ID)
	wantContent(t, contentOf(t, fs, "a"), pattern(30_000, 1))
	if _, err := fs.Lookup(t.Context(), root, RootIno, "b"); !errors.Is(err, ErrNotExist) {
		t.Errorf("a file that was created after the view: %v", err)
	}
	wantContent(t, contentOf(t, env.fs, "a"), pattern(30_000, 2))
	env.gc(eager)
	env.checkStore(false)
}

// TestSnapshotID checks the two forms of an ID: a UUID for people, and 32
// hex digits in keys, which is what the IDs of before were.
func TestSnapshotID(t *testing.T) {
	before := time.Now()
	id := NewSnapshotID()
	if v := id[6] >> 4; v != 7 {
		t.Errorf("version %d, want 7", v)
	}
	if v := id[8] >> 6; v != 0b10 {
		t.Errorf("variant %b, want 10", v)
	}
	if d := id.Time().Sub(before); d < -time.Millisecond || d > time.Minute {
		t.Errorf("the time of the ID is %v, made at %v", id.Time(), before)
	}
	s, key := id.String(), id.Key()
	if len(s) != 36 || strings.ReplaceAll(s, "-", "") != key || len(key) != 32 {
		t.Errorf("String %q, Key %q", s, key)
	}
	if next := NewSnapshotID(); next.Key() <= key {
		t.Errorf("%s was made after %s and does not sort after it", next, id)
	}
	for _, form := range []string{s, key, strings.ToUpper(s)} {
		if got, err := ParseSnapshotID(form); err != nil || got != id {
			t.Errorf("ParseSnapshotID(%q) = %s, %v", form, got, err)
		}
	}
	// An ID of before it was a UUID: any bits where the version is.
	old := SnapshotID(idAt(before, 0xff))
	if got, err := ParseSnapshotID(old.String()); err != nil || got != old {
		t.Errorf("an ID of before: %s, %v", got, err)
	}
	if got, err := parseSnapshotKey(old.Key()); err != nil || got != old {
		t.Errorf("the key of an ID of before: %s, %v", got, err)
	}
	// What is stored is the 32 digits and nothing else.
	if _, err := parseSnapshotKey(s); err == nil {
		t.Error("a UUID with hyphens was taken for a key")
	}
	for _, bad := range []string{"", "nothing", key[:31], s + "0"} {
		if _, err := ParseSnapshotID(bad); err == nil {
			t.Errorf("ParseSnapshotID(%q) succeeded", bad)
		}
	}
	if got, want := SnapshotMetaKey("fs", id), "fs/snap/"+key+"/meta"; got != want {
		t.Errorf("SnapshotMetaKey = %q, want %q", got, want)
	}
}
