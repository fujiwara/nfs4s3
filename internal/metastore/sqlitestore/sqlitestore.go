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

	"github.com/benbjohnson/litestream"
	_ "modernc.org/sqlite" // the driver Litestream itself uses

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
)

const (
	dbFileName = "meta.db"

	// maxGroupSize bounds the batches that share one sync.
	maxGroupSize = 1024

	// openAttempts bounds how often Open restores again after it lost the
	// race for the next transaction ID to another writer.
	openAttempts = 5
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

	// Logger receives the logs of the store and of Litestream. Nil
	// discards them.
	Logger *slog.Logger
}

// Store is a metastore.Store backed by SQLite and Litestream.
type Store struct {
	logger *slog.Logger
	lsdb   *litestream.DB
	wdb    *sql.DB // the single write connection
	rdb    *sql.DB // read connections

	// mu is held shared by every operation and exclusively by Close, so
	// that Close waits for the commits in progress.
	mu     sync.RWMutex
	closed bool

	fenced atomic.Bool

	requests chan *commitRequest
	done     chan struct{}
}

type commitRequest struct {
	batch *metastore.Batch
	err   chan error
}

var _ metastore.Store = (*Store)(nil)

// Open restores the database from the object store and becomes its only
// writer by committing a new writer generation, which fences the previous
// writer.
func Open(ctx context.Context, opts Options) (*Store, error) {
	if opts.ObjectStore == nil {
		return nil, errors.New("sqlitestore: object store is required")
	}
	if opts.Dir == "" {
		return nil, errors.New("sqlitestore: local directory is required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	var err error
	for range openAttempts {
		var s *Store
		s, err = open(ctx, opts)
		if err == nil {
			return s, nil
		}
		if !errors.Is(err, metastore.ErrFenced) {
			return nil, err
		}
		// Another writer took the next transaction ID first. Restore
		// what it wrote and try again.
		opts.Logger.Warn("lost the race to open the metadata store, retrying", "error", err)
	}
	return nil, fmt.Errorf("sqlitestore: open %s: %w", opts.Prefix, err)
}

func open(ctx context.Context, opts Options) (_ *Store, err error) {
	// The local files are only a cache of the replica. Starting from the
	// replica every time keeps a stale local copy from being trusted.
	if err := os.RemoveAll(opts.Dir); err != nil {
		return nil, fmt.Errorf("sqlitestore: clear %s: %w", opts.Dir, err)
	}
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("sqlitestore: create %s: %w", opts.Dir, err)
	}
	dbPath := filepath.Join(opts.Dir, dbFileName)

	lsdb := litestream.NewDB(dbPath)
	lsdb.Logger = opts.Logger
	// Only the commit loop syncs, so that it knows when a commit has
	// reached the object store.
	lsdb.MonitorInterval = 0
	client := newReplicaClient(opts.ObjectStore, opts.Prefix, opts.Logger)
	replica := litestream.NewReplicaWithClient(lsdb, client)
	replica.MonitorEnabled = false
	lsdb.Replica = replica

	if err := lsdb.EnsureExists(ctx); err != nil {
		return nil, fmt.Errorf("sqlitestore: restore: %w", err)
	}
	if err := lsdb.Open(); err != nil {
		return nil, fmt.Errorf("sqlitestore: open litestream: %w", err)
	}
	s := &Store{
		logger:   opts.Logger,
		lsdb:     lsdb,
		requests: make(chan *commitRequest, maxGroupSize),
		done:     make(chan struct{}),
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

	// Claim the next transaction ID. Of the writers that restored the
	// same state, only one can write it.
	if _, err := s.wdb.ExecContext(ctx, bumpGeneration); err != nil {
		return nil, fmt.Errorf("sqlitestore: bump writer generation: %w", err)
	}
	if err := s.sync(ctx); err != nil {
		return nil, err
	}

	go s.commitLoop()
	return s, nil
}

const schema = `
CREATE TABLE IF NOT EXISTS kv (key BLOB PRIMARY KEY, value BLOB NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS writer (id INTEGER PRIMARY KEY CHECK (id = 1), generation INTEGER NOT NULL);
`

const bumpGeneration = `
INSERT INTO writer (id, generation) VALUES (1, 1)
ON CONFLICT (id) DO UPDATE SET generation = generation + 1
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

// sync replicates the local commits and returns after they have reached the
// object store.
func (s *Store) sync(ctx context.Context) error {
	err := s.lsdb.SyncAndWait(ctx)
	if errors.Is(err, objstore.ErrPreconditionFailed) {
		s.fenced.Store(true)
		return fmt.Errorf("%w: %w", metastore.ErrFenced, err)
	}
	if err != nil {
		return fmt.Errorf("sqlitestore: sync: %w", err)
	}
	return nil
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
	if len(keys) == 0 {
		return nil, nil
	}
	// One read transaction gives all keys the same view.
	tx, err := s.rdb.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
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

	rows, err := s.rdb.QueryContext(ctx, query, args...)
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

func (s *Store) commitGroup(group []*commitRequest) error {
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
	return s.sync(ctx)
}

func (s *Store) Close(ctx context.Context) error {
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
	var errs []error
	if s.rdb != nil {
		errs = append(errs, s.rdb.Close())
	}
	if s.wdb != nil {
		errs = append(errs, s.wdb.Close())
	}
	// Every commit has already been synced. Litestream syncs once more on
	// close, which a fenced writer can only fail, so do not let it retry.
	s.lsdb.ShutdownSyncTimeout = 0
	if err := s.lsdb.Close(context.Background()); err != nil && !s.fenced.Load() {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
