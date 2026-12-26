// Package metastoretest is the conformance test suite that every
// metastore.Store implementation must pass.
package metastoretest

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/fujiwara/nfs4s3/metastore"
)

// Backend is one metadata store location shared by the writers a test opens.
type Backend interface {
	// Open opens a new writer on the backend, as a freshly started process
	// would. It must release the writer when the test ends, even if the
	// test never closes it.
	//
	// A writer that is fenced while it opens may either fail with
	// metastore.ErrFenced or take over again.
	Open(t testing.TB) (metastore.Store, error)
}

func open(t testing.TB, b Backend) metastore.Store {
	t.Helper()
	s, err := b.Open(t)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

// Run runs the suite. newBackend is called once per subtest and must return
// an empty backend.
func Run(t *testing.T, newBackend func(t *testing.T) Backend) {
	tests := []struct {
		name string
		fn   func(t *testing.T, b Backend)
	}{
		{"GetPutDelete", testGetPutDelete},
		{"BatchIsAtomicAcrossKeys", testBatchAcrossKeys},
		{"LastMutationWins", testLastMutationWins},
		{"Counters", testCounters},
		{"EmptyBatch", testEmptyBatch},
		{"EmptyAndLargeValues", testValues},
		{"MultiGet", testMultiGet},
		{"ScanOrder", testScanOrder},
		{"ScanPrefixStartLimit", testScanPrefixStartLimit},
		{"ScanPagination", testScanPagination},
		{"DurableAcrossReopen", testDurable},
		{"ConcurrentCommits", testConcurrentCommits},
		{"Fencing", testFencing},
		{"ConcurrentOpen", testConcurrentOpen},
		{"Closed", testClosed},
		{"View", testView},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.fn(t, newBackend(t))
		})
	}
}

func commit(t *testing.T, s metastore.Store, fn func(b *metastore.Batch)) {
	t.Helper()
	var b metastore.Batch
	fn(&b)
	if err := s.Commit(t.Context(), &b); err != nil {
		t.Fatalf("Commit: %v", err)
	}
}

func put(t *testing.T, s metastore.Store, key, value string) {
	t.Helper()
	commit(t, s, func(b *metastore.Batch) { b.Put([]byte(key), []byte(value)) })
}

func get(t *testing.T, s metastore.Store, key string) []byte {
	t.Helper()
	v, err := s.Get(t.Context(), []byte(key))
	if err != nil {
		t.Fatalf("Get(%q): %v", key, err)
	}
	return v
}

func wantValue(t *testing.T, s metastore.Store, key, want string) {
	t.Helper()
	if got := get(t, s, key); got == nil || string(got) != want {
		t.Errorf("Get(%q) = %q, want %q", key, got, want)
	}
}

func wantMissing(t *testing.T, s metastore.Store, key string) {
	t.Helper()
	if got := get(t, s, key); got != nil {
		t.Errorf("Get(%q) = %q, want missing", key, got)
	}
}

func scan(t *testing.T, s metastore.Store, prefix, start []byte, limit int) []metastore.KV {
	t.Helper()
	kvs, err := s.Scan(t.Context(), prefix, start, limit)
	if err != nil {
		t.Fatalf("Scan(%x, %x, %d): %v", prefix, start, limit, err)
	}
	return kvs
}

func keysOf(kvs []metastore.KV) [][]byte {
	keys := make([][]byte, len(kvs))
	for i, kv := range kvs {
		keys[i] = kv.Key
	}
	return keys
}

func wantKeys(t *testing.T, got []metastore.KV, want ...[]byte) {
	t.Helper()
	gotKeys := keysOf(got)
	if len(gotKeys) != len(want) {
		t.Errorf("got keys %x, want %x", gotKeys, want)
		return
	}
	for i := range want {
		if !bytes.Equal(gotKeys[i], want[i]) {
			t.Errorf("got keys %x, want %x", gotKeys, want)
			return
		}
	}
}

