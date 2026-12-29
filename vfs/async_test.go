package vfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/objstore"
)

// asyncEnv is a file system that acknowledges changes early, on the real
// metadata store, whose lazy commits wait until something asks for them.
type asyncEnv struct {
	*testEnv
	interval time.Duration
}

func openLazyMeta(t *testing.T, objs objstore.Store, interval time.Duration) *sqlitestore.Store {
	t.Helper()
	meta, err := sqlitestore.Open(t.Context(), sqlitestore.Options{
		ObjectStore:        objs,
		Prefix:             "fs-test/meta",
		Dir:                t.TempDir(),
		FenceCheckInterval: -1,
		RetryInterval:      time.Millisecond,
		LazyInterval:       interval,
		Compaction:         sqlitestore.Compaction{Intervals: []time.Duration{time.Hour}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = meta.Close(context.Background()) })
	return meta
}

func newAsyncEnv(t *testing.T, async Async) *asyncEnv {
	t.Helper()
	return newAsyncEnvWith(t, async, time.Hour)
}

func newAsyncEnvWith(t *testing.T, async Async, interval time.Duration) *asyncEnv {
	t.Helper()
	objs := objstore.NewInject(objstore.NewMemory())
	return &asyncEnv{newEnvOn(t, objs, openLazyMeta(t, objs, interval), func(o *Options) { o.Async = async }), interval}
}

// takeover opens the file system as a new process does after the old one
// died: with what is in the object store.
func (e *asyncEnv) takeover() {
	e.t.Helper()
	e.fs.stop()
	e.fs.wg.Wait()
	e.fs.packer.close()
	old := e.meta
	e.meta = openLazyMeta(e.t, e.objs, e.interval)
	e.open()
	// The store of the server that is gone was taken over, and nothing
	// that it still has can reach the object store. It is closed here
	// and not at the end of the test: a test of thousands of crashes
	// would have more files open than a process may.
	_ = old.Close(context.Background())
}

func (e *asyncEnv) exists(dir uint64, name string) bool {
	e.t.Helper()
	_, err := e.fs.Lookup(e.t.Context(), root, dir, name)
	if err != nil && !errors.Is(err, ErrNotExist) {
		e.t.Fatalf("Lookup(%q): %v", name, err)
	}
	return err == nil
}

// TestAsyncNamespace checks that changes of the namespace take no upload,
// that a synchronous write persists them, and that a crash loses only what
// came after it, leaving a consistent file system.
func TestAsyncNamespace(t *testing.T) {
	env := newAsyncEnv(t, AsyncNamespace)
	ctx := t.Context()
	// The first creation reserves inode numbers, which is not lazy.
	env.create(alice, RootIno, "first", 0o644)
	before := env.puts()
	dir := env.mkdir(alice, RootIno, "dir", 0o755)
	for i := range 20 {
		env.create(alice, dir.Ino, fmt.Sprint("file", i), 0o644)
	}
	if err := tRename(env.fs, ctx, alice, dir.Ino, "file0", RootIno, "moved"); err != nil {
		t.Fatal(err)
	}
	if err := tRemove(env.fs, ctx, alice, dir.Ino, "file1"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.fs.SetAttr(ctx, alice, dir.Ino, SetAttr{Mode: new(uint32(0o700))}); err != nil {
		t.Fatal(err)
	}
	if n := env.puts() - before; n != 0 {
		t.Errorf("the changes of the namespace took %d uploads, want none", n)
	}

	file := env.lookup(alice, dir.Ino, "file2")
	if err := env.fs.Write(ctx, alice, file.Ino, 0, []byte("data"), true); err != nil {
		t.Fatal(err)
	}
	env.create(alice, RootIno, "late", 0o644)
	if err := tRemove(env.fs, ctx, alice, dir.Ino, "file3"); err != nil {
		t.Fatal(err)
	}

	env.takeover()
	if !env.exists(RootIno, "moved") || env.exists(dir.Ino, "file0") || env.exists(dir.Ino, "file1") {
		t.Error("changes made before a synchronous write are missing after a crash")
	}
	if got := env.attr(dir.Ino).Mode; got != 0o700 {
		t.Errorf("the mode set before a synchronous write is %o after a crash", got)
	}
	wantContent(t, env.readAll(alice, file.Ino), []byte("data"))
	if env.exists(RootIno, "late") || !env.exists(dir.Ino, "file3") {
		t.Error("changes that were never uploaded are there after a crash")
	}
	env.checkInvariants()
}

// TestAsyncCommitPersistsTheCreation checks that committing a file with
// nothing to flush still waits for its creation.
func TestAsyncCommitPersistsTheCreation(t *testing.T) {
	env := newAsyncEnv(t, AsyncNamespace)
	file := env.create(alice, RootIno, "empty", 0o644)
	env.commit(file.Ino)
	env.create(alice, RootIno, "late", 0o644)
	env.takeover()
	if !env.exists(RootIno, "empty") {
		t.Error("a file that was committed is missing after a crash")
	}
	if env.exists(RootIno, "late") {
		t.Error("a file that was never uploaded is there after a crash")
	}

	// The same for a file whose data was flushed before its mode changed.
	flushed := env.create(alice, RootIno, "flushed", 0o644)
	env.write(alice, flushed.Ino, 0, []byte("data"))
	env.commit(flushed.Ino)
	if _, err := env.fs.SetAttr(t.Context(), alice, flushed.Ino, SetAttr{Mode: new(uint32(0o600))}); err != nil {
		t.Fatal(err)
	}
	env.commit(flushed.Ino)
	env.takeover()
	if got := env.attr(flushed.Ino).Mode; got != 0o600 {
		t.Errorf("the mode of a file that was committed is %o after a crash", got)
	}
	env.checkInvariants()
}

// TestAsyncAll checks that with AsyncAll neither a synchronous write nor a
// commit uploads, that the flush does, and that a crash loses what the flush
// has not reached.
func TestAsyncAll(t *testing.T) {
	env := newAsyncEnv(t, AsyncAll)
	ctx := t.Context()
	kept := env.create(alice, RootIno, "kept", 0o644)
	before := env.puts()
	if err := env.fs.Write(ctx, alice, kept.Ino, 0, pattern(10000, 1), true); err != nil {
		t.Fatal(err)
	}
	env.commit(kept.Ino)
	if n := env.puts() - before; n != 0 {
		t.Errorf("a synchronous write and a commit took %d uploads, want none", n)
	}
	wantContent(t, env.readAll(alice, kept.Ino), pattern(10000, 1))
	// What the background flush does.
	if err := env.fs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	lost := env.create(alice, RootIno, "lost", 0o644)
	if err := env.fs.Write(ctx, alice, lost.Ino, 0, pattern(10000, 2), true); err != nil {
		t.Fatal(err)
	}
	if err := env.fs.Write(ctx, alice, kept.Ino, 0, []byte("overwritten"), true); err != nil {
		t.Fatal(err)
	}

	env.takeover()
	wantContent(t, env.readAll(alice, kept.Ino), pattern(10000, 1))
	if env.exists(RootIno, "lost") {
		t.Error("a file that the flush never reached is there after a crash")
	}
	env.checkInvariants()
}

// TestAsyncAllFlushDoesNotHoldWriters checks that with AsyncAll a write to a
// file does not wait for S3 behind the background flush of that file.
func TestAsyncAllFlushDoesNotHoldWriters(t *testing.T) {
	env := newAsyncEnv(t, AsyncAll)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	if err := env.fs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := env.fs.Write(ctx, alice, f.Ino, 0, pattern(10000, 1), true); err != nil {
		t.Fatal(err)
	}
	// The data of the flush reaches S3, its metadata does not yet.
	waiting, release := make(chan struct{}, 1), make(chan struct{})
	env.objs.SetHook(func(op objstore.Op, key string) error {
		if op == objstore.OpPut && strings.HasPrefix(key, "fs-test/meta/") {
			select {
			case waiting <- struct{}{}:
			default:
			}
			<-release
		}
		return nil
	})
	flushed := make(chan error, 1)
	go func() { flushed <- env.fs.Sync(ctx) }()
	<-waiting
	written := make(chan error, 1)
	go func() {
		written <- env.fs.Write(ctx, alice, f.Ino, 5000, pattern(10000, 2), true)
	}()
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Minute):
		t.Error("a write waits for the flush that waits for S3")
	}
	select {
	case err := <-flushed:
		t.Fatalf("the flush returned before its metadata was in S3: %v", err)
	default:
	}
	close(release)
	if err := <-flushed; err != nil {
		t.Fatal(err)
	}
	want := append(pattern(5000, 1)[:5000:5000], pattern(10000, 2)...)
	wantContent(t, env.readAll(alice, f.Ino), want)
	env.checkInvariants()
}

