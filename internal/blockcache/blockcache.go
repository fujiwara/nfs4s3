// Package blockcache caches objects of the object store in blocks of a fixed
// size, in memory and on a local disk.
//
// It is meant for objects that never change, such as data segments, so
// nothing is ever invalidated. What the disk holds is only a cache: it is
// emptied at every start and may be lost at any time.
package blockcache

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fujiwara/nfs4s3/internal/objstore"
)

const (
	// DefaultBlockSize is the size of a cached block.
	DefaultBlockSize = 1 << 20

	// DefaultMemoryBytes is the default size of the memory tier.
	DefaultMemoryBytes = 256 << 20

	defaultPrefetchers = 8
	fetchTimeout       = time.Minute
	spillQueue         = 64
)

// Options configure New. Zero fields take the defaults.
type Options struct {
	// BlockSize is the size of a block. Default 1 MiB.
	BlockSize int64

	// MemoryBytes bounds the blocks held in memory. Default 256 MiB.
	MemoryBytes int64

	// DiskBytes bounds the blocks held on disk, which are those that fell
	// out of memory. Zero disables the disk tier.
	DiskBytes int64

	// Dir is the directory of the disk tier. New removes whatever it
	// contains. Required when DiskBytes is set.
	Dir string

	// Prefetchers bounds the blocks that Prefetch loads at a time.
	// Default 8.
	Prefetchers int

	// Logger receives the errors of background work. Nil discards them.
	Logger *slog.Logger
}

// Stats count what the cache did since it was created.
type Stats struct {
	MemoryHits int64 // blocks served from memory
	DiskHits   int64 // blocks served from disk
	Misses     int64 // blocks fetched from the object store
}

type blockID struct {
	key string
	n   int64
}

// flight is a block being loaded. Everyone who wants the block waits for
// the same load.
type flight struct {
	done chan struct{}
	data []byte
	err  error
}

// closed is the done channel of a flight that never had to fly.
var closed = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

type memEntry struct {
	id   blockID
	data []byte
}

type diskEntry struct {
	id   blockID
	size int64
}

// Cache is a block cache in front of an object store. It is safe for
// concurrent use.
type Cache struct {
	store objstore.Store
	opts  Options

	mu        sync.Mutex
	mem       map[blockID]*list.Element // of memEntry, most recently used first
	memList   *list.List
	memBytes  int64
	disk      map[blockID]*list.Element // of diskEntry
	diskList  *list.List
	diskBytes int64
	flights   map[blockID]*flight

	spill       chan memEntry
	prefetchers chan struct{}

	ctx  context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup

	memoryHits, diskHits, misses atomic.Int64
}

// New creates a cache of the objects in a store.
func New(store objstore.Store, opts Options) (*Cache, error) {
	if opts.BlockSize == 0 {
		opts.BlockSize = DefaultBlockSize
	}
	if opts.MemoryBytes == 0 {
		opts.MemoryBytes = DefaultMemoryBytes
	}
	if opts.Prefetchers == 0 {
		opts.Prefetchers = defaultPrefetchers
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.BlockSize < 0 || opts.MemoryBytes < 0 || opts.DiskBytes < 0 || opts.Prefetchers < 0 {
		return nil, errors.New("blockcache: negative option")
	}
	c := &Cache{
		store: store, opts: opts,
		mem: make(map[blockID]*list.Element), memList: list.New(),
		disk: make(map[blockID]*list.Element), diskList: list.New(),
		flights:     make(map[blockID]*flight),
		prefetchers: make(chan struct{}, opts.Prefetchers),
	}
	c.ctx, c.stop = context.WithCancel(context.Background())
	if opts.DiskBytes > 0 {
		if opts.Dir == "" {
			return nil, errors.New("blockcache: a disk cache needs a directory")
		}
		if err := os.RemoveAll(opts.Dir); err != nil {
			return nil, fmt.Errorf("blockcache: clear %s: %w", opts.Dir, err)
		}
		if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
			return nil, fmt.Errorf("blockcache: create %s: %w", opts.Dir, err)
		}
		c.spill = make(chan memEntry, spillQueue)
		c.wg.Go(c.spillLoop)
	}
	return c, nil
}

