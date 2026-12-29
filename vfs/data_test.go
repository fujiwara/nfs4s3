package vfs

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/blockcache"
	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/objstore"
)

func TestWriteAndRead(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)

	if data, eof, err := env.fs.Read(ctx, alice, f.Ino, 0, 100); err != nil || !eof || len(data) != 0 {
		t.Errorf("read of an empty file = %d bytes, %v, %v", len(data), eof, err)
	}
	want := pattern(100_000, 1)
	env.write(alice, f.Ino, 0, want)

	// Buffered data is visible at once, with its size and times.
	a := env.attr(f.Ino)
	if a.Size != 100_000 || a.Change <= f.Change || a.Mtime.Before(f.Mtime) {
		t.Errorf("attributes with a buffered write = %+v", a)
	}
	wantContent(t, env.readAll(alice, f.Ino), want)
	if kvs := env.scanAll(extentPrefix(f.Ino)); len(kvs) != 0 {
		t.Errorf("%d extents before the commit", len(kvs))
	}

	env.commit(f.Ino)
	if got := env.attr(f.Ino); got != a {
		t.Errorf("attributes changed by the commit: %+v, before: %+v", got, a)
	}
	wantContent(t, env.readAll(alice, f.Ino), want)
	if n := env.fs.buffered.Load(); n != 0 {
		t.Errorf("%d bytes still buffered after the commit", n)
	}
	if len(env.fs.bufs) != 0 {
		t.Errorf("%d buffers left after the commit", len(env.fs.bufs))
	}

	// Reads of parts, across the end and beyond it.
	for _, tc := range []struct {
		off     uint64
		size    int
		wantLen int
		wantEOF bool
	}{
		{0, 10, 10, false},
		{99_990, 10, 10, true},
		{99_990, 100, 10, true},
		{50_000, 1, 1, false},
		{100_000, 10, 0, true},
		{200_000, 10, 0, true},
		{10, 0, 0, false},
	} {
		data, eof, err := env.fs.Read(ctx, alice, f.Ino, tc.off, tc.size)
		if err != nil || len(data) != tc.wantLen || eof != tc.wantEOF {
			t.Errorf("Read(%d, %d) = %d bytes, eof %v, %v", tc.off, tc.size, len(data), eof, err)
			continue
		}
		wantContent(t, data, want[min(tc.off, 100_000):][:tc.wantLen])
	}
	_, _, err := env.fs.Read(ctx, alice, f.Ino, 0, -1)
	wantErr(t, err, ErrInvalid)
	wantErr(t, env.fs.Write(ctx, alice, f.Ino, MaxFileSize, []byte("x"), false), ErrFileTooBig)
	wantErr(t, env.fs.Write(ctx, alice, 999_999, 0, []byte("x"), false), ErrStale)
	if err := env.fs.Commit(ctx, Cred{}, 999_999); err != nil {
		t.Errorf("Commit of a file without buffered writes: %v", err)
	}

	env.reopen()
	wantContent(t, env.readAll(alice, f.Ino), want)
	env.checkInvariants()
}

func TestInlineAndSegmentExtents(t *testing.T) {
	env := newEnv(t)
	small := env.create(alice, RootIno, "small", 0o644)
	env.write(alice, small.Ino, 0, pattern(4096, 1))
	env.commit(small.Ino)
	large := env.create(alice, RootIno, "large", 0o644)
	env.write(alice, large.Ino, 0, pattern(4097, 2))
	env.commit(large.Ino)

	if puts := env.puts(); puts != 1 {
		t.Errorf("%d segments uploaded, want 1: data up to the threshold is stored inline", puts)
	}
	for ino, wantInline := range map[uint64]bool{small.Ino: true, large.Ino: false} {
		kvs := env.scanAll(extentPrefix(ino))
		if len(kvs) != 1 {
			t.Fatalf("inode %d has %d extents, want 1", ino, len(kvs))
		}
		e, err := decodeExtent(0, kvs[0].Value)
		if err != nil || e.inline() != wantInline {
			t.Errorf("inode %d: inline = %v, %v, want %v", ino, e.inline(), err, wantInline)
		}
	}
	wantContent(t, env.readAll(alice, small.Ino), pattern(4096, 1))
	wantContent(t, env.readAll(alice, large.Ino), pattern(4097, 2))
	env.checkInvariants()
}

// Where no writer waits for S3, a small write is stored with the metadata
// only at the head of its file: small writes all over a large file would
// fill the metadata, which a start has to restore. Where a writer waits,
// every small write is, so that its sync is one upload.
func TestInlineOnlyAtTheHeadWhenNobodyWaits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		async Async
		// What the writer says for itself.
		caller Async
		// Whether a small write far into a file is stored inline.
		far bool
	}{
		{"every change waits", AsyncNone, AsyncDefault, true},
		{"names do not wait", AsyncNamespace, AsyncDefault, true},
		{"nothing waits", AsyncAll, AsyncDefault, false},
		{"a writer that does not wait, where the others do", AsyncNone, AsyncAll, false},
		{"a writer whose names do not wait, where the others wait", AsyncNone, AsyncNamespace, true},
		{"a writer that waits, where the others do not", AsyncAll, AsyncNone, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objs := objstore.NewInject(objstore.NewMemory())
			env := newEnvOn(t, objs, openLazyMeta(t, objs, time.Hour), func(o *Options) { o.Async = tc.async })
			f := env.create(alice, RootIno, "f", 0o644)
			writer := alice
			writer.Async = tc.caller
			// One piece at the head, one that ends at the threshold, one
			// that crosses it, one far into the file.
			pieces := []struct {
				off    uint64
				length int
				inline bool
			}{
				{0, 1000, true},
				{3000, 1096, true},
				{4000, 1000, tc.far},
				{1 << 20, 4096, tc.far},
			}
			for i, p := range pieces {
				env.write(writer, f.Ino, p.off, pattern(p.length, byte(i+1)))
				// A commit is acknowledged early where nothing waits; this
				// flushes in every mode.
				if err := env.fs.Sync(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			got := map[uint64]bool{}
			for _, kv := range env.scanAll(extentPrefix(f.Ino)) {
				off, _ := parseExtentKey(kv.Key)
				e, err := decodeExtent(off, kv.Value)
				if err != nil {
					t.Fatal(err)
				}
				got[off] = e.inline()
			}
			// The piece at 3000 cut the one at the head, and the one at
			// 4000 cut that: what is checked is where each begins.
			for _, p := range pieces {
				inline, ok := got[p.off]
				if !ok || inline != p.inline {
					t.Errorf("the piece at %d of %d bytes: inline = %v (found %v), want %v", p.off, p.length, inline, ok, p.inline)
				}
			}
			for i, p := range pieces[2:] {
				data, _, err := env.fs.Read(t.Context(), alice, f.Ino, p.off, p.length)
				if err != nil {
					t.Fatal(err)
				}
				wantContent(t, data, pattern(p.length, byte(i+3)))
			}
			env.checkInvariants()
		})
	}
}

