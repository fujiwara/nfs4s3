package vfs

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
)

// sparseModel is what a file must look like: its bytes, and which of them
// were written and not made a hole since.
type sparseModel struct {
	data []byte
	has  []bool
}

func (m *sparseModel) grow(size int) {
	for len(m.data) < size {
		m.data = append(m.data, 0)
		m.has = append(m.has, false)
	}
}

func (m *sparseModel) write(off int, data []byte) {
	m.grow(off + len(data))
	copy(m.data[off:], data)
	for i := range data {
		m.has[off+i] = true
	}
}

func (m *sparseModel) punch(off, length int) {
	for i := off; i < min(off+length, len(m.data)); i++ {
		m.data[i], m.has[i] = 0, false
	}
}

func (m *sparseModel) truncate(size int) {
	m.grow(size)
	m.data, m.has = m.data[:size], m.has[:size]
}

// seek is lseek with SEEK_DATA or SEEK_HOLE: the position, and false for
// ENXIO.
func (m *sparseModel) seek(off int, hole bool) (int, bool) {
	if off >= len(m.data) {
		return 0, false
	}
	for i := off; i < len(m.data); i++ {
		if m.has[i] != hole {
			return i, true
		}
	}
	if hole {
		return len(m.data), true
	}
	return 0, false
}

func (m *sparseModel) check(t *testing.T, env *testEnv, ino uint64, r *rand.Rand) {
	t.Helper()
	ctx := t.Context()
	if got := env.readAll(alice, ino); !bytes.Equal(got, m.data) {
		t.Fatalf("content differs: %d bytes, want %d", len(got), len(m.data))
	}
	if a := env.attr(ino); a.Size != uint64(len(m.data)) {
		t.Fatalf("size = %d, want %d", a.Size, len(m.data))
	}
	for range 20 {
		off := r.IntN(len(m.data) + 10)
		for _, hole := range []bool{false, true} {
			want, ok := m.seek(off, hole)
			got, eof, err := env.fs.Seek(ctx, alice, ino, uint64(off), hole)
			switch {
			case !ok:
				if !errors.Is(err, ErrNoData) {
					t.Fatalf("Seek(%d, hole %v) = %d, %v, want ErrNoData", off, hole, got, err)
				}
			case err != nil || got != uint64(want) || eof != (want == len(m.data)):
				t.Fatalf("Seek(%d, hole %v) = %d, eof %v, %v, want %d", off, hole, got, eof, err, want)
			}
		}
	}
	// What a sparse read calls data is what was written, and the rest
	// reads as zeros.
	off := r.IntN(len(m.data) + 1)
	data, covered, _, err := env.fs.ReadSparse(ctx, alice, ino, uint64(off), 200_000)
	if err != nil {
		t.Fatal(err)
	}
	has := make([]bool, len(data))
	for _, c := range covered {
		if c.Start < uint64(off) || c.End > uint64(off+len(data)) || c.Start >= c.End {
			t.Fatalf("range %v outside the read at %d of %d bytes", c, off, len(data))
		}
		for i := c.Start; i < c.End; i++ {
			has[i-uint64(off)] = true
		}
	}
	for i := range data {
		if has[i] != m.has[off+i] {
			t.Fatalf("byte %d: data %v, want %v", off+i, has[i], m.has[off+i])
		}
	}
}

