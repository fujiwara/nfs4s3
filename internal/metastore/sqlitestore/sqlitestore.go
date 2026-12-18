// Package sqlitestore implements metastore.Store on SQLite replicated to the
// object store by Litestream, which is embedded as a library.
package sqlitestore

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/benbjohnson/litestream"
	_ "modernc.org/sqlite" // the driver Litestream itself uses

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
)

const (
	dbFileName = "meta.db"

	// maxGroupSize bounds the batches that share one sync.
	maxGroupSize = 1024

	// DefaultFenceCheckInterval is how often an idle store checks that it
	// is still the writer.
	DefaultFenceCheckInterval = 10 * time.Second
)

// Options configure Open.
type Options struct {
	// ObjectStore holds the replica.
	ObjectStore objstore.Store

	// Prefix is the key prefix of the replica, without a trailing slash.
	Prefix string

	// Dir is a local directory for the SQLite file. Open removes whatever
	// it contains and restores the database from the object store.
	Dir string

	// FenceCheckInterval is how often the store checks in the background
	// that it is still the writer, so that a fenced writer notices even
	// when it commits nothing. Zero means DefaultFenceCheckInterval, and a
	// negative value disables the check.
	FenceCheckInterval time.Duration

	// GroupCommitWindow is how long the store waits for more batches
	// after the first one of a group has arrived. All batches of a group
	// share one upload. Zero does not wait: a group is then what arrived
	// during the upload of the previous one.
	GroupCommitWindow time.Duration

	// RetryInterval is how long a commit waits before it tries again to
	// reach the object store. The wait doubles with every failure, up to
	// five seconds. Default 100 ms.
	RetryInterval time.Duration

	// Compaction tunes how Litestream merges and expires the files of the
	// replica. The zero value uses the defaults.
	Compaction Compaction

	// OnCommit, if set, is called after every group of batches has
	// reached the object store, with the number of batches and the time
	// from the first of them being taken up until then.
	OnCommit func(batches int, d time.Duration)

	// OnFenced, if set, is called once, on a goroutine of its own, when
	// the store finds that another writer has taken over. From then on
	// every operation fails with ErrFenced.
	OnFenced func()

	// Logger receives the logs of the store and of Litestream. Nil
	// discards them.
	Logger *slog.Logger
}

// Compaction is the schedule on which Litestream maintains the replica.
// Zero fields take the defaults of DefaultCompaction.
type Compaction struct {
	// Intervals are the compaction intervals of level 1 and up. Each
	// level merges the files of the level below.
	Intervals []time.Duration

	// L0Retention is how long level 0 files are kept after they have been
	// merged into level 1.
	L0Retention time.Duration

	// L0RetentionCheckInterval is how often expired level 0 files are
	// looked for.
	L0RetentionCheckInterval time.Duration

	// SnapshotInterval is how often a full snapshot is written.
	SnapshotInterval time.Duration

	// SnapshotRetention is how long snapshots and the files they
	// supersede are kept.
	SnapshotRetention time.Duration
}

// DefaultCompaction returns the schedule used when Options.Compaction is
// zero. Nobody reads the replica while the writer runs, so level 0 files are
// kept only briefly; the fewer files there are, the faster the next start.
func DefaultCompaction() Compaction {
	return Compaction{
		Intervals:                []time.Duration{30 * time.Second, 5 * time.Minute, time.Hour},
		L0Retention:              time.Minute,
		L0RetentionCheckInterval: 15 * time.Second,
		SnapshotInterval:         24 * time.Hour,
		SnapshotRetention:        24 * time.Hour,
	}
}

func (c Compaction) withDefaults() Compaction {
	d := DefaultCompaction()
	if len(c.Intervals) == 0 {
		c.Intervals = d.Intervals
	}
	if c.L0Retention == 0 {
		c.L0Retention = d.L0Retention
	}
	if c.L0RetentionCheckInterval == 0 {
		c.L0RetentionCheckInterval = d.L0RetentionCheckInterval
	}
	if c.SnapshotInterval == 0 {
		c.SnapshotInterval = d.SnapshotInterval
	}
	if c.SnapshotRetention == 0 {
		c.SnapshotRetention = d.SnapshotRetention
	}
	return c
}

