package sqlitestore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/fujiwara/nfs4s3/metastore"
)

// Snapshot is a read-only copy of the store as it was when the snapshot was
// opened. It implements metastore.Store; Commit fails with ErrReadOnly.
type Snapshot struct {
	db *sql.DB
}

var _ metastore.Store = (*Snapshot)(nil)

// ErrEmpty is returned by OpenSnapshot when the store holds no data yet.
var ErrEmpty = errors.New("sqlitestore: the store is empty")

// OpenSnapshot restores what the store held last into the local directory
// and opens it for reading. Unlike Open, it does not become the writer, so
// a server that has the store open keeps running. Of the options it uses
// ObjectStore, Prefix, Dir and Logger.
//
// The snapshot holds every commit that was acknowledged before the call.
// If the writer changes while the snapshot is being restored, the restore
// can fail; try again then.
func OpenSnapshot(ctx context.Context, opts Options) (_ *Snapshot, err error) {
	if opts.ObjectStore == nil {
		return nil, errors.New("sqlitestore: object store is required")
	}
	if opts.Dir == "" {
		return nil, errors.New("sqlitestore: local directory is required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	h, _, found, err := readHead(ctx, opts.ObjectStore, headKey(opts.Prefix))
	if err != nil {
		return nil, err
	}
	if !found || h.Data == 0 {
		return nil, ErrEmpty
	}
	if err := os.RemoveAll(opts.Dir); err != nil {
		return nil, fmt.Errorf("sqlitestore: clear %s: %w", opts.Dir, err)
	}
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("sqlitestore: create %s: %w", opts.Dir, err)
	}
	dbPath := filepath.Join(opts.Dir, dbFileName)
	if err := restore(ctx, opts.Logger, headClient(opts.ObjectStore, opts.Prefix, h, opts.Logger), dbPath); err != nil {
		return nil, err
	}
	db, err := openSQL(dbPath, true, replicated)
	if err != nil {
		return nil, err
	}
	return &Snapshot{db: db}, nil
}

func (s *Snapshot) Get(ctx context.Context, key []byte) ([]byte, error) {
	return get(ctx, s.db, key)
}

func (s *Snapshot) MultiGet(ctx context.Context, keys [][]byte) ([][]byte, error) {
	return multiGet(ctx, s.db, keys)
}

func (s *Snapshot) Scan(ctx context.Context, prefix, start []byte, limit int) ([]metastore.KV, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("sqlitestore: scan limit must be positive: %d", limit)
	}
	return scan(ctx, s.db, prefix, start, limit)
}

func (s *Snapshot) Commit(ctx context.Context, batch *metastore.Batch) error {
	return metastore.ErrReadOnly
}

func (s *Snapshot) Close(ctx context.Context) error {
	return s.db.Close()
}
