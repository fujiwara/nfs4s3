package objstore

import (
	"context"
	"errors"
	"io"
	"iter"
	"sync/atomic"
)

// Op names an operation of a Store.
type Op int

// The operations of a Store.
const (
	OpPut Op = iota
	OpGet
	OpGetRange
	OpHead
	OpDelete
	OpList
	OpCopy
	numOps
)

func (o Op) String() string {
	return [...]string{"put", "get", "get-range", "head", "delete", "list", "copy"}[o]
}

// ErrLostReply, when a hook of Inject returns an error that wraps it, makes
// the operation take effect and fail all the same, like a request whose
// reply never arrived.
var ErrLostReply = errors.New("objstore: reply lost")

// Inject wraps a Store to count its requests and to make them fail or wait.
// It serves tests and measurements.
type Inject struct {
	Store

	hook   atomic.Pointer[func(op Op, key string) error]
	counts [numOps]atomic.Int64
}

// NewInject wraps a store.
func NewInject(store Store) *Inject {
	return &Inject{Store: store}
}

// SetHook installs a function that runs before every request. When it
// returns an error, the request fails with it, without reaching the store
// unless the error wraps ErrLostReply. The function may sleep to delay the
// request. Nil removes the hook.
func (s *Inject) SetHook(hook func(op Op, key string) error) {
	if hook == nil {
		s.hook.Store(nil)
		return
	}
	s.hook.Store(&hook)
}

// Count returns how many requests of a kind reached the store.
func (s *Inject) Count(op Op) int64 {
	return s.counts[op].Load()
}

// before runs the hook. It reports whether the request is to be made, and
// the error to fail it with.
func (s *Inject) before(op Op, key string) (bool, error) {
	var err error
	if hook := s.hook.Load(); hook != nil {
		err = (*hook)(op, key)
	}
	run := err == nil || errors.Is(err, ErrLostReply)
	if run {
		s.counts[op].Add(1)
	}
	return run, err
}

func (s *Inject) Put(ctx context.Context, key string, body io.Reader, opts PutOptions) (string, error) {
	run, injected := s.before(OpPut, key)
	if !run {
		return "", injected
	}
	etag, err := s.Store.Put(ctx, key, body, opts)
	if injected != nil {
		return "", injected
	}
	return etag, err
}

func (s *Inject) Get(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error) {
	if run, err := s.before(OpGet, key); !run || err != nil {
		return nil, ObjectInfo{}, err
	}
	return s.Store.Get(ctx, key)
}

func (s *Inject) GetRange(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	if run, err := s.before(OpGetRange, key); !run || err != nil {
		return nil, err
	}
	return s.Store.GetRange(ctx, key, offset, length)
}

func (s *Inject) Head(ctx context.Context, key string) (ObjectInfo, error) {
	if run, err := s.before(OpHead, key); !run || err != nil {
		return ObjectInfo{}, err
	}
	return s.Store.Head(ctx, key)
}

// Copy is injected by the key of the copy.
func (s *Inject) Copy(ctx context.Context, src, dst string) error {
	run, injected := s.before(OpCopy, dst)
	if !run {
		return injected
	}
	if err := s.Store.Copy(ctx, src, dst); err != nil {
		return err
	}
	return injected
}

func (s *Inject) Delete(ctx context.Context, key string) error {
	run, injected := s.before(OpDelete, key)
	if !run {
		return injected
	}
	if err := s.Store.Delete(ctx, key); err != nil {
		return err
	}
	return injected
}

func (s *Inject) List(ctx context.Context, prefix string) iter.Seq2[ObjectInfo, error] {
	if run, err := s.before(OpList, prefix); !run || err != nil {
		return func(yield func(ObjectInfo, error) bool) {
			yield(ObjectInfo{}, err)
		}
	}
	return s.Store.List(ctx, prefix)
}
