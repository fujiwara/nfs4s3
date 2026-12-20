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
	"slices"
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

	// maxPipeline bounds Options.Pipeline.
	maxPipeline = 64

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

	// Pipeline is how many commits may be on their way to the object
	// store at a time. With one, a commit is uploaded after the one
	// before it has arrived; with more, their uploads overlap, and a
	// commit is acknowledged when it and all before it have arrived.
	// Default 1.
	Pipeline int

	// LazyInterval is how long a batch given to CommitLazy may wait for
	// its upload. Zero makes CommitLazy the same as Commit.
	LazyInterval time.Duration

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
	// settling are the groups that are committed locally and wait for the
	// object store, in the order of their commits.
	settling chan *group
	done     chan struct{}
	window   time.Duration
	retry    time.Duration
	lazy     time.Duration

	onCommit func(batches int, d time.Duration)
	// What Stats reports.
	commits, batches, syncRetries atomic.Uint64
	// pending are the groups that wait for the object store, in the
	// order in which they were taken up. Stats reports the first. Two
	// loops add and remove them, and one variable that both set did not
	// hold what tla/Pending.tla asks for.
	pendingMu sync.Mutex
	pending   []*group

	// closing is closed when Close begins. It ends the wait of commits
	// that cannot reach the object store.
	closing   chan struct{}
	closeOnce sync.Once

	// background stops the fence check and the cleanup of old generations.
	background context.CancelFunc
	wg         sync.WaitGroup
}

// commitRequest is a batch to commit. One without a batch only waits for
// what was committed before it.
type commitRequest struct {
	batch *metastore.Batch
	// lazy requests are answered when the batch is committed locally.
	lazy bool
	err  chan error
}

// group is the requests that share one sync.
type group struct {
	// requests are the ones that wait for the object store.
	requests []*commitRequest
	// batches counts the batches that the sync of the group persists.
	batches int
	// start is when the group began to wait for the object store.
	start   time.Time
	uploads uploads
	// idle groups found nothing to sync: they wait for the groups
	// before them only.
	idle bool
}

var _ metastore.Lazy = (*Store)(nil)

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
func Open(ctx context.Context, opts Options) (*Store, error) {
	return open(ctx, opts, nil)
}

