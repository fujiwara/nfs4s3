// Package metastore defines the ordered key-value store that holds the
// file system metadata.
//
// The interface is deliberately thin so that every implementation keeps the
// same semantics. Implementation specific features (transactions with
// conflict detection, merge operators, TTL, snapshots) are not exposed.
//
// The file system (package vfs) relies on more than the methods say, and an
// implementation that is not the one of this module has to give it:
//
//   - A commit that returned is durable. Where the documentation here says
//     "in S3", another store reads "durable".
//   - There is one writer. Opening the store ends the writer before: every
//     commit of it fails with ErrFenced from then on, also one that was on
//     its way. The file system keeps its locks in the memory of one process,
//     and two writers destroy it.
//   - Reads are fast. The file system reads key by key, several times in a
//     request, and keeps no cache of what it read.
//   - A store whose readers see a batch before it is durable implements
//     Syncer.
//
// The package metastoretest checks the methods, and that one of several
// writers that were opened can commit.
package metastore

import (
	"context"
	"encoding/binary"
	"errors"
)

var (
	// ErrFenced is returned once another writer has taken over the store.
	// The caller must terminate the process when it sees this error.
	ErrFenced = errors.New("metastore: fenced by another writer")

	// ErrClosed is returned by operations on a closed store.
	ErrClosed = errors.New("metastore: closed")

	// ErrReadOnly is returned by Commit on a store that cannot be
	// written to, such as a snapshot.
	ErrReadOnly = errors.New("metastore: read-only")
)

// KV is a key and its value.
type KV struct {
	Key   []byte
	Value []byte
}

// Store is an ordered key-value store persisted to S3.
//
// Implementations must be safe for concurrent use. Only one process may
// write to a store: opening it fences the previous writer.
type Store interface {
	// Get returns the value of a key, or nil when the key does not exist.
	// The value of an existing key is never nil.
	Get(ctx context.Context, key []byte) ([]byte, error)

	// MultiGet returns the values of the keys in the same order. The
	// entry of a missing key is nil.
	MultiGet(ctx context.Context, keys [][]byte) ([][]byte, error)

	// Scan returns up to limit entries whose key has the prefix and is
	// not less than start, in ascending bytewise order. A nil start scans
	// from the beginning of the prefix. It does not give a consistent
	// view against concurrent commits.
	Scan(ctx context.Context, prefix, start []byte, limit int) ([]KV, error)

	// Commit applies the batch atomically and returns after it has been
	// persisted to S3. While S3 cannot be reached it keeps trying and does
	// not return. When it returns an error other than ErrFenced, the
	// batch may or may not have been applied, and the store cannot be
	// relied on any more: that happens when the context ends, when the
	// store is closed, or when the local database fails.
	Commit(ctx context.Context, batch *Batch) error

	// Close completes the commits in progress and closes the store.
	Close(ctx context.Context) error
}

// Syncer is a Store whose readers see a batch before it is in S3: between
// the moment a commit is applied and the moment it returns, a crash can
// still take back what a Get or a Scan shows. Whoever acts on what it read
// in a way that cannot be undone, as the garbage collection does when it
// deletes an object, calls Sync first.
type Syncer interface {
	// Sync returns after every batch that was applied before the call
	// has been persisted to S3. It fails as Commit does.
	Sync(ctx context.Context) error
}

// Viewer is a Store that can show itself as it is at one moment. A snapshot
// of the file system is made of such a view; a store without it has none.
type Viewer interface {
	// View returns the store as it is now: with every batch that was
	// applied before the call, whether it is in S3 yet or not, and with
	// none that is applied after. The store goes on meanwhile. The view
	// is to be closed.
	View(ctx context.Context) (View, error)
}

// View is a store at one moment.
type View interface {
	// Scan is Store.Scan, on the view.
	Scan(ctx context.Context, prefix, start []byte, limit int) ([]KV, error)
	Close() error
}

// Lazy is a Store that can acknowledge a batch before it is in S3.
type Lazy interface {
	Store

	// CommitLazy applies the batch atomically and returns before it has
	// been persisted to S3. A crash can take the batch back. The store
	// persists it on its own after a time that it was configured with,
	// and no later than the next batch given to Commit: batches are
	// persisted in the order in which they were applied.
	CommitLazy(ctx context.Context, batch *Batch) error

	// Sync returns after every batch that was applied before the call
	// has been persisted to S3. It fails as Commit does.
	Sync(ctx context.Context) error
}

// Op is a single mutation in a Batch: it sets the value of the key, deletes
// the key, or, with Add, adds Delta to the counter that the key holds.
type Op struct {
	Key    []byte
	Value  []byte
	Delete bool
	Add    bool
	Delta  int64
}

// Batch is a set of mutations applied atomically by Store.Commit. They are
// applied in the order they were added: when a key is set or deleted more
// than once, the last mutation wins, and what is added to a key is added to
// what the mutations before left there.
type Batch struct {
	ops []Op
}

// Put sets the value of a key. A nil value is stored as an empty value.
func (b *Batch) Put(key, value []byte) {
	if value == nil {
		value = []byte{}
	}
	b.ops = append(b.ops, Op{Key: key, Value: value})
}

// Delete removes a key.
func (b *Batch) Delete(key []byte) {
	b.ops = append(b.ops, Op{Key: key, Delete: true})
}

// Add adds delta to the counter that a key holds, and makes the key one
// that holds zero before if it is not there. A counter is a value that
// EncodeCounter made; adding to another value fails the commit with
// ErrNotCounter, and nothing of the batch is applied.
//
// What two batches add to a key is the sum, whichever is applied first:
// whoever counts need not know the count, nor the order of the commits.
func (b *Batch) Add(key []byte, delta int64) {
	b.ops = append(b.ops, Op{Key: key, Add: true, Delta: delta})
}

// ErrNotCounter is returned by Commit for a batch that adds to a key whose
// value is not a counter.
var ErrNotCounter = errors.New("metastore: the value is not a counter")

// EncodeCounter returns the value of a counter.
func EncodeCounter(n int64) []byte {
	return binary.BigEndian.AppendUint64(nil, uint64(n))
}

// DecodeCounter returns the counter that a value holds. No value, as of a
// key that is not there, is zero.
func DecodeCounter(value []byte) (int64, error) {
	switch len(value) {
	case 0:
		if value == nil {
			return 0, nil
		}
	case 8:
		return int64(binary.BigEndian.Uint64(value)), nil
	}
	return 0, ErrNotCounter
}

// AddCounter returns the value of a counter after delta was added to it:
// what a store puts in the place of value for an Op that adds.
func AddCounter(value []byte, delta int64) ([]byte, error) {
	n, err := DecodeCounter(value)
	if err != nil {
		return nil, err
	}
	return EncodeCounter(n + delta), nil
}

// Len returns the number of mutations.
func (b *Batch) Len() int {
	return len(b.ops)
}

// Ops returns the mutations in the order they were added.
func (b *Batch) Ops() []Op {
	return b.ops
}

// PrefixEnd returns the smallest key greater than every key with the
// prefix, or nil when there is no such key.
func PrefixEnd(prefix []byte) []byte {
	for i := len(prefix) - 1; i >= 0; i-- {
		if prefix[i] != 0xff {
			end := make([]byte, i+1)
			copy(end, prefix)
			end[i]++
			return end
		}
	}
	return nil
}
