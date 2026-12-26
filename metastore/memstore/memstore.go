// Package memstore implements metastore.Store in memory, for tests.
//
// A Disk stands for what a real store keeps in S3: it outlives the writers
// opened on it, and opening a writer fences the one before. Tests can copy a
// Disk, and can make commits fail, wait, or be lost on the way back.
package memstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/fujiwara/nfs4s3/metastore"
)

// ErrLostReply, when the hook of a Disk returns an error that wraps it,
// makes the commit take effect and fail all the same, like a commit whose
// acknowledgement never arrived.
var ErrLostReply = errors.New("memstore: reply lost")

// Disk is the persistent state of a store.
type Disk struct {
	mu         sync.Mutex
	data       map[string][]byte
	keys       []string // sorted
	generation uint64
	hook       func(batch *metastore.Batch) error
}

// NewDisk returns an empty disk.
func NewDisk() *Disk {
	return &Disk{data: make(map[string][]byte)}
}

// SetHook installs a function that runs before every commit, without any
// lock held, so it may block. When it returns an error, the commit fails
// with it and is not applied, unless the error wraps ErrLostReply. Nil
// removes the hook.
func (d *Disk) SetHook(hook func(batch *metastore.Batch) error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.hook = hook
}

// Snapshot returns a copy of the disk as it is now, without the hook.
func (d *Disk) Snapshot() *Disk {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := &Disk{data: make(map[string][]byte, len(d.data)), keys: slices.Clone(d.keys), generation: d.generation}
	// values are never modified in place
	maps.Copy(c.data, d.data)
	return c
}

// Store is a writer on a Disk.
type Store struct {
	disk       *Disk
	generation uint64
	closed     bool // guarded by disk.mu
}

var (
	_ metastore.Store  = (*Store)(nil)
	_ metastore.Viewer = (*Store)(nil)
)

// Open returns a new writer on the disk and fences the writers opened
// before.
func Open(d *Disk) *Store {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.generation++
	return &Store{disk: d, generation: d.generation}
}

// check reports why the store cannot be used. The caller holds disk.mu.
func (s *Store) check(ctx context.Context) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case s.closed:
		return metastore.ErrClosed
	case s.generation != s.disk.generation:
		return metastore.ErrFenced
	}
	return nil
}

func (s *Store) Get(ctx context.Context, key []byte) ([]byte, error) {
	d := s.disk
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := s.check(ctx); err != nil {
		return nil, err
	}
	return clone(d.data[string(key)]), nil
}

func (s *Store) MultiGet(ctx context.Context, keys [][]byte) ([][]byte, error) {
	d := s.disk
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := s.check(ctx); err != nil {
		return nil, err
	}
	values := make([][]byte, len(keys))
	for i, key := range keys {
		values[i] = clone(d.data[string(key)])
	}
	return values, nil
}

func (s *Store) Scan(ctx context.Context, prefix, start []byte, limit int) ([]metastore.KV, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("memstore: scan limit %d", limit)
	}
	d := s.disk
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := s.check(ctx); err != nil {
		return nil, err
	}
	from := prefix
	if bytes.Compare(start, prefix) > 0 {
		from = start
	}
	var kvs []metastore.KV
	for i := sort.SearchStrings(d.keys, string(from)); i < len(d.keys) && len(kvs) < limit; i++ {
		key := d.keys[i]
		if !strings.HasPrefix(key, string(prefix)) {
			break
		}
		kvs = append(kvs, metastore.KV{Key: []byte(key), Value: clone(d.data[key])})
	}
	return kvs, nil
}

func (s *Store) Commit(ctx context.Context, batch *metastore.Batch) error {
	d := s.disk
	d.mu.Lock()
	err := s.check(ctx)
	hook := d.hook
	d.mu.Unlock()
	if err != nil || batch.Len() == 0 {
		return err
	}
	var injected error
	if hook != nil {
		if injected = hook(batch); injected != nil && !errors.Is(injected, ErrLostReply) {
			return injected
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	// The hook may have taken long enough for another writer to open.
	if err := s.check(ctx); err != nil {
		return err
	}
	// What the keys of the batch hold after it; nil for one that is
	// deleted. Worked out first, so that a batch that fails changes
	// nothing.
	after := make(map[string][]byte, batch.Len())
	for _, op := range batch.Ops() {
		key := string(op.Key)
		switch {
		case op.Delete:
			after[key] = nil
		case op.Add:
			value, touched := after[key]
			if !touched {
				value = d.data[key]
			}
			sum, err := metastore.AddCounter(value, op.Delta)
			if err != nil {
				return fmt.Errorf("memstore: add to %q: %w", key, err)
			}
			after[key] = sum
		default:
			after[key] = clone(op.Value)
		}
	}
	for key, value := range after {
		i := sort.SearchStrings(d.keys, key)
		present := i < len(d.keys) && d.keys[i] == key
		switch {
		case value == nil && present:
			d.keys = slices.Delete(d.keys, i, i+1)
			delete(d.data, key)
		case value != nil:
			if !present {
				d.keys = slices.Insert(d.keys, i, key)
			}
			d.data[key] = value
		}
	}
	return injected
}

// View returns the store as it is now.
func (s *Store) View(ctx context.Context) (metastore.View, error) {
	d := s.disk
	d.mu.Lock()
	err := s.check(ctx)
	d.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return view{Open(d.Snapshot())}, nil
}

type view struct{ s *Store }

func (v view) Scan(ctx context.Context, prefix, start []byte, limit int) ([]metastore.KV, error) {
	return v.s.Scan(ctx, prefix, start, limit)
}

func (v view) Close() error { return nil }

func (s *Store) Close(ctx context.Context) error {
	s.disk.mu.Lock()
	defer s.disk.mu.Unlock()
	s.closed = true
	return nil
}

// clone copies a value. A missing value stays nil, an empty one does not
// become nil.
func clone(v []byte) []byte {
	if v == nil {
		return nil
	}
	return append([]byte{}, v...)
}