// TestAsyncAllFlushOfARemovedFileHoldsNoLock checks that with AsyncAll the
// flush of a file that was removed meanwhile does not wait for S3 under the
// lock of the inode, which the inodes of other files share: removing a tree
// that was just written stood still for every such flush.
func TestAsyncAllFlushOfARemovedFileHoldsNoLock(t *testing.T) {
	env := newAsyncEnv(t, AsyncAll)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	if err := env.fs.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := env.fs.Write(ctx, alice, f.Ino, 0, pattern(10000, 1), true); err != nil {
		t.Fatal(err)
	}
	// The file is removed while its data is uploaded, and the metadata
	// of the flush does not reach S3 yet.
	uploading, releaseData := make(chan struct{}, 1), make(chan struct{})
	waiting, releaseMeta := make(chan struct{}, 1), make(chan struct{})
	env.objs.SetHook(func(op objstore.Op, key string) error {
		if op != objstore.OpPut {
			return nil
		}
		at, release := uploading, releaseData
		if strings.HasPrefix(key, "fs-test/meta/") {
			at, release = waiting, releaseMeta
		}
		select {
		case at <- struct{}{}:
		default:
		}
		<-release
		return nil
	})
	flushed := make(chan error, 1)
	go func() { flushed <- env.fs.Sync(ctx) }()
	<-uploading
	if err := tRemove(env.fs, ctx, alice, RootIno, "f"); err != nil {
		t.Fatal(err)
	}
	close(releaseData)
	<-waiting
	looked := make(chan error, 1)
	go func() {
		_, err := env.fs.GetAttr(ctx, f.Ino)
		looked <- err
	}()
	select {
	case err := <-looked:
		if !errors.Is(err, ErrStale) {
			t.Errorf("GetAttr of the removed file: %v, want ErrStale", err)
		}
	case <-time.After(time.Minute):
		t.Error("the lock of the inode is held by a flush that waits for S3")
	}
	select {
	case err := <-flushed:
		t.Fatalf("the flush returned before its metadata was in S3: %v", err)
	default:
	}
	close(releaseMeta)
	if err := <-flushed; err != nil {
		t.Fatal(err)
	}
	if n := env.fs.buffered.Load(); n != 0 {
		t.Errorf("%d bytes still buffered", n)
	}
	env.checkInvariants()
}

