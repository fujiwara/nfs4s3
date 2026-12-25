package blockcache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/objstore"
)

const testBlock = 1000

func newTestCache(t *testing.T, objects map[string][]byte, modify ...func(*Options)) (*Cache, *objstore.Inject) {
	t.Helper()
	store := objstore.NewInject(objstore.NewMemory())
	for key, data := range objects {
		if _, err := store.Put(t.Context(), key, bytes.NewReader(data), objstore.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	opts := Options{BlockSize: testBlock, MemoryBytes: 10 * testBlock}
	for _, fn := range modify {
		fn(&opts)
	}
	c, err := New(store, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c, store
}

func testData(n int, seed uint64) []byte {
	r := rand.New(rand.NewPCG(seed, 0))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestReadAt(t *testing.T) {
	// The last block is short.
	data := testData(5*testBlock+123, 1)
	c, store := newTestCache(t, map[string][]byte{"a": data})
	ctx := t.Context()
	for _, r := range [][2]int64{
		{0, 1}, {0, testBlock}, {1, testBlock}, {testBlock - 1, 2}, {500, 3000},
		{0, int64(len(data))}, {5 * testBlock, 123}, {5*testBlock + 122, 1}, {7, 0},
	} {
		got, err := c.ReadAt(ctx, "a", r[0], r[1])
		if err != nil {
			t.Fatalf("ReadAt(%d, %d): %v", r[0], r[1], err)
		}
		if !bytes.Equal(got, data[r[0]:r[0]+r[1]]) {
			t.Errorf("ReadAt(%d, %d) returned other bytes than were stored", r[0], r[1])
		}
	}
	// Every block was fetched once.
	if n := store.Count(objstore.OpGetRange); n != 6 {
		t.Errorf("%d range requests, want 6", n)
	}
	if s := c.Stats(); s.Misses != 6 || s.MemoryHits == 0 {
		t.Errorf("stats %+v, want 6 misses and hits from memory", s)
	}

	if _, err := c.ReadAt(ctx, "a", int64(len(data))-1, 2); err == nil {
		t.Error("a read past the end of the object succeeded")
	}
	if _, err := c.ReadAt(ctx, "a", 10*testBlock, 1); err == nil {
		t.Error("a read of a block past the end of the object succeeded")
	}
	if _, err := c.ReadAt(ctx, "missing", 0, 1); !errors.Is(err, objstore.ErrNotFound) {
		t.Errorf("read of a missing object: %v, want ErrNotFound", err)
	}
}

// TestSingleFetch checks that concurrent reads of a block share one request.
func TestSingleFetch(t *testing.T) {
	data := testData(testBlock, 2)
	c, store := newTestCache(t, map[string][]byte{"a": data})
	release := make(chan struct{})
	store.SetHook(func(op objstore.Op, key string) error {
		<-release
		return nil
	})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			got, err := c.ReadAt(t.Context(), "a", 10, 100)
			if err != nil || !bytes.Equal(got, data[10:110]) {
				t.Errorf("ReadAt: %v", err)
			}
		})
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := store.Count(objstore.OpGetRange); n != 1 {
		t.Errorf("%d range requests, want 1", n)
	}
}

// TestFailedFetchIsNotCached checks that a read after a failed one tries
// again, and that a reader that gives up does not fail the others.
func TestFailedFetchIsNotCached(t *testing.T) {
	data := testData(testBlock, 3)
	c, store := newTestCache(t, map[string][]byte{"a": data})
	injected := errors.New("injected failure")
	store.SetHook(func(objstore.Op, string) error { return injected })
	if _, err := c.ReadAt(t.Context(), "a", 0, 10); !errors.Is(err, injected) {
		t.Fatalf("ReadAt = %v, want the injected failure", err)
	}
	store.SetHook(nil)
	if _, err := c.ReadAt(t.Context(), "a", 0, 10); err != nil {
		t.Fatalf("ReadAt after the failure: %v", err)
	}

	// A reader that gives up waiting for a block leaves the load to the
	// others.
	if _, err := store.Put(t.Context(), "b", bytes.NewReader(data), objstore.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	store.SetHook(func(objstore.Op, string) error {
		started <- struct{}{}
		<-release
		return nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	gaveUp := make(chan error, 1)
	go func() {
		_, err := c.ReadAt(ctx, "b", 0, 10)
		gaveUp <- err
	}()
	<-started
	other := make(chan error, 1)
	go func() {
		_, err := c.ReadAt(t.Context(), "b", 0, 10)
		other <- err
	}()
	cancel()
	if err := <-gaveUp; !errors.Is(err, context.Canceled) {
		t.Errorf("the reader that gave up got %v", err)
	}
	close(release)
	if err := <-other; err != nil {
		t.Errorf("the reader that kept waiting got %v", err)
	}
}

func TestMemoryEviction(t *testing.T) {
	data := testData(30*testBlock, 4)
	c, store := newTestCache(t, map[string][]byte{"a": data})
	ctx := t.Context()
	for n := range int64(30) {
		if _, err := c.ReadAt(ctx, "a", n*testBlock, testBlock); err != nil {
			t.Fatal(err)
		}
	}
	c.mu.Lock()
	memBytes, blocks := c.memBytes, len(c.mem)
	c.mu.Unlock()
	if memBytes > 10*testBlock || blocks != 10 {
		t.Errorf("memory holds %d bytes in %d blocks, want 10 blocks", memBytes, blocks)
	}
	// The most recent blocks are still there, the oldest are not.
	before := store.Count(objstore.OpGetRange)
	if _, err := c.ReadAt(ctx, "a", 29*testBlock, testBlock); err != nil {
		t.Fatal(err)
	}
	if n := store.Count(objstore.OpGetRange) - before; n != 0 {
		t.Errorf("a recent block took %d requests", n)
	}
	if _, err := c.ReadAt(ctx, "a", 0, testBlock); err != nil {
		t.Fatal(err)
	}
	if n := store.Count(objstore.OpGetRange) - before; n != 1 {
		t.Errorf("an evicted block took %d requests, want 1", n)
	}
}

func TestDiskTier(t *testing.T) {
	data := testData(30*testBlock, 5)
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/stale", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, store := newTestCache(t, map[string][]byte{"a": data}, func(o *Options) {
		o.MemoryBytes = 2 * testBlock
		o.DiskBytes = 8 * testBlock
		o.Dir = dir
	})
	if _, err := os.Stat(dir + "/stale"); !os.IsNotExist(err) {
		t.Errorf("the directory was not emptied: %v", err)
	}
	ctx := t.Context()
	onDisk := func() int {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.disk)
	}
	// Read slowly enough for the disk to keep up.
	for n := range int64(6) {
		if _, err := c.ReadAt(ctx, "a", n*testBlock, testBlock); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "blocks to reach the disk", func() bool { return onDisk() == max(0, int(n)-1) })
	}
	before := store.Count(objstore.OpGetRange)
	for n := range int64(4) {
		got, err := c.ReadAt(ctx, "a", n*testBlock+1, testBlock-1)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, data[n*testBlock+1:(n+1)*testBlock]) {
			t.Errorf("block %d read from the disk differs", n)
		}
	}
	if n := store.Count(objstore.OpGetRange) - before; n != 0 {
		t.Errorf("blocks on disk took %d requests", n)
	}
	if s := c.Stats(); s.DiskHits != 4 {
		t.Errorf("stats %+v, want 4 disk hits", s)
	}

	// The disk tier is bounded too.
	for n := range int64(30) {
		if _, err := c.ReadAt(ctx, "a", n*testBlock, testBlock); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "the spill queue to drain", func() bool { return len(c.spill) == 0 })
	c.Close()
	c.mu.Lock()
	diskBytes := c.diskBytes
	c.mu.Unlock()
	if diskBytes > 8*testBlock {
		t.Errorf("the disk tier holds %d bytes, want at most %d", diskBytes, 8*testBlock)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 8 {
		t.Errorf("%d files in the cache directory, want at most 8", len(entries))
	}
}

// TestLostDiskFile checks that a block whose file is gone is fetched again.
func TestLostDiskFile(t *testing.T) {
	data := testData(4*testBlock, 6)
	dir := t.TempDir()
	c, store := newTestCache(t, map[string][]byte{"a": data}, func(o *Options) {
		o.MemoryBytes = testBlock
		o.DiskBytes = 8 * testBlock
		o.Dir = dir
	})
	ctx := t.Context()
	for n := range int64(2) {
		if _, err := c.ReadAt(ctx, "a", n*testBlock, testBlock); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "block 0 to reach the disk", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.disk) == 1
	})
	if err := os.Remove(c.path(blockID{"a", 0})); err != nil {
		t.Fatal(err)
	}
	before := store.Count(objstore.OpGetRange)
	got, err := c.ReadAt(ctx, "a", 0, testBlock)
	if err != nil || !bytes.Equal(got, data[:testBlock]) {
		t.Fatalf("ReadAt after the file was lost: %v", err)
	}
	if n := store.Count(objstore.OpGetRange) - before; n != 1 {
		t.Errorf("%d requests, want 1", n)
	}

	// The same for a file whose content was damaged. Reading block 0
	// has moved block 1 to the disk.
	waitFor(t, "block 1 to reach the disk", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, ok := c.disk[blockID{"a", 1}]
		return ok
	})
	path := c.path(blockID{"a", 1})
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b[10] ^= 0xff
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = c.ReadAt(ctx, "a", testBlock, testBlock)
	if err != nil || !bytes.Equal(got, data[testBlock:2*testBlock]) {
		t.Fatalf("ReadAt after the file was damaged: %v", err)
	}
	if n := store.Count(objstore.OpGetRange) - before; n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
}