func testGetPutDelete(t *testing.T, b Backend) {
	s := open(t, b)
	wantMissing(t, s, "k")
	put(t, s, "k", "v1")
	wantValue(t, s, "k", "v1")
	put(t, s, "k", "v2")
	wantValue(t, s, "k", "v2")
	commit(t, s, func(b *metastore.Batch) { b.Delete([]byte("k")) })
	wantMissing(t, s, "k")
	// Deleting a missing key is not an error.
	commit(t, s, func(b *metastore.Batch) { b.Delete([]byte("k")) })
}

func testBatchAcrossKeys(t *testing.T, b Backend) {
	s := open(t, b)
	put(t, s, "I/1", "old")
	put(t, s, "D/1/x", "gone")
	commit(t, s, func(b *metastore.Batch) {
		b.Put([]byte("I/1"), []byte("new"))
		b.Put([]byte("I/2"), []byte("child"))
		b.Delete([]byte("D/1/x"))
		b.Put([]byte("D/1/y"), []byte("2"))
	})
	wantValue(t, s, "I/1", "new")
	wantValue(t, s, "I/2", "child")
	wantMissing(t, s, "D/1/x")
	wantValue(t, s, "D/1/y", "2")
}

func testLastMutationWins(t *testing.T, b Backend) {
	s := open(t, b)
	put(t, s, "c", "old")
	commit(t, s, func(b *metastore.Batch) {
		b.Put([]byte("a"), []byte("1"))
		b.Put([]byte("a"), []byte("2"))
		b.Put([]byte("b"), []byte("1"))
		b.Delete([]byte("b"))
		b.Delete([]byte("c"))
		b.Put([]byte("c"), []byte("new"))
	})
	wantValue(t, s, "a", "2")
	wantMissing(t, s, "b")
	wantValue(t, s, "c", "new")
}

// wantCounter checks the counter that a key holds.
func wantCounter(t *testing.T, s metastore.Store, key string, want int64) {
	t.Helper()
	got := get(t, s, key)
	if n, err := metastore.DecodeCounter(got); err != nil || got == nil || n != want {
		t.Errorf("counter %q = %d (%x, %v), want %d", key, n, got, err, want)
	}
}

func testCounters(t *testing.T, b Backend) {
	ctx := t.Context()
	s := open(t, b)
	// A key that is not there holds zero; what is added in one batch
	// and in several is summed, with the other mutations in their order.
	commit(t, s, func(b *metastore.Batch) {
		b.Add([]byte("n"), 5)
		b.Add([]byte("n"), -2)
		b.Add([]byte("zero"), 0)
		b.Put([]byte("set"), metastore.EncodeCounter(100))
		b.Add([]byte("set"), 1)
		b.Add([]byte("gone"), 7)
		b.Delete([]byte("gone"))
		b.Put([]byte("other"), []byte("x"))
	})
	wantCounter(t, s, "n", 3)
	wantCounter(t, s, "zero", 0)
	wantCounter(t, s, "set", 101)
	wantMissing(t, s, "gone")
	commit(t, s, func(b *metastore.Batch) {
		b.Add([]byte("n"), -10)
		b.Delete([]byte("set"))
		b.Add([]byte("set"), 4)
	})
	wantCounter(t, s, "n", -7)
	wantCounter(t, s, "set", 4)

	// Adding to what is not a counter fails, and the batch with it.
	var bad metastore.Batch
	bad.Put([]byte("with"), []byte("y"))
	bad.Add([]byte("n"), 1)
	bad.Add([]byte("other"), 1)
	if err := s.Commit(ctx, &bad); !errors.Is(err, metastore.ErrNotCounter) {
		t.Errorf("adding to a value that is not a counter: %v, want ErrNotCounter", err)
	}
	wantMissing(t, s, "with")
	wantCounter(t, s, "n", -7)
	wantValue(t, s, "other", "x")

	// From many batches at a time, each of which knows only its own part.
	const writers, each = 8, 25
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			for range each {
				var b metastore.Batch
				b.Add([]byte("shared"), int64(i+1))
				b.Add([]byte("count"), 1)
				if err := s.Commit(ctx, &b); err != nil {
					t.Errorf("Commit: %v", err)
					return
				}
			}
		})
	}
	wg.Wait()
	wantCounter(t, s, "shared", each*writers*(writers+1)/2)
	wantCounter(t, s, "count", writers*each)

	// And there after the store was opened again.
	next := open(t, b)
	wantCounter(t, next, "shared", each*writers*(writers+1)/2)
	wantCounter(t, next, "n", -7)
}

