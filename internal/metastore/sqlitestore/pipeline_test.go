package sqlitestore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
)

// gateStore holds the uploads of level 0 files back until they are let
// through, one by one and in any order, or made to fail.
type gateStore struct {
	objstore.Store
	mu    sync.Mutex
	held  bool
	gates []*gate
}

type gate struct {
	key  string
	pass chan error
}

func (g *gateStore) hold() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held = true
}

func (g *gateStore) Put(ctx context.Context, key string, body io.Reader, opts objstore.PutOptions) (string, error) {
	g.mu.Lock()
	var mine *gate
	if g.held && strings.Contains(key, "/ltx/0/") {
		mine = &gate{key: key, pass: make(chan error, 1)}
		g.gates = append(g.gates, mine)
	}
	g.mu.Unlock()
	if mine != nil {
		if err := <-mine.pass; err != nil {
			return "", err
		}
	}
	return g.Store.Put(ctx, key, body, opts)
}

// release lets through the uploads that are held back and have no answer
// yet, and those that begin from now on.
func (g *gateStore) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held = false
	for _, gate := range g.gates {
		select {
		case gate.pass <- nil:
		default:
		}
	}
}

// waitGates waits until n uploads are held back and returns them in the
// order in which they began.
func (g *gateStore) waitGates(t *testing.T, n int) []*gate {
	t.Helper()
	waitFor(t, fmt.Sprint(n, " uploads to begin"), func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return len(g.gates) >= n
	})
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]*gate(nil), g.gates...)
}

func withPipeline(n int) func(*Options) {
	return func(o *Options) {
		o.Pipeline = n
		o.RetryInterval = time.Millisecond
		// Keep compaction away from the files that are held back.
		o.Compaction.Intervals = []time.Duration{time.Hour}
	}
}

// commitAsync commits a key in the background and returns where its result
// arrives.
func commitAsync(t *testing.T, s *Store, key string) chan error {
	t.Helper()
	result := make(chan error, 1)
	go func() {
		var b metastore.Batch
		b.Put([]byte(key), []byte("v"))
		result <- s.Commit(context.Background(), &b)
	}()
	return result
}

// pending reports whether a commit has not been answered yet.
func pending(result chan error) bool {
	select {
	case err := <-result:
		result <- err
		return false
	case <-time.After(50 * time.Millisecond):
		return true
	}
}

// TestPipelineKeepsTheOrder lets the second of two commits arrive first. It
// must not be acknowledged before the first has arrived: a process that
// takes over could not read it.
func TestPipelineKeepsTheOrder(t *testing.T) {
	gated := &gateStore{Store: objstore.NewMemory()}
	s := openStore(t, gated, withPipeline(4))
	gated.hold()

	first := commitAsync(t, s, "first")
	gated.waitGates(t, 1)
	second := commitAsync(t, s, "second")
	gates := gated.waitGates(t, 2)

	gates[1].pass <- nil
	if !pending(second) {
		t.Fatal("the second commit was acknowledged before the first had arrived")
	}
	gates[0].pass <- nil
	for name, result := range map[string]chan error{"first": first, "second": second} {
		if err := <-result; err != nil {
			t.Errorf("the %s commit: %v", name, err)
		}
	}
}

