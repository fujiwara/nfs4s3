package sqlitestore

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/objstore"
)

// failHeadWrites makes the writes of the head fail: fails[i] is the error
// of the i-th write, nil for none.
func failHeadWrites(store *objstore.Inject, fails ...error) *atomic.Int64 {
	var writes atomic.Int64
	store.SetHook(func(op objstore.Op, key string) error {
		if op != objstore.OpPut || key != headKey(testPrefix) {
			return nil
		}
		if n := int(writes.Add(1)); n <= len(fails) {
			return fails[n-1]
		}
		return nil
	})
	return &writes
}

// A start does not fail because a write of the head failed, whether the
// write was carried out (the reply was lost) or not.
func TestOpenWithFailedHeadWrite(t *testing.T) {
	lost := fmt.Errorf("%w", objstore.ErrLostReply)
	refused := errors.New("connection reset")
	cases := []struct {
		name   string
		fails  []error
		writes int64
	}{
		{"claim, reply lost", []error{lost}, 2},
		{"claim, not written", []error{refused}, 3},
		{"claim, not written twice, then the reply lost", []error{refused, refused, lost}, 4},
		{"publish, reply lost", []error{nil, lost}, 2},
		{"publish, not written", []error{nil, refused}, 3},
		{"both, reply lost", []error{lost, lost}, 2},
	}
	for _, existing := range []bool{false, true} {
		for _, c := range cases {
			name := c.name
			if existing {
				name += ", existing store"
			}
			t.Run(name, func(t *testing.T) {
				ctx := t.Context()
				mem := objstore.NewMemory()
				want := uint64(1)
				if existing {
					mustCommit(t, openStore(t, mem), "before")
					want = 2
				}
				store := objstore.NewInject(mem)
				writes := failHeadWrites(store, c.fails...)
				s := openStore(t, store)
				wantWrites := c.writes
				if existing {
					// The writer of an existing store writes the
					// head once more, in the background, when it
					// cuts the chain.
					waitFor(t, "the chain to be cut", func() bool { return len(headOf(t, mem).Chain) == 0 })
					wantWrites++
				}
				s.headMu.Lock()
				known := s.headETag
				s.headMu.Unlock()
				if n := writes.Load(); n != wantWrites {
					t.Errorf("%d writes of the head, want %d", n, wantWrites)
				}
				store.SetHook(nil)
				h, etag, found, err := readHead(ctx, mem, headKey(testPrefix))
				if err != nil || !found || h.Generation != want || h.Data != want {
					t.Errorf("head = %+v, %v, %v; want generation and data %d", h, found, err, want)
				}
				if etag != known {
					t.Errorf("the store knows the head as %q, it is %q", known, etag)
				}
				// The store is the writer, and the next one finds
				// what it wrote.
				mustCommit(t, s, "after")
				next := openStore(t, mem)
				if v, err := next.Get(ctx, []byte("after")); err != nil || v == nil {
					t.Errorf("the next writer reads %q, %v", v, err)
				}
				if existing {
					if v, err := next.Get(ctx, []byte("before")); err != nil || v == nil {
						t.Errorf("the next writer reads %q, %v", v, err)
					}
				}
			})
		}
	}
}

// A write of the head that keeps failing fails the start, and so does a
// head that cannot be read after a failed write.
func TestOpenGivesUpOnHeadWrites(t *testing.T) {
	refused := errors.New("connection reset")
	mem := objstore.NewMemory()
	mustCommit(t, openStore(t, mem), "before")

	store := objstore.NewInject(mem)
	fails := make([]error, 100)
	for i := range fails {
		fails[i] = refused
	}
	writes := failHeadWrites(store, fails...)
	_, err := Open(t.Context(), Options{ObjectStore: store, Prefix: testPrefix, Dir: t.TempDir()})
	if !errors.Is(err, refused) {
		t.Errorf("Open = %v, want the error of the write", err)
	}
	if n := writes.Load(); n != headWriteAttempts {
		t.Errorf("%d writes of the head, want %d", n, headWriteAttempts)
	}

	unreadable := errors.New("no route to host")
	failing := false
	store.SetHook(func(op objstore.Op, key string) error {
		if key != headKey(testPrefix) {
			return nil
		}
		switch {
		case op == objstore.OpPut:
			failing = true
			return refused
		case failing:
			return unreadable
		}
		return nil
	})
	_, err = Open(t.Context(), Options{ObjectStore: store, Prefix: testPrefix, Dir: t.TempDir()})
	if !errors.Is(err, refused) || !errors.Is(err, unreadable) {
		t.Errorf("Open = %v, want the errors of the write and of the read", err)
	}

	// Nothing of it harmed the store.
	store.SetHook(nil)
	if v, err := openStore(t, mem).Get(t.Context(), []byte("before")); err != nil || v == nil {
		t.Errorf("the next writer reads %q, %v", v, err)
	}
}