func TestSparseRandom(t *testing.T) {
	for _, async := range []bool{false, true} {
		name := "sync"
		if async {
			name = "async"
		}
		t.Run(name, func(t *testing.T) {
			env := newEnv(t, func(o *Options) { o.InlineThreshold = 64 })
			if async {
				env = newAsyncEnv(t, AsyncAll).testEnv
			}
			ctx := t.Context()
			r := rand.New(rand.NewPCG(1, 2))
			f := env.create(alice, RootIno, "f", 0o644)
			var m sparseModel
			const limit = 300_000
			for step := range 300 {
				off := r.IntN(limit)
				n := 1 + r.IntN(40_000)
				if r.IntN(4) == 0 {
					n = 1 + r.IntN(100)
				}
				switch op := r.IntN(10); {
				case op < 4:
					data := pattern(n, byte(step))
					env.write(alice, f.Ino, uint64(off), data)
					m.write(off, data)
				case op < 7:
					if err := env.fs.Deallocate(ctx, alice, f.Ino, uint64(off), uint64(n)); err != nil {
						t.Fatal(err)
					}
					m.punch(off, n)
				case op < 8:
					if err := env.fs.Allocate(ctx, alice, f.Ino, uint64(off), uint64(n)); err != nil {
						t.Fatal(err)
					}
					m.grow(off + n)
				case op < 9:
					env.truncate(alice, f.Ino, uint64(off))
					m.truncate(off)
				default:
					env.commit(f.Ino)
				}
				if len(m.data) > 0 {
					m.check(t, env, f.Ino, r)
				}
			}
			if err := env.fs.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			m.check(t, env, f.Ino, r)
			env.reopen()
			m.check(t, env, f.Ino, r)
			// With nothing buffered, the file takes what was written and
			// not made a hole since.
			held := 0
			for _, has := range m.has {
				if has {
					held++
				}
			}
			if a := env.attr(f.Ino); a.Used != uint64(held) {
				t.Errorf("the file takes %d bytes, want %d", a.Used, held)
			}
			env.checkInvariants()
		})
	}
}

func TestDeallocate(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	data := pattern(3<<20, 1)
	env.write(alice, f.Ino, 0, data)
	env.commit(f.Ino)
	before := env.attr(f.Ino)

	// A hole in the middle frees what the file referred to there, and
	// the file ends where it did.
	if err := env.fs.Deallocate(ctx, alice, f.Ino, 1<<20, 1<<20); err != nil {
		t.Fatal(err)
	}
	want := bytes.Clone(data)
	clear(want[1<<20 : 2<<20])
	wantContent(t, env.readAll(alice, f.Ino), want)
	after := env.attr(f.Ino)
	if after.Size != before.Size || after.Change == before.Change || !after.Mtime.After(before.Mtime) {
		t.Errorf("attributes after = %+v, before %+v", after, before)
	}
	if before.Used != 3<<20 || after.Used != 2<<20 {
		t.Errorf("the file takes %d bytes, %d before, want 2 MiB and 3 MiB", after.Used, before.Used)
	}
	if report := env.checkStore(true); report.LiveBytes != 2<<20 || report.SegmentBytes != 3<<20 {
		t.Errorf("%d of %d bytes are referenced, want %d of %d", report.LiveBytes, report.SegmentBytes, 2<<20, 3<<20)
	}

	// Beyond the end it changes nothing, and it never makes a file longer.
	if err := env.fs.Deallocate(ctx, alice, f.Ino, 2<<20, 10<<20); err != nil {
		t.Fatal(err)
	}
	if a := env.attr(f.Ino); a.Size != before.Size {
		t.Errorf("size = %d, want %d", a.Size, before.Size)
	}
	clear(want[2<<20:])
	wantContent(t, env.readAll(alice, f.Ino), want)

	// More than the file system reports as free is not allocated.
	if err := env.fs.Allocate(ctx, alice, f.Ino, 0, 2*UnlimitedBytes); !errors.Is(err, ErrNoSpace) {
		t.Errorf("Allocate of twice the free space = %v, want ErrNoSpace", err)
	}
	if a := env.attr(f.Ino); a.Size != before.Size {
		t.Errorf("size = %d, want %d", a.Size, before.Size)
	}

	// The last bytes of a file that are only buffered: the size stays.
	g := env.create(alice, RootIno, "g", 0o644)
	env.write(alice, g.Ino, 0, pattern(1000, 2))
	if err := env.fs.Deallocate(ctx, alice, g.Ino, 500, 500); err != nil {
		t.Fatal(err)
	}
	if a := env.attr(g.Ino); a.Size != 1000 {
		t.Errorf("size = %d, want 1000", a.Size)
	}
	env.commit(g.Ino)
	want = append(pattern(1000, 2)[:500:500], make([]byte, 500)...)
	wantContent(t, env.readAll(alice, g.Ino), want)

	// Who may not write may not make holes, and only files have them.
	wantErr(t, env.fs.Deallocate(ctx, bob, f.Ino, 0, 10), ErrAccess)
	wantErr(t, env.fs.Allocate(ctx, bob, f.Ino, 0, 10), ErrAccess)
	wantErr(t, env.fs.Deallocate(ctx, alice, RootIno, 0, 10), ErrIsDir)
	wantErr(t, env.fs.Deallocate(ctx, alice, f.Ino, 0, 0), ErrInvalid)
	wantErr(t, env.fs.Allocate(ctx, alice, f.Ino, 0, 0), ErrInvalid)
	wantErr(t, env.fs.Allocate(ctx, alice, f.Ino, MaxFileSize, 1), ErrFileTooBig)
	h := env.create(alice, RootIno, "h", 0o600)
	env.write(alice, h.Ino, 0, []byte("x"))
	_, _, err := env.fs.Seek(ctx, bob, h.Ino, 0, false)
	wantErr(t, err, ErrAccess)
	env.checkInvariants()
}

