package vfs

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/blockcache"
	"github.com/fujiwara/nfs4s3/internal/objstore"
)

// soakEnv sets how long TestSoak runs, as a duration such as "30m".
const soakEnv = "NFS4S3_SOAK"

// soakFile is the content a file must have. Hard links share one.
type soakFile struct {
	content []byte
}

// soakWorker works in a directory of its own and knows what it must hold.
type soakWorker struct {
	t     *testing.T
	id    int
	rng   *rand.Rand
	dir   string
	names map[string]*soakFile
	seq   int
	ops   int
}

// retry runs an operation until the object store lets it through.
func (w *soakWorker) retry(ctx context.Context, what string, fn func() error) bool {
	for {
		err := fn()
		if err == nil {
			return true
		}
		if errors.Is(err, ErrUnavailable) && ctx.Err() == nil {
			continue
		}
		if ctx.Err() == nil {
			w.t.Errorf("worker %d: %s: %v", w.id, what, err)
		}
		return false
	}
}

func (w *soakWorker) pick() (string, *soakFile) {
	if len(w.names) == 0 {
		return "", nil
	}
	names := slices.Sorted(func(yield func(string) bool) {
		for n := range w.names {
			if !yield(n) {
				return
			}
		}
	})
	name := names[w.rng.IntN(len(names))]
	return name, w.names[name]
}

func (w *soakWorker) newName() string {
	w.seq++
	return fmt.Sprintf("f%d", w.seq)
}

// step does one random operation. It reports whether to go on.
func (w *soakWorker) step(ctx context.Context, fs *FS, dir uint64) bool {
	w.ops++
	name, f := w.pick()
	var ino uint64
	if f != nil {
		attr, err := fs.Lookup(ctx, alice, dir, name)
		if err != nil {
			w.t.Errorf("worker %d: lookup %s: %v", w.id, name, err)
			return false
		}
		ino = attr.Ino
	}
	op := w.rng.IntN(100)
	switch {
	case f == nil || op < 8 && len(w.names) < 12:
		name := w.newName()
		if _, _, _, err := fs.Create(ctx, alice, dir, name, 0o644, true); err != nil {
			w.t.Errorf("worker %d: create %s: %v", w.id, name, err)
			return false
		}
		w.names[name] = &soakFile{}
	case op < 45:
		off := w.rng.IntN(120_000)
		data := pattern(1+w.rng.IntN(30_000), byte(w.rng.IntN(256)))
		err := fs.Write(ctx, alice, ino, uint64(off), data, w.rng.IntN(4) == 0)
		if err != nil && !errors.Is(err, ErrUnavailable) {
			w.t.Errorf("worker %d: write %s: %v", w.id, name, err)
			return false
		}
		// A write that could not be persisted yet is still in the
		// buffer.
		f.content = writeAt(f.content, off, data)
	case op < 55:
		err := fs.Commit(ctx, ino)
		if err != nil && !errors.Is(err, ErrUnavailable) {
			w.t.Errorf("worker %d: commit %s: %v", w.id, name, err)
			return false
		}
	case op < 63:
		size := uint64(w.rng.IntN(150_000))
		if !w.retry(ctx, "truncate "+name, func() error {
			_, err := fs.SetAttr(ctx, alice, ino, SetAttr{Size: &size})
			return err
		}) {
			return false
		}
		f.content = truncateTo(f.content, int(size))
	case op < 70:
		// Onto a new name or onto an existing one, which it replaces.
		to := w.newName()
		if other, _ := w.pick(); other != name && w.rng.IntN(2) == 0 {
			to = other
		}
		if !w.retry(ctx, "rename "+name, func() error {
			_, _, err := fs.Rename(ctx, alice, dir, name, dir, to)
			return err
		}) {
			return false
		}
		if w.names[to] != f {
			// Renaming a link onto another link of the same file
			// does nothing.
			w.names[to] = f
			delete(w.names, name)
		}
	case op < 75:
		to := w.newName()
		if !w.retry(ctx, "link "+name, func() error {
			_, err := fs.Link(ctx, alice, ino, dir, to)
			return err
		}) {
			return false
		}
		w.names[to] = f
	case op < 82:
		if !w.retry(ctx, "remove "+name, func() error {
			_, err := fs.Remove(ctx, alice, dir, name)
			return err
		}) {
			return false
		}
		delete(w.names, name)
	default:
		var got []byte
		if !w.retry(ctx, "read "+name, func() (err error) {
			got, err = readFile(ctx, fs, ino)
			return err
		}) {
			return false
		}
		if string(got) != string(f.content) {
			w.t.Errorf("worker %d: %s reads as %d bytes that differ from the %d written", w.id, name, len(got), len(f.content))
			return false
		}
	}
	return true
}

// verify compares the directory of the worker with what it must hold.
func (w *soakWorker) verify(env *testEnv) {
	w.t.Helper()
	dir := env.lookup(alice, RootIno, w.dir).Ino
	got := env.names(dir)
	slices.Sort(got)
	want := make([]string, 0, len(w.names))
	links := make(map[*soakFile]uint32)
	for name, f := range w.names {
		want = append(want, name)
		links[f]++
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		w.t.Errorf("worker %d: the directory holds %v, want %v", w.id, got, want)
		return
	}
	for name, f := range w.names {
		attr := env.lookup(alice, dir, name)
		if attr.Nlink != links[f] {
			w.t.Errorf("worker %d: %s has link count %d, want %d", w.id, name, attr.Nlink, links[f])
		}
		got := env.readAll(alice, attr.Ino)
		if string(got) != string(f.content) {
			w.t.Errorf("worker %d: %s holds %d bytes that differ from the %d written", w.id, name, len(got), len(f.content))
		}
	}
}

