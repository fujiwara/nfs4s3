package vfs

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/objstore"
)

func (e *testEnv) copy(cred Cred, src, srcOff, dst, dstOff, count uint64) uint64 {
	e.t.Helper()
	n, err := e.fs.Copy(e.t.Context(), cred, src, srcOff, dst, dstOff, count)
	if err != nil {
		e.t.Fatalf("Copy: %v", err)
	}
	return n
}

func TestCopy(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	src := env.create(alice, RootIno, "src", 0o644)
	data := pattern(3<<20, 1)
	env.write(alice, src.Ino, 0, data)
	env.commit(src.Ino)

	// A whole file: the object store copies its segment, and no data is
	// read or written by the server.
	dst := env.create(alice, RootIno, "dst", 0o644)
	gets, puts := env.gets(), env.puts()
	if n := env.copy(alice, src.Ino, 0, dst.Ino, 0, 0); n != uint64(len(data)) {
		t.Fatalf("copied %d bytes, want %d", n, len(data))
	}
	if c := env.objs.Count(objstore.OpCopy); c != 1 {
		t.Errorf("%d copies of objects, want 1", c)
	}
	if env.gets() != gets || env.puts() != puts {
		t.Errorf("the copy read %d and wrote %d objects", env.gets()-gets, env.puts()-puts)
	}
	wantContent(t, env.readAll(alice, dst.Ino), data)
	if a := env.attr(dst.Ino); a.Size != uint64(len(data)) || a.Used != uint64(len(data)) {
		t.Errorf("the copy has size %d and takes %d bytes", a.Size, a.Used)
	}
	// The check reads the objects: the copy says it is the segment it
	// was copied from, and its record knows that.
	env.checkStore(true)

	// The copy stays when the source is gone, and can be copied again.
	if err := tRemove(env.fs, ctx, alice, RootIno, "src"); err != nil {
		t.Fatal(err)
	}
	env.gc(GCOptions{})
	env.gc(GCOptions{})
	wantContent(t, env.readAll(alice, dst.Ino), data)
	again := env.create(alice, RootIno, "again", 0o644)
	env.copy(alice, dst.Ino, 0, again.Ino, 0, 0)
	wantContent(t, env.readAll(alice, again.Ino), data)
	env.checkStore(true)

	// A part of a segment that is less than half of it is read and
	// written; a part that is more is copied as the object, and the rest
	// of the object is not referenced.
	copies := env.objs.Count(objstore.OpCopy)
	part := env.create(alice, RootIno, "part", 0o644)
	env.copy(alice, dst.Ino, 1000, part.Ino, 5000, 1<<20)
	if c := env.objs.Count(objstore.OpCopy); c != copies {
		t.Errorf("a third of a segment was copied as an object")
	}
	want := make([]byte, 5000+1<<20)
	copy(want[5000:], data[1000:])
	wantContent(t, env.readAll(alice, part.Ino), want)
	most := env.create(alice, RootIno, "most", 0o644)
	env.copy(alice, dst.Ino, 100, most.Ino, 0, 2<<20)
	if c := env.objs.Count(objstore.OpCopy); c != copies+1 {
		t.Errorf("two thirds of a segment were not copied as an object")
	}
	wantContent(t, env.readAll(alice, most.Ino), data[100:100+2<<20])

	// Into a file that has data and buffered writes there: the range is
	// replaced, what is around it stays.
	old := pattern(4<<20, 2)
	env.write(alice, again.Ino, 0, old)
	env.commit(again.Ino)
	env.write(alice, again.Ino, 1<<20, pattern(100, 3))
	env.copy(alice, dst.Ino, 0, again.Ino, 1<<20-10, 2<<20)
	want = bytes.Clone(old)
	copy(want[1<<20-10:], data[:2<<20])
	wantContent(t, env.readAll(alice, again.Ino), want)

	// What is buffered for the source is copied too.
	env.write(alice, dst.Ino, 0, []byte("buffered"))
	small := env.create(alice, RootIno, "small", 0o644)
	env.copy(alice, dst.Ino, 0, small.Ino, 0, 100)
	wantContent(t, env.readAll(alice, small.Ino), append([]byte("buffered"), data[8:100]...))

	// Holes stay holes, and the copy ends where the source does.
	sparse := env.create(alice, RootIno, "sparse", 0o644)
	env.write(alice, sparse.Ino, 1<<20, pattern(8192, 4))
	env.truncate(alice, sparse.Ino, 3<<20)
	holes := env.create(alice, RootIno, "holes", 0o644)
	if n := env.copy(alice, sparse.Ino, 0, holes.Ino, 0, 100<<20); n != 3<<20 {
		t.Errorf("copied %d bytes of a file of 3 MiB", n)
	}
	if a := env.attr(holes.Ino); a.Size != 3<<20 || a.Used != 8192 {
		t.Errorf("the copy of a sparse file has size %d and takes %d bytes", a.Size, a.Used)
	}
	if pos, _, err := env.fs.Seek(ctx, alice, holes.Ino, 0, false); err != nil || pos != 1<<20 {
		t.Errorf("data of the copy starts at %d, %v", pos, err)
	}

	// What cannot be copied.
	for name, tc := range map[string]struct {
		cred              Cred
		src, off, dst, to uint64
		want              error
	}{
		"from the end":      {alice, dst.Ino, uint64(len(data)), small.Ino, 0, ErrInvalid},
		"onto itself":       {alice, dst.Ino, 0, dst.Ino, 100, ErrInvalid},
		"from a directory":  {alice, RootIno, 0, small.Ino, 0, ErrIsDir},
		"to a directory":    {alice, dst.Ino, 0, RootIno, 0, ErrIsDir},
		"to another's file": {bob, dst.Ino, 0, small.Ino, 0, ErrAccess},
		"beyond every file": {alice, dst.Ino, 0, small.Ino, MaxFileSize - 10, ErrFileTooBig},
	} {
		if _, err := env.fs.Copy(ctx, tc.cred, tc.src, tc.off, tc.dst, tc.to, 1000); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	// Within a file, when the ranges are apart.
	env.copy(alice, dst.Ino, 0, dst.Ino, 4<<20, 1000)
	if got := env.readAll(alice, dst.Ino); !bytes.Equal(got[4<<20:], got[:1000]) {
		t.Error("a copy within a file")
	}

	env.reopen()
	wantContent(t, env.readAll(alice, again.Ino), want)
	env.checkInvariants()
	env.checkStore(true)
}

// TestCopyRandom copies random ranges between files that are written,
// truncated and given holes at random, and compares them with their models.
func TestCopyRandom(t *testing.T) {
	for _, async := range []bool{false, true} {
		name := "sync"
		if async {
			name = "async"
		}
		t.Run(name, func(t *testing.T) {
			// Segments of 64 KiB, so that copies of objects and of
			// bytes both happen.
			small := func(o *Options) { o.SegmentTargetSize = 64 << 10 }
			env := newEnv(t, small)
			if async {
				objs := objstore.NewInject(objstore.NewMemory())
				env = newEnvOn(t, objs, openLazyMeta(t, objs, time.Hour), small, func(o *Options) { o.Async = AsyncAll })
			}
			ctx := t.Context()
			r := rand.New(rand.NewPCG(7, 7))
			const files, maxSize = 3, 400 << 10
			inos := make([]uint64, files)
			models := make([]*sparseModel, files)
			for i := range inos {
				inos[i] = env.create(alice, RootIno, string(rune('a'+i)), 0o644).Ino
				models[i] = &sparseModel{}
			}
			objectCopies := env.objs.Count(objstore.OpCopy)
			for step := range 300 {
				i := r.IntN(files)
				m, ino := models[i], inos[i]
				switch op := r.IntN(10); {
				case op < 4:
					off, n := r.IntN(maxSize), 1+r.IntN(100<<10)
					data := pattern(n, byte(step))
					env.write(alice, ino, uint64(off), data)
					m.write(off, data)
				case op < 5 && len(m.data) > 0:
					off, n := r.IntN(len(m.data)), 1+r.IntN(100<<10)
					if err := env.fs.Deallocate(ctx, alice, ino, uint64(off), uint64(n)); err != nil {
						t.Fatal(err)
					}
					m.punch(off, n)
				case op < 6:
					size := r.IntN(maxSize)
					env.truncate(alice, ino, uint64(size))
					m.truncate(size)
				case op < 7:
					env.commit(ino)
				case len(m.data) > 0:
					j := r.IntN(files)
					off, to, n := r.IntN(len(m.data)), r.IntN(maxSize), r.IntN(300<<10)
					length := min(n, len(m.data)-off)
					if n == 0 {
						length = len(m.data) - off
					}
					got, err := env.fs.Copy(ctx, alice, ino, uint64(off), inos[j], uint64(to), uint64(n))
					if i == j && off < to+length && to < off+length {
						if !errors.Is(err, ErrInvalid) {
							t.Fatalf("step %d: overlapping copy: %v", step, err)
						}
						break
					}
					if err != nil || got != uint64(length) {
						t.Fatalf("step %d: Copy = %d, %v, want %d", step, got, err, length)
					}
					// The model: a hole for the range, then what the
					// source has there.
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
					for k := range inos {
						if len(models[k].data) > 0 {
							models[k].check(t, env, inos[k], r)
						}
					}
				}
			}
			if env.objs.Count(objstore.OpCopy) == objectCopies {
				t.Error("no object was copied")
			}
			if err := env.fs.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			env.gc(GCOptions{RepackThreshold: 0.5})
			env.gc(GCOptions{RepackThreshold: 0.5})
			env.reopen()
			for k := range inos {
				if len(models[k].data) > 0 {
					models[k].check(t, env, inos[k], r)
				}
			}
			env.checkInvariants()
			env.checkStore(true)
		})
	}
}

// TestCopyAgainstGC is the sequence of tla/Gc.copy.fails.cfg: the garbage
// collection runs after the object store has copied a segment and before
// the commit that points to the copy. The copy is a flight, so the run
// must leave the new object alone, though nothing knows it yet.
func TestCopyAgainstGC(t *testing.T) {
	env := newEnv(t)
	src := env.create(alice, RootIno, "src", 0o644)
	data := pattern(3<<20, 1)
	env.write(alice, src.Ino, 0, data)
	env.commit(src.Ino)
	// A second segment, of which the copy takes less than half: that
	// part is read after the first segment was copied.
	tail := pattern(1<<20, 2)
	env.write(alice, src.Ino, 3<<20, tail)
	env.commit(src.Ino)
	env.reopen() // nothing is cached

	var ran atomic.Bool
	env.objs.SetHook(func(op objstore.Op, key string) error {
		if op != objstore.OpGetRange || env.objs.Count(objstore.OpCopy) == 0 || !ran.CompareAndSwap(false, true) {
			return nil
		}
		// Strays of any age go.
		if _, err := env.fs.GC(t.Context(), GCOptions{}); err != nil {
			t.Errorf("GC: %v", err)
		}
		return nil
	})
	dst := env.create(alice, RootIno, "dst", 0o644)
	env.copy(alice, src.Ino, 0, dst.Ino, 0, 3<<20+1000)
	env.objs.SetHook(nil)
	if !ran.Load() {
		t.Fatal("the garbage collection did not run during the copy")
	}
	wantContent(t, env.readAll(alice, dst.Ino), append(bytes.Clone(data), tail[:1000]...))
	env.checkStore(true)
}

// TestCopyDuringRead: a read of the destination that runs while a range is
// copied into it sees the file from before or from after, never the
// buffered writes from before over the copy.
func TestCopyDuringRead(t *testing.T) {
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
			// Buffered: B at the start. Stored: A. Copied: C.
			if len(data) != size || data[0] == 'B' && data[size-1] != 'A' {
				result <- fmt.Errorf("a buffered write from before the copy over the copy: %d bytes, %q ... %q", len(data), data[0], data[size-1])
				return
			}
		}
	}()
	for range 50 {
		env.write(alice, dst.Ino, 0, bytes.Repeat([]byte("B"), 4096))
		env.copy(alice, src.Ino, 0, dst.Ino, 0, size)
		env.write(alice, dst.Ino, 0, stored)
		env.commit(dst.Ino)
	}
	close(stop)
	if err := <-result; err != nil {
		t.Error(err)
	}
}

// TestCopyWithoutCopyObject: on a store that cannot copy objects, the data
// is read and written.
func TestCopyWithoutCopyObject(t *testing.T) {
	env := newEnv(t)
	src := env.create(alice, RootIno, "src", 0o644)
	data := pattern(3<<20, 1)
	env.write(alice, src.Ino, 0, data)
	env.commit(src.Ino)
	env.objs.SetHook(func(op objstore.Op, key string) error {
		if op == objstore.OpCopy {
			return errors.New("not implemented")
		}
		return nil
	})
	dst := env.create(alice, RootIno, "dst", 0o644)
	puts := env.puts()
	if n := env.copy(alice, src.Ino, 0, dst.Ino, 0, 0); n != uint64(len(data)) {
		t.Fatalf("copied %d bytes", n)
	}
	env.objs.SetHook(nil)
	if env.puts() == puts {
		t.Error("nothing was written")
	}
	wantContent(t, env.readAll(alice, dst.Ino), data)
	env.checkStore(true)
}
