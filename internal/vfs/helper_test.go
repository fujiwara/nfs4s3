package vfs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/metastore/memstore"
	"github.com/fujiwara/nfs4s3/internal/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
	"github.com/fujiwara/nfs4s3/internal/segment"
)

var errInjected = errors.New("injected failure")

// failPuts makes the uploads to the object store fail, or work again.
func (e *testEnv) failPuts(fail bool) {
	if !fail {
		e.objs.SetHook(nil)
		return
	}
	e.objs.SetHook(func(op objstore.Op, key string) error {
		if op == objstore.OpPut {
			return errInjected
		}
		return nil
	})
}

func (e *testEnv) puts() int64 { return e.objs.Count(objstore.OpPut) }
func (e *testEnv) gets() int64 { return e.objs.Count(objstore.OpGetRange) }

var (
	root  = Cred{UID: 0, GID: 0}
	alice = Cred{UID: 1000, GID: 1000, Groups: []uint32{1000, 50}}
	bob   = Cred{UID: 1001, GID: 1001}
)

// testEnv is a file system on an in-memory object store.
type testEnv struct {
	t    *testing.T
	objs *objstore.Inject
	meta metastore.Store
	// disk is what the metadata store persists, when it is in memory.
	disk *memstore.Disk
	fs   *FS
	opts Options
}

// newEnv returns a file system whose metadata is in memory, which makes a
// commit as fast as a map write.
func newEnv(t *testing.T, modify ...func(*Options)) *testEnv {
	t.Helper()
	disk := memstore.NewDisk()
	env := newEnvOn(t, objstore.NewInject(objstore.NewMemory()), memstore.Open(disk), modify...)
	env.disk = disk
	return env
}

// newFaultyEnv is like newEnv, except that the metadata is in the real
// store, which goes through the same wrapper as the data, so that injected
// failures hit it too.
func newFaultyEnv(t *testing.T, modify ...func(*Options)) *testEnv {
	t.Helper()
	objs := objstore.NewInject(objstore.NewMemory())
	meta, err := sqlitestore.Open(t.Context(), sqlitestore.Options{
		ObjectStore:        objs,
		Prefix:             "fs-test/meta",
		Dir:                t.TempDir(),
		FenceCheckInterval: -1,
		RetryInterval:      time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = meta.Close(context.Background()) })
	return newEnvOn(t, objs, meta, modify...)
}

func newEnvOn(t *testing.T, objs *objstore.Inject, meta metastore.Store, modify ...func(*Options)) *testEnv {
	t.Helper()
	// The root is world-writable and sticky, like /tmp, so that the test
	// users can work in it.
	if err := Mkfs(t.Context(), meta, MkfsOptions{Mode: 0o1777}); err != nil {
		t.Fatal(err)
	}
	// Root squash and the background flush are off unless a test asks.
	env := &testEnv{t: t, objs: objs, meta: meta, opts: Options{FSID: "fs-test", DisableRootSquash: true, FlushInterval: -1}}
	for _, fn := range modify {
		fn(&env.opts)
	}
	env.open()
	return env
}

func (e *testEnv) open() {
	e.t.Helper()
	fs, err := Open(e.t.Context(), e.meta, e.objs, e.opts)
	if err != nil {
		e.t.Fatal(err)
	}
	e.fs = fs
	e.t.Cleanup(func() { _ = fs.Close(context.Background()) })
}

// reopen closes the file system, which flushes it, and opens it again.
func (e *testEnv) reopen() {
	e.t.Helper()
	if err := e.fs.Close(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
	e.open()
}

// crash opens the file system again without flushing the old instance, as
// a new process does after the old one died.
func (e *testEnv) crash() {
	e.t.Helper()
	e.fs.stop()
	e.fs.wg.Wait()
	e.fs.packer.close()
	if e.disk != nil {
		// Whatever the old instance still tries to commit is refused.
		e.meta = memstore.Open(e.disk)
	}
	e.open()
}

func wantErr(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("got error %v, want %v", err, want)
	}
}

func (e *testEnv) create(cred Cred, dir uint64, name string, mode uint32) Attr {
	e.t.Helper()
	attr, created, err := tCreate(e.fs, e.t.Context(), cred, dir, name, mode, true)
	if err != nil || !created {
		e.t.Fatalf("Create(%q) = %v, %v", name, created, err)
	}
	return attr
}