func testEmptyBatch(t *testing.T, b Backend) {
	s := open(t, b)
	if err := s.Commit(t.Context(), &metastore.Batch{}); err != nil {
		t.Errorf("Commit of an empty batch: %v", err)
	}
}

func testValues(t *testing.T, b Backend) {
	s := open(t, b)
	commit(t, s, func(b *metastore.Batch) {
		b.Put([]byte("empty"), []byte{})
		b.Put([]byte("nil"), nil)
	})
	for _, key := range []string{"empty", "nil"} {
		if v := get(t, s, key); v == nil || len(v) != 0 {
			t.Errorf("Get(%q) = %v, want an empty non-nil value", key, v)
		}
	}
	kvs := scan(t, s, []byte("empty"), nil, 10)
	if len(kvs) != 1 || kvs[0].Value == nil || len(kvs[0].Value) != 0 {
		t.Errorf("Scan of an empty value: %v", kvs)
	}

	large := make([]byte, 1<<20)
	for i := range large {
		large[i] = byte(i * 31)
	}
	binaryKey := []byte{0x00, 0xff, 0x00, 'k', 0x00}
	commit(t, s, func(b *metastore.Batch) { b.Put(binaryKey, large) })
	v, err := s.Get(t.Context(), binaryKey)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(v, large) {
		t.Errorf("large value mismatch: len=%d", len(v))
	}
}

func testMultiGet(t *testing.T, b Backend) {
	s := open(t, b)
	commit(t, s, func(b *metastore.Batch) {
		b.Put([]byte("a"), []byte("1"))
		b.Put([]byte("b"), []byte{})
		b.Put([]byte("c"), []byte("3"))
	})
	keys := [][]byte{[]byte("c"), []byte("missing"), []byte("a"), []byte("b"), []byte("c")}
	vals, err := s.MultiGet(t.Context(), keys)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]byte{[]byte("3"), nil, []byte("1"), {}, []byte("3")}
	if len(vals) != len(want) {
		t.Fatalf("got %d values, want %d", len(vals), len(want))
	}
	for i := range want {
		if (vals[i] == nil) != (want[i] == nil) || !bytes.Equal(vals[i], want[i]) {
			t.Errorf("value[%d] of %q = %v, want %v", i, keys[i], vals[i], want[i])
		}
	}
	if vals, err := s.MultiGet(t.Context(), nil); err != nil || len(vals) != 0 {
		t.Errorf("MultiGet(nil) = %v, %v", vals, err)
	}
}

func be64(prefix string, n uint64) []byte {
	return binary.BigEndian.AppendUint64([]byte(prefix), n)
}

// testScanOrder checks that keys built from big-endian integers come back in
// numeric order, which the key encoding of the file system relies on.
func testScanOrder(t *testing.T, b Backend) {
	s := open(t, b)
	nums := []uint64{0, 1, 2, 255, 256, 257, 65535, 65536, 1 << 31, 1<<32 - 1, 1 << 32, 1 << 40, 1<<63 - 1, 1 << 63, 1<<64 - 1}
	commit(t, s, func(b *metastore.Batch) {
		// Insert in reverse so the order cannot come from insertion.
		for _, num := range slices.Backward(nums) {
			b.Put(be64("E/", num), []byte(fmt.Sprint(num)))
		}
	})
	kvs := scan(t, s, []byte("E/"), nil, 100)
	if len(kvs) != len(nums) {
		t.Fatalf("got %d entries, want %d", len(kvs), len(nums))
	}
	for i, kv := range kvs {
		if !bytes.Equal(kv.Key, be64("E/", nums[i])) || string(kv.Value) != fmt.Sprint(nums[i]) {
			t.Errorf("entry %d: key=%x value=%s, want %d", i, kv.Key, kv.Value, nums[i])
		}
	}
}

