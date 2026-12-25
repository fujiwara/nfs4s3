package objstore

import (
	"context"
	"io"
	"iter"
	"time"
)

// Request is one request to a store, as an observer is told about it.
type Request struct {
	Op Op
	// Size is the number of bytes of the object or of the range that was
	// written or asked for, or -1 when the request has none or it is not
	// known.
	Size int64
	// Duration is the time the request took. For Get and GetRange it is the
	// time until the response began; the body is read by the caller.
	Duration time.Duration
	Err      error
}

// Observer is told about every request to a store.
type Observer func(Request)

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

// bodySize is the number of bytes left in a body, or -1. The body is not
// wrapped to count them: the uploader looks at what the body can do.
func bodySize(body io.Reader) int64 {
	switch b := body.(type) {
	case interface{ Len() int }:
		return int64(b.Len())
	case io.Seeker:
		at, err := b.Seek(0, io.SeekCurrent)
		if err != nil {
			return -1
		}
		end, err := b.Seek(0, io.SeekEnd)
		if err != nil {
			return -1
		}
		if _, err := b.Seek(at, io.SeekStart); err != nil {
			return -1
		}
		return end - at
	}
	return -1
}

func (o *Observed) Put(ctx context.Context, key string, body io.Reader, opts PutOptions) (string, error) {
	size := bodySize(body)
	start := time.Now()
	etag, err := o.store.Put(ctx, key, body, opts)
	o.observe(Request{OpPut, size, time.Since(start), err})
	return etag, err
}

func (o *Observed) Get(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error) {
	start := time.Now()
	rc, info, err := o.store.Get(ctx, key)
	size := info.Size
	if err != nil {
		size = -1
	}
	o.observe(Request{OpGet, size, time.Since(start), err})
	return rc, info, err
}

func (o *Observed) GetRange(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	start := time.Now()
	rc, err := o.store.GetRange(ctx, key, offset, length)
	o.observe(Request{OpGetRange, length, time.Since(start), err})
	return rc, err
}

func (o *Observed) Head(ctx context.Context, key string) (ObjectInfo, error) {
	start := time.Now()
	info, err := o.store.Head(ctx, key)
	o.observe(Request{OpHead, -1, time.Since(start), err})
	return info, err
}

func (o *Observed) Copy(ctx context.Context, src, dst string) error {
	start := time.Now()
	err := o.store.Copy(ctx, src, dst)
	o.observe(Request{OpCopy, -1, time.Since(start), err})
	return err
}

func (o *Observed) Delete(ctx context.Context, key string) error {
	start := time.Now()
	err := o.store.Delete(ctx, key)
	o.observe(Request{OpDelete, -1, time.Since(start), err})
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
		o.observe(Request{OpList, -1, time.Since(start), failed})
	}
}

// Attempt is one HTTP request to S3.
type Attempt struct {
	// Operation is the name of the S3 API, such as PutObject or
	// UploadPart.
	Operation string
	// Number is 1 for the first attempt of a call and counts its
	// retries from 2. It is 0 if the SDK did not say.
	Number int
	// Status is the HTTP status of the response, and 0 without one.
	Status int
	// Err is why there was no response.
	Err error
	// Duration is the time until the response began or the request
	// failed.
	Duration time.Duration
}
