package vfs

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/objstore"
)

func (e *testEnv) clone(cred Cred, src, srcOff, dst, dstOff, count uint64) {
	e.t.Helper()
	if err := e.fs.Clone(e.t.Context(), cred, src, srcOff, dst, dstOff, count); err != nil {
		e.t.Fatalf("Clone: %v", err)
	}
}

func TestClone(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	src := env.create(alice, RootIno, "src", 0o644)
	data := pattern(3<<20, 1)
	env.write(alice, src.Ino, 0, data)
	env.commit(src.Ino)

	// A whole file: no request to the object store at all.
	dst := env.create(alice, RootIno, "dst", 0o644)
	gets, puts, copies, objects := env.gets(), env.puts(), env.objs.Count(objstore.OpCopy), len(env.segmentObjects())
	env.clone(alice, src.Ino, 0, dst.Ino, 0, 0)
	if env.gets() != gets || env.puts() != puts || env.objs.Count(objstore.OpCopy) != copies || len(env.segmentObjects()) != objects {
		t.Error("the clone made requests to the object store")
	}
	wantContent(t, env.readAll(alice, dst.Ino), data)
	if a := env.attr(dst.Ino); a.Size != uint64(len(data)) || a.Used != uint64(len(data)) {
		t.Errorf("the clone has size %d and takes %d bytes", a.Size, a.Used)
	}
	env.checkStore(true)

	// A write to the one is not in the other.
	env.write(alice, dst.Ino, 100, []byte("changed"))
	env.commit(dst.Ino)
	wantContent(t, env.readAll(alice, src.Ino), data)
	changed := bytes.Clone(data)
	copy(changed[100:], "changed")
	wantContent(t, env.readAll(alice, dst.Ino), changed)
	env.checkStore(true)

	// The clone stays when the source is gone, through runs of the
	// garbage collection, and the segment goes with its last reference.
	if err := tRemove(env.fs, ctx, alice, RootIno, "src"); err != nil {
		t.Fatal(err)
	}
	env.gc(GCOptions{})
	env.gc(GCOptions{})
	wantContent(t, env.readAll(alice, dst.Ino), changed)
	env.checkStore(true)
	again := env.create(alice, RootIno, "again", 0o644)
	env.clone(alice, dst.Ino, 0, again.Ino, 0, 0)
	if err := tRemove(env.fs, ctx, alice, RootIno, "dst"); err != nil {
		t.Fatal(err)
	}
	env.gc(GCOptions{})
	wantContent(t, env.readAll(alice, again.Ino), changed)
	env.checkStore(true)

	// A part, to another place, into a file with data and buffered
	// writes there.
	part := env.create(alice, RootIno, "part", 0o644)
	old := pattern(4<<20, 2)
	env.write(alice, part.Ino, 0, old)
	env.commit(part.Ino)
	env.write(alice, part.Ino, 1<<20, pattern(100, 3))
	env.clone(alice, again.Ino, 50, part.Ino, 1<<20-10, 2<<20)
	want := bytes.Clone(old)
	copy(want[1<<20-10:], changed[50:50+2<<20])
	wantContent(t, env.readAll(alice, part.Ino), want)

	// What is buffered for the source is in the clone.
	env.write(alice, again.Ino, 0, []byte("buffered"))
	small := env.create(alice, RootIno, "small", 0o644)
	env.clone(alice, again.Ino, 0, small.Ino, 0, 50)
	wantContent(t, env.readAll(alice, small.Ino), append([]byte("buffered"), changed[8:50]...))

	// Holes stay holes.
	sparse := env.create(alice, RootIno, "sparse", 0o644)
	env.write(alice, sparse.Ino, 1<<20, pattern(8192, 4))
	env.truncate(alice, sparse.Ino, 3<<20)
	holes := env.create(alice, RootIno, "holes", 0o644)
	env.clone(alice, sparse.Ino, 0, holes.Ino, 0, 0)
	if a := env.attr(holes.Ino); a.Size != 3<<20 || a.Used != 8192 {
		t.Errorf("the clone of a sparse file has size %d and takes %d bytes", a.Size, a.Used)
	}
	// Within a file, when the ranges are apart.
	env.clone(alice, holes.Ino, 1<<20, holes.Ino, 5<<20, 8192)
	if got := env.readAll(alice, holes.Ino); !bytes.Equal(got[5<<20:], got[1<<20:1<<20+8192]) {
		t.Error("a clone within a file")
	}

	// What cannot be cloned.
	size := uint64(len(changed))
	for name, tc := range map[string]struct {
		cred                     Cred
		src, off, dst, to, count uint64
		want                     error
	}{
		"beyond the end":    {alice, again.Ino, size - 10, small.Ino, 0, 11, ErrInvalid},
		"from past the end": {alice, again.Ino, size + 1, small.Ino, 0, 0, ErrInvalid},
		"onto itself":       {alice, again.Ino, 0, again.Ino, 100, 1000, ErrInvalid},
		"from a directory":  {alice, RootIno, 0, small.Ino, 0, 0, ErrIsDir},
		"to a directory":    {alice, again.Ino, 0, RootIno, 0, 0, ErrIsDir},
		"to another's file": {bob, again.Ino, 0, small.Ino, 0, 0, ErrAccess},
		"beyond every file": {alice, again.Ino, 0, small.Ino, MaxFileSize - 10, 1000, ErrFileTooBig},
	} {
		if err := env.fs.Clone(ctx, tc.cred, tc.src, tc.off, tc.dst, tc.to, tc.count); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}

	env.reopen()
	wantContent(t, env.readAll(alice, part.Ino), want)
	env.checkStore(true)
}

