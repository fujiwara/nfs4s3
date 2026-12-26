// Package pebblestore implements metastore.Store on Pebble, in a directory
// of the local disk. It is an example of a metadata store that is not the
// one of nfs4s3.
//
// One process has the database open, which a lock on a file in the directory
// (flock) makes sure of: the lock is there for as long as the process holds
// the file open, and is gone with the process. A process that opens the
// store with Takeover says so in another file, the claim, and waits for the
// lock. The writer looks at the claim several times a second; when it finds
// one that is not its own, it ends its commits, closes the database and
// gives up the lock. A commit that returned without an error therefore was
// made while the lock was held, and whoever has the lock next reads it.
//
// A writer that hangs keeps the lock, and a takeover waits until it is
// killed. The lock works between processes of one host, or of several on a
// file system that has flock for all of them.
package pebblestore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cockroachdb/pebble/v2"
	"golang.org/x/sys/unix"

	"github.com/fujiwara/nfs4s3/metastore"
)

// ErrInUse is returned by Open without Takeover when a process has the
// store open.
var ErrInUse = errors.New("pebblestore: the store is in use by a process that is alive")

// Options configure a store.
type Options struct {
	// Dir holds the database. It is created when it does not exist.
	Dir string
	// Takeover makes Open take the store from a process that has it
	// open, which then stops. Without it Open fails with ErrInUse.
	Takeover bool
	// OnFenced, if set, is called once when another process has taken
	// the store over.
	OnFenced func()
	// OnCommit, if set, is called for every batch that was made durable
	// by its own commit, with the time that took.
	OnCommit func(batches int, d time.Duration)
	// LazyInterval is how long a batch of CommitLazy may wait until it
	// is durable. Zero makes CommitLazy the same as Commit.
	LazyInterval time.Duration
	// WatchInterval is how often the writer looks for a claim of
	// another. Default: 20 ms.
	WatchInterval time.Duration
	// Logger gets the log of the store and of Pebble. Default: none.
	Logger *slog.Logger
}

// Stats are the counts of a store.
type Stats struct {
	// Commits counts the batches that were made durable.
	Commits uint64
	// PendingSince is when the oldest commit in progress began, or zero.
	PendingSince time.Time
}

// Store is a metastore.Store on Pebble.
type Store struct {
	opts       Options
	generation uint64

	// mu is held for reading by everything that uses the database, and
	// for writing by what closes it.
	mu     sync.RWMutex
	db     *pebble.DB // nil once closed or fenced
	lock   *os.File   // the lock of the writer
	fenced bool
	closed bool

	commits atomic.Uint64
	// dirty says that a lazy batch waits to be made durable.
	dirty atomic.Bool

	// addMu is held while a batch that adds to counters reads them and
	// is applied.
	addMu sync.Mutex

	pendingMu sync.Mutex
	pending   map[uint64]time.Time
	pendingID uint64

	stop chan struct{}
	wg   sync.WaitGroup
}

var (
	_ metastore.Lazy   = (*Store)(nil)
	_ metastore.Syncer = (*Store)(nil)
)

// Open becomes the writer of the store.
func Open(ctx context.Context, opts Options) (*Store, error) {
	if opts.Dir == "" {
		return nil, errors.New("pebblestore: a directory is required")
	}
	if opts.WatchInterval <= 0 {
		opts.WatchInterval = 20 * time.Millisecond
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("pebblestore: %w", err)
	}
	lock, err := os.OpenFile(filepath.Join(opts.Dir, "writer.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("pebblestore: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			lock.Close() // gives the lock up, if it was taken
		}
	}()

	// Without a takeover, the lock comes first: nobody is told to stop.
	locked := false
	if !opts.Takeover {
		if locked, err = tryLock(lock); err != nil {
			return nil, err
		}
		if !locked {
			return nil, ErrInUse
		}
	}
	generation, err := claim(opts.Dir)
	if err != nil {
		return nil, err
	}
	// The writer finds the claim and gives the lock up. A claim after
	// this one wins: its process waits for the same lock.
	for !locked {
		if locked, err = tryLock(lock); err != nil {
			return nil, err
		}
		if locked {
			break
		}
		if latest, err := readClaim(opts.Dir); err != nil {
			return nil, err
		} else if latest != generation {
			return nil, fmt.Errorf("%w: generation %d claimed the store while generation %d waited for it", metastore.ErrFenced, latest, generation)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("pebblestore: waiting for the writer to stop: %w", context.Cause(ctx))
		case <-time.After(opts.WatchInterval / 2):
		}
	}
	if latest, err := readClaim(opts.Dir); err != nil {
		return nil, err
	} else if latest != generation {
		return nil, fmt.Errorf("%w: generation %d claimed the store", metastore.ErrFenced, latest)
	}
	db, err := pebble.Open(filepath.Join(opts.Dir, "db"), &pebble.Options{Logger: pebbleLogger{opts.Logger}})
	if err != nil {
		return nil, fmt.Errorf("pebblestore: open the database: %w", err)
	}
	s := &Store{
		opts:       opts,
		generation: generation,
		db:         db,
		lock:       lock,
		pending:    make(map[uint64]time.Time),
		stop:       make(chan struct{}),
	}
	s.wg.Go(s.watch)
	if opts.LazyInterval > 0 {
		s.wg.Go(s.flushLoop)
	}
	ok = true
	return s, nil
}