// Another writer that takes over between a failed write of the head and the
// look at what became of it is not overwritten.
func TestHeadReplacedAfterFailedWrite(t *testing.T) {
	refused := errors.New("connection reset")
	for _, c := range []struct {
		name  string
		write int64 // the write of the head that fails
	}{{"claim", 1}, {"publish", 2}} {
		t.Run(c.name, func(t *testing.T) {
			ctx := t.Context()
			mem := objstore.NewMemory()
			mustCommit(t, openStore(t, mem), "before")

			store := objstore.NewInject(mem)
			var writes atomic.Int64
			var rival *Store
			store.SetHook(func(op objstore.Op, key string) error {
				if op != objstore.OpPut || key != headKey(testPrefix) || writes.Add(1) != c.write {
					return nil
				}
				rival = openStore(t, mem)
				return refused
			})
			s, err := Open(ctx, Options{ObjectStore: store, Prefix: testPrefix, Dir: t.TempDir(), FenceCheckInterval: -1})
			if c.write == 1 {
				// The claim starts over, on top of the rival's.
				if err != nil {
					t.Fatalf("Open: %v", err)
				}
				defer s.Close(ctx)
				mustCommit(t, s, "after")
				if err := commitKey(t, rival, "rival"); !errors.Is(err, metastore.ErrFenced) {
					t.Errorf("commit of the writer that was replaced: %v", err)
				}
				return
			}
			// The rival claimed after this writer: it is the writer.
			if !errors.Is(err, metastore.ErrFenced) {
				t.Fatalf("Open = %v, want ErrFenced", err)
			}
			mustCommit(t, rival, "rival")
		})
	}
}

// A start does not fail because the first upload of the replica failed,
// whether the file arrived (the reply was lost) or not.
func TestOpenWithFailedFirstSync(t *testing.T) {
	lost := fmt.Errorf("%w", objstore.ErrLostReply)
	refused := errors.New("connection reset")
	for _, existing := range []bool{false, true} {
		for _, c := range []struct {
			name  string
			fails []error
		}{
			{"reply lost", []error{lost}},
			{"not written", []error{refused}},
			{"not written twice, then the reply lost", []error{refused, refused, lost}},
		} {
			name := c.name
			if existing {
				name += ", existing store"
			}
			t.Run(name, func(t *testing.T) {
				ctx := t.Context()
				mem := objstore.NewMemory()
				// The directory of the writer that starts: what is put
				// there first is its first sync, a snapshot of a new
				// store or what a restore left to upload.
				dir := fmt.Sprintf("/gen/%016x/ltx/", 1)
				if existing {
					mustCommit(t, openStore(t, mem), "before")
					dir = fmt.Sprintf("/gen/%016x/ltx/", 2)
				}
				store := objstore.NewInject(mem)
				var writes atomic.Int64
				store.SetHook(func(op objstore.Op, key string) error {
					if op != objstore.OpPut || !strings.Contains(key, dir) {
						return nil
					}
					if n := int(writes.Add(1)); n <= len(c.fails) {
						return c.fails[n-1]
					}
					return nil
				})
				s := openStore(t, store, func(o *Options) { o.RetryInterval = time.Millisecond })
				// After a reply that was lost the file is there, and
				// is not put again.
				if n := int(writes.Load()); n < len(c.fails) {
					t.Fatalf("%d uploads into the directory of the writer at the start: not all %d failures were met", n, len(c.fails))
				}
				store.SetHook(nil)
				// The store is the writer, and the next one finds
				// what it wrote.
				mustCommit(t, s, "after")
				next := openStore(t, mem)
				keys := []string{"after"}
				if existing {
					keys = append(keys, "before")
				}
				for _, key := range keys {
					if v, err := next.Get(ctx, []byte(key)); err != nil || v == nil {
						t.Errorf("the next writer reads %q as %q, %v", key, v, err)
					}
				}
			})
		}
	}
}