// TestCloneRandom clones and copies random ranges between files that are
// written, truncated and given holes at random, with runs of the garbage
// collection that repack, and compares the files with their models.
func TestCloneRandom(t *testing.T) {
	for _, async := range []bool{false, true} {
		name := "sync"
		if async {
			name = "async"
		}
		t.Run(name, func(t *testing.T) {
			small := func(o *Options) { o.SegmentTargetSize = 64 << 10 }
			env := newEnv(t, small)
			if async {
				objs := objstore.NewInject(objstore.NewMemory())
				env = newEnvOn(t, objs, openLazyMeta(t, objs, time.Hour), small, func(o *Options) { o.Async = AsyncAll })
			}
			ctx := t.Context()
			r := rand.New(rand.NewPCG(11, 11))
			const files, maxSize = 4, 400 << 10
			inos := make([]uint64, files)
			models := make([]*sparseModel, files)
			for i := range inos {
				inos[i] = env.create(alice, RootIno, string(rune('a'+i)), 0o644).Ino
				models[i] = &sparseModel{}
			}
			check := func() {
				for k := range inos {
					if len(models[k].data) > 0 {
						models[k].check(t, env, inos[k], r)
					}
				}
			}
			for step := range 400 {
				i := r.IntN(files)
				m, ino := models[i], inos[i]
				switch op := r.IntN(12); {
				case op < 3:
					off, n := r.IntN(maxSize), 1+r.IntN(100<<10)
					data := pattern(n, byte(step))
					env.write(alice, ino, uint64(off), data)
					m.write(off, data)
				case op < 4 && len(m.data) > 0:
					off, n := r.IntN(len(m.data)), 1+r.IntN(100<<10)
					if err := env.fs.Deallocate(ctx, alice, ino, uint64(off), uint64(n)); err != nil {
						t.Fatal(err)
					}
					m.punch(off, n)
				case op < 5:
					size := r.IntN(maxSize)
					env.truncate(alice, ino, uint64(size))
					m.truncate(size)
				case op < 6:
					env.commit(ino)
				case op < 7:
					if err := env.fs.Sync(ctx); err != nil {
						t.Fatal(err)
					}
					env.gc(GCOptions{RepackThreshold: 0.7})
				case len(m.data) > 0:
					j := r.IntN(files)
					off, to := r.IntN(len(m.data)), r.IntN(maxSize)
					length := r.IntN(len(m.data) - off + 1)
					if length == 0 {
						length = len(m.data) - off
					}
					overlap := i == j && off < to+length && to < off+length
					var err error
					if op < 11 {
						err = env.fs.Clone(ctx, alice, ino, uint64(off), inos[j], uint64(to), uint64(length))
					} else {
						_, err = env.fs.Copy(ctx, alice, ino, uint64(off), inos[j], uint64(to), uint64(length))
					}
					if overlap {
						if !errors.Is(err, ErrInvalid) {
							t.Fatalf("step %d: overlapping ranges: %v", step, err)
						}
						break
					}
					if err != nil {
						t.Fatalf("step %d: %v", step, err)
					}
					data, has := bytes.Clone(m.data[off:off+length]), append([]bool(nil), m.has[off:off+length]...)
					d := models[j]
					d.grow(to + length)
					d.punch(to, length)
					for k := range length {
						if has[k] {
							d.data[to+k], d.has[to+k] = data[k], true
						}
					}
				}
				if step%10 == 0 {
					check()
				}
			}
			if err := env.fs.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			env.gc(GCOptions{RepackThreshold: 0.5})
			env.gc(GCOptions{RepackThreshold: 0.5})
			env.reopen()
			check()
			env.checkStore(true)
			// With every file gone, nothing is left.
			for i := range inos {
				if err := tRemove(env.fs, ctx, alice, RootIno, string(rune('a'+i))); err != nil {
					t.Fatal(err)
				}
			}
			if err := env.fs.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			env.gc(GCOptions{})
			env.gc(GCOptions{})
			if left := env.segmentObjects(); len(left) != 0 {
				t.Errorf("%d segments are left when no file is", len(left))
			}
			env.checkStore(true)
		})
	}
}