// TestSoak is the long-running test: for round after round, workers change
// and read files while the object store fails now and then and the garbage
// collection runs back to back. Every round ends with everything persisted,
// a garbage collection at rest, the consistency check, and a restart without
// a clean shutdown; then the files are compared with what was written.
//
// It runs for a few seconds by default and for the duration in NFS4S3_SOAK
// when that is set.
func TestSoak(t *testing.T) {
	if testing.Short() {
		t.Skip("skipped with -short")
	}
	duration := 4 * time.Second
	round := time.Second
	if v := os.Getenv(soakEnv); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			t.Fatalf("%s: %v", soakEnv, err)
		}
		duration, round = d, 20*time.Second
	}

	env := newEnv(t, func(o *Options) {
		o.InlineThreshold = 64
		o.InlineLimit = 512
		o.SegmentTargetSize = 128 << 10
		o.GroupCommitWindow = time.Millisecond
		o.ReadAhead = 64 << 10
	})
	cache, err := blockcache.New(env.objs, blockcache.Options{BlockSize: 16 << 10, MemoryBytes: 1 << 20, DiskBytes: 4 << 20, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cache.Close)
	env.opts.Cache = cache
	env.reopen()

	const workers = 6
	ws := make([]*soakWorker, workers)
	for i := range ws {
		ws[i] = &soakWorker{t: t, id: i, rng: rand.New(rand.NewPCG(uint64(i), 7)), dir: fmt.Sprint("w", i), names: make(map[string]*soakFile)}
		env.mkdir(alice, RootIno, ws[i].dir, 0o755)
	}

	// About one request in thirty fails; of the uploads that fail, half
	// arrive all the same.
	var faults atomic.Bool
	var faultMu sync.Mutex
	faultRNG := rand.New(rand.NewPCG(1, 2))
	var injected atomic.Int64
	env.objs.SetHook(func(op objstore.Op, key string) error {
		if !faults.Load() {
			return nil
		}
		faultMu.Lock()
		n := faultRNG.IntN(60)
		faultMu.Unlock()
		switch {
		case n == 0:
			injected.Add(1)
			return errInjected
		case n == 1 && op == objstore.OpPut:
			injected.Add(1)
			return fmt.Errorf("%w: %w", errInjected, objstore.ErrLostReply)
		}
		return nil
	})

	gcOpts := GCOptions{RepackThreshold: 0.7}
	var total struct {
		rounds, gcRuns, gcFailed, deleted, repacked, strays int
	}
	deadline := time.Now().Add(duration)
	for time.Now().Before(deadline) && !t.Failed() {
		total.rounds++
		// The workers and the GC finish what they are at when the
		// round ends: an operation that is cut short may or may not
		// have happened, and the comparison below needs to know.
		ctx := t.Context()
		var stopped atomic.Bool
		fs := env.fs
		faults.Store(true)
		var wg sync.WaitGroup
		var mu sync.Mutex
		wg.Go(func() {
			for !stopped.Load() {
				s, err := fs.GC(ctx, gcOpts)
				mu.Lock()
				total.deleted += s.DeletedSegments
				total.repacked += s.RepackedSegments
				total.strays += s.DeletedStrays
				switch {
				case err == nil:
					total.gcRuns++
				case errors.Is(err, ErrUnavailable):
					total.gcFailed++
				default:
					t.Errorf("GC: %v", err)
				}
				mu.Unlock()
			}
		})
		for _, w := range ws {
			wg.Go(func() {
				dir, err := fs.Lookup(ctx, alice, RootIno, w.dir)
				if err != nil {
					t.Errorf("worker %d: %v", w.id, err)
					return
				}
				for !stopped.Load() && !t.Failed() && w.step(ctx, fs, dir.Ino) {
				}
			})
		}
		time.Sleep(round)
		stopped.Store(true)
		wg.Wait()
		faults.Store(false)
		if t.Failed() {
			break
		}

		// At rest: persist everything, collect the garbage, and check.
		if err := env.fs.Sync(t.Context()); err != nil {
			t.Fatalf("sync: %v", err)
		}
		for range 4 {
			s := env.gc(gcOpts)
			total.deleted += s.DeletedSegments
			total.repacked += s.RepackedSegments
			total.strays += s.DeletedStrays
		}
		r := env.checkStore(true)
		if r.DeadSegments != 0 || r.StrayObjects != 0 || r.Unlinked != 0 {
			t.Errorf("round %d: left behind: %+v", total.rounds, r)
		}
		for _, w := range ws {
			w.verify(env)
		}
		// A restart without a clean shutdown loses nothing of it.
		env.crash()
		for _, w := range ws {
			w.verify(env)
		}
		if t.Failed() {
			t.Logf("round %d failed", total.rounds)
		}
	}

	ops := 0
	for _, w := range ws {
		ops += w.ops
	}
	r := env.checkStore(true)
	stats := cache.Stats()
	t.Logf("%d rounds, %d operations, %d failures injected; %d GC runs (%d more failed) deleted %d segments and %d stray objects and repacked %d",
		total.rounds, ops, injected.Load(), total.gcRuns, total.gcFailed, total.deleted, total.strays, total.repacked)
	t.Logf("at the end: %d files, %d extents, %d segments with %d bytes, %d of them referenced; cache: %d blocks from memory, %d from disk, %d fetched",
		r.Files, r.Extents, r.Segments, r.SegmentBytes, r.LiveBytes, stats.MemoryHits, stats.DiskHits, stats.Misses)
	if total.deleted == 0 || total.repacked == 0 || injected.Load() == 0 {
		t.Error("the run did not exercise the garbage collection or the failures")
	}
}