func (e *testEnv) mkdir(cred Cred, dir uint64, name string, mode uint32) Attr {
	e.t.Helper()
	attr, err := tMkdir(e.fs, e.t.Context(), cred, dir, name, mode)
	if err != nil {
		e.t.Fatalf("Mkdir(%q): %v", name, err)
	}
	return attr
}

func (e *testEnv) attr(ino uint64) Attr {
	e.t.Helper()
	attr, err := e.fs.GetAttr(e.t.Context(), ino)
	if err != nil {
		e.t.Fatalf("GetAttr(%d): %v", ino, err)
	}
	return attr
}

func (e *testEnv) lookup(cred Cred, dir uint64, name string) Attr {
	e.t.Helper()
	attr, err := e.fs.Lookup(e.t.Context(), cred, dir, name)
	if err != nil {
		e.t.Fatalf("Lookup(%q): %v", name, err)
	}
	return attr
}

func (e *testEnv) write(cred Cred, ino, off uint64, data []byte) {
	e.t.Helper()
	if err := e.fs.Write(e.t.Context(), cred, ino, off, data, false); err != nil {
		e.t.Fatalf("Write(%d, %d bytes): %v", off, len(data), err)
	}
}

func (e *testEnv) commit(ino uint64) {
	e.t.Helper()
	if err := e.fs.Commit(e.t.Context(), ino); err != nil {
		e.t.Fatalf("Commit: %v", err)
	}
}

func (e *testEnv) readAll(cred Cred, ino uint64) []byte {
	e.t.Helper()
	var out []byte
	for {
		data, eof, err := e.fs.Read(e.t.Context(), cred, ino, uint64(len(out)), 300_000)
		if err != nil {
			e.t.Fatalf("Read at %d: %v", len(out), err)
		}
		out = append(out, data...)
		if eof {
			return out
		}
		if len(data) == 0 {
			e.t.Fatalf("Read at %d returned nothing before the end", len(out))
		}
	}
}

func (e *testEnv) truncate(cred Cred, ino, size uint64) {
	e.t.Helper()
	if _, err := e.fs.SetAttr(e.t.Context(), cred, ino, SetAttr{Size: &size}); err != nil {
		e.t.Fatalf("truncate to %d: %v", size, err)
	}
}

func (e *testEnv) names(dir uint64) []string {
	e.t.Helper()
	var names []string
	var cookie uint64
	for {
		entries, eof, err := e.fs.ReadDir(e.t.Context(), root, dir, cookie, 100)
		if err != nil {
			e.t.Fatalf("ReadDir: %v", err)
		}
		for _, de := range entries {
			names = append(names, de.Name)
			cookie = de.Cookie
		}
		if eof {
			return names
		}
	}
}