// Store is a metastore.Store backed by SQLite and Litestream.
type Store struct {
	logger      *slog.Logger
	objectStore objstore.Store
	headKey     string
	headETag    string // of the head this writer published
	root        string // replica directory of this writer generation

	lsdb    *litestream.DB
	lsstore *litestream.Store
	wdb     *sql.DB // the single write connection
	rdb     *sql.DB // read connections

	// mu is held shared by every operation and exclusively by Close, so
	// that Close waits for the commits in progress.
	mu     sync.RWMutex
	closed bool

	fenced   atomic.Bool
	onFenced func()

	requests chan *commitRequest
	done     chan struct{}
	window   time.Duration
	retry    time.Duration

	onCommit func(batches int, d time.Duration)
	// What Stats reports.
	commits, batches, syncRetries atomic.Uint64
	// pendingSince is when the group that is being committed was taken
	// up, in Unix nanoseconds, or zero while there is none.
	pendingSince atomic.Int64

	// closing is closed when Close begins. It ends the wait of commits
	// that cannot reach the object store.
	closing   chan struct{}
	closeOnce sync.Once

	// background stops the fence check and the cleanup of old generations.
	background context.CancelFunc
	wg         sync.WaitGroup
}

type commitRequest struct {
	batch *metastore.Batch
	err   chan error
}

var _ metastore.Store = (*Store)(nil)