func testScanPrefixStartLimit(t *testing.T, b Backend) {
	s := open(t, b)
	keys := [][]byte{
		{'a'},
		{'a', 0x00},
		{'a', 0x00, 0x00},
		{'a', 0x01},
		{'a', 0xff},
		{'a', 0xff, 0xff},
		{'b'},
		{'b', 'x'},
		{0xff},
		{0xff, 0x00},
		{0xff, 0xff},
		{0xff, 0xff, 0x01},
	}
	commit(t, s, func(b *metastore.Batch) {
		for _, k := range keys {
			b.Put(k, k)
		}
	})

	wantKeys(t, scan(t, s, []byte{'a'}, nil, 100), keys[0:6]...)
	wantKeys(t, scan(t, s, []byte{'a', 0xff}, nil, 100), keys[4:6]...)
	wantKeys(t, scan(t, s, []byte{'b'}, nil, 100), keys[6:8]...)
	// A prefix made only of 0xff has no upper bound.
	wantKeys(t, scan(t, s, []byte{0xff}, nil, 100), keys[8:12]...)
	wantKeys(t, scan(t, s, []byte{0xff, 0xff}, nil, 100), keys[10:12]...)
	// An empty prefix scans everything.
	wantKeys(t, scan(t, s, nil, nil, 100), keys...)
	wantKeys(t, scan(t, s, []byte{'c'}, nil, 100))

	// start is inclusive and need not exist.
	wantKeys(t, scan(t, s, []byte{'a'}, []byte{'a', 0x01}, 100), keys[3:6]...)
	wantKeys(t, scan(t, s, []byte{'a'}, []byte{'a', 0x00, 0x01}, 100), keys[3:6]...)
	// start before the prefix scans from the beginning of the prefix.
	wantKeys(t, scan(t, s, []byte{'b'}, []byte{'a'}, 100), keys[6:8]...)
	// start beyond the prefix yields nothing.
	wantKeys(t, scan(t, s, []byte{'a'}, []byte{'b'}, 100))

	wantKeys(t, scan(t, s, []byte{'a'}, nil, 2), keys[0:2]...)
	wantKeys(t, scan(t, s, []byte{'a'}, []byte{'a', 0x00}, 1), keys[1])

	if _, err := s.Scan(t.Context(), []byte{'a'}, nil, 0); err == nil {
		t.Error("Scan with limit 0: expected an error")
	}
}

func testScanPagination(t *testing.T, b Backend) {
	s := open(t, b)
	const n = 1000
	commit(t, s, func(b *metastore.Batch) {
		for i := range n {
			b.Put(be64("D/", uint64(i)), []byte{byte(i)})
		}
		b.Put([]byte("C/before"), nil)
		b.Put([]byte("E/after"), nil)
	})
	var start []byte
	seen := 0
	for {
		kvs := scan(t, s, []byte("D/"), start, 64)
		for _, kv := range kvs {
			if !bytes.Equal(kv.Key, be64("D/", uint64(seen))) {
				t.Fatalf("entry %d: key=%x", seen, kv.Key)
			}
			seen++
		}
		if len(kvs) < 64 {
			break
		}
		// Resume right after the last key.
		start = append(bytes.Clone(kvs[len(kvs)-1].Key), 0x00)
	}
	if seen != n {
		t.Errorf("saw %d entries, want %d", seen, n)
	}
}

// testDurable abandons a writer without closing it, as a crash would, and
// checks that everything it committed is visible to the next writer.
func testDurable(t *testing.T, b Backend) {
	s1 := open(t, b)
	put(t, s1, "a", "1")
	commit(t, s1, func(b *metastore.Batch) {
		b.Put([]byte("b"), []byte("2"))
		b.Put([]byte("gone"), []byte("x"))
	})
	commit(t, s1, func(b *metastore.Batch) { b.Delete([]byte("gone")) })

	s2 := open(t, b)
	wantValue(t, s2, "a", "1")
	wantValue(t, s2, "b", "2")
	wantMissing(t, s2, "gone")
	put(t, s2, "c", "3")
	if err := s2.Close(t.Context()); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s3 := open(t, b)
	wantValue(t, s3, "a", "1")
	wantValue(t, s3, "b", "2")
	wantValue(t, s3, "c", "3")
	wantKeys(t, scan(t, s3, nil, nil, 10), []byte("a"), []byte("b"), []byte("c"))
}

