// Package objstore abstracts the object store that holds data segments and
// other objects written by the Go side of nfs4s3.
//
// A store that is not S3 implements Store and passes objstoretest.Run. The
// file system (package vfs) needs of it: Put with IfNoneMatch, GetRange,
// Copy, List in key order with LastModified, and an object that can be read
// as soon as the Put of it has returned. Put with IfMatch is used by the
// metadata store on SQLite alone.
package objstore

import (
	"context"
	"errors"
	"io"
	"iter"
	"time"
)

var (
	// ErrNotFound is returned when the requested object does not exist.
	ErrNotFound = errors.New("objstore: object not found")

	// ErrPreconditionFailed is returned when a conditional write loses,
	// i.e. the object already exists for IfNoneMatch, or its ETag differs
	// from IfMatch.
	ErrPreconditionFailed = errors.New("objstore: precondition failed")
)

// ObjectInfo describes a stored object.
type ObjectInfo struct {
	Key          string
	Size         int64
	ETag         string
	LastModified time.Time
}

// PutOptions are the conditions of a write. At most one of them may be set.
type PutOptions struct {
	// IfNoneMatch makes the write succeed only when the object does not
	// exist (If-None-Match: *).
	IfNoneMatch bool

	// IfMatch makes the write succeed only when the current ETag of the
	// object equals this value.
	IfMatch string
}

// Store is an object store with conditional writes.
//
// Implementations must be safe for concurrent use.
type Store interface {
	// Put writes an object and returns its ETag. When a condition in opts
	// does not hold, it returns ErrPreconditionFailed and leaves the
	// object untouched.
	Put(ctx context.Context, key string, body io.Reader, opts PutOptions) (etag string, err error)

	// Get returns the whole object.
	Get(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error)

	// GetRange returns length bytes starting at offset. A range that runs
	// past the end of the object is truncated.
	GetRange(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error)

	// Head returns the metadata of an object.
	Head(ctx context.Context, key string) (ObjectInfo, error)

	// Copy makes dst an object with the content of src, in the store
	// itself: the data does not pass through the caller. It replaces
	// what dst held. A missing src is ErrNotFound.
	Copy(ctx context.Context, src, dst string) error

	// Delete removes an object. Deleting a missing object is not an error.
	Delete(ctx context.Context, key string) error

	// List iterates over the objects whose key has the prefix, in
	// ascending key order.
	List(ctx context.Context, prefix string) iter.Seq2[ObjectInfo, error]
}

// Validate reports conditions that cannot be asked for together.
func (o PutOptions) Validate() error {
	if o.IfNoneMatch && o.IfMatch != "" {
		return errors.New("objstore: IfNoneMatch and IfMatch are mutually exclusive")
	}
	return nil
}