func TestSequentialWritesCoalesce(t *testing.T) {
	env := newEnv(t)
	f := env.create(alice, RootIno, "f", 0o644)
	want := pattern(1<<20, 5)
	for off := 0; off < len(want); off += 8192 {
		env.write(alice, f.Ino, uint64(off), want[off:off+8192])
	}
	env.commit(f.Ino)
	if kvs := env.scanAll(extentPrefix(f.Ino)); len(kvs) != 1 {
		t.Errorf("%d extents for sequential writes, want 1", len(kvs))
	}
	if puts := env.puts(); puts != 1 {
		t.Errorf("%d segments uploaded, want 1", puts)
	}
	wantContent(t, env.readAll(alice, f.Ino), want)
}

func TestLargeWriteSpansExtentsAndSegments(t *testing.T) {
	env := newEnv(t, func(o *Options) { o.SegmentTargetSize = 5 << 20 })
	f := env.create(alice, RootIno, "f", 0o644)
	want := pattern(11<<20+123, 9)
	env.write(alice, f.Ino, 0, want)
	env.commit(f.Ino)
	if kvs := env.scanAll(extentPrefix(f.Ino)); len(kvs) != 3 {
		t.Errorf("%d extents, want 3 of at most %d bytes", len(kvs), MaxExtentSize)
	}
	if puts := env.puts(); puts != 2 {
		t.Errorf("%d segments uploaded, want 2", puts)
	}
	wantContent(t, env.readAll(alice, f.Ino), want)
	// A read that crosses an extent boundary.
	data, _, err := env.fs.Read(t.Context(), alice, f.Ino, MaxExtentSize-10, 20)
	if err != nil {
		t.Fatal(err)
	}
	wantContent(t, data, want[MaxExtentSize-10:MaxExtentSize+10])
	env.checkInvariants()
}

func TestHoles(t *testing.T) {
	env := newEnv(t)
	f := env.create(alice, RootIno, "f", 0o644)
	want := make([]byte, 9<<20+10_000)
	// A write far beyond the end leaves a hole that is larger than an extent.
	copy(want[9<<20:], pattern(10_000, 1))
	env.write(alice, f.Ino, 9<<20, want[9<<20:])
	copy(want[1000:], pattern(5000, 2))
	env.write(alice, f.Ino, 1000, want[1000:6000])
	wantContent(t, env.readAll(alice, f.Ino), want)
	env.commit(f.Ino)
	wantContent(t, env.readAll(alice, f.Ino), want)
	if a := env.attr(f.Ino); a.Size != uint64(len(want)) {
		t.Errorf("size = %d, want %d", a.Size, len(want))
	}
	if puts := env.puts(); puts != 1 {
		t.Errorf("%d segments uploaded, want 1: holes take no space", puts)
	}
	env.checkInvariants()
}

func TestOverwrite(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	want := pattern(300_000, 1)
	env.write(alice, f.Ino, 0, want)
	env.commit(f.Ino)

	overwrite := func(off, n int, seed byte) {
		t.Helper()
		data := pattern(n, seed)
		if off+n > len(want) {
			want = append(want, make([]byte, off+n-len(want))...)
		}
		copy(want[off:], data)
		env.write(alice, f.Ino, uint64(off), data)
	}
	// In the middle of an extent, which splits it in two.
	overwrite(100_000, 50_000, 2)
	wantContent(t, env.readAll(alice, f.Ino), want)
	env.commit(f.Ino)
	wantContent(t, env.readAll(alice, f.Ino), want)
	if kvs := env.scanAll(extentPrefix(f.Ino)); len(kvs) != 3 {
		t.Errorf("%d extents after an overwrite in the middle, want 3", len(kvs))
	}
	// A slice of a record is read with a range request for just that slice.
	gets := env.gets()
	data, _, err := env.fs.Read(ctx, alice, f.Ino, 200_000, 100)
	if err != nil {
		t.Fatal(err)
	}
	wantContent(t, data, want[200_000:200_100])
	if n := env.gets() - gets; n != 1 {
		t.Errorf("%d range requests for a read inside one extent, want 1", n)
	}

	overwrite(0, 10, 3)           // the head of an extent, inline
	overwrite(149_990, 20, 4)     // across two extents
	overwrite(90_000, 120_000, 5) // covering an extent entirely
	overwrite(299_000, 20_000, 6) // across the end of the file
	overwrite(5, 100, 7)          // across an inline extent and a slice
	overwrite(120_000, 10, 8)     // buffered twice before the flush
	overwrite(120_005, 10_000, 9)
	wantContent(t, env.readAll(alice, f.Ino), want)
	env.commit(f.Ino)
	wantContent(t, env.readAll(alice, f.Ino), want)
	if a := env.attr(f.Ino); a.Size != 319_000 {
		t.Errorf("size = %d, want 319000", a.Size)
	}
	env.checkInvariants()

	env.reopen()
	wantContent(t, env.readAll(alice, f.Ino), want)
}

