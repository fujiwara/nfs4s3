package vfs

import (
	"context"
	"fmt"
	"math/rand"
	"testing"

	"github.com/fujiwara/nfs4s3/internal/metastore/memstore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
)

// BenchmarkWriteAtRandom writes 4 KiB at a random place of a file and asks
// for its attributes, as a client does, while the file has many pieces
// waiting to be uploaded: what it has when it is written at random between
// two flushes.
func BenchmarkWriteAtRandom(b *testing.B) {
	for _, waiting := range []int{100, 10_000, 100_000} {
		b.Run(fmt.Sprintf("%d-waiting", waiting), func(b *testing.B) {
			ctx := context.Background()
			meta := memstore.Open(memstore.NewDisk())
			if err := Mkfs(ctx, meta, MkfsOptions{Mode: 0o1777}); err != nil {
				b.Fatal(err)
			}
			fs, err := Open(ctx, meta, objstore.NewMemory(), Options{
				FSID: "fs-test", DisableRootSquash: true, FlushInterval: -1, GCInterval: -1, BufferLimit: 1 << 40,
			})
			if err != nil {
				b.Fatal(err)
			}
			// Not closed: closing would upload what the benchmark buffered.
			f, _, _, err := fs.Create(ctx, alice, RootIno, "f", 0o644, true)
			if err != nil {
				b.Fatal(err)
			}
			rng := rand.New(rand.NewSource(1))
			data := pattern(4096, 1)
			// Twice the size of a write apart, so that pieces do not join.
			place := func() uint64 { return uint64(rng.Intn(1<<22)) * 8192 }
			for range waiting {
				if err := fs.Write(ctx, alice, f.Ino, place(), data, false); err != nil {
					b.Fatal(err)
				}
			}
			b.ResetTimer()
			for b.Loop() {
				if err := fs.Write(ctx, alice, f.Ino, place(), data, false); err != nil {
					b.Fatal(err)
				}
				if _, err := fs.GetAttr(ctx, f.Ino); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Writes at random places and of random lengths leave the chunks sorted and
// apart, holding what a plain array holds after the same writes, and the
// count of their bytes is what they hold.
func TestWriteChunksAgainstAnArray(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	const size = 4000
	for round := range 200 {
		want := make([]byte, size)
		written := make([]bool, size)
		var chunks []chunk
		var bytes int64
		for i := range 60 {
			off := rng.Intn(size - 1)
			data := pattern(1+rng.Intn(min(300, size-off)), byte(round+i))
			copy(want[off:], data)
			for j := range data {
				written[off+j] = true
			}
			var added int64
			chunks, added = writeChunks(chunks, uint64(off), data)
			bytes += added
		}
		if got := chunksBytes(chunks); got != bytes {
			t.Fatalf("round %d: the chunks hold %d bytes, counted %d", round, got, bytes)
		}
		var end uint64
		covered := 0
		for i, c := range chunks {
			if len(c.data) == 0 || i > 0 && c.off < end {
				t.Fatalf("round %d: chunk %d at %d of %d bytes after one that ends at %d", round, i, c.off, len(c.data), end)
			}
			end = c.end()
			for j, v := range c.data {
				if !written[int(c.off)+j] || want[int(c.off)+j] != v {
					t.Fatalf("round %d: byte %d differs", round, int(c.off)+j)
				}
			}
			covered += len(c.data)
		}
		n := 0
		for _, w := range written {
			if w {
				n++
			}
		}
		if covered != n {
			t.Fatalf("round %d: the chunks cover %d bytes, %d were written", round, covered, n)
		}
	}
}