// TestAsyncCloseLosesNothing checks that a file system that is closed has
// uploaded everything.
func TestAsyncCloseLosesNothing(t *testing.T) {
	env := newAsyncEnv(t, AsyncAll)
	ctx := t.Context()
	file := env.create(alice, RootIno, "file", 0o644)
	if err := env.fs.Write(ctx, alice, file.Ino, 0, pattern(10000, 3), true); err != nil {
		t.Fatal(err)
	}
	env.create(alice, RootIno, "last", 0o644)
	if err := env.fs.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := env.meta.Close(ctx); err != nil {
		t.Fatal(err)
	}
	env.meta = openLazyMeta(t, env.objs, env.interval)
	env.open()
	wantContent(t, env.readAll(alice, file.Ino), pattern(10000, 3))
	if !env.exists(RootIno, "last") {
		t.Error("the last file is missing after a close")
	}
	env.checkInvariants()
}

// TestAsyncGCWaitsForTheRemoval checks that the GC does not delete the data
// of a file whose removal a crash could still take back.
func TestAsyncGCWaitsForTheRemoval(t *testing.T) {
	env := newAsyncEnv(t, AsyncNamespace)
	ctx := t.Context()
	file := env.create(alice, RootIno, "file", 0o644)
	env.write(alice, file.Ino, 0, pattern(100000, 4))
	env.commit(file.Ino)
	if err := tRemove(env.fs, ctx, alice, RootIno, "file"); err != nil {
		t.Fatal(err)
	}
	// The server dies as soon as the segment is gone.
	died := errors.New("died")
	deleted := 0
	env.objs.SetHook(func(op objstore.Op, key string) error {
		if op == objstore.OpDelete && !strings.Contains(key, "/meta/") {
			deleted++
			return fmt.Errorf("%w: %w", died, objstore.ErrLostReply)
		}
		return nil
	})
	if _, err := env.fs.GC(ctx, GCOptions{RepackThreshold: 0.5}); !errors.Is(err, died) {
		t.Fatalf("GC: %v, want it to stop at the deletion", err)
	}
	env.objs.SetHook(nil)
	if deleted != 1 {
		t.Fatalf("the GC deleted %d segments, want 1", deleted)
	}

	// The removal was uploaded before the segment went: the file is not
	// back, pointing at nothing.
	env.takeover()
	if env.exists(RootIno, "file") {
		t.Error("the file is back after a crash, without its data")
	}
	env.checkInvariants()
}