// Open becomes the only writer of the store and restores the database from
// the object store.
//
// It works in this order, which is what makes a commit that the previous
// writer acknowledged impossible to lose:
//
//  1. Replace the head object with a conditional write. The previous writer
//     checks the head after every sync and no longer acknowledges anything.
//  2. Restore the database from the replica directory the head points to.
//  3. Replicate it into a new directory that belongs to this writer alone.
//  4. Point the head at the new directory, again with a conditional write.
//     This fails with ErrFenced if yet another writer has claimed the store.
func Open(ctx context.Context, opts Options) (_ *Store, err error) {
	if opts.ObjectStore == nil {
		return nil, errors.New("sqlitestore: object store is required")
	}
	if opts.Dir == "" {
		return nil, errors.New("sqlitestore: local directory is required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.FenceCheckInterval == 0 {
		opts.FenceCheckInterval = DefaultFenceCheckInterval
	}
	compaction := opts.Compaction.withDefaults()

	s := &Store{
		logger:      opts.Logger,
		objectStore: opts.ObjectStore,
		onFenced:    opts.OnFenced,
		headKey:     headKey(opts.Prefix),
		requests:    make(chan *commitRequest, maxGroupSize),
		done:        make(chan struct{}),
		closing:     make(chan struct{}),
		window:      opts.GroupCommitWindow,
		retry:       opts.RetryInterval,
		onCommit:    opts.OnCommit,
	}
	if s.retry <= 0 {
		s.retry = defaultRetryInterval
	}
	h, etag, err := claimHead(ctx, s.objectStore, s.headKey)
	if err != nil {
		return nil, err
	}
	s.root = generationRoot(opts.Prefix, h.Generation)
	opts.Logger.Info("claimed the metadata store", "generation", h.Generation, "data", h.Data)

	// The local files are only a cache of the replica. Starting from the
	// replica every time keeps a stale local copy from being trusted.
	if err := os.RemoveAll(opts.Dir); err != nil {
		return nil, fmt.Errorf("sqlitestore: clear %s: %w", opts.Dir, err)
	}
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("sqlitestore: create %s: %w", opts.Dir, err)
	}
	dbPath := filepath.Join(opts.Dir, dbFileName)
	if h.Data != 0 {
		// From here on the writer of that directory, if it still runs,
		// adds nothing to it.
		from := generationRoot(opts.Prefix, h.Data)
		err := seal(ctx, s.objectStore, from)
		if err == nil {
			err = restore(ctx, opts, from, dbPath)
		}
		if err != nil {
			// A process that claimed the store after this one removes
			// that directory once it is the writer. Then the head is
			// no longer ours, and that is what happened.
			if info, herr := s.objectStore.Head(ctx, s.headKey); herr == nil && info.ETag != etag {
				return nil, fmt.Errorf("%w: the head was replaced (%w)", metastore.ErrFenced, err)
			}
			return nil, err
		}
	}

	// Litestream sees the restored file as a new database and starts the
	// replica in the new directory with a full snapshot.
	s.lsdb = litestream.NewDB(dbPath)
	// Only the commit loop syncs, so that it knows when a commit has
	// reached the object store.
	s.lsdb.MonitorInterval = 0
	replica := litestream.NewReplicaWithClient(s.lsdb, newReplicaClient(s.objectStore, s.root, opts.Logger))
	replica.MonitorEnabled = false
	s.lsdb.Replica = replica

	levels := litestream.CompactionLevels{{Level: 0}}
	for i, interval := range compaction.Intervals {
		levels = append(levels, &litestream.CompactionLevel{Level: i + 1, Interval: interval})
	}
	s.lsstore = litestream.NewStore([]*litestream.DB{s.lsdb}, levels)
	s.lsstore.Logger = opts.Logger
	s.lsstore.L0Retention = compaction.L0Retention
	s.lsstore.L0RetentionCheckInterval = compaction.L0RetentionCheckInterval
	s.lsstore.SnapshotInterval = compaction.SnapshotInterval
	s.lsstore.SnapshotRetention = compaction.SnapshotRetention
	s.lsdb.SetLogger(opts.Logger)
	s.lsdb.L0Retention = compaction.L0Retention
	if err := s.lsstore.Open(ctx); err != nil {
		return nil, fmt.Errorf("sqlitestore: open litestream: %w", err)
	}
	defer func() {
		if err != nil {
			s.closeDBs()
		}
	}()

	if s.wdb, err = openSQL(dbPath, false); err != nil {
		return nil, err
	}
	s.wdb.SetMaxOpenConns(1)
	if s.rdb, err = openSQL(dbPath, true); err != nil {
		return nil, err
	}
	if _, err := s.wdb.ExecContext(ctx, schema); err != nil {
		return nil, fmt.Errorf("sqlitestore: create schema: %w", err)
	}
	if _, err := s.wdb.ExecContext(ctx, setGeneration, h.Generation); err != nil {
		return nil, fmt.Errorf("sqlitestore: record writer generation: %w", err)
	}
	if err := s.replicate(ctx); err != nil {
		return nil, err
	}
	if _, s.headETag, err = publishHead(ctx, s.objectStore, s.headKey, h, etag); err != nil {
		return nil, err
	}

	bg, cancel := context.WithCancel(context.Background())
	s.background = cancel
	s.wg.Go(func() {
		// The directories of earlier generations are garbage now. A
		// failure only leaves them for the next writer to remove.
		if err := removeOtherGenerations(bg, s.objectStore, opts.Prefix, h.Generation); err != nil && bg.Err() == nil {
			s.logger.Warn("failed to remove old replica generations", "error", err)
		}
	})
	if opts.FenceCheckInterval > 0 {
		s.wg.Go(func() { s.watchHead(bg, opts.FenceCheckInterval) })
	}
	go s.commitLoop()
	return s, nil
}