func TestPrefetch(t *testing.T) {
	data := testData(20*testBlock, 7)
	c, store := newTestCache(t, map[string][]byte{"a": data}, func(o *Options) {
		o.MemoryBytes = 20 * testBlock
		o.Prefetchers = 2
		o.PrefetchBlocks = 3
	})
	release := make(chan struct{})
	store.SetHook(func(objstore.Op, string) error { <-release; return nil })
	// Each prefetcher asks for several blocks with one request, and what
	// is beyond them is left: the answer says how far the prefetch got.
	if got := c.Prefetch("a", 0, 10*testBlock); got != 6*testBlock {
		t.Errorf("the prefetch covers %d bytes, want %d", got, 6*testBlock)
	}
	c.mu.Lock()
	flying := len(c.flights)
	c.mu.Unlock()
	if flying != 6 {
		t.Errorf("%d blocks being prefetched, want 6", flying)
	}
	close(release)
	// A prefetcher is free a moment after its blocks are there, and the
	// second prefetch below needs both.
	waitFor(t, "the prefetch", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.mem) == 6 && len(c.flights) == 0 && len(c.prefetchers) == 0
	})
	if n := store.Count(objstore.OpGetRange); n != 2 {
		t.Errorf("the prefetch of 6 blocks took %d requests, want 2", n)
	}
	before := store.Count(objstore.OpGetRange)
	got, err := c.ReadAt(t.Context(), "a", 0, 6*testBlock)
	if err != nil || !bytes.Equal(got, data[:6*testBlock]) {
		t.Fatalf("reading prefetched blocks: %v", err)
	}
	if n := store.Count(objstore.OpGetRange) - before; n != 0 {
		t.Errorf("reading prefetched blocks took %d requests", n)
	}
	// What is there already is not asked for again: one request for the
	// blocks 6 and 7, between those in the cache and one read meanwhile.
	if _, err := c.ReadAt(t.Context(), "a", 8*testBlock, 1); err != nil {
		t.Fatal(err)
	}
	before = store.Count(objstore.OpGetRange)
	if got := c.Prefetch("a", testBlock/2, 9*testBlock); got != 9*testBlock {
		t.Errorf("the prefetch covers %d bytes, want %d", got, 9*testBlock)
	}
	waitFor(t, "the second prefetch", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.mem) == 10 && len(c.flights) == 0 && len(c.prefetchers) == 0
	})
	if n := store.Count(objstore.OpGetRange) - before; n != 2 {
		t.Errorf("the prefetch of 3 blocks around one in the cache took %d requests, want 2", n)
	}
	// The end of the object is inside the last request.
	c.Prefetch("a", 18*testBlock, 5*testBlock)
	// A prefetch of nothing does nothing, one of what is missing fails
	// without a trace.
	c.Prefetch("a", 0, 0)
	c.Prefetch("missing", 0, 1)
	waitFor(t, "the last prefetches", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.flights) == 0
	})
	got, err = c.ReadAt(t.Context(), "a", 18*testBlock, 2*testBlock)
	if err != nil || !bytes.Equal(got, data[18*testBlock:]) {
		t.Fatalf("reading the end of the object: %v", err)
	}
}