func TestTruncate(t *testing.T) {
	env := newEnv(t)
	f := env.create(alice, RootIno, "f", 0o644)
	want := pattern(200_000, 1)
	env.write(alice, f.Ino, 0, want)
	env.commit(f.Ino)

	// Shrinking cuts an extent; growing again must read zeros, not what
	// was there before.
	env.truncate(alice, f.Ino, 50_000)
	wantContent(t, env.readAll(alice, f.Ino), want[:50_000])
	env.checkInvariants()
	env.truncate(alice, f.Ino, 120_000)
	want = append(want[:50_000:50_000], make([]byte, 70_000)...)
	wantContent(t, env.readAll(alice, f.Ino), want)
	if a := env.attr(f.Ino); a.Size != 120_000 {
		t.Errorf("size = %d, want 120000", a.Size)
	}

	// The same with data that is still buffered.
	env.write(alice, f.Ino, 100_000, pattern(100_000, 2))
	env.truncate(alice, f.Ino, 150_000)
	env.truncate(alice, f.Ino, 180_000)
	want = append(want[:100_000:100_000], pattern(100_000, 2)[:50_000]...)
	want = append(want, make([]byte, 30_000)...)
	wantContent(t, env.readAll(alice, f.Ino), want)
	env.commit(f.Ino)
	wantContent(t, env.readAll(alice, f.Ino), want)
	env.checkInvariants()

	// Buffered data beyond the new size never reaches the store.
	env.write(alice, f.Ino, 500_000, pattern(10_000, 3))
	env.truncate(alice, f.Ino, 10)
	env.commit(f.Ino)
	wantContent(t, env.readAll(alice, f.Ino), want[:10])
	if n := env.fs.buffered.Load(); n != 0 {
		t.Errorf("%d bytes buffered after a truncation and a commit", n)
	}

	env.truncate(alice, f.Ino, 0)
	if kvs := env.scanAll(extentPrefix(f.Ino)); len(kvs) != 0 {
		t.Errorf("%d extents in an empty file", len(kvs))
	}
	// A truncation to the current size still counts as a modification.
	before := env.attr(f.Ino)
	env.truncate(alice, f.Ino, 0)
	if a := env.attr(f.Ino); a.Change <= before.Change {
		t.Error("truncation to the same size did not advance the change attribute")
	}
	env.checkInvariants()
	env.reopen()
	if got := env.readAll(alice, f.Ino); len(got) != 0 {
		t.Errorf("%d bytes after reopen, want none", len(got))
	}
}

func TestDurability(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	synced := env.create(alice, RootIno, "synced", 0o644)
	committed := env.create(alice, RootIno, "committed", 0o644)
	unstable := env.create(alice, RootIno, "unstable", 0o644)
	if err := env.fs.Write(ctx, alice, synced.Ino, 0, pattern(20_000, 1), true); err != nil {
		t.Fatal(err)
	}
	env.write(alice, committed.Ino, 0, pattern(20_000, 2))
	env.commit(committed.Ino)
	env.write(alice, committed.Ino, 5000, pattern(100, 9)) // after the commit
	env.write(alice, unstable.Ino, 0, pattern(20_000, 3))

	env.crash()
	wantContent(t, env.readAll(alice, synced.Ino), pattern(20_000, 1))
	wantContent(t, env.readAll(alice, committed.Ino), pattern(20_000, 2))
	// An unstable write that was never committed is gone after a crash,
	// and so is what it did to the attributes.
	if a := env.attr(unstable.Ino); a.Size != 0 || a.Change != unstable.Change {
		t.Errorf("uncommitted file after a crash: %+v", a)
	}
	env.checkInvariants()

	// Close persists what is buffered.
	env.write(alice, unstable.Ino, 0, pattern(20_000, 4))
	env.reopen()
	wantContent(t, env.readAll(alice, unstable.Ino), pattern(20_000, 4))
}

func TestFlushFailure(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	want := pattern(50_000, 1)
	env.write(alice, f.Ino, 0, want)

	env.failPuts(true)
	wantErr(t, env.fs.Commit(ctx, Cred{}, f.Ino), errInjected)
	// The data stays buffered and visible, and newer writes stay on top.
	wantContent(t, env.readAll(alice, f.Ino), want)
	copy(want[100:], pattern(200, 2))
	env.write(alice, f.Ino, 100, want[100:300])
	wantErr(t, env.fs.Write(ctx, alice, f.Ino, 40_000, want[40_000:40_010], true), errInjected)
	wantErr(t, env.fs.Sync(ctx), errInjected)
	wantContent(t, env.readAll(alice, f.Ino), want)
	if n := env.fs.buffered.Load(); n != 50_000 {
		t.Errorf("%d bytes buffered, want 50000", n)
	}

	env.failPuts(false)
	env.commit(f.Ino)
	wantContent(t, env.readAll(alice, f.Ino), want)
	if n := env.fs.buffered.Load(); n != 0 {
		t.Errorf("%d bytes buffered after the commit", n)
	}
	env.checkInvariants()
	env.crash()
	wantContent(t, env.readAll(alice, f.Ino), want)
}

func TestRemoveWithBufferedWrites(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	env.write(alice, f.Ino, 0, pattern(30_000, 1))
	env.commit(f.Ino)
	env.write(alice, f.Ino, 10_000, pattern(30_000, 2))
	if err := tRemove(env.fs, ctx, alice, RootIno, "f"); err != nil {
		t.Fatal(err)
	}
	_, _, err := env.fs.Read(ctx, alice, f.Ino, 0, 10)
	wantErr(t, err, ErrStale)
	if err := env.fs.Sync(ctx); err != nil {
		t.Errorf("Sync after removing a file with buffered writes: %v", err)
	}
	if n := env.fs.buffered.Load(); n != 0 || len(env.fs.bufs) != 0 {
		t.Errorf("%d bytes in %d buffers left", n, len(env.fs.bufs))
	}
	if kvs := env.scanAll(extentPrefix(f.Ino)); len(kvs) != 0 {
		t.Errorf("%d extents of a removed file", len(kvs))
	}
	env.checkInvariants()
}

func TestWriteClearsSetID(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	mode := uint32(0o6777)
	for i, tc := range []struct {
		writer Cred
		want   uint32
	}{
		{bob, 0o777},
		{root, 0o6777},
	} {
		f := env.create(alice, RootIno, fmt.Sprint("f", i), 0o777)
		if _, err := env.fs.SetAttr(ctx, alice, f.Ino, SetAttr{Mode: &mode}); err != nil {
			t.Fatal(err)
		}
		if err := env.fs.Write(ctx, tc.writer, f.Ino, 0, []byte("x"), false); err != nil {
			t.Fatal(err)
		}
		if a := env.attr(f.Ino); a.Mode != tc.want {
			t.Errorf("mode after a buffered write by uid %d = %o, want %o", tc.writer.UID, a.Mode, tc.want)
		}
		env.commit(f.Ino)
		if a := env.attr(f.Ino); a.Mode != tc.want {
			t.Errorf("mode after a committed write by uid %d = %o, want %o", tc.writer.UID, a.Mode, tc.want)
		}
	}
	// Without group execute, the set-group-ID bit marks mandatory
	// locking and is kept. A truncation counts as a write.
	f := env.create(alice, RootIno, "g", 0o644)
	mode = 0o6644
	if _, err := env.fs.SetAttr(ctx, alice, f.Ino, SetAttr{Mode: &mode}); err != nil {
		t.Fatal(err)
	}
	env.truncate(alice, f.Ino, 10)
	if a := env.attr(f.Ino); a.Mode != 0o2644 {
		t.Errorf("mode after a truncation = %o, want 2644", a.Mode)
	}
}