// restore downloads the database from the replica directory of an earlier
// generation.
func restore(ctx context.Context, opts Options, root, dbPath string) error {
	src := litestream.NewDB(dbPath)
	src.Logger = opts.Logger
	src.Replica = litestream.NewReplicaWithClient(src, newReplicaClient(opts.ObjectStore, root, opts.Logger))
	if err := src.EnsureExists(ctx); err != nil {
		return fmt.Errorf("sqlitestore: restore from %s: %w", root, err)
	}
	// EnsureExists treats an empty replica as a new database. The head
	// says there is one, so its absence means lost data.
	if _, err := os.Stat(dbPath); err != nil {
		return fmt.Errorf("sqlitestore: restore from %s: the replica holds no database: %w", root, err)
	}
	// Drop what the restore left behind, so that Litestream starts the
	// new replica from scratch.
	if err := os.RemoveAll(src.MetaPath()); err != nil {
		return fmt.Errorf("sqlitestore: clear %s: %w", src.MetaPath(), err)
	}
	return nil
}

const schema = `
CREATE TABLE IF NOT EXISTS kv (key BLOB PRIMARY KEY, value BLOB NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS writer (id INTEGER PRIMARY KEY CHECK (id = 1), generation INTEGER NOT NULL);
`

const setGeneration = `
INSERT INTO writer (id, generation) VALUES (1, ?1)
ON CONFLICT (id) DO UPDATE SET generation = ?1
`

func openSQL(dbPath string, readOnly bool) (*sql.DB, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(wal)")
	if readOnly {
		q.Add("_pragma", "query_only(1)")
	} else {
		q.Set("_txlock", "immediate")
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("sqlitestore: open %s: %w", dbPath, err)
	}
	return db, nil
}

// replicate ships the local commits to the object store.
func (s *Store) replicate(ctx context.Context) error {
	err := s.lsdb.SyncAndWait(ctx)
	if errors.Is(err, objstore.ErrPreconditionFailed) {
		// Something else wrote into the directory of this generation.
		s.markFenced()
		return fmt.Errorf("%w: %w", metastore.ErrFenced, err)
	}
	if err != nil {
		return fmt.Errorf("sqlitestore: sync: %w", err)
	}
	return nil
}

// sync replicates the local commits and returns after they have reached the
// object store and are known to be seen by a writer that takes over.
//
// A process that takes over seals the directory before it restores, so a
// level 0 file that was created was created before that. If all that was
// uploaded are such files, nothing more is needed.
//
// Otherwise (a snapshot stood in for the files, or nothing was uploaded
// because an earlier attempt had done it) the head tells: a writer that takes
// over replaces the head before it restores, so if the head is still ours
// after the upload, the upload was complete before the new writer started to
// read the replica. The look has to come after the upload for that.
func (s *Store) sync(ctx context.Context) error {
	var u uploads
	if err := s.replicate(withUploads(ctx, &u)); err != nil {
		return err
	}
	if u.created.Load() > 0 && u.other.Load() == 0 {
		return nil
	}
	return s.checkHead(ctx)
}

// markFenced records that another writer has taken over, and tells the
// owner of the store the first time.
func (s *Store) markFenced() {
	if s.fenced.CompareAndSwap(false, true) && s.onFenced != nil {
		// The owner may close the store in response, which waits for
		// the goroutine this runs on.
		go s.onFenced()
	}
}

// checkHead reports ErrFenced when another writer has replaced the head.
func (s *Store) checkHead(ctx context.Context) error {
	info, err := s.objectStore.Head(ctx, s.headKey)
	if err != nil {
		return fmt.Errorf("sqlitestore: check head: %w", err)
	}
	if info.ETag != s.headETag {
		s.markFenced()
		return fmt.Errorf("%w: the head was replaced", metastore.ErrFenced)
	}
	return nil
}

// watchHead lets a writer that commits nothing notice that it was fenced.
func (s *Store) watchHead(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if err := s.checkHead(ctx); errors.Is(err, metastore.ErrFenced) {
			s.logger.Error("fenced by another writer")
			return
		}
	}
}

// begin takes the shared lock for one operation.
func (s *Store) begin(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.RLock()
	switch {
	case s.closed:
		s.mu.RUnlock()
		return metastore.ErrClosed
	case s.fenced.Load():
		s.mu.RUnlock()
		return metastore.ErrFenced
	}
	return nil
}