func testConcurrentCommits(t *testing.T, b Backend) {
	s := open(t, b)
	const workers, perWorker = 16, 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for w := range workers {
		wg.Go(func() {
			for i := range perWorker {
				var batch metastore.Batch
				batch.Put(fmt.Appendf(nil, "w/%02d/%02d", w, i), []byte("v"))
				batch.Put(fmt.Appendf(nil, "last/%02d", w), fmt.Append(nil, i))
				if err := s.Commit(t.Context(), &batch); err != nil {
					errs <- err
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("Commit: %v", err)
	}

	check := func(s metastore.Store) {
		t.Helper()
		if n := len(scan(t, s, []byte("w/"), nil, 1000)); n != workers*perWorker {
			t.Errorf("got %d entries, want %d", n, workers*perWorker)
		}
		for w := range workers {
			wantValue(t, s, fmt.Sprintf("last/%02d", w), fmt.Sprint(perWorker-1))
		}
	}
	check(s)
	check(open(t, b))
}

// testFencing opens a second writer while the first is still running and
// checks that the first can no longer commit.
func testFencing(t *testing.T, b Backend) {
	ctx := t.Context()
	old := open(t, b)
	put(t, old, "before", "1")

	cur := open(t, b)
	wantValue(t, cur, "before", "1")
	put(t, cur, "cur", "1")

	var batch metastore.Batch
	batch.Put([]byte("stale"), []byte("x"))
	if err := old.Commit(ctx, &batch); !errors.Is(err, metastore.ErrFenced) {
		t.Fatalf("Commit on the old writer: got %v, want ErrFenced", err)
	}
	// Once fenced, the old writer stays unusable.
	if err := old.Commit(ctx, &batch); !errors.Is(err, metastore.ErrFenced) {
		t.Errorf("second Commit on the old writer: got %v, want ErrFenced", err)
	}
	if _, err := old.Get(ctx, []byte("before")); !errors.Is(err, metastore.ErrFenced) {
		t.Errorf("Get on the old writer: got %v, want ErrFenced", err)
	}
	if _, err := old.MultiGet(ctx, [][]byte{[]byte("before")}); !errors.Is(err, metastore.ErrFenced) {
		t.Errorf("MultiGet on the old writer: got %v, want ErrFenced", err)
	}
	if _, err := old.Scan(ctx, nil, nil, 10); !errors.Is(err, metastore.ErrFenced) {
		t.Errorf("Scan on the old writer: got %v, want ErrFenced", err)
	}

	// The current writer is unaffected and never sees the stale write.
	put(t, cur, "cur", "2")
	wantMissing(t, cur, "stale")
	if err := cur.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}

	next := open(t, b)
	wantValue(t, next, "before", "1")
	wantValue(t, next, "cur", "2")
	wantMissing(t, next, "stale")
	wantKeys(t, scan(t, next, nil, nil, 10), []byte("before"), []byte("cur"))
}

// testConcurrentOpen starts several writers at once, as a botched failover
// would. Whatever the interleaving, exactly one of them may keep writing.
func testConcurrentOpen(t *testing.T, b Backend) {
	ctx := t.Context()
	put(t, open(t, b), "before", "1")

	const writers = 4
	stores := make([]metastore.Store, writers)
	errs := make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() { stores[i], errs[i] = b.Open(t) })
	}
	wg.Wait()

	survivors := 0
	for i, s := range stores {
		if errs[i] != nil {
			if !errors.Is(errs[i], metastore.ErrFenced) {
				t.Errorf("writer %d: Open: got %v, want nil or ErrFenced", i, errs[i])
			}
			continue
		}
		var batch metastore.Batch
		batch.Put(fmt.Appendf(nil, "writer/%d", i), []byte("x"))
		switch err := s.Commit(ctx, &batch); {
		case err == nil:
			survivors++
		case !errors.Is(err, metastore.ErrFenced):
			t.Errorf("writer %d: Commit: got %v, want nil or ErrFenced", i, err)
		}
	}
	if survivors != 1 {
		t.Errorf("%d writers could commit, want exactly 1", survivors)
	}

	next := open(t, b)
	wantValue(t, next, "before", "1")
	if n := len(scan(t, next, []byte("writer/"), nil, 10)); n != 1 {
		t.Errorf("%d writers left a commit behind, want exactly 1", n)
	}
}

func testClosed(t *testing.T, b Backend) {
	ctx := t.Context()
	s := open(t, b)
	put(t, s, "k", "v")
	if err := s.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := s.Close(ctx); err != nil {
		t.Errorf("second Close: %v", err)
	}
	var batch metastore.Batch
	batch.Put([]byte("k2"), []byte("v"))
	if err := s.Commit(ctx, &batch); !errors.Is(err, metastore.ErrClosed) {
		t.Errorf("Commit: got %v, want ErrClosed", err)
	}
	if _, err := s.Get(ctx, []byte("k")); !errors.Is(err, metastore.ErrClosed) {
		t.Errorf("Get: got %v, want ErrClosed", err)
	}
	if _, err := s.MultiGet(ctx, [][]byte{[]byte("k")}); !errors.Is(err, metastore.ErrClosed) {
		t.Errorf("MultiGet: got %v, want ErrClosed", err)
	}
	if _, err := s.Scan(ctx, nil, nil, 10); !errors.Is(err, metastore.ErrClosed) {
		t.Errorf("Scan: got %v, want ErrClosed", err)
	}
}

// BenchmarkCommit measures commits of one small batch each: one at a time,
// which shows the latency of a single commit, and from many goroutines,
// which shows what group commit gains.
func BenchmarkCommit(b *testing.B, backend Backend) {
	value := bytes.Repeat([]byte("v"), 200)
	var seq atomic.Uint64
	commitOne := func(s metastore.Store) error {
		var batch metastore.Batch
		n := seq.Add(1)
		batch.Put(be64("I/", n), value)
		batch.Put(be64("D/", n), value[:16])
		return s.Commit(b.Context(), &batch)
	}

	b.Run("Serial", func(b *testing.B) {
		s := open(b, backend)
		for b.Loop() {
			if err := commitOne(s); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Parallel64", func(b *testing.B) {
		s := open(b, backend)
		b.SetParallelism(64)
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if err := commitOne(s); err != nil {
					b.Error(err)
					return
				}
			}
		})
	})
}

