package objstore

import (
	"context"
	"io"
	"iter"
	"time"
)

// Observer is told about every request to a store: which operation, how
// long it took, and how it ended. For Get and GetRange the time is that
// until the response began; the body is read by the caller.
type Observer func(op Op, d time.Duration, err error)

// Observed wraps a Store and reports its requests to an observer.
type Observed struct {
	store   Store
	observe Observer
}

var _ Store = (*Observed)(nil)

// NewObserved wraps a store.
func NewObserved(store Store, observe Observer) *Observed {
	return &Observed{store: store, observe: observe}
}

func (o *Observed) Put(ctx context.Context, key string, body io.Reader, opts PutOptions) (string, error) {
	start := time.Now()
	etag, err := o.store.Put(ctx, key, body, opts)
	o.observe(OpPut, time.Since(start), err)
	return etag, err
}

func (o *Observed) Get(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error) {
	start := time.Now()
	rc, info, err := o.store.Get(ctx, key)
	o.observe(OpGet, time.Since(start), err)
	return rc, info, err
}

func (o *Observed) GetRange(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	start := time.Now()
	rc, err := o.store.GetRange(ctx, key, offset, length)
	o.observe(OpGetRange, time.Since(start), err)
	return rc, err
}

func (o *Observed) Head(ctx context.Context, key string) (ObjectInfo, error) {
	start := time.Now()
	info, err := o.store.Head(ctx, key)
	o.observe(OpHead, time.Since(start), err)
	return info, err
}

func (o *Observed) Delete(ctx context.Context, key string) error {
	start := time.Now()
	err := o.store.Delete(ctx, key)
	o.observe(OpDelete, time.Since(start), err)
	return err
}

// List reports one request per listing, however many pages it takes, when
// the listing ends.
func (o *Observed) List(ctx context.Context, prefix string) iter.Seq2[ObjectInfo, error] {
	return func(yield func(ObjectInfo, error) bool) {
		start := time.Now()
		var failed error
		for info, err := range o.store.List(ctx, prefix) {
			if err != nil {
				failed = err
			}
			if !yield(info, err) {
				break
			}
		}
		o.observe(OpList, time.Since(start), failed)
	}
}
