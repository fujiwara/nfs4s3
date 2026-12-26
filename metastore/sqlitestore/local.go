package sqlitestore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/fujiwara/nfs4s3/metastore"
)

// Local is a store in a file of a local directory and nowhere else. It is
// not the store of a file system: nothing of it is in the object store,
// what it holds is gone with the directory, and opening it ends no writer.
// It is for what can be made again, such as the view of a snapshot.
//
// It implements metastore.Store. A commit that returned is there after the
// process ends; after the machine fails, the latest ones may be missing.
type Local struct {
	lock *os.File
	wdb  *sql.DB
	rdb  *sql.DB

	// mu is held for reading by every call, and for writing to close.
	mu     sync.RWMutex
	closed bool
}

var _ metastore.Store = (*Local)(nil)

// ErrInUse is returned by OpenLocal for a directory that a store which is
// still open has.
var ErrInUse = errors.New("sqlitestore: the directory is in use")

// OpenLocal opens the store in the directory, which it creates, with what
// the store held when it was closed.
func OpenLocal(ctx context.Context, dir string) (_ *Local, err error) {
	if dir == "" {
		return nil, errors.New("sqlitestore: local directory is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("sqlitestore: create %s: %w", dir, err)
	}
	// Two processes on one file would each take what the other writes
	// for its own.
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("sqlitestore: %w", err)
	}
	s := &Local{lock: lock}
	defer func() {
		if err != nil {
			_ = s.closeFiles()
		}
	}()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: %s", ErrInUse, dir)
		}
		return nil, fmt.Errorf("sqlitestore: lock %s: %w", dir, err)
	}
	dbPath := filepath.Join(dir, dbFileName)
	// The file is all there is: it has to be whole after a failure of
	// the machine.
	if s.wdb, err = openSQL(dbPath, false, "normal"); err != nil {
		return nil, err
	}
	s.wdb.SetMaxOpenConns(1)
	if _, err := s.wdb.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS kv (key BLOB PRIMARY KEY, value BLOB NOT NULL) WITHOUT ROWID`); err != nil {
		return nil, fmt.Errorf("sqlitestore: create the table in %s: %w", dbPath, err)
	}
	if s.rdb, err = openSQL(dbPath, true, "normal"); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Local) begin() error {
	s.mu.RLock()
	if s.closed {
		s.mu.RUnlock()
		return metastore.ErrClosed
	}
	return nil
}

func (s *Local) Get(ctx context.Context, key []byte) ([]byte, error) {
	if err := s.begin(); err != nil {
		return nil, err
	}
	defer s.mu.RUnlock()
	return get(ctx, s.rdb, key)
}

func (s *Local) MultiGet(ctx context.Context, keys [][]byte) ([][]byte, error) {
	if err := s.begin(); err != nil {
		return nil, err
	}
	defer s.mu.RUnlock()
	return multiGet(ctx, s.rdb, keys)
}

func (s *Local) Scan(ctx context.Context, prefix, start []byte, limit int) ([]metastore.KV, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("sqlitestore: scan limit must be positive: %d", limit)
	}
	if err := s.begin(); err != nil {
		return nil, err
	}
	defer s.mu.RUnlock()
	return scan(ctx, s.rdb, prefix, start, limit)
}

func (s *Local) Commit(ctx context.Context, batch *metastore.Batch) error {
	if err := s.begin(); err != nil {
		return err
	}
	defer s.mu.RUnlock()
	if batch.Len() == 0 {
		return nil
	}
	// A commit that began is carried out, as that of the other stores.
	ctx = context.WithoutCancel(ctx)
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlitestore: begin: %w", err)
	}
	defer tx.Rollback()
	if err := applyBatch(ctx, tx, batch); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlitestore: commit: %w", err)
	}
	return nil
}

// applyBatch carries out a batch in a transaction.
func applyBatch(ctx context.Context, tx *sql.Tx, batch *metastore.Batch) error {
	for _, op := range batch.Ops() {
		var err error
		value := op.Value
		if op.Add {
			// The transaction is the only writer: what it reads is
			// what the batches before it left.
			var old []byte
			if old, err = get(ctx, tx, op.Key); err == nil {
				if value, err = metastore.AddCounter(old, op.Delta); err != nil {
					return fmt.Errorf("sqlitestore: add to %q: %w", op.Key, err)
				}
			}
		}
		switch {
		case err != nil:
		case op.Delete:
			_, err = tx.ExecContext(ctx, `DELETE FROM kv WHERE key = ?`, op.Key)
		default:
			_, err = tx.ExecContext(ctx, `INSERT INTO kv (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, op.Key, value)
		}
		if err != nil {
			return fmt.Errorf("sqlitestore: apply batch: %w", err)
		}
	}
	return nil
}

// Close closes the store. What it holds stays in the directory.
func (s *Local) Close(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.closeFiles()
}

func (s *Local) closeFiles() error {
	var errs []error
	for _, db := range []*sql.DB{s.rdb, s.wdb} {
		if db != nil {
			errs = append(errs, db.Close())
		}
	}
	// Closing the file gives the lock back.
	return errors.Join(append(errs, s.lock.Close())...)
}
