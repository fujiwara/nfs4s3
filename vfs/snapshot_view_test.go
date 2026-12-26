package vfs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"iter"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/metastore/memstore"
	"github.com/fujiwara/nfs4s3/objstore"
)

// watchedObjects counts the requests to an object store: those that change
// it, and all of them.
type watchedObjects struct {
	objstore.Store
	changes, requests atomic.Int64
}

func (w *watchedObjects) Put(ctx context.Context, key string, body io.Reader, opts objstore.PutOptions) (string, error) {
	w.changes.Add(1)
	w.requests.Add(1)
	return w.Store.Put(ctx, key, body, opts)
}

func (w *watchedObjects) Copy(ctx context.Context, src, dst string) error {
	w.changes.Add(1)
	w.requests.Add(1)
	return w.Store.Copy(ctx, src, dst)
}

func (w *watchedObjects) Delete(ctx context.Context, key string) error {
	w.changes.Add(1)
	w.requests.Add(1)
	return w.Store.Delete(ctx, key)
}

func (w *watchedObjects) Get(ctx context.Context, key string) (io.ReadCloser, objstore.ObjectInfo, error) {
	w.requests.Add(1)
	return w.Store.Get(ctx, key)
}

func (w *watchedObjects) GetRange(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	w.requests.Add(1)
	return w.Store.GetRange(ctx, key, offset, length)
}

func (w *watchedObjects) Head(ctx context.Context, key string) (objstore.ObjectInfo, error) {
	w.requests.Add(1)
	return w.Store.Head(ctx, key)
}

func (w *watchedObjects) List(ctx context.Context, prefix string) iter.Seq2[objstore.ObjectInfo, error] {
	w.requests.Add(1)
	return w.Store.List(ctx, prefix)
}