// TestPipelineRetries makes an upload fail. It is tried again, and the
// commits behind it wait.
func TestPipelineRetries(t *testing.T) {
	ctx := t.Context()
	mem := objstore.NewMemory()
	gated := &gateStore{Store: mem}
	s := openStore(t, gated, withPipeline(4))
	gated.hold()

	first := commitAsync(t, s, "first")
	gated.waitGates(t, 1)
	second := commitAsync(t, s, "second")
	gates := gated.waitGates(t, 2)
	gates[1].pass <- nil
	gates[0].pass <- errors.New("injected")
	// The second attempt of the first upload.
	gates = gated.waitGates(t, 3)
	if !pending(first) || !pending(second) {
		t.Fatal("a commit was acknowledged although the first upload failed")
	}
	gates[2].pass <- nil
	if err := <-first; err != nil {
		t.Errorf("the first commit: %v", err)
	}
	if err := <-second; err != nil {
		t.Errorf("the second commit: %v", err)
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	next := openStore(t, mem)
	for _, key := range []string{"first", "second"} {
		if v, err := next.Get(ctx, []byte(key)); err != nil || v == nil {
			t.Errorf("Get(%q) = %v, %v", key, v, err)
		}
	}
}

// TestTakeoverAtAGap takes the store over while the second of two commits
// has arrived and the first has not. Neither was acknowledged. The process
// that takes over must read up to the gap, seal it, and leave the writer
// with no way to acknowledge either.
func TestTakeoverAtAGap(t *testing.T) {
	ctx := t.Context()
	mem := objstore.NewMemory()
	gated := &gateStore{Store: mem}
	stale := openStore(t, gated, withPipeline(4))
	mustCommit(t, stale, "before")
	gated.hold()

	first := commitAsync(t, stale, "first")
	gated.waitGates(t, 1)
	second := commitAsync(t, stale, "second")
	gates := gated.waitGates(t, 2)
	gates[1].pass <- nil
	waitFor(t, "the second upload to arrive", func() bool {
		_, err := mem.Head(ctx, gates[1].key)
		return err == nil
	})

	next := openStore(t, mem)
	if v, err := next.Get(ctx, []byte("before")); err != nil || v == nil {
		t.Errorf("Get(before) = %v, %v", v, err)
	}
	for _, key := range []string{"first", "second"} {
		if v, err := next.Get(ctx, []byte(key)); err != nil || v != nil {
			t.Errorf("a commit that was not acknowledged was restored: Get(%q) = %q, %v", key, v, err)
		}
	}

	// The upload that was held back finds the seal in its place.
	gates[0].pass <- nil
	for name, result := range map[string]chan error{"first": first, "second": second} {
		if err := <-result; !errors.Is(err, metastore.ErrFenced) {
			t.Errorf("the %s commit: got %v, want ErrFenced", name, err)
		}
	}

	// The file behind the gap stays where it is and is never read.
	mustCommit(t, next, "after")
	last := openStore(t, mem)
	for key, want := range map[string]bool{"before": true, "after": true, "first": false, "second": false} {
		v, err := last.Get(ctx, []byte(key))
		if err != nil || (v != nil) != want {
			t.Errorf("Get(%q) = %q, %v; there: %v", key, v, err, want)
		}
	}
}

// TestPipelineOverlaps checks that the uploads do overlap. Writers that each
// wait for their commit before the next otherwise wait twice: for the upload
// that is under way, and for their own.
//
// It counts the uploads that are under way together, and does not compare
// times: on a slow machine what a commit costs besides the upload hides the
// gain.
func TestPipelineOverlaps(t *testing.T) {
	const (
		delay   = 100 * time.Millisecond
		writers = 4
		commits = 5
	)
	run := func(pipeline int) (together int64, took time.Duration) {
		slow := objstore.NewInject(objstore.NewMemory())
		s := openStore(t, slow, withPipeline(pipeline))
		var underWay, most atomic.Int64
		slow.SetHook(func(op objstore.Op, key string) error {
			// The uploads of the commits; a compaction uploads too.
			if op == objstore.OpPut && strings.Contains(key, "/ltx/0/") {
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
		start := time.Now()
		var wg sync.WaitGroup
		for w := range writers {
			wg.Go(func() {
				// Out of step with the other writers.
				time.Sleep(time.Duration(w) * delay / writers)
				for i := range commits {
					if err := commitKey(t, s, fmt.Sprint("k/", w, "/", i)); err != nil {
						t.Error(err)
					}
				}
			})
		}
		wg.Wait()
		return most.Load(), time.Since(start)
	}
	one, oneTook := run(1)
	four, fourTook := run(4)
	t.Logf("%d writers, %d commits each: %v one upload at a time, %v with four on their way", writers, commits, oneTook, fourTook)
	if one != 1 {
		t.Errorf("without a pipeline %d uploads were under way together", one)
	}
	if four < 2 {
		t.Errorf("with a pipeline of four no two uploads were under way together")
	}
}

// TestPendingSinceWhileTheNextGroupUploads checks what the store reports
// while one group is answered and the next is on its way: the health check
// reads it to tell whether commits are stuck. See tla/Pending.tla, whose
// configuration Pending.before.fails.cfg is the store that failed here.
func TestPendingSinceWhileTheNextGroupUploads(t *testing.T) {
	for _, pipeline := range []int{1, 4} {
		t.Run(fmt.Sprint("pipeline ", pipeline), func(t *testing.T) {
			gated := &gateStore{Store: objstore.NewMemory()}
			s := openStore(t, gated, withPipeline(pipeline))
			if since := s.Stats().PendingSince; !since.IsZero() {
				t.Fatalf("pending since %v with no commit", since)
			}
			gated.hold()
			first := commitAsync(t, s, "first")
			gated.waitGates(t, 1)
			began := time.Now()
			second := commitAsync(t, s, "second")
			if pipeline > 1 {
				gated.waitGates(t, 2)
			}
			if since := s.Stats().PendingSince; since.IsZero() || since.After(began) {
				t.Errorf("pending since %v while the first commit, begun before %v, waits", since, began)
			}

			gated.waitGates(t, 1)[0].pass <- nil
			if err := <-first; err != nil {
				t.Fatal(err)
			}
			// The first commit is answered and the second still waits.
			gates := gated.waitGates(t, 2)
			since := s.Stats().PendingSince
			if since.IsZero() {
				t.Error("nothing is pending while the second commit waits for its upload")
			}
			if pipeline > 1 && since.Before(began) {
				t.Errorf("pending since %v, when the first commit began: the second began after %v", since, began)
			}

			gates[1].pass <- nil
			if err := <-second; err != nil {
				t.Fatal(err)
			}
			if since := s.Stats().PendingSince; !since.IsZero() {
				t.Errorf("pending since %v after all commits were answered", since)
			}
		})
	}
}