// tryLock takes the lock of the writer if no open file has it.
func tryLock(f *os.File) (bool, error) {
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, unix.EWOULDBLOCK):
			return false, nil
		case errors.Is(err, unix.EINTR):
		default:
			return false, fmt.Errorf("pebblestore: lock: %w", err)
		}
	}
}

// claim writes the next generation into the claim and returns it. Claims
// are made one at a time, under a lock of their own.
func claim(dir string) (uint64, error) {
	guard, err := os.OpenFile(filepath.Join(dir, "claim.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return 0, fmt.Errorf("pebblestore: %w", err)
	}
	defer guard.Close()
	for {
		if err := unix.Flock(int(guard.Fd()), unix.LOCK_EX); err == nil {
			break
		} else if !errors.Is(err, unix.EINTR) {
			return 0, fmt.Errorf("pebblestore: lock the claim: %w", err)
		}
	}
	latest, err := readClaim(dir)
	if err != nil {
		return 0, err
	}
	generation := latest + 1
	// Replaced as a whole, so that a reader never finds half a number.
	tmp := filepath.Join(dir, "claim.tmp")
	if err := os.WriteFile(tmp, []byte(strconv.FormatUint(generation, 10)+"\n"), 0o600); err != nil {
		return 0, fmt.Errorf("pebblestore: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, "claim")); err != nil {
		return 0, fmt.Errorf("pebblestore: %w", err)
	}
	return generation, nil
}

// readClaim returns the generation that claimed the store last, or zero.
func readClaim(dir string) (uint64, error) {
	data, err := os.ReadFile(filepath.Join(dir, "claim"))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("pebblestore: read the claim: %w", err)
	}
	generation, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("pebblestore: read the claim: %w", err)
	}
	return generation, nil
}

// watch looks for the claim of another process, and gives the store up
// when there is one.
func (s *Store) watch() {
	ticker := time.NewTicker(s.opts.WatchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
		}
		latest, err := readClaim(s.opts.Dir)
		if err != nil {
			s.opts.Logger.Warn("pebblestore: looking for a claim", "error", err)
			continue
		}
		if latest == s.generation {
			continue
		}
		s.opts.Logger.Warn("pebblestore: another process claimed the store", "generation", s.generation, "claimed-by", latest)
		// Waits for the commits in progress: they were made under
		// the lock, and are acknowledged.
		s.mu.Lock()
		gave := s.release()
		s.fenced = true
		s.mu.Unlock()
		if gave && s.opts.OnFenced != nil {
			s.opts.OnFenced()
		}
		return
	}
}

// release closes the database and gives the lock up, in this order: the
// next writer must not open a database that is still being written. The
// caller holds mu for writing. It reports whether there was a database to
// close.
func (s *Store) release() bool {
	if s.db == nil {
		return false
	}
	if err := s.db.Close(); err != nil {
		s.opts.Logger.Error("pebblestore: closing the database", "error", err)
	}
	s.db = nil
	s.lock.Close()
	return true
}

// flushLoop makes the lazy batches durable.
func (s *Store) flushLoop() {
	ticker := time.NewTicker(s.opts.LazyInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
		}
		if s.dirty.Load() {
			if err := s.Sync(context.Background()); err != nil && !errors.Is(err, metastore.ErrFenced) && !errors.Is(err, metastore.ErrClosed) {
				s.opts.Logger.Error("pebblestore: making lazy batches durable", "error", err)
			}
		}
	}
}