// The view of a snapshot is the file system as the snapshot has it, while
// the file system goes on, and changes nothing.
func TestSnapshotView(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	env.file("a", pattern(30_000, 1))
	env.file("b", pattern(30_000, 2))
	snap := env.snapshot("")

	env.remove("a")
	bAttr := env.lookup(alice, RootIno, "b")
	env.write(alice, bAttr.Ino, 0, pattern(30_000, 3))
	env.commit(bAttr.Ino)
	env.file("c", pattern(30_000, 4))
	for range 2 {
		env.gc(eager)
	}

	objs := &watchedObjects{Store: env.objs}
	disk := memstore.NewDisk()
	meta := memstore.Open(disk)
	vopts := ViewOptions{FSID: env.opts.FSID, TempDir: t.TempDir()}
	stats, err := LoadSnapshotView(ctx, meta, objs, snap.ID, vopts)
	if err != nil {
		t.Fatal(err)
	}
	if !stats.Loaded || stats.Keys == 0 || stats.Segments != 2 {
		t.Errorf("the load: %+v", stats)
	}
	// With what a server would ask for.
	opts := env.opts
	opts.GCInterval = 1
	view, err := Open(ctx, meta, objs, opts)
	if err != nil {
		t.Fatal(err)
	}
	if id, ok := view.View(); !ok || id != snap.ID {
		t.Errorf("View: %s, %t", id, ok)
	}
	if _, ok := env.fs.View(); ok {
		t.Error("the file system is taken for a view")
	}
	wantContent(t, contentOf(t, view, "a"), pattern(30_000, 1))
	wantContent(t, contentOf(t, view, "b"), pattern(30_000, 2))
	if _, err := view.Lookup(ctx, root, RootIno, "c"); !errors.Is(err, ErrNotExist) {
		t.Errorf("a file that was made after the snapshot: %v", err)
	}
	// Another file system to a client that has both.
	if view.ID() == env.fs.ID() {
		t.Error("the view has the identity of the file system")
	}
	if _, _, err := view.Handles().Decode(env.fs.Handles().Encode(RootIno, 0)); err == nil {
		t.Error("the view takes a file handle of the file system")
	}

	a, err := view.Lookup(ctx, root, RootIno, "a")
	if err != nil {
		t.Fatal(err)
	}
	for what, err := range map[string]error{
		"Remove": tRemove(view, ctx, root, RootIno, "a"),
		"Write":  view.Write(ctx, root, a.Ino, 0, []byte("x"), true),
		"Create": func() error { _, _, err := tCreate(view, ctx, root, RootIno, "new", 0o644, false); return err }(),
		"Rename": tRename(view, ctx, root, RootIno, "a", RootIno, "z"),
		"Delete": view.objs.Delete(ctx, "x"),
	} {
		if !errors.Is(err, ErrReadOnly) {
			t.Errorf("%s in a view: %v, want ErrReadOnly", what, err)
		}
	}
	// Refused before they begin, and not when they come to the objects.
	commits := 0
	disk.SetHook(func(*metastore.Batch) error { commits++; return nil })
	if _, err := view.GC(ctx, eager); err != ErrReadOnly {
		t.Errorf("GC in a view: %v, want ErrReadOnly", err)
	}
	if _, err := view.CreateSnapshot(ctx, ""); err != ErrReadOnly {
		t.Errorf("CreateSnapshot in a view: %v, want ErrReadOnly", err)
	}
	if err := view.DeleteSnapshot(ctx, snap.ID); err != ErrReadOnly {
		t.Errorf("DeleteSnapshot in a view: %v, want ErrReadOnly", err)
	}
	disk.SetHook(nil)
	if commits != 0 {
		t.Errorf("%d commits by what a view refuses", commits)
	}
	// The snapshots are those of the file system, and not of the view.
	if snaps, err := view.Snapshots(ctx); err != nil || len(snaps) != 0 {
		t.Errorf("snapshots of the view: %+v, %v", snaps, err)
	}
	if err := view.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if n := objs.changes.Load(); n != 0 {
		t.Errorf("the view changed the object store %d times", n)
	}

	// A store that has the view is left as it is.
	before := objs.requests.Load()
	identity, err := meta.Get(ctx, keyIdentity)
	if err != nil {
		t.Fatal(err)
	}
	if stats, err := LoadSnapshotView(ctx, meta, objs, snap.ID, vopts); err != nil || stats.Loaded {
		t.Errorf("the view again: %+v, %v", stats, err)
	}
	if n := objs.requests.Load() - before; n != 0 {
		t.Errorf("%d requests to the object store for a view that is there", n)
	}
	if got, err := meta.Get(ctx, keyIdentity); err != nil || !bytes.Equal(got, identity) {
		t.Errorf("the identity of the view changed: %v", err)
	}

	// Not over another view, and not over a file system.
	second := env.snapshot("")
	if _, err := LoadSnapshotView(ctx, meta, objs, second.ID, vopts); !errors.Is(err, ErrExist) || !strings.Contains(err.Error(), snap.ID.String()) {
		t.Errorf("another snapshot into the store of a view: %v", err)
	}
	if _, err := LoadSnapshotView(ctx, env.meta, objs, snap.ID, vopts); !errors.Is(err, ErrExist) {
		t.Errorf("a view into the store of the file system: %v", err)
	}
	half := memstore.Open(memstore.NewDisk())
	var b metastore.Batch
	b.Put(keyRestoring, []byte(snap.ID.String()))
	if err := half.Commit(ctx, &b); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshotView(ctx, half, objs, snap.ID, vopts); !errors.Is(err, ErrExist) {
		t.Errorf("a view into the store of a file system whose restore did not finish: %v", err)
	}
	if n := objs.changes.Load(); n != 0 {
		t.Errorf("the object store was changed %d times", n)
	}
	wantContent(t, contentOf(t, env.fs, "c"), pattern(30_000, 4))
	env.checkStore(false)
}

