package vfs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
)

// asyncEnv is a file system that acknowledges changes early, on the real
// metadata store, whose lazy commits wait until something asks for them.
type asyncEnv struct {
	*testEnv
}

func openLazyMeta(t *testing.T, objs objstore.Store) *sqlitestore.Store {
	t.Helper()
	meta, err := sqlitestore.Open(t.Context(), sqlitestore.Options{
		ObjectStore:        objs,
		Prefix:             "fs-test/meta",
		Dir:                t.TempDir(),
		FenceCheckInterval: -1,
		RetryInterval:      time.Millisecond,
		LazyInterval:       time.Hour,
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
	objs := objstore.NewInject(objstore.NewMemory())
	return &asyncEnv{newEnvOn(t, objs, openLazyMeta(t, objs), func(o *Options) { o.Async = async })}
}

// takeover opens the file system as a new process does after the old one
// died: with what is in the object store.
func (e *asyncEnv) takeover() {
	e.t.Helper()
	e.fs.stop()
	e.fs.wg.Wait()
	e.fs.packer.close()
	e.meta = openLazyMeta(e.t, e.objs)
	e.open()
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
	env.meta = openLazyMeta(t, env.objs)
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