// testView checks that a view of a store that has one is the store of one
// moment, while the store goes on.
func testView(t *testing.T, b Backend) {
	s := open(t, b)
	viewer, ok := s.(metastore.Viewer)
	if !ok {
		t.Skip("the store has no views")
	}
	ctx := t.Context()
	put(t, s, "v/a", "1")
	put(t, s, "v/b", "2")
	v, err := viewer.View(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// What is committed from here on is not in the view, however many
	// commits follow.
	put(t, s, "v/a", "changed")
	commit(t, s, func(b *metastore.Batch) { b.Delete([]byte("v/b")) })
	for i := range 200 {
		put(t, s, fmt.Sprintf("v/c%03d", i), "new")
	}
	got, err := v.Scan(ctx, []byte("v/"), nil, 1000)
	if err != nil {
		t.Fatal(err)
	}
	wantKeys(t, got, []byte("v/a"), []byte("v/b"))
	if string(got[0].Value) != "1" || string(got[1].Value) != "2" {
		t.Errorf("the view has %q and %q, want 1 and 2", got[0].Value, got[1].Value)
	}
	// It is scanned as the store is.
	got, err = v.Scan(ctx, []byte("v/"), []byte("v/b"), 1)
	if err != nil {
		t.Fatal(err)
	}
	wantKeys(t, got, []byte("v/b"))
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	wantValue(t, s, "v/a", "changed")
	wantMissing(t, s, "v/b")
	// A view that is taken now has what the store has now.
	v, err = viewer.View(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	got, err = v.Scan(ctx, []byte("v/"), nil, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 201 {
		t.Errorf("the second view has %d keys, want 201", len(got))
	}
}