func (s *Store) Get(ctx context.Context, key []byte) ([]byte, error) {
	if err := s.begin(ctx); err != nil {
		return nil, err
	}
	defer s.mu.RUnlock()
	return get(ctx, s.rdb, key)
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func get(ctx context.Context, q queryer, key []byte) ([]byte, error) {
	var value []byte
	err := q.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sqlitestore: get: %w", err)
	}
	if value == nil {
		value = []byte{}
	}
	return value, nil
}

func (s *Store) MultiGet(ctx context.Context, keys [][]byte) ([][]byte, error) {
	if err := s.begin(ctx); err != nil {
		return nil, err
	}
	defer s.mu.RUnlock()
	return multiGet(ctx, s.rdb, keys)
}

func multiGet(ctx context.Context, db *sql.DB, keys [][]byte) ([][]byte, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	// One read transaction gives all keys the same view.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("sqlitestore: begin read: %w", err)
	}
	defer tx.Rollback()
	values := make([][]byte, len(keys))
	for i, key := range keys {
		if values[i], err = get(ctx, tx, key); err != nil {
			return nil, err
		}
	}
	return values, nil
}

func (s *Store) Scan(ctx context.Context, prefix, start []byte, limit int) ([]metastore.KV, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("sqlitestore: scan limit must be positive: %d", limit)
	}
	if err := s.begin(ctx); err != nil {
		return nil, err
	}
	defer s.mu.RUnlock()
	return scan(ctx, s.rdb, prefix, start, limit)
}

func scan(ctx context.Context, db *sql.DB, prefix, start []byte, limit int) ([]metastore.KV, error) {
	lo := prefix
	if bytes.Compare(start, prefix) > 0 {
		lo = start
	}
	// BLOB keys compare bytewise (memcmp), which is the order the
	// interface promises.
	query := `SELECT key, value FROM kv WHERE 1`
	var args []any
	if len(lo) > 0 {
		query += ` AND key >= ?`
		args = append(args, lo)
	}
	if hi := metastore.PrefixEnd(prefix); hi != nil {
		query += ` AND key < ?`
		args = append(args, hi)
	}
	query += ` ORDER BY key LIMIT ?`
	args = append(args, limit)

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlitestore: scan: %w", err)
	}
	defer rows.Close()
	var kvs []metastore.KV
	for rows.Next() {
		var kv metastore.KV
		if err := rows.Scan(&kv.Key, &kv.Value); err != nil {
			return nil, fmt.Errorf("sqlitestore: scan: %w", err)
		}
		if kv.Value == nil {
			kv.Value = []byte{}
		}
		kvs = append(kvs, kv)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlitestore: scan: %w", err)
	}
	return kvs, nil
}

// Commit hands the batch to the commit loop and waits for its sync.
func (s *Store) Commit(ctx context.Context, batch *metastore.Batch) error {
	if err := s.begin(ctx); err != nil {
		return err
	}
	defer s.mu.RUnlock()
	if batch.Len() == 0 {
		return nil
	}
	req := &commitRequest{batch: batch, err: make(chan error, 1)}
	select {
	case s.requests <- req:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-req.err:
		return err
	case <-ctx.Done():
		// The batch is already queued and may still be applied.
		return ctx.Err()
	}
}

// commitLoop is the only goroutine that writes to SQLite and syncs. The
// requests that arrive while one sync is running form the next group, and
// Litestream ships each group as one LTX file.
func (s *Store) commitLoop() {
	defer close(s.done)
	for req := range s.requests {
		group := []*commitRequest{req}
		if s.window > 0 {
			group = s.collect(group)
		}
	drain:
		for len(group) < maxGroupSize {
			select {
			case next, ok := <-s.requests:
				if !ok {
					break drain
				}
				group = append(group, next)
			default:
				break drain
			}
		}
		err := s.commitGroup(group)
		for _, r := range group {
			r.err <- err
		}
	}
}

