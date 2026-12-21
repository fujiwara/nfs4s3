package vfs

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/blockcache"
	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
	"github.com/fujiwara/nfs4s3/internal/segment"
)

// eager deletes and repacks at once.
var eager = GCOptions{RepackThreshold: 0.5}

func (e *testEnv) gc(opts GCOptions) GCStats {
	e.t.Helper()
	stats, err := e.fs.GC(e.t.Context(), opts)
	if err != nil {
		e.t.Fatalf("GC: %v", err)
	}
	return stats
}

// segmentObjects returns the keys of the objects under the segment prefix.
func (e *testEnv) segmentObjects() []string {
	e.t.Helper()
	var keys []string
	for info, err := range e.objs.List(e.t.Context(), e.opts.FSID+"/seg/") {
		if err != nil {
			e.t.Fatal(err)
		}
		keys = append(keys, info.Key)
	}
	return keys
}

// testClock is a clock that tests move.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock() *testClock { return &testClock{now: time.Now()} }

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func TestGCUnreferencedSegments(t *testing.T) {
	clock := newTestClock()
	env := newEnv(t, func(o *Options) { o.Now = clock.Now })
	opts := GCOptions{Grace: time.Hour}

	a := env.create(alice, RootIno, "a", 0o644)
	env.write(alice, a.Ino, 0, pattern(20_000, 1))
	env.commit(a.Ino)
	b := env.create(alice, RootIno, "b", 0o644)
	env.write(alice, b.Ino, 0, pattern(30_000, 2))
	env.commit(b.Ino)
	if s := env.gc(opts); s.Segments != 2 || s.LiveBytes != 50_000 || s.DeletedSegments != 0 || s.WaitingSegments != 0 || s.LiveRatio[10] != 2 {
		t.Errorf("with everything referenced: %+v", s)
	}

	// Overwriting a file entirely and removing another leaves their
	// segments without references.
	env.write(alice, a.Ino, 0, pattern(20_000, 3))
	env.commit(a.Ino)
	if _, err := env.fs.Remove(t.Context(), alice, RootIno, "b"); err != nil {
		t.Fatal(err)
	}
	if s := env.gc(opts); s.Segments != 3 || s.WaitingSegments != 2 || s.DeletedSegments != 0 || s.LiveRatio[0] != 2 {
		t.Errorf("first run after: %+v", s)
	}
	clock.advance(59 * time.Minute)
	if s := env.gc(opts); s.WaitingSegments != 2 || s.DeletedSegments != 0 {
		t.Errorf("before the grace time is over: %+v", s)
	}
	if n := len(env.segmentObjects()); n != 3 {
		t.Errorf("%d objects, want 3", n)
	}
	clock.advance(2 * time.Minute)
	if s := env.gc(opts); s.WaitingSegments != 0 || s.DeletedSegments != 2 || s.DeletedBytes != 50_000 {
		t.Errorf("after the grace time: %+v", s)
	}
	if n := len(env.segmentObjects()); n != 1 {
		t.Errorf("%d objects, want 1", n)
	}
	if s := env.gc(opts); s.Segments != 1 || s.DeletedSegments != 0 {
		t.Errorf("a run with nothing to do: %+v", s)
	}
	wantContent(t, env.readAll(alice, a.Ino), pattern(20_000, 3))
	if r := env.checkStore(true); r.Segments != 1 || r.DeadSegments != 0 {
		t.Errorf("check: %+v", r)
	}
	if last, ok := env.fs.LastGC(); !ok || last.Segments != 1 {
		t.Errorf("LastGC = %+v, %v", last, ok)
	}
}

// TestGCDeleteInterrupted stops the deletion of a segment between its
// object and its records.
func TestGCDeleteInterrupted(t *testing.T) {
	env := newEnv(t)
	a := env.create(alice, RootIno, "a", 0o644)
	env.write(alice, a.Ino, 0, pattern(20_000, 1))
	env.commit(a.Ino)
	env.truncate(alice, a.Ino, 0)

	stop := errors.New("stopped")
	env.disk.SetHook(func(*metastore.Batch) error { return stop })
	if _, err := env.fs.GC(t.Context(), eager); !errors.Is(err, stop) {
		t.Fatalf("GC = %v", err)
	}
	env.disk.SetHook(nil)
	if n := len(env.segmentObjects()); n != 0 {
		t.Fatalf("%d objects, want 0", n)
	}
	// The record of a segment without an object and without
	// references is no problem, and the next run removes it.
	if r := env.checkStore(true); r.Segments != 1 || r.DeadSegments != 1 {
		t.Errorf("check: %+v", r)
	}
	if s := env.gc(eager); s.DeletedSegments != 1 {
		t.Errorf("second run: %+v", s)
	}
	if r := env.checkStore(true); r.Segments != 0 {
		t.Errorf("check: %+v", r)
	}
}