// TestAsyncNeedsALazyStore checks that a store that cannot acknowledge early
// is refused.
func TestAsyncNeedsALazyStore(t *testing.T) {
	meta := newEnvUnformatted(t)
	if err := Mkfs(t.Context(), meta, MkfsOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), meta, objstore.NewMemory(), Options{FSID: "fs-test", Async: AsyncNamespace}); err == nil {
		t.Error("Open with a store that is not lazy succeeded")
	}
}

// TestAsyncCrashes makes random changes, with uploads of the lazy ones at
// moments of their own, and kills the server again and again. After every
// crash the file system must be consistent, and with AsyncNamespace a file
// must hold what a synchronous write or a commit left in it. With callers
// that each say what waits for them, it must hold what the synchronous
// write or the commit of one whose data waits left in it, whoever wrote it.
//
// A file that was put in the place of another by a rename has what it held
// then, when the rename is not lost.
func TestAsyncCrashes(t *testing.T) {
	rounds, steps := 15, 60
	if testing.Short() {
		rounds = 4
	}
	// With the time of the soak test set, each mode runs for half of it.
	soak, _ := time.ParseDuration(os.Getenv(soakEnv))
	for _, mode := range []struct {
		name  string
		async Async
		// mixed: every change is made by a caller that says for itself
		// what waits, one of the three at random.
		mixed bool
	}{{"namespace", AsyncNamespace, false}, {"all", AsyncAll, false}, {"callers", AsyncNone, true}} {
		t.Run(mode.name, func(t *testing.T) {
			env := newAsyncEnvWith(t, mode.async, 2*time.Millisecond)
			ctx := t.Context()
			rng := rand.New(rand.NewPCG(1, uint64(mode.async)))
			// who makes the next change, and whether its sync of a file
			// waits for S3.
			who := func() Cred {
				if !mode.mixed {
					return alice
				}
				return as(alice, []Async{AsyncNone, AsyncNamespace, AsyncAll}[rng.IntN(3)])
			}
			syncs := func(c Cred) bool { return env.fs.asyncOf(c) != AsyncAll }
			commit := func(c Cred, ino uint64) {
				t.Helper()
				if err := env.fs.Commit(ctx, c, ino); err != nil {
					t.Fatalf("Commit: %v", err)
				}
			}
			var (
				names   = map[string]uint64{} // what the directory holds
				content = map[uint64][]byte{} // what the files hold now
				durable = map[uint64][]byte{} // what a crash must leave in them
				// The files that were put in the place of another: the name
				// that has such a file after a crash has it with what it held.
				saved = map[string]savedFile{}
				// The files that each name has had since the last crash. A
				// crash leaves the names as they were at some moment since.
				held = map[string]map[uint64]bool{}
				seq  int
			)
			named := func(name string, ino uint64) {
				names[name] = ino
				if held[name] == nil {
					held[name] = map[uint64]bool{}
				}
				held[name][ino] = true
			}
			// rewritten: the file is no longer what was saved.
			rewritten := func(ino uint64) {
				maps.DeleteFunc(saved, func(_ string, s savedFile) bool { return s.ino == ino })
			}
			pick := func() (string, uint64) {
				if len(names) == 0 {
					return "", 0
				}
				sorted := slices.Sorted(maps.Keys(names))
				name := sorted[rng.IntN(len(sorted))]
				return name, names[name]
			}
			links := func(ino uint64) (n int) {
				for _, i := range names {
					if i == ino {
						n++
					}
				}
				return n
			}
			forget := func(name string) {
				ino := names[name]
				delete(names, name)
				if links(ino) == 0 {
					delete(content, ino)
					delete(durable, ino)
				}
			}
			start := time.Now()
			for round := 0; round < rounds || time.Since(start) < soak/2; round++ {
				for range steps {
					name, ino := pick()
					c := who()
					seq++
					switch op := rng.IntN(11); {
					case op < 2 || name == "":
						name = fmt.Sprint("f", seq)
						named(name, env.create(c, RootIno, name, 0o644).Ino)
						content[names[name]] = nil
					case op < 5:
						// Small writes are stored with the metadata, large ones in segments.
						data := pattern(1+rng.IntN([]int{100, 20000}[rng.IntN(2)]), byte(seq))
						off := rng.IntN(len(content[ino]) + 1)
						sync := rng.IntN(2) == 0
						if err := env.fs.Write(ctx, c, ino, uint64(off), data, sync); err != nil {
							t.Fatal(err)
						}
						content[ino] = append(content[ino][:off:off], append(data, content[ino][min(off+len(data), len(content[ino])):]...)...)
						delete(durable, ino)
						rewritten(ino)
						if sync && syncs(c) {
							durable[ino] = content[ino]
						}
					case op < 6:
						commit(c, ino)
						if syncs(c) {
							durable[ino] = content[ino]
						}
					case op < 7:
						size := rng.IntN(len(content[ino]) + 1)
						env.truncate(c, ino, uint64(size))
						content[ino] = content[ino][:size:size]
						delete(durable, ino)
						rewritten(ino)
					case op < 8:
						to := fmt.Sprint("r", seq)
						if err := tRename(env.fs, ctx, c, RootIno, name, RootIno, to); err != nil {
							t.Fatal(err)
						}
						delete(names, name)
						named(to, ino)
					case op < 9:
						to := fmt.Sprint("l", seq)
						if err := tLink(env.fs, ctx, c, ino, RootIno, to); err != nil {
							t.Fatal(err)
						}
						named(to, ino)
					case op < 10:
						// As a program saves a document: over another file.
						to, victim := pick()
						if victim == ino {
							break
						}
						if err := tRename(env.fs, ctx, c, RootIno, name, RootIno, to); err != nil {
							t.Fatal(err)
						}
						delete(names, name)
						forget(to)
						delete(saved, to)
						// A name that had this file before has it after a
						// crash also when this rename is lost: then the
						// name says nothing about the rename.
						if !held[to][ino] {
							saved[to] = savedFile{ino, bytes.Clone(content[ino])}
						}
						named(to, ino)
					default:
						if err := tRemove(env.fs, ctx, c, RootIno, name); err != nil {
							t.Fatal(err)
						}
						forget(name)
					}
					if rng.IntN(40) == 0 {
						if _, err := env.fs.GC(ctx, eager); err != nil {
							t.Fatal(err)
						}
					}
					if rng.IntN(20) == 0 {
						// Let the timer upload what has gathered.
						time.Sleep(3 * time.Millisecond)
					}
				}

				// Half of the crashes come right after a commit that has
				// nothing to flush, only lazy changes to wait for.
				// Among callers of every kind, the changes are those of one
				// that does not wait and the commits those of one that does.
				if name, ino := pick(); name != "" && mode.async != AsyncAll && rng.IntN(2) == 0 {
					c := alice
					if mode.mixed {
						c = as(alice, AsyncAll)
					}
					commit(alice, ino)
					size := rng.IntN(len(content[ino]) + 1)
					env.truncate(c, ino, uint64(size))
					content[ino] = content[ino][:size:size]
					if mode.mixed {
						// A write that was answered as stored: the flush
						// that the commit starts is not waited for by
						// its writer, and is by who commits.
						data := pattern(1+rng.IntN(20000), byte(round))
						if err := env.fs.Write(ctx, c, ino, uint64(size), data, true); err != nil {
							t.Fatal(err)
						}
						content[ino] = append(content[ino], data...)
					}
					rewritten(ino)
					commit(alice, ino)
					durable[ino] = content[ino]
				}
				// The next server uploads lazy changes soon, late, or
				// only with something that waits.
				env.interval = []time.Duration{time.Millisecond, 20 * time.Millisecond, time.Hour}[rng.IntN(3)]
				env.takeover()
				for _, p := range env.checkStore(false).Problems {
					t.Fatalf("round %d: %s", round, p)
				}
				for ino, want := range durable {
					if got := env.readAll(alice, ino); !bytes.Equal(got, want) {
						t.Fatalf("round %d: inode %d holds %d bytes after the crash, which is not what was committed (%d bytes)", round, ino, len(got), len(want))
					}
				}
				for name, s := range saved {
					if !env.exists(RootIno, name) || env.lookup(alice, RootIno, name).Ino != s.ino {
						continue // the rename is lost, with all after it
					}
					if got := env.readAll(alice, s.ino); !bytes.Equal(got, s.content) {
						t.Fatalf("round %d: %q was replaced by inode %d, which holds %d bytes after the crash and held %d when it was renamed", round, name, s.ino, len(got), len(s.content))
					}
				}
				clear(saved)
				// Go on from what the crash left.
				lost := len(names)
				clear(names)
				clear(content)
				clear(held)
				for _, name := range env.names(RootIno) {
					ino := env.lookup(alice, RootIno, name).Ino
					named(name, ino)
					content[ino] = env.readAll(alice, ino)
				}
				for ino := range durable {
					if _, ok := content[ino]; !ok {
						t.Fatalf("round %d: inode %d can be read, but has no name", round, ino)
					}
				}
				if round%100 == 0 || lost != len(names) && soak == 0 {
					t.Logf("round %d: %d names before the crash, %d after", round, lost, len(names))
				}
			}
		})
	}
}

// savedFile is a file that a rename put in the place of another, and what
// it held then.
type savedFile struct {
	ino     uint64
	content []byte
}