func TestBufferedWriteTimes(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	env.write(alice, f.Ino, 0, []byte("data"))
	written := env.attr(f.Ino)
	if !written.Mtime.After(f.Mtime) || !written.Ctime.Equal(written.Mtime) {
		t.Errorf("times after a write: %+v, created: %+v", written, f)
	}
	// A chmod between the write and its flush does not hide the write.
	mode := uint32(0o600)
	if _, err := env.fs.SetAttr(ctx, alice, f.Ino, SetAttr{Mode: &mode}); err != nil {
		t.Fatal(err)
	}
	env.commit(f.Ino)
	a := env.attr(f.Ino)
	if !a.Mtime.Equal(written.Mtime) || !a.Ctime.After(written.Ctime) || a.Mode != 0o600 {
		t.Errorf("after write, chmod and commit: %+v, after the write: %+v", a, written)
	}

	// A modification time set after a buffered write wins over it.
	env.write(alice, f.Ino, 0, []byte("more"))
	when := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	if _, err := env.fs.SetAttr(ctx, alice, f.Ino, SetAttr{Mtime: &when}); err != nil {
		t.Fatal(err)
	}
	if a := env.attr(f.Ino); !a.Mtime.Equal(when) {
		t.Errorf("mtime = %v, want %v", a.Mtime, when)
	}
	env.commit(f.Ino)
	if a := env.attr(f.Ino); !a.Mtime.Equal(when) {
		t.Errorf("mtime after the commit = %v, want %v", a.Mtime, when)
	}
	// But a write after that moves it again.
	env.write(alice, f.Ino, 0, []byte("again"))
	env.commit(f.Ino)
	if a := env.attr(f.Ino); !a.Mtime.After(when) {
		t.Errorf("mtime after another write = %v", a.Mtime)
	}
}

func TestBackgroundFlush(t *testing.T) {
	env := newEnv(t, func(o *Options) { o.FlushInterval = 10 * time.Millisecond })
	f := env.create(alice, RootIno, "f", 0o644)
	env.write(alice, f.Ino, 0, pattern(10_000, 1))
	deadline := time.Now().Add(time.Minute)
	for env.fs.buffered.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the write was not flushed in the background")
		}
		time.Sleep(5 * time.Millisecond)
	}
	env.crash()
	wantContent(t, env.readAll(alice, f.Ino), pattern(10_000, 1))
}

func TestBufferLimit(t *testing.T) {
	env := newEnv(t, func(o *Options) { o.BufferLimit = 100_000 })
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	want := append(pattern(40_000, 1), pattern(70_000, 2)...)

	// Uploads hang, so that nothing leaves the buffer for now.
	release := make(chan struct{})
	env.objs.SetHook(func(op objstore.Op, key string) error {
		if op == objstore.OpPut {
			<-release
		}
		return nil
	})
	env.write(alice, f.Ino, 0, want[:40_000])
	// Above half of the limit the buffer is flushed in the background;
	// above the limit, writes are turned away.
	env.write(alice, f.Ino, 40_000, want[40_000:])
	if n := env.fs.buffered.Load(); n != 110_000 {
		t.Errorf("%d bytes buffered, want 110000", n)
	}
	wantErr(t, env.fs.Write(ctx, alice, f.Ino, 110_000, pattern(10, 3), false), ErrBusy)
	wantContent(t, env.readAll(alice, f.Ino), want)

	close(release)
	deadline := time.Now().Add(time.Minute)
	for env.fs.buffered.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the buffer was not flushed in the background")
		}
		time.Sleep(time.Millisecond)
	}
	env.objs.SetHook(nil)
	want = append(want, pattern(10, 3)...)
	env.write(alice, f.Ino, 110_000, want[110_000:])
	wantContent(t, env.readAll(alice, f.Ino), want)
	env.checkInvariants()

	// A synchronous write does not stay in the buffer, so it is taken
	// even when the buffer is full.
	env.failPuts(true)
	g := env.create(alice, RootIno, "g", 0o644)
	env.write(alice, g.Ino, 0, pattern(100_000, 4))
	wantErr(t, env.fs.Write(ctx, alice, g.Ino, 0, pattern(10, 5), false), ErrBusy)
	wantErr(t, env.fs.Write(ctx, alice, g.Ino, 0, pattern(10, 5), true), ErrUnavailable)
	env.failPuts(false)
	if err := env.fs.Write(ctx, alice, g.Ino, 0, pattern(10, 5), true); err != nil {
		t.Fatal(err)
	}
}