func TestGCStrayObjects(t *testing.T) {
	clock := newTestClock()
	env := newEnv(t, func(o *Options) { o.Now = clock.Now })
	a := env.create(alice, RootIno, "a", 0o644)
	env.write(alice, a.Ino, 0, pattern(20_000, 1))
	env.commit(a.Ino)

	// What a server leaves behind that stops after an upload.
	w, err := segment.NewWriter(env.opts.FSID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Append(a.Ino, 0, pattern(5000, 2)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Upload(t.Context(), env.objs); err != nil {
		t.Fatal(err)
	}
	// Something that is no segment is left alone.
	junk := env.opts.FSID + "/seg/00/README"
	if _, err := env.objs.Put(t.Context(), junk, strings.NewReader("x"), objstore.PutOptions{}); err != nil {
		t.Fatal(err)
	}

	opts := GCOptions{StrayAge: 24 * time.Hour}
	if s := env.gc(opts); s.WaitingStrays != 1 || s.DeletedStrays != 0 {
		t.Errorf("a fresh stray object: %+v", s)
	}
	clock.advance(25 * time.Hour)
	if s := env.gc(opts); s.WaitingStrays != 0 || s.DeletedStrays != 1 {
		t.Errorf("an old stray object: %+v", s)
	}
	// The junk and the segment of the file, in whatever order their
	// names put them.
	keys := env.segmentObjects()
	if len(keys) != 2 || !slices.Contains(keys, junk) {
		t.Errorf("objects left: %q", keys)
	}
	wantContent(t, env.readAll(alice, a.Ino), pattern(20_000, 1))
}

func TestGCRepack(t *testing.T) {
	env := newEnv(t, func(o *Options) {
		o.GroupCommitWindow = 100 * time.Millisecond
		o.Uploaders = 1
	})
	ctx := t.Context()
	const files = 8
	inos := make([]uint64, files)
	for i := range inos {
		inos[i] = env.create(alice, RootIno, fmt.Sprint("f", i), 0o644).Ino
		env.write(alice, inos[i], 0, pattern(10_000, byte(i)))
	}
	if err := env.fs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(env.segmentObjects()); n != 1 {
		t.Fatalf("%d segments, want the files to share one", n)
	}
	old := env.segmentObjects()[0]

	// Remove most files, and overwrite the middle of one that stays, so
	// that it refers to parts of its record.
	for i := 2; i < files; i++ {
		if _, err := env.fs.Remove(ctx, alice, RootIno, fmt.Sprint("f", i)); err != nil {
			t.Fatal(err)
		}
	}
	env.write(alice, inos[1], 4000, []byte("in the middle"))
	env.commit(inos[1])
	want1 := pattern(10_000, 1)
	copy(want1[4000:], "in the middle")

	// A segment that is used for more than the threshold stays.
	if s := env.gc(GCOptions{RepackThreshold: 0.1}); s.RepackedSegments != 0 {
		t.Errorf("above the threshold: %+v", s)
	}
	s := env.gc(eager)
	if s.RepackedSegments != 1 || s.RepackedBytes != 20_000-13 || s.SkippedBytes != 0 || s.LiveRatio[2] != 1 {
		t.Errorf("repack: %+v", s)
	}
	wantContent(t, env.readAll(alice, inos[0]), pattern(10_000, 0))
	wantContent(t, env.readAll(alice, inos[1]), want1)
	env.checkStore(true)

	// The old segment is unreferenced now and goes in the next run.
	s = env.gc(eager)
	if s.DeletedSegments != 1 || s.RepackedSegments != 0 || s.Segments != 2 {
		t.Errorf("run after the repack: %+v", s)
	}
	for _, key := range env.segmentObjects() {
		if key == old {
			t.Error("the old segment is still there")
		}
	}
	// What is left is fully used.
	if s := env.gc(eager); s.Segments != 1 || s.LiveBytes != s.SegmentBytes || s.LiveRatio[10] != 1 {
		t.Errorf("last run: %+v", s)
	}
	env.reopen()
	wantContent(t, env.readAll(alice, inos[0]), pattern(10_000, 0))
	wantContent(t, env.readAll(alice, inos[1]), want1)
	env.checkStore(true)
}

// TestGCRepackLimit checks that a run copies no more than it may, and
// starts with the segments that are used least.
func TestGCRepackLimit(t *testing.T) {
	env := newEnv(t)
	var inos []uint64
	for i, keep := range []int{3000, 1000, 2000} {
		a := env.create(alice, RootIno, fmt.Sprint("f", i), 0o644)
		env.write(alice, a.Ino, 0, pattern(10_000, byte(i)))
		env.commit(a.Ino)
		env.truncate(alice, a.Ino, uint64(keep))
		inos = append(inos, a.Ino)
	}
	s := env.gc(GCOptions{RepackThreshold: 0.5, RepackLimit: 3500})
	if s.RepackedSegments != 2 || s.RepackedBytes != 3000 {
		t.Errorf("limited run: %+v", s)
	}
	s = env.gc(eager)
	if s.RepackedSegments != 1 || s.RepackedBytes != 3000 || s.DeletedSegments != 2 {
		t.Errorf("next run: %+v", s)
	}
	for i, keep := range []int{3000, 1000, 2000} {
		wantContent(t, env.readAll(alice, inos[i]), pattern(10_000, byte(i))[:keep])
	}
	env.gc(eager)
	env.checkStore(true)
}

// TestGCRepackRace changes files while their data is being copied.
func TestGCRepackRace(t *testing.T) {
	env := newEnv(t, func(o *Options) {
		o.GroupCommitWindow = 100 * time.Millisecond
		o.Uploaders = 1
	})
	ctx := t.Context()
	names := []string{"kept", "cut", "removed", "rewritten", "ballast"}
	inos := make(map[string]uint64)
	for i, name := range names {
		inos[name] = env.create(alice, RootIno, name, 0o644).Ino
		size := 10_000
		if name == "ballast" {
			size = 100_000
		}
		env.write(alice, inos[name], 0, pattern(size, byte(i)))
	}
	if err := env.fs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := env.fs.Remove(ctx, alice, RootIno, "ballast"); err != nil {
		t.Fatal(err)
	}

	// The upload of the copies is where the files change.
	var once sync.Once
	env.objs.SetHook(func(op objstore.Op, key string) error {
		if op != objstore.OpPut {
			return nil
		}
		once.Do(func() {
			env.truncate(alice, inos["cut"], 2500)
			if _, err := env.fs.Remove(ctx, alice, RootIno, "removed"); err != nil {
				t.Error(err)
			}
			// As small as to be stored inline, without an upload.
			if err := env.fs.Write(ctx, alice, inos["rewritten"], 100, []byte("changed"), true); err != nil {
				t.Error(err)
			}
		})
		return nil
	})
	s := env.gc(eager)
	env.objs.SetHook(nil)
	if s.RepackedSegments != 1 || s.RepackedBytes != 10_000 || s.SkippedBytes != 30_000 {
		t.Errorf("repack: %+v", s)
	}
	rewritten := pattern(10_000, 3)
	copy(rewritten[100:], "changed")
	verify := func() {
		t.Helper()
		wantContent(t, env.readAll(alice, inos["kept"]), pattern(10_000, 0))
		wantContent(t, env.readAll(alice, inos["cut"]), pattern(10_000, 1)[:2500])
		wantContent(t, env.readAll(alice, inos["rewritten"]), rewritten)
	}
	verify()
	env.checkStore(true)
	// The old segment is still in use by what was not moved, and is
	// repacked again.
	for range 3 {
		env.gc(eager)
	}
	verify()
	if r := env.checkStore(true); r.DeadSegments != 0 || r.LiveBytes != r.SegmentBytes {
		t.Errorf("after more runs: %+v", r)
	}
}

// TestGCLeavesFlightsAlone checks that a segment whose flushes are not all
// committed is not judged by the references it has so far.
func TestGCLeavesFlightsAlone(t *testing.T) {
	env := newEnv(t, func(o *Options) {
		o.GroupCommitWindow = 100 * time.Millisecond
		o.Uploaders = 1
	})
	ctx := t.Context()
	a := env.create(alice, RootIno, "a", 0o644)
	b := env.create(alice, RootIno, "b", 0o644)
	env.write(alice, a.Ino, 0, pattern(10_000, 1))
	env.write(alice, b.Ino, 0, pattern(10_000, 2))

	// Hold the commit of the flush of b, and let all others pass.
	held := make(chan struct{})
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	var holdOnce sync.Once
	env.disk.SetHook(func(batch *metastore.Batch) error {
		for _, op := range batch.Ops() {
			if string(op.Key) == string(inodeKey(b.Ino)) {
				holdOnce.Do(func() {
					close(held)
					<-release
				})
			}
		}
		return nil
	})
	var wg sync.WaitGroup
	for _, ino := range []uint64{a.Ino, b.Ino} {
		wg.Go(func() {
			if err := env.fs.Commit(ctx, ino); err != nil {
				t.Error(err)
			}
		})
	}
	<-held
	// The flush of a is through. Remove a: the segment they share has
	// no reference left, and b's are still to come.
	for env.attr(a.Ino).Size != 10_000 || len(env.scanAll(extentPrefix(a.Ino))) == 0 {
		time.Sleep(time.Millisecond)
	}
	if _, err := env.fs.Remove(ctx, alice, RootIno, "a"); err != nil {
		t.Fatal(err)
	}
	if s := env.gc(eager); s.DeletedSegments != 0 || s.Segments != 0 {
		t.Errorf("GC during the flight: %+v", s)
	}
	if n := len(env.segmentObjects()); n != 1 {
		t.Fatalf("%d objects, want 1", n)
	}
	letGo()
	wg.Wait()
	env.disk.SetHook(nil)
	wantContent(t, env.readAll(alice, b.Ino), pattern(10_000, 2))
	// Now the segment is settled, and half used.
	if s := env.gc(GCOptions{}); s.Segments != 1 || s.LiveBytes != 10_000 || s.DeletedSegments != 0 {
		t.Errorf("GC after the flight: %+v", s)
	}
	env.checkStore(true)
}

// TestGCLeavesNewFlightsAlone checks the same for a segment that is created
// after the run of the GC began: it is among the records the run reads as
// soon as one of its flushes has committed.
func TestGCLeavesNewFlightsAlone(t *testing.T) {
	env := newEnv(t, func(o *Options) {
		o.GroupCommitWindow = 100 * time.Millisecond
		o.Uploaders = 1
	})
	ctx := t.Context()
	a := env.create(alice, RootIno, "a", 0o644)
	b := env.create(alice, RootIno, "b", 0o644)

	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	var wg sync.WaitGroup
	var once sync.Once
	env.fs.gcBeforeScan = func() {
		once.Do(func() {
			env.write(alice, a.Ino, 0, pattern(10_000, 1))
			env.write(alice, b.Ino, 0, pattern(10_000, 2))
			// Hold the commit of the flush of b, and let all others pass.
			held := make(chan struct{})
			var holdOnce sync.Once
			env.disk.SetHook(func(batch *metastore.Batch) error {
				for _, op := range batch.Ops() {
					if string(op.Key) == string(inodeKey(b.Ino)) {
						holdOnce.Do(func() {
							close(held)
							<-release
						})
					}
				}
				return nil
			})
			for _, ino := range []uint64{a.Ino, b.Ino} {
				wg.Go(func() {
					if err := env.fs.Commit(ctx, ino); err != nil {
						t.Error(err)
					}
				})
			}
			<-held
			// The flush of a is through. Remove a: the segment they
			// share has a record and no reference, and b's are still
			// to come.
			for env.attr(a.Ino).Size != 10_000 || len(env.scanAll(extentPrefix(a.Ino))) == 0 {
				time.Sleep(time.Millisecond)
			}
			if _, err := env.fs.Remove(ctx, alice, RootIno, "a"); err != nil {
				t.Error(err)
			}
		})
	}
	if s := env.gc(eager); s.DeletedSegments != 0 || s.Segments != 0 {
		t.Errorf("GC during the flight: %+v", s)
	}
	if n := len(env.segmentObjects()); n != 1 {
		t.Fatalf("%d objects, want 1", n)
	}
	letGo()
	wg.Wait()
	env.disk.SetHook(nil)
	wantContent(t, env.readAll(alice, b.Ino), pattern(10_000, 2))
	env.checkStore(true)
}

// TestGCAccounting checks that bytes a crash left unaccounted are found.
func TestGCAccounting(t *testing.T) {
	env := newEnv(t, func(o *Options) {
		o.GroupCommitWindow = 100 * time.Millisecond
		o.Uploaders = 1
	})
	ctx := t.Context()
	a := env.create(alice, RootIno, "a", 0o644)
	b := env.create(alice, RootIno, "b", 0o644)
	env.write(alice, a.Ino, 0, pattern(20_000, 1))
	env.write(alice, b.Ino, 0, pattern(5000, 2))
	// The two flushes share a segment. The server stops before the
	// second one commits.
	stopped := errors.New("stopped")
	env.disk.SetHook(func(batch *metastore.Batch) error {
		for _, op := range batch.Ops() {
			if string(op.Key) == string(inodeKey(b.Ino)) {
				return stopped
			}
		}
		return nil
	})
	if err := env.fs.Sync(ctx); !errors.Is(err, stopped) {
		t.Fatalf("Sync = %v", err)
	}
	env.disk.SetHook(nil)
	env.crash()
	if r := env.checkStore(false); r.UnaccountedBytes != 5000 || r.Segments != 1 {
		t.Fatalf("check before: %+v", r)
	}
	if s := env.gc(GCOptions{}); s.AccountedBytes != 5000 {
		t.Errorf("GC: %+v", s)
	}
	env.checkStore(true)
	if s := env.gc(GCOptions{}); s.AccountedBytes != 0 {
		t.Errorf("second GC: %+v", s)
	}
	wantContent(t, env.readAll(alice, a.Ino), pattern(20_000, 1))
}

// TestReadDuringGC lets the GC move the data of a file and delete the
// segment between the two halves of a read: finding the extents, and
// fetching what they point to.
func TestReadDuringGC(t *testing.T) {
	env := newEnv(t, func(o *Options) {
		o.GroupCommitWindow = 100 * time.Millisecond
		o.Uploaders = 1
	})
	ctx := t.Context()
	a := env.create(alice, RootIno, "a", 0o644)
	ballast := env.create(alice, RootIno, "ballast", 0o644)
	env.write(alice, a.Ino, 0, pattern(10_000, 1))
	env.write(alice, ballast.Ino, 0, pattern(50_000, 2))
	if err := env.fs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := env.fs.Remove(ctx, alice, RootIno, "ballast"); err != nil {
		t.Fatal(err)
	}
	var fetches atomic.Int32
	env.objs.SetHook(func(op objstore.Op, key string) error {
		if op != objstore.OpGetRange {
			return nil
		}
		// The hook runs for the fetches of the GC too.
		if fetches.Add(1) == 1 {
			env.gc(eager)
			env.gc(eager)
		}
		return nil
	})
	got := env.readAll(alice, a.Ino)
	env.objs.SetHook(nil)
	wantContent(t, got, pattern(10_000, 1))
	if n := len(env.segmentObjects()); n != 1 {
		t.Errorf("%d segments, want only the new one", n)
	}
	if fetches.Load() < 3 {
		t.Errorf("%d fetches, want the read to have tried again", fetches.Load())
	}
	env.checkStore(true)
}

// TestReadOfMissingSegment checks that a read of data that is really gone
// fails, and does not try forever.
func TestReadOfMissingSegment(t *testing.T) {
	env := newEnv(t)
	a := env.create(alice, RootIno, "a", 0o644)
	env.write(alice, a.Ino, 0, pattern(10_000, 1))
	env.commit(a.Ino)
	if err := env.objs.Delete(t.Context(), env.segmentObjects()[0]); err != nil {
		t.Fatal(err)
	}
	gets := env.gets()
	_, _, err := env.fs.Read(t.Context(), alice, a.Ino, 0, 100)
	if !errors.Is(err, objstore.ErrNotFound) || errors.Is(err, ErrUnavailable) {
		t.Errorf("Read = %v, want a lasting error that says the object is missing", err)
	}
	if n := env.gets() - gets; n != readRetries+1 {
		t.Errorf("%d fetches, want %d", n, readRetries+1)
	}
}

func TestGCInBackground(t *testing.T) {
	env := newEnv(t, func(o *Options) {
		o.GCInterval = 5 * time.Millisecond
		o.GC = GCOptions{RepackThreshold: 0.5}
	})
	a := env.create(alice, RootIno, "a", 0o644)
	env.write(alice, a.Ino, 0, pattern(20_000, 1))
	env.commit(a.Ino)
	env.truncate(alice, a.Ino, 5000)
	deadline := time.Now().Add(10 * time.Second)
	for {
		keys := env.segmentObjects()
		last, _ := env.fs.LastGC()
		if len(keys) == 1 && last.Segments == 1 && last.LiveBytes == 5000 && last.SegmentBytes == 5000 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the background GC did not repack and delete: %d objects, last run %+v", len(keys), last)
		}
		time.Sleep(5 * time.Millisecond)
	}
	wantContent(t, env.readAll(alice, a.Ino), pattern(20_000, 1)[:5000])
	if err := env.fs.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	env.checkStore(true)
}

func TestDefaultGCOptions(t *testing.T) {
	o := Options{FSID: "x"}
	if err := o.setDefaults(); err != nil {
		t.Fatal(err)
	}
	if o.GCInterval != 10*time.Minute || o.GC.Grace != time.Hour || o.GC.StrayAge != 24*time.Hour || o.GC.RepackThreshold != 0.5 {
		t.Errorf("defaults: %v %+v", o.GCInterval, o.GC)
	}
}

// TestGCUnderLoad runs the GC, as eagerly as it gets, while files are
// written, overwritten, truncated, removed and read.
func TestGCUnderLoad(t *testing.T) {
	env := newEnv(t, func(o *Options) {
		o.InlineThreshold = 64
		o.SegmentTargetSize = 64 << 10
		o.GroupCommitWindow = time.Millisecond
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	duration := 2 * time.Second
	if testing.Short() {
		duration = 500 * time.Millisecond
	}

	const workers = 6
	final := make([][]byte, workers)
	names := make([]string, workers)
	var wg, gcWG sync.WaitGroup
	var runs atomic.Int64
	var gcStats struct {
		sync.Mutex
		deleted, repacked int
	}
	gcWG.Go(func() {
		for ctx.Err() == nil {
			s, err := env.fs.GC(ctx, GCOptions{RepackThreshold: 0.7})
			if err != nil && ctx.Err() == nil {
				t.Errorf("GC: %v", err)
				return
			}
			runs.Add(1)
			gcStats.Lock()
			gcStats.deleted += s.DeletedSegments
			gcStats.repacked += s.RepackedSegments
			gcStats.Unlock()
		}
	})
	stop := time.Now().Add(duration)
	for w := range workers {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(w), 42))
			var content []byte
			name := fmt.Sprintf("w%d-0", w)
			ino := env.create(alice, RootIno, name, 0o644).Ino
			fail := func(what string, err error) {
				t.Errorf("worker %d: %s: %v", w, what, err)
			}
			for i := 0; time.Now().Before(stop) && !t.Failed(); i++ {
				switch op := rng.IntN(20); {
				case op < 10:
					off := rng.IntN(60_000)
					data := pattern(1+rng.IntN(20_000), byte(rng.IntN(256)))
					if err := env.fs.Write(ctx, alice, ino, uint64(off), data, rng.IntN(3) == 0); err != nil {
						fail("write", err)
						return
					}
					content = writeAt(content, off, data)
				case op < 13:
					if err := env.fs.Commit(ctx, ino); err != nil {
						fail("commit", err)
						return
					}
				case op < 15:
					size := uint64(rng.IntN(80_000))
					if _, err := env.fs.SetAttr(ctx, alice, ino, SetAttr{Size: &size}); err != nil {
						fail("truncate", err)
						return
					}
					content = truncateTo(content, int(size))
				case op < 16:
					if _, err := env.fs.Remove(ctx, alice, RootIno, name); err != nil {
						fail("remove", err)
						return
					}
					name = fmt.Sprintf("w%d-%d", w, i)
					attr, _, _, err := env.fs.Create(ctx, alice, RootIno, name, 0o644, false)
					if err != nil {
						fail("create", err)
						return
					}
					ino, content = attr.Ino, nil
				default:
					got, err := readFile(ctx, env.fs, ino)
					if err != nil {
						fail("read", err)
						return
					}
					if string(got) != string(content) {
						t.Errorf("worker %d: read %d bytes that differ from the %d written", w, len(got), len(content))
						return
					}
				}
			}
			final[w], names[w] = content, name
		})
	}
	wg.Wait()
	cancel()
	gcWG.Wait()
	if t.Failed() {
		return
	}
	if err := env.fs.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	// With nothing else going on, a few runs leave no garbage.
	for range 4 {
		env.gc(GCOptions{RepackThreshold: 0.7})
	}
	for w, name := range names {
		wantContent(t, env.readAll(alice, env.lookup(alice, RootIno, name).Ino), final[w])
	}
	r := env.checkStore(true)
	if r.DeadSegments != 0 || r.StrayObjects != 0 {
		t.Errorf("garbage left: %+v", r)
	}
	gcStats.Lock()
	defer gcStats.Unlock()
	t.Logf("%d GC runs deleted %d segments and repacked %d; %d segments with %d bytes remain, %d referenced",
		runs.Load(), gcStats.deleted, gcStats.repacked, r.Segments, r.SegmentBytes, r.LiveBytes)
	if gcStats.deleted == 0 || gcStats.repacked == 0 {
		t.Error("the GC had nothing to do; the test does not test it")
	}
}