// TestDeallocateDuringRead: a read that runs while a hole is made sees the
// file from before or from after, never the buffered writes from before
// over the extents from after.
func TestDeallocateDuringRead(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	const size = 64 << 10
	f := env.create(alice, RootIno, "f", 0o644)
	stored := bytes.Repeat([]byte("A"), size)
	env.write(alice, f.Ino, 0, stored)
	env.commit(f.Ino)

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
			data, _, err := env.fs.Read(ctx, alice, f.Ino, 0, size)
			if err != nil {
				result <- err
				return
			}
			if len(data) != size {
				result <- fmt.Errorf("read %d bytes, want %d", len(data), size)
				return
			}
			// Buffered: B at the start. Stored: A everywhere.
			if data[0] == 'B' && data[size-1] != 'A' {
				result <- fmt.Errorf("a buffered write from before the hole over the hole: %q ... %q", data[0], data[size-1])
				return
			}
		}
	}()
	for range 50 {
		env.write(alice, f.Ino, 0, bytes.Repeat([]byte("B"), 4096))
		if err := env.fs.Deallocate(ctx, alice, f.Ino, 0, size); err != nil {
			t.Fatal(err)
		}
		env.write(alice, f.Ino, 0, stored)
		env.commit(f.Ino)
	}
	close(stop)
	if err := <-result; err != nil {
		t.Error(err)
	}
}

// TestStatFS: a file system that does not count and has no limit reports a
// size that is none, less what the last run of the garbage collection
// found stored.
func TestStatFS(t *testing.T) {
	env := newPlainEnv(t)
	ctx := t.Context()
	st, err := env.fs.StatFS(ctx)
	if err != nil || st.BytesTotal != UnlimitedBytes || st.BytesFree != UnlimitedBytes {
		t.Fatalf("StatFS = %+v, %v", st, err)
	}
	f := env.create(alice, RootIno, "f", 0o644)
	env.write(alice, f.Ino, 0, pattern(3<<20, 1))
	env.commit(f.Ino)
	if st, err = env.fs.StatFS(ctx); err != nil || st.BytesFree != UnlimitedBytes {
		t.Errorf("StatFS before the garbage collection has run = %+v, %v", st, err)
	}
	env.gc(GCOptions{})
	st, err = env.fs.StatFS(ctx)
	if err != nil || st.BytesTotal != UnlimitedBytes || st.BytesFree != UnlimitedBytes-3<<20 {
		t.Errorf("StatFS after 3 MiB were stored = %+v, %v", st, err)
	}
	// A file is made longer by what is free, and not by more: twice
	// of it is what a program tries.
	if err := env.fs.Allocate(ctx, alice, f.Ino, 0, 1<<50); err != nil {
		t.Errorf("Allocate without a limit: %v", err)
	}
	wantErr(t, env.fs.Allocate(ctx, alice, f.Ino, 0, 2*st.BytesFree), ErrNoSpace)
	if 2*uint64(UnlimitedBytes) > MaxFileSize {
		t.Error("twice the size of a file system without a limit is no offset in a file")
	}
}