// Close stops the background work. Reads fail afterwards.
func (c *Cache) Close() {
	c.stop()
	c.wg.Wait()
}

// Stats returns the counters of the cache.
func (c *Cache) Stats() Stats {
	return Stats{
		MemoryHits: c.memoryHits.Load(),
		DiskHits:   c.diskHits.Load(),
		Misses:     c.misses.Load(),
	}
}

// ReadAt returns length bytes of an object from an offset. The range must
// lie inside the object.
func (c *Cache) ReadAt(ctx context.Context, key string, offset, length int64) ([]byte, error) {
	if offset < 0 || length < 0 {
		return nil, errors.New("blockcache: negative range")
	}
	if length == 0 {
		return nil, nil
	}
	bs := c.opts.BlockSize
	first, last := offset/bs, (offset+length-1)/bs
	// Start all loads before waiting for any, so that they run together.
	flights := make([]*flight, 0, last-first+1)
	for n := first; n <= last; n++ {
		flights = append(flights, c.load(blockID{key, n}, false))
	}
	out := make([]byte, length)
	for i, f := range flights {
		select {
		case <-f.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if f.err != nil {
			return nil, f.err
		}
		start := (first + int64(i)) * bs
		from, to := max(offset, start), min(offset+length, start+bs)
		if to-start > int64(len(f.data)) {
			return nil, fmt.Errorf("blockcache: %s ends at %d, before the end of the range %d+%d", key, start+int64(len(f.data)), offset, length)
		}
		copy(out[from-offset:], f.data[from-start:to-start])
	}
	return out, nil
}

// Prefetch loads the blocks of a range in the background, as far as there
// are free prefetchers. It does not report errors: a later read finds them.
func (c *Cache) Prefetch(key string, offset, length int64) {
	if offset < 0 || length <= 0 {
		return
	}
	bs := c.opts.BlockSize
	for n := offset / bs; n <= (offset+length-1)/bs; n++ {
		c.load(blockID{key, n}, true)
	}
}

// load returns the flight that delivers a block, starting one unless the
// block is in memory or already on its way. A prefetch gives up, and
// returns nil, when all prefetchers are busy.
func (c *Cache) load(id blockID, prefetch bool) *flight {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.mem[id]; ok {
		c.memList.MoveToFront(el)
		if !prefetch {
			c.memoryHits.Add(1)
		}
		return &flight{done: closed, data: el.Value.(memEntry).data}
	}
	if f, ok := c.flights[id]; ok {
		return f
	}
	if prefetch {
		select {
		case c.prefetchers <- struct{}{}:
		default:
			return nil
		}
	}
	f := &flight{done: make(chan struct{})}
	c.flights[id] = f
	_, onDisk := c.disk[id]
	// The load does not belong to the caller that happened to start it:
	// others may be waiting for it when that caller gives up.
	go func() {
		if prefetch {
			defer func() { <-c.prefetchers }()
		}
		f.data, f.err = c.fetch(id, onDisk)
		c.mu.Lock()
		delete(c.flights, id)
		if f.err == nil {
			c.insert(id, f.data)
		}
		c.mu.Unlock()
		close(f.done)
	}()
	return f
}

// fetch reads a block from the disk tier or from the object store.
func (c *Cache) fetch(id blockID, onDisk bool) ([]byte, error) {
	if onDisk {
		data, err := c.readDisk(id)
		if err == nil {
			c.diskHits.Add(1)
			c.mu.Lock()
			if el, ok := c.disk[id]; ok {
				c.diskList.MoveToFront(el)
			}
			c.mu.Unlock()
			return data, nil
		}
		// The file was evicted meanwhile, or the disk failed. The
		// object store still has the block.
		c.forget(id)
	}
	ctx, cancel := context.WithTimeout(c.ctx, fetchTimeout)
	defer cancel()
	c.misses.Add(1)
	rc, err := c.store.GetRange(ctx, id.key, id.n*c.opts.BlockSize, c.opts.BlockSize)
	if err != nil {
		return nil, fmt.Errorf("blockcache: %w", err)
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, c.opts.BlockSize))
	if err != nil {
		return nil, fmt.Errorf("blockcache: read %s at block %d: %w", id.key, id.n, err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("blockcache: %s has no block %d", id.key, id.n)
	}
	return data, nil
}

// insert puts a block into memory and moves the least recently used ones
// out to make room. The caller holds mu.
func (c *Cache) insert(id blockID, data []byte) {
	if _, ok := c.mem[id]; ok {
		return
	}
	c.mem[id] = c.memList.PushFront(memEntry{id, data})
	c.memBytes += int64(len(data))
	for c.memBytes > c.opts.MemoryBytes && c.memList.Len() > 1 {
		el := c.memList.Back()
		e := el.Value.(memEntry)
		c.memList.Remove(el)
		delete(c.mem, e.id)
		c.memBytes -= int64(len(e.data))
		if _, onDisk := c.disk[e.id]; c.spill != nil && !onDisk {
			select {
			case c.spill <- e:
			default:
				// The disk cannot keep up; the block is dropped.
			}
		}
	}
}

func (c *Cache) path(id blockID) string {
	sum := sha256.Sum256([]byte(id.key))
	return filepath.Join(c.opts.Dir, fmt.Sprintf("%s-%d", hex.EncodeToString(sum[:16]), id.n))
}

// forget drops a block from the disk tier.
func (c *Cache) forget(id blockID) {
	c.mu.Lock()
	if el, ok := c.disk[id]; ok {
		c.diskBytes -= el.Value.(diskEntry).size
		c.diskList.Remove(el)
		delete(c.disk, id)
	}
	c.mu.Unlock()
	_ = os.Remove(c.path(id))
}

// spillLoop writes the blocks that fell out of memory to the disk.
func (c *Cache) spillLoop() {
	for {
		select {
		case <-c.ctx.Done():
			return
		case e := <-c.spill:
			if err := c.writeDisk(e); err != nil {
				c.opts.Logger.Warn("failed to write a block to the disk cache", "error", err)
			}
		}
	}
}

// A file of the disk tier is the block followed by its CRC-32C, so that a
// damaged file is fetched again instead of being served.
var crcTable = crc32.MakeTable(crc32.Castagnoli)

func (c *Cache) readDisk(id blockID) ([]byte, error) {
	b, err := os.ReadFile(c.path(id))
	if err != nil {
		return nil, err
	}
	if len(b) <= 4 {
		return nil, errors.New("blockcache: short file")
	}
	data := b[: len(b)-4 : len(b)-4]
	if crc32.Checksum(data, crcTable) != binary.BigEndian.Uint32(b[len(b)-4:]) {
		return nil, errors.New("blockcache: checksum mismatch")
	}
	return data, nil
}

func (c *Cache) writeDisk(e memEntry) error {
	path := c.path(e.id)
	tmp := path + ".tmp"
	b := make([]byte, 0, len(e.data)+4)
	b = append(b, e.data...)
	b = binary.BigEndian.AppendUint32(b, crc32.Checksum(e.data, crcTable))
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	var evicted []blockID
	c.mu.Lock()
	if _, ok := c.disk[e.id]; !ok {
		c.disk[e.id] = c.diskList.PushFront(diskEntry{e.id, int64(len(e.data))})
		c.diskBytes += int64(len(e.data))
	}
	for c.diskBytes > c.opts.DiskBytes && c.diskList.Len() > 1 {
		el := c.diskList.Back()
		d := el.Value.(diskEntry)
		c.diskList.Remove(el)
		delete(c.disk, d.id)
		c.diskBytes -= d.size
		evicted = append(evicted, d.id)
	}
	c.mu.Unlock()
	for _, id := range evicted {
		_ = os.Remove(c.path(id))
	}
	return nil
}
