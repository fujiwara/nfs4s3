package sqlitestore

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
)

func startFollower(t *testing.T, store objstore.Store, modify ...func(*Options)) *Follower {
	t.Helper()
	opts := Options{ObjectStore: store, Prefix: testPrefix, Dir: t.TempDir(), FenceCheckInterval: -1}
	if os.Getenv("FOLLOWER_LOG") != "" {
		opts.Logger = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	for _, fn := range modify {
		fn(&opts)
	}
	f, err := Follow(opts, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return f
}

// startFollowerIn starts a follower again where one was closed. Its copy is
// thrown away, as at any start.
func startFollowerIn(t *testing.T, old *Follower) *Follower {
	t.Helper()
	f, err := Follow(old.opts, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return f
}

func promote(t *testing.T, f *Follower) *Store {
	t.Helper()
	s, err := f.Promote(t.Context())
	if err != nil {
		t.Fatalf("Promote: %v", err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s
}

// TestFollowerPromote checks that a follower has what the writer committed,
// also what it committed after the follower last looked, and that the
// writer it replaces is fenced.
func TestFollowerPromote(t *testing.T) {
	counting := newReads()
	writer := openStore(t, counting)
	for i := range 20 {
		mustCommit(t, writer, fmt.Sprintf("before/%02d", i))
	}
	f := startFollower(t, counting)
	waitFor(t, "the follower to restore", func() bool { return f.Status().Restored })
	for i := range 20 {
		mustCommit(t, writer, fmt.Sprintf("during/%02d", i))
	}
	waitFor(t, "the follower to apply a commit", func() bool { return f.Status().TXID > 20 })
	// The follower does not see these before it takes over.
	f.Close()
	for i := range 20 {
		mustCommit(t, writer, fmt.Sprintf("after/%02d", i))
	}

	counting.reset()
	s := promote(t, f)
	// It reads what it had not seen, and no snapshot.
	if n := counting.snapshots.Load(); n != 0 {
		t.Errorf("the follower read %d snapshots when it took over, want none", n)
	}
	// Litestream reads some of its own again when it starts, and the
	// first compaction of the new writer, in the background, reads the
	// level 0 files of the directory before it.
	if n := counting.files.Load(); n < 20 {
		t.Errorf("the follower read %d files when it took over, want the 20 it had not seen at least", n)
	}
	for _, key := range []string{"before/00", "before/19", "during/00", "during/19", "after/00", "after/19"} {
		if !has(t, s, key) {
			t.Errorf("the promoted follower does not have %q", key)
		}
	}
	if err := commitKey(t, writer, "late"); err == nil {
		t.Error("the writer that was replaced committed")
	}
	mustCommit(t, s, "new")
	next := openStore(t, counting)
	if !has(t, next, "after/19") || !has(t, next, "new") || has(t, next, "late") {
		t.Error("the writer after the promoted follower has not what it had")
	}
}

// TestFollowerOfAnotherGeneration is tla/Takeover.any.fails.cfg: the writer
// is replaced by another process while the follower does not look, and
// then the follower takes over. What it followed is of no use, once the new
// writer has cut its chain: until then its directory continues the one that
// was followed, see TestChainFollower.
func TestFollowerOfAnotherGeneration(t *testing.T) {
	mem := newReads()
	first := openStore(t, mem)
	mustCommit(t, first, "first")
	f := startFollower(t, mem)
	waitFor(t, "the follower to restore", func() bool { return f.Status().Restored })
	f.Close()
	mustCommit(t, first, "unseen")
	second := openStore(t, mem)
	mustCommit(t, second, "second")
	waitFor(t, "the chain to be cut", func() bool { return len(headOf(t, mem).Chain) == 0 })

	mem.reset()
	s := promote(t, f)
	if n := mem.snapshots.Load(); n == 0 {
		t.Error("the follower did not restore from the directory of the new writer")
	}
	for _, key := range []string{"first", "unseen", "second"} {
		if !has(t, s, key) {
			t.Errorf("the promoted follower does not have %q", key)
		}
	}
}

// TestFollowerContinues checks when a follower keeps its copy: of the
// directory that the head points to, or of one in its chain when the copy is
// not beyond what is read from that. A copy beyond it has transactions that
// the directory after it has others for; a copy of a directory that the head
// does not name could be such a one, and nothing tells.
func TestFollowerContinues(t *testing.T) {
	mem := objstore.NewMemory()
	writer := openStore(t, mem)
	for i := range 5 {
		mustCommit(t, writer, fmt.Sprintf("k/%d", i))
	}
	f := startFollower(t, mem)
	waitFor(t, "the follower to apply the commits", func() bool { return f.Status().TXID >= 6 })
	f.Close()
	at := f.Status().TXID
	for _, c := range []struct {
		name string
		head head
		want bool
	}{
		{"the directory of the head", head{Generation: 1, Data: 1}, true},
		{"a directory of the chain, up to the copy", head{Generation: 2, Data: 2, Chain: []link{{Generation: 1, Last: at}}}, true},
		{"a directory of the chain, beyond the copy", head{Generation: 2, Data: 2, Chain: []link{{Generation: 1, Last: at + 3}}}, true},
		{"a directory of the chain that ends before the copy", head{Generation: 2, Data: 2, Chain: []link{{Generation: 1, Last: at - 1}}}, false},
		{"a directory that the head does not name", head{Generation: 2, Data: 2}, false},
		{"another directory of the chain", head{Generation: 3, Data: 3, Chain: []link{{Generation: 2, Last: at}}}, false},
	} {
		if got := f.continues(c.head); got != c.want {
			t.Errorf("%s: the follower keeps its copy: %t, want %t", c.name, got, c.want)
		}
	}
}

// TestFollowerStartsOver checks that a follower takes up the directory of a
// writer that replaced the one it followed, with its copy or with a new one.
func TestFollowerStartsOver(t *testing.T) {
	mem := objstore.NewMemory()
	first := openStore(t, mem)
	mustCommit(t, first, "first")
	f := startFollower(t, mem)
	waitFor(t, "the follower to restore", func() bool { return f.Status().Restored })
	generation := f.Status().Generation
	second := openStore(t, mem)
	mustCommit(t, second, "second")
	waitFor(t, "the follower to follow the new writer", func() bool {
		st := f.Status()
		return st.Generation > generation && st.Restored
	})
	mustCommit(t, second, "third")
	s := promote(t, f)
	for _, key := range []string{"first", "second", "third"} {
		if !has(t, s, key) {
			t.Errorf("the promoted follower does not have %q", key)
		}
	}
}

// TestFollowerBeforeAnyWriter checks a follower of a store that nobody has
// written to yet.
func TestFollowerBeforeAnyWriter(t *testing.T) {
	mem := objstore.NewMemory()
	f := startFollower(t, mem)
	time.Sleep(50 * time.Millisecond)
	s := promote(t, f)
	mustCommit(t, s, "k")
}

// reads counts the files of the replica that are read.
type reads struct {
	*objstore.Inject
	snapshots, files atomic.Int64
}

func newReads() *reads { return newReadsOf(objstore.NewMemory()) }

// newReadsOf counts what is read from a store through it.
func newReadsOf(store objstore.Store) *reads {
	r := &reads{Inject: objstore.NewInject(store)}
	r.SetHook(func(op objstore.Op, key string) error {
		if op == objstore.OpGet || op == objstore.OpGetRange {
			switch {
			case strings.Contains(key, "/ltx/9/"):
				r.snapshots.Add(1)
			case strings.Contains(key, "/ltx/"):
				r.files.Add(1)
			}
		}
		return nil
	})
	return r
}

func (r *reads) reset() {
	r.snapshots.Store(0)
	r.files.Store(0)
}

// dump returns everything a store or a snapshot holds.
func dump(t *testing.T, scan func(ctx context.Context, prefix, start []byte, limit int) ([]metastore.KV, error)) []metastore.KV {
	t.Helper()
	var all []metastore.KV
	var start []byte
	for {
		kvs, err := scan(t.Context(), nil, start, 1000)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, kvs...)
		if len(kvs) < 1000 {
			return all
		}
		start = append(kvs[len(kvs)-1].Key, 0)
	}
}

// TestFollowerHasWhatARestoreHas compares the database of a follower that
// takes over with what a restore reads from the same directory, after a
// writer that puts, replaces and deletes values of many sizes, with files on
// their way at a time and a compaction that removes the level 0 files, while
// the follower sometimes lags behind that.
func TestFollowerHasWhatARestoreHas(t *testing.T) {
	for _, pipeline := range []int{1, 4} {
		t.Run(fmt.Sprint("pipeline ", pipeline), func(t *testing.T) {
			mem := newReads()
			writer := openStore(t, mem, withFastCompaction, func(o *Options) { o.Pipeline = pipeline })
			f := startFollower(t, mem)
			rng := rand.New(rand.NewPCG(1, uint64(pipeline)))
			deadline := time.Now().Add(4 * time.Second)
			for i := 0; time.Now().Before(deadline); i++ {
				var b metastore.Batch
				for range 1 + rng.IntN(5) {
					key := fmt.Appendf(nil, "k/%04d", rng.IntN(500))
					if rng.IntN(4) == 0 {
						b.Delete(key)
						continue
					}
					value := make([]byte, rng.IntN(6000))
					for j := range value {
						value[j] = byte(rng.Uint32())
					}
					b.Put(key, value)
				}
				if err := writer.Commit(t.Context(), &b); err != nil {
					t.Fatal(err)
				}
				if i%200 == 199 {
					// Longer than the level 0 files are kept.
					f.Close()
					time.Sleep(1500 * time.Millisecond)
					f = startFollowerIn(t, f)
				}
			}
			if err := writer.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			snap, err := OpenSnapshot(t.Context(), Options{ObjectStore: mem, Prefix: testPrefix, Dir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			want := dump(t, snap.Scan)
			_ = snap.Close(t.Context())

			waitFor(t, "the follower to restore", func() bool { return f.Status().Restored })
			mem.reset()
			s := promote(t, f)
			if n := mem.snapshots.Load(); n != 0 {
				t.Errorf("the follower read %d snapshots when it took over: it restored", n)
			}
			got := dump(t, s.Scan)
			if len(want) == 0 || len(got) != len(want) {
				t.Fatalf("the follower has %d keys, a restore %d", len(got), len(want))
			}
			for i := range want {
				if !bytes.Equal(got[i].Key, want[i].Key) || !bytes.Equal(got[i].Value, want[i].Value) {
					t.Fatalf("key %q differs from the restore (%q)", got[i].Key, want[i].Key)
				}
			}
			var ok string
			if err := s.rdb.QueryRowContext(t.Context(), `PRAGMA integrity_check`).Scan(&ok); err != nil || ok != "ok" {
				t.Errorf("integrity check of the follower's database: %q, %v", ok, err)
			}
		})
	}
}

// TestFollowerReadsAhead checks that a follower that is many commits behind
// does not take a request after the other for them when it takes over.
func TestFollowerReadsAhead(t *testing.T) {
	const (
		behind = 200
		delay  = 20 * time.Millisecond
	)
	slow := objstore.NewInject(objstore.NewMemory())
	writer := openStore(t, slow, func(o *Options) {
		// Keep the level 0 files.
		o.Compaction.Intervals = []time.Duration{time.Hour}
	})
	mustCommit(t, writer, "first")
	f := startFollower(t, slow)
	waitFor(t, "the follower to restore", func() bool { return f.Status().Restored })
	f.Close()
	for i := range behind {
		mustCommit(t, writer, fmt.Sprintf("behind/%03d", i))
	}
	var underWay, most atomic.Int64
	slow.SetHook(func(op objstore.Op, key string) error {
		if op == objstore.OpGet && strings.Contains(key, "/ltx/0/") {
			n := underWay.Add(1)
			for {
				m := most.Load()
				if n <= m || most.CompareAndSwap(m, n) {
					break
				}
			}
			time.Sleep(delay)
			underWay.Add(-1)
		}
		return nil
	})
	s := promote(t, f)
	slow.SetHook(nil)
	if !has(t, s, fmt.Sprintf("behind/%03d", behind-1)) {
		t.Fatal("the promoted follower does not have the last commit")
	}
	// The requests that are under way together are counted, and no time
	// is compared: on a busy machine the rest of a takeover hides what
	// reading ahead gains.
	if most.Load() < 4 {
		t.Errorf("taking over %d commits behind had at most %d requests under way at a time", behind, most.Load())
	}
}