func truncateTo(b []byte, size int) []byte {
	if size <= len(b) {
		return b[:size]
	}
	return append(b, make([]byte, size-len(b))...)
}

func readFile(ctx context.Context, fs *FS, ino uint64) ([]byte, error) {
	var out []byte
	missing := 0
	for {
		data, eof, err := fs.Read(ctx, alice, ino, uint64(len(out)), 32<<10)
		// The tests that read during a GC run it without a grace
		// time, back to back. A read then can find its segment
		// repacked and deleted more often in a row than it starts
		// over by itself (readRetries); the grace time is what
		// prevents that otherwise. A segment that is gone for good
		// stays an error, and the check of the store finds it too.
		if errors.Is(err, objstore.ErrNotFound) && missing < 50 {
			missing++
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, data...)
		if eof {
			return out, nil
		}
	}
}

// TestGCWaitsForWhatItRead checks that the GC does not delete a segment on
// the strength of a removal that is applied but not in S3 yet: the one who
// removes waits for the upload, the GC reads without waiting with it, and a
// crash would bring the file back. See tla/Gc.tla, Gc.applied.fails.cfg.
func TestGCWaitsForWhatItRead(t *testing.T) {
	objs := objstore.NewInject(objstore.NewMemory())
	// The real metadata store, whose commits are applied before they are
	// uploaded, and no early acknowledgements.
	env := newEnvOn(t, objs, openLazyMeta(t, objs, 0))
	ctx := t.Context()
	file := env.create(alice, RootIno, "file", 0o644)
	env.write(alice, file.Ino, 0, pattern(100000, 4))
	env.commit(file.Ino)

	// The upload of the removal does not arrive for now.
	var deleted atomic.Int64
	held, release := make(chan struct{}, 1), make(chan struct{})
	objs.SetHook(func(op objstore.Op, key string) error {
		switch {
		case op == objstore.OpPut && strings.Contains(key, "/meta/"):
			select {
			case held <- struct{}{}:
			default:
			}
			<-release
		case op == objstore.OpDelete && !strings.Contains(key, "/meta/"):
			deleted.Add(1)
		}
		return nil
	})
	removed := make(chan error, 1)
	go func() { removed <- tRemove(env.fs, ctx, alice, RootIno, "file") }()
	<-held
	collected := make(chan error, 1)
	go func() {
		_, err := env.fs.GC(ctx, GCOptions{RepackThreshold: 0.5})
		collected <- err
	}()
	select {
	case err := <-collected:
		t.Errorf("the GC ended (%v) while the removal it read is not in S3", err)
	case <-time.After(300 * time.Millisecond):
	}
	if n := deleted.Load(); n != 0 {
		t.Errorf("the GC deleted %d segments while the removal that frees them is not in S3", n)
	}

	close(release)
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	if err := <-collected; err != nil {
		t.Fatal(err)
	}
	if n := deleted.Load(); n != 1 {
		t.Errorf("the GC deleted %d segments after the removal arrived, want 1", n)
	}
	env.checkInvariants()
}