// use returns the database for one operation, with mu held for reading
// until done is called.
func (s *Store) use(ctx context.Context) (db *pebble.DB, done func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	s.mu.RLock()
	switch {
	case s.fenced:
		err = metastore.ErrFenced
	case s.closed:
		err = metastore.ErrClosed
	}
	if err != nil {
		s.mu.RUnlock()
		return nil, nil, err
	}
	return s.db, s.mu.RUnlock, nil
}

// Get implements metastore.Store.
func (s *Store) Get(ctx context.Context, key []byte) ([]byte, error) {
	db, done, err := s.use(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	return get(db, key)
}

func get(db *pebble.DB, key []byte) ([]byte, error) {
	value, closer, err := db.Get(key)
	if errors.Is(err, pebble.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pebblestore: get: %w", err)
	}
	defer closer.Close()
	// Never nil for a key that exists.
	return append([]byte{}, value...), nil
}

// MultiGet implements metastore.Store.
func (s *Store) MultiGet(ctx context.Context, keys [][]byte) ([][]byte, error) {
	db, done, err := s.use(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	values := make([][]byte, len(keys))
	for i, key := range keys {
		if values[i], err = get(db, key); err != nil {
			return nil, err
		}
	}
	return values, nil
}

// Scan implements metastore.Store.
func (s *Store) Scan(ctx context.Context, prefix, start []byte, limit int) ([]metastore.KV, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("pebblestore: scan limit must be positive: %d", limit)
	}
	db, done, err := s.use(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	lower := prefix
	if bytes.Compare(start, lower) > 0 {
		lower = start
	}
	it, err := db.NewIter(&pebble.IterOptions{LowerBound: lower, UpperBound: metastore.PrefixEnd(prefix)})
	if err != nil {
		return nil, fmt.Errorf("pebblestore: scan: %w", err)
	}
	var kvs []metastore.KV
	for ok := it.First(); ok && len(kvs) < limit; ok = it.Next() {
		kvs = append(kvs, metastore.KV{
			Key:   append([]byte{}, it.Key()...),
			Value: append([]byte{}, it.Value()...),
		})
	}
	if err := it.Close(); err != nil {
		return nil, fmt.Errorf("pebblestore: scan: %w", err)
	}
	return kvs, nil
}

// Commit implements metastore.Store: the batch is in the log of Pebble, and
// the log on the disk, when it returns.
func (s *Store) Commit(ctx context.Context, batch *metastore.Batch) error {
	return s.commit(ctx, batch, pebble.Sync)
}

// CommitLazy implements metastore.Lazy: the batch is applied, and on the
// disk within the interval, or with the next Commit or Sync. Pebble writes
// one log, so batches become durable in the order they were applied.
func (s *Store) CommitLazy(ctx context.Context, batch *metastore.Batch) error {
	if s.opts.LazyInterval <= 0 {
		return s.commit(ctx, batch, pebble.Sync)
	}
	return s.commit(ctx, batch, pebble.NoSync)
}

func (s *Store) commit(ctx context.Context, batch *metastore.Batch, how *pebble.WriteOptions) error {
	db, done, err := s.use(ctx)
	if err != nil {
		return err
	}
	defer done()
	b := db.NewBatch()
	defer b.Close()
	// What the batch adds to is read first, and nothing may be added to
	// it in between: batches that add are applied one at a time. They
	// are made durable after that, together with the others, so that
	// only the reading and the applying is done alone.
	adds := slices.ContainsFunc(batch.Ops(), func(op metastore.Op) bool { return op.Add })
	if adds {
		s.addMu.Lock()
		defer func() {
			if adds {
				s.addMu.Unlock()
			}
		}()
	}
	// What the keys of the batch hold as its mutations so far leave them;
	// nil for one that was deleted.
	var after map[string][]byte
	if adds {
		after = make(map[string][]byte, batch.Len())
	}
	for _, op := range batch.Ops() {
		value := op.Value
		if op.Add {
			old, touched := after[string(op.Key)]
			if !touched {
				if old, err = get(db, op.Key); err != nil {
					return err
				}
			}
			if value, err = metastore.AddCounter(old, op.Delta); err != nil {
				return fmt.Errorf("pebblestore: add to %q: %w", op.Key, err)
			}
		}
		if adds {
			if op.Delete {
				after[string(op.Key)] = nil
			} else {
				after[string(op.Key)] = value
			}
		}
		if op.Delete {
			err = b.Delete(op.Key, nil)
		} else {
			err = b.Set(op.Key, value, nil)
		}
		if err != nil {
			return fmt.Errorf("pebblestore: commit: %w", err)
		}
	}
	if adds && how.Sync {
		// Applied in its turn, then written to the disk like a lazy
		// batch that is synced: readers see it meanwhile, as they see
		// any batch whose commit still waits.
		start, end := s.begin()
		defer end()
		if err := db.Apply(b, pebble.NoSync); err != nil {
			return fmt.Errorf("pebblestore: commit: %w", err)
		}
		s.addMu.Unlock()
		adds = false
		if err := db.LogData(nil, pebble.Sync); err != nil {
			return fmt.Errorf("pebblestore: commit: %w", err)
		}
		s.commits.Add(1)
		if s.opts.OnCommit != nil {
			s.opts.OnCommit(1, time.Since(start))
		}
		return nil
	}
	if !how.Sync {
		// Before the batch can be seen, so that a Sync that follows
		// the commit does not find nothing to do.
		s.dirty.Store(true)
		if err := db.Apply(b, how); err != nil {
			return fmt.Errorf("pebblestore: commit: %w", err)
		}
		return nil
	}
	start, end := s.begin()
	defer end()
	if err := db.Apply(b, how); err != nil {
		return fmt.Errorf("pebblestore: commit: %w", err)
	}
	s.commits.Add(1)
	if s.opts.OnCommit != nil {
		s.opts.OnCommit(1, time.Since(start))
	}
	return nil
}

// Sync implements metastore.Syncer and metastore.Lazy: a record of the log
// that is written to the disk takes with it every batch before it. Pebble
// lets readers see a batch that its commit still waits for, so the garbage
// collection asks here before it deletes.
func (s *Store) Sync(ctx context.Context) error {
	db, done, err := s.use(ctx)
	if err != nil {
		return err
	}
	defer done()
	// A lazy batch that is applied from here on sets it again.
	s.dirty.Store(false)
	_, end := s.begin()
	defer end()
	if err := db.LogData(nil, pebble.Sync); err != nil {
		s.dirty.Store(true)
		return fmt.Errorf("pebblestore: sync: %w", err)
	}
	return nil
}

// begin notes a commit that waits for the disk, and returns what takes the
// note back.
func (s *Store) begin() (time.Time, func()) {
	start := time.Now()
	s.pendingMu.Lock()
	s.pendingID++
	id := s.pendingID
	s.pending[id] = start
	s.pendingMu.Unlock()
	return start, func() {
		s.pendingMu.Lock()
		delete(s.pending, id)
		s.pendingMu.Unlock()
	}
}

// Stats returns the counts of the store.
func (s *Store) Stats() Stats {
	st := Stats{Commits: s.commits.Load()}
	s.pendingMu.Lock()
	for _, start := range s.pending {
		if st.PendingSince.IsZero() || start.Before(st.PendingSince) {
			st.PendingSince = start
		}
	}
	s.pendingMu.Unlock()
	return st
}

// Close makes what was applied durable, closes the database and gives the
// lock up. A store that was fenced has done so already.
func (s *Store) Close(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	var err error
	if s.db != nil {
		// Closing the database does not write the log to the disk.
		if serr := s.db.LogData(nil, pebble.Sync); serr != nil {
			err = fmt.Errorf("pebblestore: close: %w", serr)
		}
		s.release()
	}
	s.mu.Unlock()
	close(s.stop)
	s.wg.Wait()
	return err
}

// pebbleLogger gives the log of Pebble to slog.
type pebbleLogger struct{ l *slog.Logger }

func (p pebbleLogger) Infof(format string, args ...any) {
	p.l.Debug("pebble: " + fmt.Sprintf(format, args...))
}

func (p pebbleLogger) Errorf(format string, args ...any) {
	p.l.Error("pebble: " + fmt.Sprintf(format, args...))
}

func (p pebbleLogger) Fatalf(format string, args ...any) {
	p.l.Error("pebble: " + fmt.Sprintf(format, args...))
	os.Exit(1)
}