// TestGroupCommit checks that the data of flushes that wait together goes
// into one segment, and that each file still gets its own.
func TestGroupCommit(t *testing.T) {
	env := newEnv(t, func(o *Options) {
		o.GroupCommitWindow = 200 * time.Millisecond
		o.Uploaders = 2
	})
	ctx := t.Context()
	const files = 16
	inos := make([]uint64, files)
	for i := range inos {
		inos[i] = env.create(alice, RootIno, fmt.Sprint("f", i), 0o644).Ino
		env.write(alice, inos[i], 0, pattern(10_000+i, byte(i)))
	}
	puts := env.puts()
	var wg sync.WaitGroup
	for _, ino := range inos {
		wg.Go(func() {
			if err := env.fs.Commit(ctx, Cred{}, ino); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := env.puts() - puts; n > 2 {
		t.Errorf("%d files took %d uploads, want at most one per uploader", files, n)
	}
	for i, ino := range inos {
		wantContent(t, env.readAll(alice, ino), pattern(10_000+i, byte(i)))
	}
	env.checkInvariants()

	// Overwriting and removing files that share a segment keeps the
	// accounting of the segment right.
	env.write(alice, inos[0], 0, pattern(20_000, 99))
	env.commit(inos[0])
	if err := tRemove(env.fs, ctx, alice, RootIno, "f1"); err != nil {
		t.Fatal(err)
	}
	env.truncate(alice, inos[2], 5000)
	env.checkInvariants()
	env.reopen()
	wantContent(t, env.readAll(alice, inos[0]), pattern(20_000, 99))
	wantContent(t, env.readAll(alice, inos[2]), pattern(10_002, 2)[:5000])
}

// TestFlushOfRemovedFile checks that data uploaded for a file that is gone
// by the time its metadata would be committed is accounted as unreferenced.
func TestFlushOfRemovedFile(t *testing.T) {
	env := newEnv(t, func(o *Options) { o.GroupCommitWindow = 100 * time.Millisecond })
	ctx := t.Context()
	kept := env.create(alice, RootIno, "kept", 0o644)
	gone := env.create(alice, RootIno, "gone", 0o644)
	env.write(alice, kept.Ino, 0, pattern(10_000, 1))
	env.write(alice, gone.Ino, 0, pattern(10_000, 2))

	// Remove the file while its data is being uploaded.
	uploading := make(chan struct{})
	release := make(chan struct{})
	env.objs.SetHook(func(op objstore.Op, key string) error {
		if op == objstore.OpPut {
			close(uploading)
			<-release
		}
		return nil
	})
	var wg sync.WaitGroup
	for _, ino := range []uint64{kept.Ino, gone.Ino} {
		wg.Go(func() {
			if err := env.fs.Commit(ctx, Cred{}, ino); err != nil {
				t.Error(err)
			}
		})
	}
	<-uploading
	env.objs.SetHook(nil)
	if err := tRemove(env.fs, ctx, alice, RootIno, "gone"); err != nil {
		t.Fatal(err)
	}
	close(release)
	wg.Wait()
	wantContent(t, env.readAll(alice, kept.Ino), pattern(10_000, 1))
	if n := env.fs.buffered.Load(); n != 0 {
		t.Errorf("%d bytes still buffered", n)
	}
	env.checkInvariants()
}

// TestCachedReads checks that reads go through the cache, and that the
// cache is filled ahead of a sequential read.
func TestCachedReads(t *testing.T) {
	const block = 64 << 10
	env := newEnv(t, func(o *Options) { o.ReadAhead = 8 * block })
	// The cache reads from the store of the environment, so it can only
	// be made after that.
	cache, err := blockcache.New(env.objs, blockcache.Options{BlockSize: block, MemoryBytes: 64 * block})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cache.Close)
	env.opts.Cache = cache
	env.reopen()

	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	want := pattern(40*block+777, 7)
	env.write(alice, f.Ino, 0, want)
	env.commit(f.Ino)

	read := func(off, n int) {
		t.Helper()
		data, _, err := env.fs.Read(ctx, alice, f.Ino, uint64(off), n)
		if err != nil {
			t.Fatal(err)
		}
		wantContent(t, data, want[off:min(off+n, len(want))])
	}
	// The same range twice is served from the cache the second time. The
	// requests cannot tell: the second read looks like the next of a
	// stream, and starts a read-ahead in the background.
	read(30*block, block)
	gets := env.gets()
	before := cache.Stats()
	read(30*block, block)
	if after := cache.Stats(); after.MemoryHits == before.MemoryHits {
		t.Errorf("a read of what was just read was not served from memory: %+v, then %+v", before, after)
	}

	// Read from the start, in order. Once the reads are seen to be
	// sequential, the blocks are there before they are asked for.
	for i := range 4 {
		read(i*block, block)
	}
	waitAhead := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(time.Minute)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(time.Millisecond)
		}
	}
	waitAhead("the read-ahead", func() bool { return cache.Stats().Misses-before.Misses >= 4+8 })
	// The blocks ahead came several with one request.
	if n := env.gets() - gets; n >= 4+8 {
		t.Errorf("%d requests for the 4 blocks read and the 8 ahead", n)
	}
	time.Sleep(20 * time.Millisecond)
	hits := cache.Stats().MemoryHits
	for i := 4; i < 10; i++ {
		read(i*block, block)
	}
	if got := cache.Stats().MemoryHits - hits; got < 6 {
		t.Errorf("%d of 6 sequential reads were served from memory", got)
	}
	// Reading on to the end returns the right bytes whatever was loaded.
	for off := 10 * block; off < len(want); off += block {
		read(off, block)
	}
	env.checkInvariants()
}