// A view whose loading was interrupted cannot be opened, and is loaded
// again.
func TestSnapshotViewInterrupted(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	env.file("a", pattern(30_000, 1))
	snap := env.snapshot("")
	disk := memstore.NewDisk()
	meta := memstore.Open(disk)
	vopts := ViewOptions{FSID: env.opts.FSID, TempDir: t.TempDir()}
	// After the mark, and with the last of the load.
	for _, last := range []bool{false, true} {
		var commits int
		disk.SetHook(func(b *metastore.Batch) error {
			commits++
			isLast := slices.ContainsFunc(b.Ops(), func(op metastore.Op) bool { return bytes.Equal(op.Key, keyView) })
			if last && isLast || !last && commits == 2 {
				return errInjected
			}
			return nil
		})
		if _, err := LoadSnapshotView(ctx, meta, env.objs, snap.ID, vopts); !errors.Is(err, errInjected) {
			t.Fatalf("a load that fails (at its end: %t): %v", last, err)
		}
		disk.SetHook(nil)
		if _, err := Open(ctx, meta, env.objs, env.opts); !errors.Is(err, ErrRestoring) {
			t.Errorf("Open after a load that failed (at its end: %t): %v", last, err)
		}
	}
	if stats, err := LoadSnapshotView(ctx, meta, env.objs, snap.ID, vopts); err != nil || !stats.Loaded {
		t.Fatalf("the load again: %+v, %v", stats, err)
	}
	view, err := Open(ctx, meta, env.objs, env.opts)
	if err != nil {
		t.Fatal(err)
	}
	defer view.Close(ctx)
	if _, ok := view.View(); !ok {
		t.Error("not a view")
	}
	wantContent(t, contentOf(t, view, "a"), pattern(30_000, 1))
}

// A snapshot that is deleted while a view of it is open takes the segments
// away once the garbage collection has run: the names and the attributes
// are still there, and reading the data fails.
func TestSnapshotViewOfADeletedSnapshot(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	env.file("gone", pattern(30_000, 1))
	env.file("kept", pattern(30_000, 2))
	snap := env.snapshot("")
	env.remove("gone")

	meta := memstore.Open(memstore.NewDisk())
	vopts := ViewOptions{FSID: env.opts.FSID, TempDir: t.TempDir()}
	if _, err := LoadSnapshotView(ctx, meta, env.objs, snap.ID, vopts); err != nil {
		t.Fatal(err)
	}
	view, err := Open(ctx, meta, env.objs, env.opts)
	if err != nil {
		t.Fatal(err)
	}
	defer view.Close(ctx)
	wantContent(t, contentOf(t, view, "gone"), pattern(30_000, 1))

	if err := env.fs.DeleteSnapshot(ctx, snap.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		env.gc(eager)
	}
	attr, err := view.Lookup(ctx, root, RootIno, "gone")
	if err != nil || attr.Size != 30_000 {
		t.Fatalf("the name and the size of the file whose data is gone: %+v, %v", attr, err)
	}
	_, err = readFile(ctx, view, attr.Ino)
	t.Logf("reading the file whose segment is gone: %v", err)
	if err == nil {
		t.Error("the data of a deleted segment was read")
	}
	// What the file system still has is still read.
	wantContent(t, contentOf(t, view, "kept"), pattern(30_000, 2))

	// Loaded already, it is served again without a look at the snapshot.
	if stats, err := LoadSnapshotView(ctx, meta, env.objs, snap.ID, vopts); err != nil || stats.Loaded {
		t.Errorf("the view of the deleted snapshot again: %+v, %v", stats, err)
	}
	// Loaded anew, it is not there.
	if _, err := LoadSnapshotView(ctx, memstore.Open(memstore.NewDisk()), env.objs, snap.ID, vopts); !errors.Is(err, ErrNoSnapshot) {
		t.Errorf("a new view of the deleted snapshot: %v", err)
	}
}
