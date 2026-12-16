//go:build slatedb

// Package slatedbstore implements metastore.Store on SlateDB.
//
// It needs cgo and the slatedb_uniffi shared library, so it is only built
// with the "slatedb" build tag.
package slatedbstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	slatedb "slatedb.io/slatedb-go/uniffi"

	"github.com/fujiwara/nfs4s3/internal/metastore"
)

// multiGetConcurrency bounds the point reads MultiGet runs at once.
const multiGetConcurrency = 16

// Options configure Open.
type Options struct {
	// ObjectStore is where the database lives. The caller keeps ownership
	// and destroys it after the store is closed.
	ObjectStore *slatedb.ObjectStore

	// Path is the prefix of the database inside the object store.
	Path string

	// FlushInterval is how often SlateDB flushes its WAL to the object
	// store, which is the group commit window. Zero keeps SlateDB's
	// default.
	FlushInterval time.Duration
}

// S3Config is the location of a bucket.
type S3Config struct {
	Bucket string
	Region string

	// Endpoint overrides the endpoint URL. Set it for S3 compatible
	// servers, which are then addressed in path style.
	Endpoint string
}

// NewS3ObjectStore opens a bucket with the S3 client on the Rust side.
// Credentials come from the AWS environment variables and the default
// credential sources of the object_store crate.
func NewS3ObjectStore(cfg S3Config) (*slatedb.ObjectStore, error) {
	builder := slatedb.ObjectStoreBuilderFromEnv(slatedb.ObjectStoreTypeS3)
	defer builder.Destroy()
	config := map[string]string{"bucket": cfg.Bucket}
	if cfg.Region != "" {
		config["region"] = cfg.Region
	}
	if cfg.Endpoint != "" {
		config["endpoint"] = cfg.Endpoint
		config["virtual_hosted_style_request"] = "false"
		if strings.HasPrefix(cfg.Endpoint, "http://") {
			config["allow_http"] = "true"
		}
	}
	for key, value := range config {
		if err := builder.WithConfig(key, value); err != nil {
			return nil, fmt.Errorf("slatedbstore: object store config %s: %w", key, err)
		}
	}
	store, err := builder.Build()
	if err != nil {
		return nil, fmt.Errorf("slatedbstore: build object store: %w", err)
	}
	return store, nil
}

// Store is a metastore.Store backed by SlateDB.
type Store struct {
	// mu is held shared by every operation and exclusively by Close, so
	// that Close waits for the commits in progress.
	mu     sync.RWMutex
	db     *slatedb.Db
	closed bool

	fenced atomic.Bool
}

var _ metastore.Store = (*Store)(nil)

// Open opens the database as its only writer. SlateDB bumps the writer
// epoch here, which fences the previous writer.
func Open(ctx context.Context, opts Options) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.ObjectStore == nil {
		return nil, errors.New("slatedbstore: object store is required")
	}
	builder := slatedb.NewDbBuilder(opts.Path, opts.ObjectStore)
	defer builder.Destroy()
	if opts.FlushInterval > 0 {
		settings := slatedb.SettingsDefault()
		defer settings.Destroy()
		value := fmt.Sprintf("%q", fmt.Sprintf("%dms", opts.FlushInterval.Milliseconds()))
		if err := settings.Set("flush_interval", value); err != nil {
			return nil, fmt.Errorf("slatedbstore: set flush_interval: %w", err)
		}
		if err := builder.WithSettings(settings); err != nil {
			return nil, fmt.Errorf("slatedbstore: apply settings: %w", err)
		}
	}
	db, err := builder.Build()
	if err != nil {
		// A writer that started after this one may already have fenced it.
		return nil, fmt.Errorf("slatedbstore: open %s: %w", opts.Path, new(Store).mapError(err))
	}
	return &Store{db: db}, nil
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