// TestReadAheadOfSmallExtents checks that the read-ahead asks for several
// blocks with one request when the file is made of many small extents, as
// one is whose writes did not arrive in order: a client with several
// connections sends them so.
func TestReadAheadOfSmallExtents(t *testing.T) {
	const (
		block  = 64 << 10
		blocks = 64
		ahead  = 32
	)
	want := pattern(blocks*block, 3)
	for _, tc := range []struct {
		name  string
		write func(env *testEnv, ino uint64)
	}{
		// The extents lie one after the other in the segment, with the
		// header of a record between them.
		{"one segment", func(env *testEnv, ino uint64) {
			// From the end to the start: no write continues another,
			// so each stays an extent of its own.
			for i := blocks - 1; i >= 0; i-- {
				env.write(alice, ino, uint64(i*block), want[i*block:(i+1)*block])
			}
			env.commit(ino)
		}},
		// What had not arrived at a flush is in the segment of the
		// next: the file goes back and forth between the two.
		{"two segments", func(env *testEnv, ino uint64) {
			for _, first := range []int{1, 0} {
				for i := first; i < blocks; i += 2 {
					env.write(alice, ino, uint64(i*block), want[i*block:(i+1)*block])
				}
				env.commit(ino)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newEnv(t, func(o *Options) { o.ReadAhead = ahead * block })
			cache, err := blockcache.New(env.objs, blockcache.Options{BlockSize: block, MemoryBytes: 2 * blocks * block})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(cache.Close)
			env.opts.Cache = cache
			env.reopen()

			f := env.create(alice, RootIno, "f", 0o644)
			tc.write(env, f.Ino)

			gets, misses := env.gets(), cache.Stats().Misses
			// The second read is seen to follow the first, and starts
			// the read-ahead.
			for i := range 2 {
				data, _, err := env.fs.Read(t.Context(), alice, f.Ino, uint64(i*block), block)
				if err != nil {
					t.Fatal(err)
				}
				wantContent(t, data, want[i*block:(i+1)*block])
			}
			deadline := time.Now().Add(time.Minute)
			for cache.Stats().Misses-misses < ahead {
				if time.Now().After(deadline) {
					t.Fatalf("timed out waiting for the read-ahead: %d blocks were asked for", cache.Stats().Misses-misses)
				}
				time.Sleep(time.Millisecond)
			}
			// Four blocks with one request, and the two reads
			// themselves. An extent at a time, it is a request for
			// every block.
			if n := env.gets() - gets; n > ahead/2 {
				t.Errorf("%d requests for %d blocks", n, cache.Stats().Misses-misses)
			}
			wantContent(t, env.readAll(alice, f.Ino), want)
			env.checkInvariants()
		})
	}
}

// TestObjectStoreFailures runs writes, commits, truncations and reads on
// several files while requests to the object store fail at random, for the
// data and for the metadata. Nothing that was acknowledged may be lost, and
// the metadata must stay consistent.
func TestObjectStoreFailures(t *testing.T) {
	env := newFaultyEnv(t, func(o *Options) {
		o.InlineThreshold = 64
		o.InlineLimit = 256
		o.SegmentTargetSize = 6000
	})
	ctx := t.Context()
	var (
		hookMu sync.Mutex
		rng    = rand.New(rand.NewPCG(7, 7))
	)
	env.objs.SetHook(func(op objstore.Op, key string) error {
		hookMu.Lock()
		n := rng.IntN(100)
		hookMu.Unlock()
		switch {
		case n < 15:
			return errInjected
		case n < 20 && op == objstore.OpPut:
			// The object is stored, but the writer is told otherwise.
			return fmt.Errorf("%w: %w", errInjected, objstore.ErrLostReply)
		}
		return nil
	})

	const workers, maxSize = 4, 30_000
	type file struct {
		ino     uint64
		visible []byte // what reads must return
	}
	files := make([]*file, workers)
	for i := range files {
		files[i] = &file{ino: env.create(alice, RootIno, fmt.Sprint("f", i), 0o644).Ino}
	}
	var wg sync.WaitGroup
	for w, f := range files {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(w), 1))
			unavailable := func(what string, err error) bool {
				if err == nil {
					return false
				}
				if !errors.Is(err, ErrUnavailable) {
					t.Errorf("%s: %v, want nil or ErrUnavailable", what, err)
				}
				return true
			}
			for range 150 {
				switch op := r.IntN(100); {
				case op < 50:
					off := r.IntN(maxSize)
					data := make([]byte, 1+r.IntN(3000))
					for i := range data {
						data[i] = byte(r.Uint32())
					}
					err := env.fs.Write(ctx, alice, f.ino, uint64(off), data, r.IntN(5) == 0)
					// A failed synchronous write leaves its data
					// in the buffer, like any write.
					if err != nil && !errors.Is(err, ErrUnavailable) {
						t.Errorf("write: %v", err)
						return
					}
					if len(f.visible) < off+len(data) {
						f.visible = append(f.visible, make([]byte, off+len(data)-len(f.visible))...)
					}
					copy(f.visible[off:], data)
				case op < 65:
					unavailable("commit", env.fs.Commit(ctx, Cred{}, f.ino))
				case op < 75:
					size := uint64(r.IntN(maxSize))
					if _, err := env.fs.SetAttr(ctx, alice, f.ino, SetAttr{Size: &size}); err != nil {
						t.Errorf("truncate: %v", err)
						return
					}
					if int(size) <= len(f.visible) {
						f.visible = f.visible[:size]
					} else {
						f.visible = append(f.visible, make([]byte, int(size)-len(f.visible))...)
					}
				default:
					off := r.IntN(maxSize)
					n := 1 + r.IntN(5000)
					data, _, err := env.fs.Read(ctx, alice, f.ino, uint64(off), n)
					if unavailable("read", err) {
						continue
					}
					var want []byte
					if off < len(f.visible) {
						want = f.visible[off:min(off+n, len(f.visible))]
					}
					if !bytes.Equal(data, want) {
						t.Errorf("read of %d bytes at %d of file %d returned other bytes than were written", n, off, w)
						return
					}
				}
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	var err error

	// Commit everything while the object store is still failing. What
	// was committed is there after a crash.
	for _, f := range files {
		for range 1000 {
			if err = env.fs.Commit(ctx, Cred{}, f.ino); err == nil {
				break
			}
		}
		if err != nil {
			t.Fatalf("commit: %v", err)
		}
	}
	env.objs.SetHook(nil)
	// A flush whose records went into two segments, of which one upload
	// failed, leaves its bytes in the other: when a flush of another file
	// shares that segment and commits, they are neither referenced nor
	// freed, as after a stop of the server. The GC accounts for them.
	unaccounted := env.checkStore(false).UnaccountedBytes
	env.crash()
	for i, f := range files {
		if got := env.readAll(alice, f.ino); !bytes.Equal(got, f.visible) {
			t.Errorf("file %d differs from what was committed after the crash", i)
		}
	}
	// It deletes a segment that nothing refers to with its records, and
	// records the rest as freed.
	env.gc(GCOptions{})
	if unaccounted > 0 {
		t.Logf("%d bytes were left by flushes that failed", unaccounted)
	}
	env.checkInvariants()
}

// TestRandomOperations runs random writes, truncations, commits and restarts
// against a file and against a byte slice, and compares the two.
func TestRandomOperations(t *testing.T) {
	for _, seed := range []uint64{1, 2, 3} {
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 99))
			// Small limits, so that every kind of extent and every
			// way to cut one comes up.
			env := newEnv(t, func(o *Options) {
				o.InlineThreshold = 64
				o.SegmentTargetSize = 3000
			})
			f := env.create(alice, RootIno, "f", 0o644)
			var model []byte
			const maxSize = 20_000
			for i := range 300 {
				switch op := rng.IntN(100); {
				case op < 60:
					off := rng.IntN(maxSize)
					n := 1 + rng.IntN(2000)
					if rng.IntN(4) == 0 {
						n = 1 + rng.IntN(40)
					}
					data := make([]byte, n)
					for j := range data {
						data[j] = byte(rng.Uint32())
					}
					if off+n > len(model) {
						model = append(model, make([]byte, off+n-len(model))...)
					}
					copy(model[off:], data)
					env.write(alice, f.Ino, uint64(off), data)
				case op < 75:
					size := rng.IntN(maxSize)
					if size > len(model) {
						model = append(model, make([]byte, size-len(model))...)
					}
					model = model[:size:size]
					env.truncate(alice, f.Ino, uint64(size))
				case op < 95:
					env.commit(f.Ino)
				default:
					env.reopen()
				}
				if a := env.attr(f.Ino); a.Size != uint64(len(model)) {
					t.Fatalf("step %d: size = %d, want %d", i, a.Size, len(model))
				}
				if rng.IntN(3) == 0 {
					off := rng.IntN(maxSize)
					n := rng.IntN(5000)
					got, _, err := env.fs.Read(t.Context(), alice, f.Ino, uint64(off), n)
					if err != nil {
						t.Fatalf("step %d: %v", i, err)
					}
					want := model[min(off, len(model)):min(off+n, len(model))]
					if !bytes.Equal(got, want) {
						t.Fatalf("step %d: Read(%d, %d) differs from the model", i, off, n)
					}
				}
				if i%50 == 49 {
					if got := env.readAll(alice, f.Ino); !bytes.Equal(got, model) {
						t.Fatalf("step %d: the file differs from the model", i)
					}
					env.checkInvariants()
				}
			}
			env.commit(f.Ino)
			wantContent(t, env.readAll(alice, f.Ino), model)
			env.checkInvariants()
			env.crash()
			wantContent(t, env.readAll(alice, f.Ino), model)
		})
	}
}