func (e *testEnv) scanAll(prefix []byte) []metastore.KV {
	e.t.Helper()
	var all []metastore.KV
	err := e.fs.scan(e.t.Context(), prefix, nil, func(kv metastore.KV) (bool, error) {
		all = append(all, kv)
		return true, nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return all
}

// checkInvariants verifies what must hold for the stored metadata whatever
// operations ran: extents of a file do not overlap and end within its size,
// every extent belongs to an inode and points into a segment that exists,
// and the bytes recorded as freed for a segment are exactly those no extent
// references any more.
func (e *testEnv) checkInvariants() {
	e.t.Helper()
	e.checkStore(true)
}

// checkStore is checkInvariants, except that with strict false a segment
// may hold bytes that are neither referenced nor recorded as freed. A crash
// between the upload of a segment and the commits that refer to it leaves
// such bytes.
func (e *testEnv) checkStore(strict bool) {
	e.t.Helper()
	live := make(map[segment.ID]uint64)
	var prevIno, prevEnd uint64
	sizes := make(map[uint64]uint64)
	for _, kv := range e.scanAll([]byte{kindInode}) {
		ino := binary.BigEndian.Uint64(kv.Key[1:])
		n, err := decodeInode(ino, kv.Value)
		if err != nil {
			e.t.Fatal(err)
		}
		sizes[ino] = n.Size
	}
	for _, kv := range e.scanAll([]byte{kindExtent}) {
		ino := binary.BigEndian.Uint64(kv.Key[1:])
		off, _ := parseExtentKey(kv.Key)
		ext, err := decodeExtent(off, kv.Value)
		if err != nil {
			e.t.Fatal(err)
		}
		size, ok := sizes[ino]
		if !ok {
			e.t.Errorf("extent at %d of inode %d, which does not exist", off, ino)
		}
		if ext.end() > size {
			e.t.Errorf("extent [%d, %d) of inode %d exceeds its size %d", off, ext.end(), ino, size)
		}
		if ino == prevIno && off < prevEnd {
			e.t.Errorf("extent at %d of inode %d overlaps the one ending at %d", off, ino, prevEnd)
		}
		prevIno, prevEnd = ino, ext.end()
		if !ext.inline() {
			live[ext.Segment] += uint64(ext.Length)
		}
	}

	total := make(map[segment.ID]uint64)
	freed := make(map[segment.ID]uint64)
	for _, kv := range e.scanAll([]byte{kindSegment}) {
		var id segment.ID
		copy(id[:], kv.Key[1:17])
		if len(kv.Key) == 17 {
			total[id] = binary.BigEndian.Uint64(kv.Value[1:])
		} else {
			freed[id] += binary.BigEndian.Uint64(kv.Value[1:])
		}
	}
	for id, n := range live {
		if _, ok := total[id]; !ok {
			e.t.Errorf("extents reference segment %s, which has no record", id)
		}
		if _, err := e.objs.Head(e.t.Context(), segment.Key(e.opts.FSID, id)); err != nil {
			e.t.Errorf("segment %s: %v", id, err)
		}
		_ = n
	}
	for id, n := range total {
		if live[id]+freed[id] > n || strict && live[id]+freed[id] != n {
			e.t.Errorf("segment %s: %d live + %d freed bytes, want %d in total", id, live[id], freed[id], n)
		}
	}
}

func pattern(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = seed + byte(i*7) + byte(i>>8)
	}
	return b
}

func wantContent(t *testing.T, got, want []byte) {
	t.Helper()
	if bytes.Equal(got, want) {
		return
	}
	if len(got) != len(want) {
		t.Errorf("content is %d bytes long, want %d", len(got), len(want))
		return
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("content differs at byte %d: got %#x, want %#x", i, got[i], want[i])
			return
		}
	}
}

// newEnvUnformatted returns a metadata store without a file system.
func newEnvUnformatted(t *testing.T) metastore.Store {
	t.Helper()
	return memstore.Open(memstore.NewDisk())
}

// The helpers below call the operations and drop the change information.

func tCreate(fs *FS, ctx context.Context, cred Cred, dir uint64, name string, mode uint32, exclusive bool) (Attr, bool, error) {
	attr, created, _, err := fs.Create(ctx, cred, dir, name, mode, exclusive)
	return attr, created, err
}

func tMkdir(fs *FS, ctx context.Context, cred Cred, dir uint64, name string, mode uint32) (Attr, error) {
	attr, _, err := fs.Mkdir(ctx, cred, dir, name, mode)
	return attr, err
}

func tSymlink(fs *FS, ctx context.Context, cred Cred, dir uint64, name, target string) (Attr, error) {
	attr, _, err := fs.Symlink(ctx, cred, dir, name, target)
	return attr, err
}

func tMknod(fs *FS, ctx context.Context, cred Cred, dir uint64, name string, typ FileType, mode uint32, rdev uint64) (Attr, error) {
	attr, _, err := fs.Mknod(ctx, cred, dir, name, typ, mode, rdev)
	return attr, err
}

func tLink(fs *FS, ctx context.Context, cred Cred, ino, dir uint64, name string) error {
	_, err := fs.Link(ctx, cred, ino, dir, name)
	return err
}

func tRemove(fs *FS, ctx context.Context, cred Cred, dir uint64, name string) error {
	_, err := fs.Remove(ctx, cred, dir, name)
	return err
}

func tRename(fs *FS, ctx context.Context, cred Cred, srcDir uint64, srcName string, dstDir uint64, dstName string) error {
	_, _, err := fs.Rename(ctx, cred, srcDir, srcName, dstDir, dstName)
	return err
}