// mapError turns the error SlateDB reports after losing the writer epoch
// into metastore.ErrFenced, and remembers it.
func (s *Store) mapError(err error) error {
	if err == nil {
		return nil
	}
	var closed *slatedb.ErrorClosed
	if errors.As(err, &closed) && closed.Reason == slatedb.CloseReasonFenced {
		s.fenced.Store(true)
		return fmt.Errorf("%w: %w", metastore.ErrFenced, err)
	}
	return err
}

func (s *Store) Get(ctx context.Context, key []byte) ([]byte, error) {
	if err := s.begin(ctx); err != nil {
		return nil, err
	}
	defer s.mu.RUnlock()
	return s.get(key)
}

func (s *Store) get(key []byte) ([]byte, error) {
	value, err := s.db.Get(key)
	if err != nil {
		return nil, s.mapError(err)
	}
	if value == nil {
		return nil, nil
	}
	if *value == nil {
		return []byte{}, nil
	}
	return *value, nil
}

// MultiGet runs the point reads concurrently, because the binding has no
// batched read.
func (s *Store) MultiGet(ctx context.Context, keys [][]byte) ([][]byte, error) {
	if err := s.begin(ctx); err != nil {
		return nil, err
	}
	defer s.mu.RUnlock()

	values := make([][]byte, len(keys))
	errs := make([]error, len(keys))
	sem := make(chan struct{}, multiGetConcurrency)
	var wg sync.WaitGroup
	for i, key := range keys {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			values[i], errs[i] = s.get(key)
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		if s.fenced.Load() {
			return nil, metastore.ErrFenced
		}
		return nil, err
	}
	return values, nil
}

func (s *Store) Scan(ctx context.Context, prefix, start []byte, limit int) ([]metastore.KV, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("slatedbstore: scan limit must be positive: %d", limit)
	}
	if err := s.begin(ctx); err != nil {
		return nil, err
	}
	defer s.mu.RUnlock()

	lo := prefix
	if bytes.Compare(start, prefix) > 0 {
		lo = start
	}
	hi := metastore.PrefixEnd(prefix)
	if hi != nil && bytes.Compare(lo, hi) >= 0 {
		return nil, nil
	}
	keyRange := slatedb.KeyRange{StartInclusive: true}
	if len(lo) > 0 {
		keyRange.Start = &lo
	}
	if hi != nil {
		keyRange.End = &hi
	}
	it, err := s.db.Scan(keyRange)
	if err != nil {
		return nil, s.mapError(err)
	}
	defer it.Destroy()

	kvs := make([]metastore.KV, 0, min(limit, 1024))
	for len(kvs) < limit {
		batch, err := it.NextBatch(uint32(min(limit-len(kvs), 1024)))
		if err != nil {
			return nil, s.mapError(err)
		}
		if len(batch) == 0 {
			break
		}
		for _, kv := range batch {
			value := kv.Value
			if value == nil {
				value = []byte{}
			}
			kvs = append(kvs, metastore.KV{Key: kv.Key, Value: value})
		}
	}
	return kvs, nil
}

// Commit writes the batch and waits until SlateDB has flushed it to the
// object store. SlateDB groups the writes of one flush interval.
func (s *Store) Commit(ctx context.Context, batch *metastore.Batch) error {
	if err := s.begin(ctx); err != nil {
		return err
	}
	defer s.mu.RUnlock()
	if batch.Len() == 0 {
		return nil
	}

	wb := slatedb.NewWriteBatch()
	defer wb.Destroy()
	for _, op := range batch.Ops() {
		var err error
		if op.Delete {
			err = wb.Delete(op.Key)
		} else {
			err = wb.Put(op.Key, op.Value)
		}
		if err != nil {
			return fmt.Errorf("slatedbstore: build write batch: %w", err)
		}
	}
	handle, err := s.db.Write(wb)
	if err != nil {
		return s.mapError(err)
	}
	defer handle.Destroy()
	return s.mapError(handle.AwaitDurable())
}

func (s *Store) Close(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	err := s.mapError(s.db.Shutdown())
	s.db.Destroy()
	if errors.Is(err, metastore.ErrFenced) {
		// A fenced writer has nothing left to flush.
		return nil
	}
	return err
}