// TestConcurrentWrites has writers, committers and readers work on the same
// file at once. Each writer owns a region and rewrites it with a single
// value, so a reader must never see a region with mixed values.
func TestConcurrentWrites(t *testing.T) {
	env := newEnv(t, func(o *Options) { o.InlineThreshold = 100 })
	ctx := t.Context()
	fs := env.fs
	f := env.create(alice, RootIno, "f", 0o644)
	const writers, region, rounds = 4, 5000, 40
	env.write(alice, f.Ino, 0, make([]byte, writers*region))

	done := make(chan struct{})
	var bg sync.WaitGroup
	bg.Go(func() {
		for {
			select {
			case <-done:
				return
			default:
			}
			if err := fs.Commit(ctx, Cred{}, f.Ino); err != nil {
				t.Errorf("Commit: %v", err)
				return
			}
		}
	})
	for r := range 2 {
		bg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				w := r % writers
				data, _, err := fs.Read(ctx, alice, f.Ino, uint64(w*region), region)
				if err != nil || len(data) != region {
					t.Errorf("Read = %d bytes, %v", len(data), err)
					return
				}
				if bytes.Count(data, data[:1]) != region {
					t.Errorf("region %d holds mixed values", w)
					return
				}
				r++
			}
		})
	}
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			for i := 1; i <= rounds; i++ {
				data := bytes.Repeat([]byte{byte(i)}, region)
				if err := fs.Write(ctx, alice, f.Ino, uint64(w*region), data, i%10 == 0); err != nil {
					t.Errorf("Write: %v", err)
					return
				}
			}
		})
	}
	wg.Wait()
	close(done)
	bg.Wait()
	env.commit(f.Ino)
	wantContent(t, env.readAll(alice, f.Ino), bytes.Repeat([]byte{rounds}, writers*region))
	env.checkInvariants()
	env.crash()
	wantContent(t, env.readAll(alice, f.Ino), bytes.Repeat([]byte{rounds}, writers*region))
}

// A read never returns buffered data from before a truncation on top of
// what the file holds after it.
func TestReadDuringTruncate(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	fs := env.fs
	f := env.create(alice, RootIno, "f", 0o644)
	const size = 64 << 10
	const rounds = 60

	var wg sync.WaitGroup
	done := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				got, _, err := fs.Read(ctx, alice, f.Ino, 0, size)
				if err != nil {
					t.Errorf("Read: %v", err)
					return
				}
				// The file is empty, or holds one round's data,
				// with or without that round's second write.
				if len(got) == 0 {
					continue
				}
				round := got[len(got)-1]
				for i, b := range got {
					if b != round && !(i < size/2 && b == round+100) {
						t.Errorf("read %d bytes ending with round %d, with %d at %d", len(got), round, b, i)
						return
					}
				}
				if len(got) != size || (got[0] != round && got[size/2-1] != got[0]) {
					t.Errorf("read %d bytes: first %d, last %d", len(got), got[0], round)
					return
				}
			}
		})
	}
	for round := byte(1); round <= rounds; round++ {
		env.truncate(alice, f.Ino, 0)
		env.write(alice, f.Ino, 0, bytes.Repeat([]byte{round}, size))
		env.commit(f.Ino)
		env.write(alice, f.Ino, 0, bytes.Repeat([]byte{round + 100}, size/2))
	}
	close(done)
	wg.Wait()
}

// TestFlushTouchesOnlyWhatItCuts checks that a flush of small writes to a
// large file reads and rewrites only the extents under the writes: with
// random writes, what a flush costs must not grow with the file.
func TestFlushTouchesOnlyWhatItCuts(t *testing.T) {
	const piece = 1 << 20
	env := newEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	want := pattern(16*piece, 3)
	for i := range 16 {
		env.write(alice, f.Ino, uint64(i*piece), want[i*piece:(i+1)*piece])
		env.commit(f.Ino)
	}
	offsets := func(extents []*extent) []uint64 {
		var out []uint64
		for _, e := range extents {
			out = append(out, e.Offset/piece)
		}
		return out
	}
	// Two writes close to each other and one far away: the extents
	// between the far ones are not even read.
	cuts := []byteRange{{1*piece + 5, 1*piece + 10}, {3*piece + 5, 3*piece + 10}, {12*piece - 1, 12*piece + 1}}
	old, err := env.fs.extentsUnder(ctx, f.Ino, cuts)
	if err != nil {
		t.Fatal(err)
	}
	if got := offsets(old); !slices.Equal(got, []uint64{1, 2, 3, 11, 12}) {
		t.Errorf("extents read for the cuts: %v, want 1 2 3 11 12", got)
	}
	// The extent between the two close writes is read but not written.
	var b metastore.Batch
	env.fs.replaceExtents(&b, f.Ino, old, cutExtents(old, cuts))
	for _, op := range b.Ops() {
		if bytes.Equal(op.Key, extentKey(f.Ino, 2*piece)) {
			t.Errorf("the batch writes the extent at %d, which no write touched", 2*piece)
		}
	}
	// Per cut extent: its removal, the pieces before and after the cut.
	// And one key for the bytes that the segments lost.
	if b.Len() > 4*3+4 {
		t.Errorf("the batch for three small writes has %d operations", b.Len())
	}

	// The same through a flush, and the file reads back as written.
	for _, c := range cuts {
		data := pattern(int(c.End-c.Start), byte(c.Start))
		copy(want[c.Start:], data)
		env.write(alice, f.Ino, c.Start, data)
	}
	env.commit(f.Ino)
	got, _, err := env.fs.Read(ctx, alice, f.Ino, 0, len(want))
	if err != nil {
		t.Fatal(err)
	}
	wantContent(t, got, want)
	env.checkInvariants()
}

