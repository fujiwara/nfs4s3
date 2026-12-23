package sqlitestore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/fujiwara/nfs4s3/internal/objstore"
)

// A writer says that it is alive by rewriting an object of its generation
// now and then, and a process that is about to claim the store can look
// whether the writer that the head names still does. That is what keeps a
// server that was started by mistake from taking a file system away from
// the one that serves it.
//
// It is no part of what makes a takeover safe: a process that claims in
// spite of a writer that is alive fences it, as before. It only keeps some
// claims from being made.

// alive is what a writer says about itself.
type alive struct {
	Writer string `json:"writer"`
	Host   string `json:"host"`
	PID    int    `json:"pid"`
	// Started is when the process claimed the store.
	Started time.Time `json:"started"`
	// Beat counts how often the writer has said it. Nobody compares
	// clocks: a writer is alive when this changes.
	Beat uint64 `json:"beat"`
	// Interval is how often it does, in nanoseconds.
	Interval time.Duration `json:"interval"`
}

// InUseError is the error of a start that found a writer alive.
type InUseError struct {
	Host    string
	PID     int
	Started time.Time
}

func (e *InUseError) Error() string {
	return fmt.Sprintf("sqlitestore: the store is in use by process %d on %s, which started at %s",
		e.PID, e.Host, e.Started.Format(time.RFC3339))
}

func aliveRoot(prefix string) string {
	return prefix + "/alive/"
}

func aliveKey(prefix string, generation uint64) string {
	return fmt.Sprintf("%s%016x", aliveRoot(prefix), generation)
}

func readAlive(ctx context.Context, store objstore.Store, key string) (a alive, found bool, err error) {
	r, _, err := store.Get(ctx, key)
	if errors.Is(err, objstore.ErrNotFound) {
		return alive{}, false, nil
	}
	if err != nil {
		return alive{}, false, err
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		return alive{}, false, err
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return alive{}, false, fmt.Errorf("sqlitestore: %s: %w", key, err)
	}
	return a, true, nil
}

func writeAlive(ctx context.Context, store objstore.Store, key string, a alive) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	_, err = store.Put(ctx, key, strings.NewReader(string(b)), objstore.PutOptions{})
	return err
}

// writerAlive looks whether the writer that the head names is alive, and
// returns an InUseError if it is. It waits for the writer to say so once
// more: for wait, or three of the writer's intervals when wait is zero.
//
// A writer that says nothing counts as gone: one that stopped or was
// killed, one that cannot reach the object store, and one that was started
// without an interval.
func writerAlive(ctx context.Context, store objstore.Store, prefix string, wait time.Duration) error {
	h, _, found, err := readHead(ctx, store, headKey(prefix))
	if err != nil || !found {
		return err
	}
	key := aliveKey(prefix, h.Generation)
	first, found, err := readAlive(ctx, store, key)
	if err != nil || !found || first.Writer != h.Writer || first.Interval <= 0 {
		return err
	}
	if wait <= 0 {
		wait = 3 * first.Interval
	}
	deadline := time.Now().Add(wait)
	poll := min(first.Interval/2, time.Second)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
		a, found, err := readAlive(ctx, store, key)
		if err != nil {
			return err
		}
		if !found {
			// It stopped meanwhile.
			return nil
		}
		if a.Beat != first.Beat || a.Writer != first.Writer {
			return &InUseError{Host: a.Host, PID: a.PID, Started: a.Started}
		}
		if !time.Now().Before(deadline) {
			return nil
		}
	}
}

// beat says that this writer is alive, every interval, until ctx ends or
// the store is fenced.
func (s *Store) beat(ctx context.Context, a alive) {
	ticker := time.NewTicker(a.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if s.fenced.Load() {
			return
		}
		a.Beat++
		if err := writeAlive(ctx, s.objectStore, s.aliveKey, a); err != nil && ctx.Err() == nil {
			s.logger.Warn("failed to say that the writer is alive", "error", err)
		}
	}
}

// removeOtherAlive deletes what the writers of the generations before keep
// said about themselves and did not take back, because they were killed.
func removeOtherAlive(ctx context.Context, store objstore.Store, prefix string, keep uint64) error {
	root := aliveRoot(prefix)
	for obj, err := range store.List(ctx, root) {
		if err != nil {
			return err
		}
		generation, perr := strconv.ParseUint(strings.TrimPrefix(obj.Key, root), 16, 64)
		if perr != nil || generation >= keep {
			continue
		}
		if err := store.Delete(ctx, obj.Key); err != nil {
			return err
		}
	}
	return nil
}

func hostname() string {
	name, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return name
}