// TestCloneAgainstGC is the sequence of tla/Gc.clone.fails.cfg and of
// Gc.clone.once.fails.cfg: a run of the garbage collection has read the
// extents of a file when that file is made a clone of another one, which
// is removed before the run reads its extents. The run saw no reference
// to the segment, and must leave it alone all the same.
func TestCloneAgainstGC(t *testing.T) {
	env := newEnv(t)
	env.fs.scanPageSize = 1
	ctx := t.Context()
	// The clone has the lower inode number: its extents are read first.
	dst := env.create(alice, RootIno, "dst", 0o644)
	env.write(alice, dst.Ino, 0, pattern(100<<10, 9))
	env.commit(dst.Ino)
	src := env.create(alice, RootIno, "src", 0o644)
	data := pattern(1<<20, 1)
	env.write(alice, src.Ino, 0, data)
	env.commit(src.Ino)

	done := false
	env.fs.gcDuringScan = func(ino uint64) {
		if ino != dst.Ino || done {
			return
		}
		done = true
		env.clone(alice, src.Ino, 0, dst.Ino, 0, 0)
		if err := tRemove(env.fs, ctx, alice, RootIno, "src"); err != nil {
			t.Error(err)
		}
	}
	env.gc(GCOptions{}) // no grace time
	env.fs.gcDuringScan = nil
	if !done {
		t.Fatal("nothing happened during the run")
	}
	env.reopen() // nothing is cached
	wantContent(t, env.readAll(alice, dst.Ino), data)
	env.checkStore(true)
	// The next run sees the reference, and the one after the file is
	// gone takes the segment.
	env.gc(GCOptions{})
	wantContent(t, env.readAll(alice, dst.Ino), data)
	if err := tRemove(env.fs, ctx, alice, RootIno, "dst"); err != nil {
		t.Fatal(err)
	}
	env.gc(GCOptions{})
	if left := env.segmentObjects(); len(left) != 0 {
		t.Errorf("%d segments are left when no file is", len(left))
	}
}

// TestCloneDuringRead: a read of the destination that runs while a range is
// cloned into it sees the file from before or from after, never the
// buffered writes from before over the clone.
func TestCloneDuringRead(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	const size = 64 << 10
	src := env.create(alice, RootIno, "src", 0o644)
	env.write(alice, src.Ino, 0, bytes.Repeat([]byte("C"), size))
	env.commit(src.Ino)
	dst := env.create(alice, RootIno, "dst", 0o644)
	stored := bytes.Repeat([]byte("A"), size)
	env.write(alice, dst.Ino, 0, stored)
	env.commit(dst.Ino)

	stop := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				result <- nil
				return
			default:
			}
			data, _, err := env.fs.Read(ctx, alice, dst.Ino, 0, size)
			if err != nil {
				result <- err
				return
			}
			// Buffered: B at the start. Stored: A. Cloned: C.
			if len(data) != size || data[0] == 'B' && data[size-1] != 'A' {
				result <- fmt.Errorf("a buffered write from before the clone over the clone: %d bytes, %q ... %q", len(data), data[0], data[size-1])
				return
			}
		}
	}()
	for range 50 {
		env.write(alice, dst.Ino, 0, bytes.Repeat([]byte("B"), 4096))
		env.clone(alice, src.Ino, 0, dst.Ino, 0, size)
		env.write(alice, dst.Ino, 0, stored)
		env.commit(dst.Ino)
	}
	close(stop)
	if err := <-result; err != nil {
		t.Error(err)
	}
}