// TestDiskRangeRead checks that a read of a block on disk reads only the
// chunks it needs, checks them, and leaves the block on the disk.
func TestDiskRangeRead(t *testing.T) {
	const block = 5*diskChunk + 100
	data := testData(3*block, 9)
	c, store := newTestCache(t, map[string][]byte{"a": data}, func(o *Options) {
		o.BlockSize = block
		o.MemoryBytes = block
		o.DiskBytes = 8 * block
		o.Dir = t.TempDir()
	})
	ctx := t.Context()
	for n := range int64(2) {
		if _, err := c.ReadAt(ctx, "a", n*block, 1); err != nil {
			t.Fatal(err)
		}
	}
	onDisk := func(n int64) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, ok := c.disk[blockID{"a", n}]
		return ok
	}
	waitFor(t, "block 0 to reach the disk", func() bool { return onDisk(0) })
	before := store.Count(objstore.OpGetRange)
	for _, r := range [][2]int64{{0, 1}, {0, block}, {diskChunk, diskChunk}, {diskChunk - 1, 2}, {3*diskChunk + 7, 2*diskChunk + 93}, {block - 1, 1}} {
		got, err := c.ReadAt(ctx, "a", r[0], r[1])
		if err != nil || !bytes.Equal(got, data[r[0]:r[0]+r[1]]) {
			t.Errorf("ReadAt(%d, %d) from the disk: wrong bytes or %v", r[0], r[1], err)
		}
	}
	if n := store.Count(objstore.OpGetRange) - before; n != 0 {
		t.Errorf("reads from the disk took %d requests", n)
	}
	c.mu.Lock()
	_, inMemory := c.mem[blockID{"a", 0}]
	c.mu.Unlock()
	if inMemory {
		t.Error("a read from the disk took the block into memory")
	}

	// Damage in one chunk: a read of another chunk does not see it, a
	// read of that chunk fetches the block again.
	path := c.path(blockID{"a", 0})
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b[2*diskChunk+5] ^= 0xff
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ReadAt(ctx, "a", 0, diskChunk); err != nil {
		t.Fatal(err)
	}
	if n := store.Count(objstore.OpGetRange) - before; n != 0 {
		t.Errorf("a read beside the damage took %d requests", n)
	}
	got, err := c.ReadAt(ctx, "a", 2*diskChunk, 10)
	if err != nil || !bytes.Equal(got, data[2*diskChunk:2*diskChunk+10]) {
		t.Fatalf("ReadAt of a damaged chunk: wrong bytes or %v", err)
	}
	if n := store.Count(objstore.OpGetRange) - before; n != 1 {
		t.Errorf("a read of a damaged chunk took %d requests, want 1", n)
	}
}