// TestAllocateQuota: a file is not made longer than its owners may still
// have, though making it longer takes nothing.
func TestAllocateQuota(t *testing.T) {
	const limit = 100 << 20
	env := newEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o644)
	env.write(alice, f.Ino, 0, pattern(1<<20, 1))
	env.commit(f.Ino)
	env.setLimits(theFS, Limits{Bytes: limit})
	wantErr(t, env.fs.Allocate(ctx, alice, f.Ino, 0, limit+1), ErrNoSpace)
	if err := env.fs.Allocate(ctx, alice, f.Ino, 0, limit); err != nil {
		t.Errorf("Allocate of what is left: %v", err)
	}
	env.setLimits(userA, Limits{Bytes: 10 << 20})
	wantErr(t, env.fs.Allocate(ctx, alice, f.Ino, 0, limit+10<<20), ErrQuota)
	// Nothing was taken: the limit is there to be written.
	env.wantUsage(userA, 1<<20, 1)
	g := env.create(alice, RootIno, "g", 0o644)
	env.write(alice, g.Ino, 0, pattern(9<<20, 2))
	env.commit(g.Ino)
	env.checkStore(true)
}

// TestSparseSetID: making a hole and allocating take the set-ID bits from
// a file as a write does, also an allocation that changes nothing else.
// Root keeps them (xfstests generic/683 and 684).
func TestSparseSetID(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	f := env.create(alice, RootIno, "f", 0o666)
	env.write(alice, f.Ino, 0, pattern(8192, 1))
	env.commit(f.Ino)
	ops := map[string]func(cred Cred) error{
		"Deallocate":           func(cred Cred) error { return env.fs.Deallocate(ctx, cred, f.Ino, 0, 100) },
		"Allocate":             func(cred Cred) error { return env.fs.Allocate(ctx, cred, f.Ino, 0, 1<<20) },
		"Allocate in the file": func(cred Cred) error { return env.fs.Allocate(ctx, cred, f.Ino, 0, 100) },
	}
	for name, op := range ops {
		for _, tc := range []struct {
			cred       Cred
			mode, want uint32
		}{
			// bob is not in the group of the file.
			{bob, 0o6666, 0o666},
			{bob, 0o6676, 0o676},
			{bob, 0o2777, 0o777},
			// alice is: the set-group-ID bit goes only with group-execute.
			{alice, 0o6666, 0o2666},
			{alice, 0o6676, 0o676},
			{root, 0o6777, 0o6777},
			{bob, 0o666, 0o666},
		} {
			mode := tc.mode
			if _, err := env.fs.SetAttr(ctx, alice, f.Ino, SetAttr{Mode: &mode}); err != nil {
				t.Fatal(err)
			}
			before := env.attr(f.Ino)
			if err := op(tc.cred); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			after := env.attr(f.Ino)
			if after.Mode != tc.want {
				t.Errorf("%s by uid %d on mode %o: mode %o, want %o", name, tc.cred.UID, tc.mode, after.Mode, tc.want)
			}
			if tc.mode != tc.want && after.Change == before.Change {
				t.Errorf("%s by uid %d on mode %o: the change attribute stayed", name, tc.cred.UID, tc.mode)
			}
		}
	}
}