// open is Open, or Follower.Promote when a follower is given.
func open(ctx context.Context, opts Options, follower *Follower) (_ *Store, err error) {
	if follower != nil {
		// Whatever comes of it, the copy is no longer followed.
		defer follower.Close()
	}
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
		settling:    make(chan *group, maxPipeline),
		done:        make(chan struct{}),
		closing:     make(chan struct{}),
		window:      opts.GroupCommitWindow,
		retry:       opts.RetryInterval,
		lazy:        opts.LazyInterval,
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
	// replica every time keeps a stale local copy from being trusted. A
	// follower has a copy that it applied the replica to itself; it is of
	// use only if it is of the directory that the head points to.
	warm := follower != nil && follower.take(h.Data)
	if !warm {
		if err := clearDir(opts.Dir); err != nil {
			return nil, err
		}
	}
	dbPath := filepath.Join(opts.Dir, dbFileName)
	if h.Data != 0 {
		// From here on the writer of that directory, if it still runs,
		// adds nothing to it.
		from := generationRoot(opts.Prefix, h.Data)
		err := seal(ctx, s.objectStore, from)
		if err == nil && warm {
			start := time.Now()
			cerr := follower.catchUp(ctx)
			switch {
			case cerr == nil:
				opts.Logger.Info("caught up with the metadata", "seconds", time.Since(start).Seconds())
			case ctx.Err() != nil:
				err = cerr
			default:
				// The copy cannot be trusted: restore.
				opts.Logger.Warn("failed to catch up with the metadata, restoring", "error", cerr)
				warm = false
				err = clearDir(opts.Dir)
			}
		}
		if err == nil && !warm {
			start := time.Now()
			if err = restore(ctx, opts, from, dbPath); err == nil {
				// The time of a start grows with this.
				var size int64
				if info, serr := os.Stat(dbPath); serr == nil {
					size = info.Size()
				}
				opts.Logger.Info("restored the metadata", "bytes", size, "seconds", time.Since(start).Seconds())
			}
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
	client := newReplicaClient(s.objectStore, s.root, opts.Logger)
	client.spill = opts.Dir
	replica := litestream.NewReplicaWithClient(s.lsdb, client)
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
	if opts.Pipeline > 1 {
		client.startPipeline(min(opts.Pipeline, maxPipeline), s.retry, s.closing)
	}
	go s.commitLoop()
	go s.settleLoop()
	return s, nil
}

// restore downloads the database from the replica directory of an earlier
// generation.
func restore(ctx context.Context, opts Options, root, dbPath string) error {
	src := litestream.NewDB(dbPath)
	src.Logger = opts.Logger
	client := newReplicaClient(opts.ObjectStore, root, opts.Logger)
	client.spill = filepath.Dir(dbPath)
	src.Replica = litestream.NewReplicaWithClient(src, client)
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
	// The local files are a cache of the replica, which every start
	// throws away: nothing reads them after a crash. So a commit need
	// not reach the disk, only Litestream, which reads the files.
	q.Add("_pragma", "synchronous(off)")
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

// sync replicates the local commits. It returns before the level 0 files
// that it created are in the object store, when the store has a pipeline;
// what it wrote, and what is still on its way, is in u.
func (s *Store) sync(ctx context.Context, u *uploads) error {
	return s.replicate(withUploads(ctx, u))
}

// settle waits until what a sync wrote is known to be seen by a writer that
// takes over.
//
// A process that takes over seals the directory before it restores, so a
// level 0 file that was created was created before that. If all that was
// uploaded are such files, they only have to arrive.
//
// Otherwise (a snapshot stood in for the files, or nothing was uploaded
// because an earlier attempt had done it) the head tells: a writer that takes
// over replaces the head before it restores, so if the head is still ours
// after the upload, the upload was complete before the new writer started to
// read the replica. The look has to come after the upload for that.
func (s *Store) settle(u *uploads) error {
	for _, up := range u.pending {
		<-up.done
		if errors.Is(up.err, objstore.ErrPreconditionFailed) {
			// Something else is in the place of the file: a seal.
			s.markFenced()
			return fmt.Errorf("%w: %w", metastore.ErrFenced, up.err)
		}
		if up.err != nil {
			return up.err
		}
	}
	if u.created > 0 && u.other == 0 {
		return nil
	}
	wait := s.retry
	for {
		err := s.checkHead(context.Background())
		if err == nil || errors.Is(err, metastore.ErrFenced) {
			return err
		}
		s.syncRetries.Add(1)
		s.logger.Warn("failed to look at the head, retrying", "error", err, "wait", wait)
		select {
		case <-s.closing:
			return fmt.Errorf("%w before the commit was persisted: %w", metastore.ErrClosed, err)
		case <-time.After(wait):
		}
		wait = min(2*wait, maxRetryInterval)
	}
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
	if batch.Len() == 0 {
		return s.request(ctx, nil)
	}
	return s.request(ctx, &commitRequest{batch: batch})
}

// CommitLazy hands the batch to the commit loop and waits until it is
// committed locally.
func (s *Store) CommitLazy(ctx context.Context, batch *metastore.Batch) error {
	if batch.Len() == 0 {
		return s.request(ctx, nil)
	}
	return s.request(ctx, &commitRequest{batch: batch, lazy: s.lazy > 0})
}

// Sync waits until what is committed locally is in the object store.
func (s *Store) Sync(ctx context.Context) error {
	// Also without lazy commits: a batch is applied, and visible to
	// readers, before its upload has arrived. The request goes through
	// the loops behind every group that was taken up before it.
	return s.request(ctx, &commitRequest{})
}

// request hands a request to the commit loop and waits for its answer. A nil
// request only checks that the store can be used.
func (s *Store) request(ctx context.Context, req *commitRequest) error {
	if err := s.begin(ctx); err != nil {
		return err
	}
	defer s.mu.RUnlock()
	if req == nil {
		return nil
	}
	req.err = make(chan error, 1)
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

// commitLoop is the only goroutine that writes to SQLite, and it decides
// when a sync begins. One sync runs at a time, on a goroutine of its own:
// the loop goes on applying the requests that arrive meanwhile, and answers
// the lazy ones, so that an upload holds up nobody who does not wait for it.
//
// The requests that wait for the object store form the next group. Its sync
// begins when the one under way has returned, and Litestream ships what was
// applied until then as one LTX file. A request is never answered with the
// sync that was under way when it was applied: that sync may have read the
// database before. See tla/Lazy.tla.
//
// A group is not answered here: it goes to settleLoop. With a pipeline its
// sync returns when the upload has only begun, so the uploads of several
// groups overlap.
//
// A group that nobody waits for is not synced: its batches go with the next
// sync, which a request that waits for the object store brings, or the time
// that lazy batches may wait.
func (s *Store) commitLoop() {
	defer close(s.settling)
	var (
		// next is the group that the next sync is for: its requests
		// wait for the object store, and its batches are all that were
		// applied since the last sync began.
		next = &group{}
		// due is when the batches of next are synced at the latest, and
		// expired that this time has come.
		timer   *time.Timer
		due     <-chan time.Time
		expired bool
		// syncing is the group whose sync is under way.
		syncing *group
		synced  = make(chan error, 1)
		// failed is why an upload was given up. Its batches are
		// applied and not in S3, and neither is anything after
		// them: no later request is answered as done. See
		// tla/Lazy.tla.
		failed error
		open   = true
	)
	for {
		if syncing == nil && failed == nil && (len(next.requests) > 0 || expired || !open && next.batches > 0) {
			g := next
			next = &group{}
			expired = false
			if due != nil {
				timer.Stop()
				due = nil
			}
			s.notePending(g)
			if g.batches == 0 {
				// Nothing was applied since the last sync began,
				// and that sync has returned.
				g.idle = true
				s.settling <- g
				continue
			}
			syncing = g
			go func() { synced <- s.syncUntilDone(context.Background(), &g.uploads) }()
		}
		if !open && syncing == nil {
			return
		}
		requests := s.requests
		if !open {
			requests = nil
		}
		select {
		case req, ok := <-requests:
			if !ok {
				open = false
				break
			}
			var taken []*commitRequest
			taken, open = s.gather(req)
			if failed != nil {
				for _, r := range taken {
					r.err <- failed
				}
				break
			}
			var waiting, lazy []*commitRequest
			batches := 0
			for _, r := range taken {
				if r.batch != nil {
					batches++
				}
				if r.lazy {
					lazy = append(lazy, r)
				} else {
					waiting = append(waiting, r)
				}
			}
			err := s.apply(taken)
			for _, r := range lazy {
				r.err <- err
			}
			if err != nil {
				for _, r := range waiting {
					r.err <- err
				}
				break
			}
			if len(waiting) > 0 {
				s.notePending(next)
			}
			next.requests = append(next.requests, waiting...)
			next.batches += batches
			if next.batches > 0 && due == nil && !expired {
				timer = time.NewTimer(s.lazy)
				due = timer.C
			}
		case <-due:
			due = nil
			expired = true
		case err := <-synced:
			g := syncing
			syncing = nil
			if err != nil {
				// What next holds was applied behind it.
				failed = err
				s.answer(g, err)
				s.answer(next, err)
				next = &group{}
				break
			}
			s.settling <- g
		}
	}
}

// gather returns the requests that one transaction applies: the first, and
// those that have arrived by now, or within the window. It reports false
// when no more requests come.
func (s *Store) gather(first *commitRequest) (_ []*commitRequest, open bool) {
	requests := []*commitRequest{first}
	if s.window > 0 && !first.lazy {
		requests = s.collect(requests)
	}
	for len(requests) < maxGroupSize {
		select {
		case next, ok := <-s.requests:
			if !ok {
				return requests, false
			}
			requests = append(requests, next)
		default:
			return requests, true
		}
	}
	return requests, true
}

// settleLoop answers the groups in the order of their commits, each when it
// and with it all before it have reached the object store.
func (s *Store) settleLoop() {
	defer close(s.done)
	// A group that failed leaves a gap in the replica, behind which
	// nothing can be read: no later group is acknowledged.
	var failed error
	for g := range s.settling {
		err := failed
		if err == nil && !g.idle {
			err = s.settle(&g.uploads)
			failed = err
		}
		if err == nil && !g.idle {
			s.commits.Add(1)
			s.batches.Add(uint64(g.batches))
			if s.onCommit != nil {
				s.onCommit(g.batches, time.Since(g.start))
			}
		}
		s.answer(g, err)
	}
}

func (s *Store) answer(g *group, err error) {
	// Before the callers go on: one that looks at the statistics right
	// after its commit must not see that commit as pending.
	s.endPending(g)
	for _, r := range g.requests {
		r.err <- err
	}
}

// notePending records that a group waits for the object store, from now on.
// Noting a group again changes nothing.
func (s *Store) notePending(g *group) {
	if !g.start.IsZero() {
		return
	}
	g.start = time.Now()
	s.pendingMu.Lock()
	s.pending = append(s.pending, g)
	s.pendingMu.Unlock()
}

// endPending records that the wait of a group is over. A group that was
// never noted is left out.
func (s *Store) endPending(g *group) {
	s.pendingMu.Lock()
	if i := slices.Index(s.pending, g); i >= 0 {
		s.pending = slices.Delete(s.pending, i, i+1)
	}
	s.pendingMu.Unlock()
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
	s.pendingMu.Lock()
	if len(s.pending) > 0 {
		st.PendingSince = s.pending[0].start
	}
	s.pendingMu.Unlock()
	return st
}

// apply commits the batches of the requests locally, in one transaction.
func (s *Store) apply(requests []*commitRequest) error {
	if s.fenced.Load() {
		return metastore.ErrFenced
	}
	if !slices.ContainsFunc(requests, func(r *commitRequest) bool { return r.batch != nil }) {
		return nil
	}
	// The group outlives the context of any single request.
	ctx := context.Background()
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlitestore: begin: %w", err)
	}
	defer tx.Rollback()
	for _, req := range requests {
		if req.batch == nil {
			continue
		}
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
	return nil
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
func (s *Store) syncUntilDone(ctx context.Context, u *uploads) error {
	wait := s.retry
	for {
		err := s.sync(ctx, u)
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