// inlineBytes returns how much of a file is stored in the metadata.
func (e *testEnv) inlineBytes(ino uint64) (n int) {
	e.t.Helper()
	extents, err := e.fs.extentsFrom(e.t.Context(), ino, 0, MaxFileSize)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, x := range extents {
		n += len(x.Inline)
	}
	return n
}

// TestInlineDataMovesToSegments checks that the small writes a file gathers
// in the metadata are moved to a segment once they pass the limit, and that
// a small file stays inline.
func TestInlineDataMovesToSegments(t *testing.T) {
	env := newEnv(t, func(o *Options) {
		o.InlineThreshold = 1000
		o.InlineLimit = 4000
	})
	small := env.create(alice, RootIno, "small", 0o644)
	env.write(alice, small.Ino, 0, pattern(1000, 1))
	env.commit(small.Ino)

	// Small writes all over a file, and some one after the other, as to
	// a log.
	f := env.create(alice, RootIno, "f", 0o644)
	want := make([]byte, 100000)
	put := func(off, n int, seed byte) {
		copy(want[off:], pattern(n, seed))
		env.write(alice, f.Ino, uint64(off), want[off:off+n])
		env.commit(f.Ino)
	}
	put(99000, 1000, 1)
	for i := range 3 {
		put(50000+i*700, 700, byte(2+i))
	}
	// 3,900 bytes so far: the next write passes the limit, and not this
	// one, or the move could begin without it.
	put(10000, 800, 5)
	if n := env.inlineBytes(f.Ino); n == 0 {
		t.Fatal("nothing is inline before the limit is passed")
	}
	puts := env.puts()
	put(20000, 1000, 6)
	for deadline := time.Now().Add(time.Minute); env.inlineBytes(f.Ino) != 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the inline data was not moved")
		}
	}
	// One upload for the write, one for all that was moved.
	if n := env.puts() - puts; n > 1 {
		t.Errorf("moving the inline data took %d uploads of segments", n)
	}
	wantContent(t, env.readAll(alice, f.Ino), want)
	// The three writes in a row are one extent now.
	extents, err := env.fs.extentsFrom(t.Context(), f.Ino, 50000, 52100)
	if err != nil || len(extents) != 1 || extents[0].Length != 2100 {
		t.Errorf("the writes in a row became %d extents, %v", len(extents), err)
	}
	if n := env.inlineBytes(small.Ino); n != 1000 {
		t.Errorf("the small file has %d bytes inline, want 1000", n)
	}
	env.waitMoves()
	env.checkInvariants()

	// A crash after the move: the file is as it was.
	env.reopen()
	wantContent(t, env.readAll(alice, f.Ino), want)
	env.checkInvariants()
}

// TestInlineMoveMeetsChanges checks the move of inline data against a file
// that changes while the data is on its way to S3: what was overwritten or
// cut off meanwhile must not come back.
func TestInlineMoveMeetsChanges(t *testing.T) {
	env := newEnv(t, func(o *Options) {
		o.InlineThreshold = 1000
		o.InlineLimit = 3000
	})
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	gone := env.create(alice, RootIno, "gone", 0o644)
	want := make([]byte, 40000)
	put := func(ino uint64, off, n int, seed byte) {
		if ino == f.Ino {
			copy(want[off:], pattern(n, seed))
		}
		env.write(alice, ino, uint64(off), pattern(n, seed))
		env.commit(ino)
	}
	// Hold the uploads of the moves, which are the segments from now on
	// that the test does not let through itself.
	var (
		mu      sync.Mutex
		held    = make(chan struct{}, 2)
		release = make(chan struct{})
		pass    bool
	)
	env.objs.SetHook(func(op objstore.Op, key string) error {
		mu.Lock()
		through := pass
		mu.Unlock()
		if op == objstore.OpPut && strings.Contains(key, "/seg/") && !through {
			held <- struct{}{}
			<-release
		}
		return nil
	})
	for _, ino := range []uint64{f.Ino, gone.Ino} {
		for i := range 3 {
			put(ino, i*10000, 1000, byte(1+i))
		}
		// One file after the other: moves that begin together can
		// share a segment, and so an upload.
		<-held
	}
	mu.Lock()
	pass = true
	mu.Unlock()
	// The first write is overwritten, the third is cut off, the second
	// stays. The other file is removed.
	put(f.Ino, 0, 1000, 9)
	size := uint64(15000)
	if _, err := env.fs.SetAttr(ctx, alice, f.Ino, SetAttr{Size: &size}); err != nil {
		t.Fatal(err)
	}
	want = want[:size]
	if _, err := env.fs.Remove(ctx, alice, RootIno, "gone"); err != nil {
		t.Fatal(err)
	}
	close(release)
	env.waitMoves()

	wantContent(t, env.readAll(alice, f.Ino), want)
	attr, err := env.fs.GetAttr(ctx, f.Ino)
	if err != nil || attr.Size != size {
		t.Errorf("size %d after the move, want %d (%v)", attr.Size, size, err)
	}
	extents, err := env.fs.extentsFrom(ctx, f.Ino, 0, MaxFileSize)
	if err != nil {
		t.Fatal(err)
	}
	moved := 0
	for _, e := range extents {
		if !e.inline() {
			moved++
			if e.Offset != 10000 {
				t.Errorf("an extent at %d points to a segment; only the write at 10000 was unchanged", e.Offset)
			}
		}
	}
	if moved != 1 {
		t.Errorf("%d extents were moved, want 1", moved)
	}
	env.checkInvariants()
}

// waitMoves waits until no inline data is on its way to a segment.
func (e *testEnv) waitMoves() {
	e.t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
		moving := false
		e.fs.inlMu.Lock()
		for _, st := range e.fs.inl {
			moving = moving || st.moving
		}
		e.fs.inlMu.Unlock()
		if !moving {
			return
		}
		if time.Now().After(deadline) {
			e.t.Fatal("inline data is still being moved")
		}
	}
}

// TestNoBackgroundWorkAfterClose checks that nothing joins the work that
// Close waits for once it has begun: operations of clients, which start
// read-ahead and the move of inline data, can still be running then.
func TestNoBackgroundWorkAfterClose(t *testing.T) {
	env := newEnv(t)
	ran := make(chan struct{}, 2)
	if !env.fs.spawn(func() { ran <- struct{}{} }) {
		t.Fatal("background work did not start on an open file system")
	}
	<-ran
	if err := env.fs.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if env.fs.spawn(func() { ran <- struct{}{} }) {
		t.Error("background work started after Close")
	}
}