func TestConcurrentReads(t *testing.T) {
	objects := make(map[string][]byte)
	for i := range 4 {
		objects[fmt.Sprint(i)] = testData(20*testBlock+i, uint64(10+i))
	}
	c, _ := newTestCache(t, objects, func(o *Options) {
		o.MemoryBytes = 5 * testBlock
		o.DiskBytes = 20 * testBlock
		o.Dir = t.TempDir()
	})
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(w), 0))
			for range 300 {
				key := fmt.Sprint(r.IntN(4))
				data := objects[key]
				off := r.IntN(len(data) - 1)
				length := 1 + r.IntN(min(3*testBlock, len(data)-off))
				if r.IntN(4) == 0 {
					c.Prefetch(key, int64(off), int64(length))
					continue
				}
				got, err := c.ReadAt(t.Context(), key, int64(off), int64(length))
				if err != nil {
					t.Errorf("ReadAt(%s, %d, %d): %v", key, off, length, err)
					return
				}
				if !bytes.Equal(got, data[off:off+length]) {
					t.Errorf("ReadAt(%s, %d, %d) returned other bytes than were stored", key, off, length)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestOptions(t *testing.T) {
	if _, err := New(objstore.NewMemory(), Options{DiskBytes: 1}); err == nil {
		t.Error("a disk cache without a directory was accepted")
	}
	if _, err := New(objstore.NewMemory(), Options{MemoryBytes: -1}); err == nil {
		t.Error("a negative size was accepted")
	}
}

// TestShortBlocksTakeTheirSize: the memory tier is bounded by the bytes of
// its blocks, so a block of an object shorter than a block must not hold
// the memory of a whole one.
func TestShortBlocksTakeTheirSize(t *testing.T) {
	const count, block = 200, 1 << 20
	objects := map[string][]byte{}
	for i := range count {
		objects[fmt.Sprintf("small-%d", i)] = testData(100, uint64(i))
	}
	c, _ := newTestCache(t, objects, func(o *Options) { o.BlockSize, o.MemoryBytes = block, 16*block })
	heap := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before := heap()
	for key, data := range objects {
		got, err := c.ReadAt(t.Context(), key, 0, int64(len(data)))
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("ReadAt(%s): %v", key, err)
		}
	}
	// All of them fit into the memory tier by their size; as whole
	// blocks they would be 200 MiB.
	if grown := int64(heap()) - int64(before); grown > 16*block {
		t.Errorf("%d blocks of 100 bytes hold %d MiB", count, grown>>20)
	}
	if st := c.Stats(); st.Misses != count {
		t.Errorf("%d fetches, want %d", st.Misses, count)
	}
	runtime.KeepAlive(c)
}

// BenchmarkFetchShort fetches objects that are shorter than a block.
func BenchmarkFetchShort(b *testing.B) {
	store := objstore.NewMemory()
	const keys = 64
	for i := range keys {
		if _, err := store.Put(b.Context(), fmt.Sprintf("small-%d", i), bytes.NewReader(testData(4096, uint64(i))), objstore.PutOptions{}); err != nil {
			b.Fatal(err)
		}
	}
	// A memory tier that keeps one block: every read is a fetch.
	c, err := New(store, Options{MemoryBytes: 1})
	if err != nil {
		b.Fatal(err)
	}
	defer c.Close()
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		if _, err := c.ReadAt(b.Context(), fmt.Sprintf("small-%d", i%keys), 0, 4096); err != nil {
			b.Fatal(err)
		}
	}
}