// collect adds to the group the requests that arrive within the window.
func (s *Store) collect(group []*commitRequest) []*commitRequest {
	timer := time.NewTimer(s.window)
	defer timer.Stop()
	for len(group) < maxGroupSize {
		select {
		case next, ok := <-s.requests:
			if !ok {
				return group
			}
			group = append(group, next)
		case <-timer.C:
			return group
		case <-s.closing:
			return group
		}
	}
	return group
}

// Stats describes the commits of a store.
type Stats struct {
	// Commits counts the groups of batches that reached the object
	// store, and Batches the batches in them.
	Commits, Batches uint64
	// SyncRetries counts the uploads that failed and were tried again.
	SyncRetries uint64
	// PendingSince is when the commit in progress began, or zero when
	// none is. A commit that has been pending for long means that the
	// object store cannot be reached, and that everything that changes
	// the file system waits.
	PendingSince time.Time
}

// Stats returns the counts of the store.
func (s *Store) Stats() Stats {
	st := Stats{
		Commits:     s.commits.Load(),
		Batches:     s.batches.Load(),
		SyncRetries: s.syncRetries.Load(),
	}
	if ns := s.pendingSince.Load(); ns != 0 {
		st.PendingSince = time.Unix(0, ns)
	}
	return st
}

func (s *Store) commitGroup(group []*commitRequest) (err error) {
	start := time.Now()
	s.pendingSince.Store(start.UnixNano())
	defer func() {
		s.pendingSince.Store(0)
		if err == nil {
			s.commits.Add(1)
			s.batches.Add(uint64(len(group)))
			if s.onCommit != nil {
				s.onCommit(len(group), time.Since(start))
			}
		}
	}()
	if s.fenced.Load() {
		return metastore.ErrFenced
	}
	// The group outlives the context of any single request.
	ctx := context.Background()
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlitestore: begin: %w", err)
	}
	defer tx.Rollback()
	for _, req := range group {
		for _, op := range req.batch.Ops() {
			if op.Delete {
				_, err = tx.ExecContext(ctx, `DELETE FROM kv WHERE key = ?`, op.Key)
			} else {
				_, err = tx.ExecContext(ctx, `INSERT INTO kv (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, op.Key, op.Value)
			}
			if err != nil {
				return fmt.Errorf("sqlitestore: apply batch: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlitestore: commit: %w", err)
	}
	return s.syncUntilDone(ctx)
}

const (
	defaultRetryInterval = 100 * time.Millisecond
	maxRetryInterval     = 5 * time.Second
)

// syncUntilDone syncs, and tries again for as long as the object store
// fails. From here on the group is committed locally, where readers see it,
// so reporting a failure would let callers go on with a state that a crash
// can still take back. The callers wait instead, and with them whatever
// they keep locked. Only being fenced or closed ends the wait.
func (s *Store) syncUntilDone(ctx context.Context) error {
	wait := s.retry
	for {
		err := s.sync(ctx)
		if err == nil || errors.Is(err, metastore.ErrFenced) {
			return err
		}
		s.syncRetries.Add(1)
		s.logger.Warn("failed to persist a commit, retrying", "error", err, "wait", wait)
		select {
		case <-s.closing:
			return fmt.Errorf("%w before the commit was persisted: %w", metastore.ErrClosed, err)
		case <-time.After(wait):
		}
		wait = min(2*wait, maxRetryInterval)
	}
}

func (s *Store) Close(ctx context.Context) error {
	s.closeOnce.Do(func() { close(s.closing) })
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	close(s.requests)
	<-s.done
	return s.closeDBs()
}

func (s *Store) closeDBs() error {
	if s.background != nil {
		s.background()
		s.wg.Wait()
	}
	var errs []error
	if s.rdb != nil {
		errs = append(errs, s.rdb.Close())
	}
	if s.wdb != nil {
		errs = append(errs, s.wdb.Close())
	}
	// Every commit has already been synced. Litestream syncs once more on
	// close, which must not hold up the shutdown.
	s.lsdb.ShutdownSyncTimeout = 0
	if err := s.lsstore.Close(context.Background()); err != nil && !s.fenced.Load() {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