// TestGCMergesSmallSegments checks that files that were written one by one,
// which leaves a segment each, end up together in one: a read of each
// would otherwise take a request to the object store.
func TestGCMergesSmallSegments(t *testing.T) {
	env := newEnv(t)
	const files, size = 30, 5000
	inos := make([]uint64, files)
	for i := range inos {
		inos[i] = env.create(alice, RootIno, fmt.Sprint("f", i), 0o644).Ino
		env.write(alice, inos[i], 0, pattern(size, byte(i)))
		env.commit(inos[i])
	}
	merge := GCOptions{MergeBelow: 100_000}

	s := env.gc(merge)
	if s.Segments != files || s.SmallSegments != files || s.MergedSegments != files || s.MergedBytes != files*size {
		t.Fatalf("first run: %+v", s)
	}
	// The segments that were left go, and the one that was made stays:
	// it is not small.
	if s = env.gc(merge); s.DeletedSegments != files || s.MergedSegments != 0 {
		t.Fatalf("second run: %+v", s)
	}
	if s = env.gc(merge); s.Segments != 1 || s.SmallSegments != 0 || s.LiveBytes != files*size {
		t.Fatalf("third run: %+v", s)
	}
	env.checkInvariants()

	// A server that starts now reads all the files with few requests.
	cache, err := blockcache.New(env.objs, blockcache.Options{MemoryBytes: 16 << 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cache.Close)
	env.opts.Cache = cache
	env.crash()
	var gets atomic.Int64
	env.objs.SetHook(func(op objstore.Op, key string) error {
		if (op == objstore.OpGet || op == objstore.OpGetRange) && strings.Contains(key, "/seg/") {
			gets.Add(1)
		}
		return nil
	})
	for i, ino := range inos {
		wantContent(t, env.readAll(alice, ino), pattern(size, byte(i)))
	}
	env.objs.SetHook(nil)
	if n := gets.Load(); n > 2 {
		t.Errorf("reading %d small files took %d requests", files, n)
	}
}

// TestGCMergeSharesUploads checks that the files of a merge are pointed to
// their copies at the same time, so that their commits share uploads of the
// metadata. One after the other, each waits for S3 by itself: on a real S3 a
// merge of 5,351 files took 12 minutes, and the server did little else.
func TestGCMergeSharesUploads(t *testing.T) {
	objs := objstore.NewInject(objstore.NewMemory())
	// The real metadata store, which uploads what is committed.
	env := newEnvOn(t, objs, openLazyMeta(t, objs, 0))
	const files, size = 30, 5000
	for i := range files {
		ino := env.create(alice, RootIno, fmt.Sprint("f", i), 0o644).Ino
		env.write(alice, ino, 0, pattern(size, byte(i)))
		env.commit(ino)
	}
	var uploads atomic.Int64
	objs.SetHook(func(op objstore.Op, key string) error {
		if op == objstore.OpPut && strings.Contains(key, "/meta/") {
			uploads.Add(1)
			time.Sleep(20 * time.Millisecond)
		}
		return nil
	})
	s := env.gc(GCOptions{MergeBelow: 100_000})
	objs.SetHook(nil)
	if s.MergedSegments != files || s.MergedBytes != files*size {
		t.Fatalf("%+v", s)
	}
	if n := uploads.Load(); n == 0 || n > files/3 {
		t.Errorf("pointing %d files to their copies took %d uploads of the metadata", files, n)
	}
	env.checkInvariants()
}

// TestGCMergeNeedsEnough checks that small segments are left alone when
// together they would make a small segment again, unless they are sparse.
func TestGCMergeNeedsEnough(t *testing.T) {
	// Files that are flushed together share a segment.
	env := newEnv(t, func(o *Options) {
		o.GroupCommitWindow = 100 * time.Millisecond
		o.Uploaders = 1
	})
	ctx := t.Context()
	for i := range 3 {
		f := env.create(alice, RootIno, fmt.Sprint("f", i), 0o644)
		env.write(alice, f.Ino, 0, pattern(5000, byte(i)))
		env.commit(f.Ino)
	}
	opts := GCOptions{MergeBelow: 100_000, RepackThreshold: 0.5}
	if s := env.gc(opts); s.SmallSegments != 3 || s.MergedSegments != 0 || s.RepackedSegments != 0 {
		t.Fatalf("three small segments: %+v", s)
	}

	// One segment with a little that is still in use and much that is
	// not: its space is freed.
	kept := env.create(alice, RootIno, "kept", 0o644)
	ballast := env.create(alice, RootIno, "ballast", 0o644)
	env.write(alice, kept.Ino, 0, pattern(6000, 7))
	env.write(alice, ballast.Ino, 0, pattern(300_000, 8))
	if err := env.fs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := tRemove(env.fs, ctx, alice, RootIno, "ballast"); err != nil {
		t.Fatal(err)
	}
	s := env.gc(opts)
	if s.MergedSegments != 1 || s.MergedBytes != 6000 {
		t.Fatalf("a sparse small segment: %+v", s)
	}
	env.gc(opts)
	if s = env.gc(opts); s.SegmentBytes != 3*5000+6000 {
		t.Errorf("after the merge: %+v", s)
	}
	wantContent(t, env.readAll(alice, kept.Ino), pattern(6000, 7))
	env.checkInvariants()
}

// TestGCMergeRace checks the merge against files that change while their
// data is copied: tla/Gc.tla, Gc.move.fails.cfg.
func TestGCMergeRace(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	names := []string{"kept", "removed", "rewritten", "more"}
	inos := make(map[string]uint64)
	for i, name := range names {
		inos[name] = env.create(alice, RootIno, name, 0o644).Ino
		env.write(alice, inos[name], 0, pattern(10_000, byte(i)))
		env.commit(inos[name])
	}
	// The upload of the copies is where the files change.
	var once sync.Once
	env.objs.SetHook(func(op objstore.Op, key string) error {
		if op != objstore.OpPut {
			return nil
		}
		once.Do(func() {
			if err := tRemove(env.fs, ctx, alice, RootIno, "removed"); err != nil {
				t.Error(err)
			}
			// As small as to be stored inline, without an upload.
			if err := env.fs.Write(ctx, alice, inos["rewritten"], 100, []byte("changed"), true); err != nil {
				t.Error(err)
			}
		})
		return nil
	})
	s := env.gc(GCOptions{MergeBelow: 30_000})
	env.objs.SetHook(nil)
	if s.MergedSegments != 4 || s.MergedBytes != 20_000 || s.SkippedBytes != 20_000 {
		t.Errorf("merge: %+v", s)
	}
	wantContent(t, env.readAll(alice, inos["kept"]), pattern(10_000, 0))
	wantContent(t, env.readAll(alice, inos["more"]), pattern(10_000, 3))
	want := pattern(10_000, 2)
	copy(want[100:], "changed")
	wantContent(t, env.readAll(alice, inos["rewritten"]), want)
	if _, err := env.fs.Lookup(ctx, alice, RootIno, "removed"); !errors.Is(err, ErrNotExist) {
		t.Errorf("the removed file: %v", err)
	}
	env.gc(GCOptions{MergeBelow: 30_000})
	env.gc(GCOptions{MergeBelow: 30_000})
	env.checkStore(false)
	env.crash()
	wantContent(t, env.readAll(alice, inos["rewritten"]), want)
	wantContent(t, env.readAll(alice, inos["kept"]), pattern(10_000, 0))
}

// TestRepackBatch: what moves together is bounded, also when it is all of
// one file.
func TestRepackBatch(t *testing.T) {
	const target = 1000
	extents := func(files ...int) []repackExtent {
		var out []repackExtent
		for ino, pieces := range files {
			for range pieces {
				out = append(out, repackExtent{ino: uint64(ino + 2), ext: &extent{Length: 100}})
			}
		}
		return out
	}
	for _, tc := range []struct {
		name  string
		files []int
		want  int
	}{
		{"small files fill one segment", []int{3, 3, 3, 3, 3}, 12},
		{"a file is finished within a second segment", []int{8, 7, 5}, 15},
		{"one large file is cut", []int{100}, 20},
		{"what is left", []int{4}, 4},
	} {
		if got := repackBatch(extents(tc.files...), target); got != tc.want {
			t.Errorf("%s: %d extents, want %d", tc.name, got, tc.want)
		}
	}
}
