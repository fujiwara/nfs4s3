package objstore

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"iter"
	"slices"
	"strings"
	"sync"
	"time"
)

// Memory is an in-memory Store for tests. It implements conditional writes
// with the same semantics as S3.
type Memory struct {
	mu      sync.RWMutex
	objects map[string]memObject
	seq     uint64
}

type memObject struct {
	data    []byte
	etag    string
	modTime time.Time
}

var _ Store = (*Memory)(nil)

// NewMemory returns an empty in-memory store.
func NewMemory() *Memory {
	return &Memory{objects: make(map[string]memObject)}
}

func (m *Memory) Put(ctx context.Context, key string, body io.Reader, opts PutOptions) (string, error) {
	if err := opts.validate(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return "", fmt.Errorf("objstore: read body of %s: %w", key, err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	cur, exists := m.objects[key]
	if opts.IfNoneMatch && exists {
		return "", fmt.Errorf("put %s: %w", key, ErrPreconditionFailed)
	}
	if opts.IfMatch != "" && (!exists || cur.etag != opts.IfMatch) {
		return "", fmt.Errorf("put %s: %w", key, ErrPreconditionFailed)
	}
	m.seq++
	obj := memObject{data: data, etag: fmt.Sprintf(`"%016x"`, m.seq), modTime: time.Now()}
	m.objects[key] = obj
	return obj.etag, nil
}

func (m *Memory) get(ctx context.Context, key string) (memObject, error) {
	if err := ctx.Err(); err != nil {
		return memObject{}, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	obj, ok := m.objects[key]
	if !ok {
		return memObject{}, fmt.Errorf("%s: %w", key, ErrNotFound)
	}
	return obj, nil
}

func (m *Memory) Get(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error) {
	obj, err := m.get(ctx, key)
	if err != nil {
		return nil, ObjectInfo{}, err
	}
	return io.NopCloser(bytes.NewReader(obj.data)), obj.info(key), nil
}

func (m *Memory) GetRange(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	if offset < 0 || length <= 0 {
		return nil, fmt.Errorf("objstore: invalid range offset=%d length=%d", offset, length)
	}
	obj, err := m.get(ctx, key)
	if err != nil {
		return nil, err
	}
	size := int64(len(obj.data))
	if offset >= size {
		return nil, fmt.Errorf("objstore: range offset=%d is beyond the end of %s (size=%d)", offset, key, size)
	}
	end := min(offset+length, size)
	return io.NopCloser(bytes.NewReader(obj.data[offset:end])), nil
}

func (m *Memory) Head(ctx context.Context, key string) (ObjectInfo, error) {
	obj, err := m.get(ctx, key)
	if err != nil {
		return ObjectInfo{}, err
	}
	return obj.info(key), nil
}

func (m *Memory) Copy(ctx context.Context, src, dst string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	obj, ok := m.objects[src]
	if !ok {
		return fmt.Errorf("copy %s: %w", src, ErrNotFound)
	}
	m.seq++
	m.objects[dst] = memObject{data: obj.data, etag: fmt.Sprintf(`"%016x"`, m.seq), modTime: time.Now()}
	return nil
}

func (m *Memory) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, key)
	return nil
}

func (m *Memory) List(ctx context.Context, prefix string) iter.Seq2[ObjectInfo, error] {
	return func(yield func(ObjectInfo, error) bool) {
		if err := ctx.Err(); err != nil {
			yield(ObjectInfo{}, err)
			return
		}
		m.mu.RLock()
		infos := make([]ObjectInfo, 0)
		for key, obj := range m.objects {
			if strings.HasPrefix(key, prefix) {
				infos = append(infos, obj.info(key))
			}
		}
		m.mu.RUnlock()
		slices.SortFunc(infos, func(a, b ObjectInfo) int { return strings.Compare(a.Key, b.Key) })
		for _, info := range infos {
			if !yield(info, nil) {
				return
			}
		}
	}
}

func (o memObject) info(key string) ObjectInfo {
	return ObjectInfo{Key: key, Size: int64(len(o.data)), ETag: o.etag, LastModified: o.modTime}
}
