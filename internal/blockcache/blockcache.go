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
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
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

	defaultPrefetchers    = 16
	defaultPrefetchBlocks = 4
	fetchTimeout          = time.Minute
	spillQueue            = 64

	// diskChunk is the unit in which a block on disk is checked and read:
	// a read of a few bytes reads this much of the file.
	diskChunk = 16 << 10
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

	// Prefetchers bounds the requests that Prefetch has under way at a
	// time. Default 16.
	Prefetchers int

	// PrefetchBlocks is how many adjacent blocks Prefetch asks for with
	// one request. Default 4.
	PrefetchBlocks int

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
	// sums are the CRC-32C of the chunks of the file. They are kept here
	// and not in the file: the disk tier does not outlive the process.
	sums []uint32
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
	// scratch holds buffers of a block that a fetch read a short block
	// into, for the next fetch.
	scratch sync.Pool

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
	if opts.PrefetchBlocks == 0 {
		opts.PrefetchBlocks = defaultPrefetchBlocks
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.BlockSize < 0 || opts.MemoryBytes < 0 || opts.DiskBytes < 0 || opts.Prefetchers < 0 || opts.PrefetchBlocks < 0 {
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
	sources := make([]source, 0, last-first+1)
	for n := first; n <= last; n++ {
		sources = append(sources, c.load(blockID{key, n}))
	}
	out := make([]byte, length)
	for i, src := range sources {
		id := blockID{key, first + int64(i)}
		start := id.n * bs
		from, to := max(offset, start), min(offset+length, start+bs)
		if src.flight == nil {
			// On disk: read what is asked for and leave the block
			// there. Taking the whole block into memory for every
			// small read costs more than the read.
			err := c.readDisk(id, src.disk, out[from-offset:to-offset], from-start)
			if err == nil {
				c.diskHits.Add(1)
				continue
			}
			if errors.Is(err, errShortBlock) {
				return nil, fmt.Errorf("blockcache: %s ends at %d, before the end of the range %d+%d", key, start+src.disk.size, offset, length)
			}
			// The file was evicted meanwhile, or the disk failed.
			// The object store still has the block.
			c.forget(id)
			src = c.load(id)
			if src.flight == nil {
				// Written to the disk again in this moment.
				src.flight = c.fetchBlock(id)
			}
		}
		f := src.flight
		select {
		case <-f.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if f.err != nil {
			return nil, f.err
		}
		if to-start > int64(len(f.data)) {
			return nil, fmt.Errorf("blockcache: %s ends at %d, before the end of the range %d+%d", key, start+int64(len(f.data)), offset, length)
		}
		copy(out[from-offset:], f.data[from-start:to-start])
	}
	return out, nil
}

// Prefetch loads the blocks of a range in the background, with one request
// for several adjacent blocks, as far as there are free prefetchers. It
// returns how many bytes from the offset are in the cache or on their way.
// It does not report errors: a later read finds them.
func (c *Cache) Prefetch(key string, offset, length int64) int64 {
	if offset < 0 || length <= 0 {
		return 0
	}
	bs := c.opts.BlockSize
	first, last := offset/bs, (offset+length-1)/bs
	c.mu.Lock()
	defer c.mu.Unlock()
	for n := first; n <= last; {
		if c.present(blockID{key, n}) {
			n++
			continue
		}
		count := int64(1)
		for count < int64(c.opts.PrefetchBlocks) && n+count <= last && !c.present(blockID{key, n + count}) {
			count++
		}
		select {
		case c.prefetchers <- struct{}{}:
		default:
			return max(n*bs-offset, 0)
		}
		flights := c.takeOff(key, n, count)
		go func(n int64) {
			defer func() { <-c.prefetchers }()
			c.fetch(key, n, flights)
		}(n)
		n += count
	}
	return length
}

// present reports whether a block is in the cache or on its way. The
// caller holds mu.
func (c *Cache) present(id blockID) bool {
	if _, ok := c.mem[id]; ok {
		return true
	}
	if _, ok := c.flights[id]; ok {
		return true
	}
	_, ok := c.disk[id]
	return ok
}

// source is where a read gets a block from: a flight, or the file of the
// disk tier that the entry describes.
type source struct {
	flight *flight
	disk   diskEntry
}

// load says where a block comes from, starting a fetch unless the block is
// in the cache or already on its way.
func (c *Cache) load(id blockID) source {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.mem[id]; ok {
		c.memList.MoveToFront(el)
		c.memoryHits.Add(1)
		return source{flight: &flight{done: closed, data: el.Value.(memEntry).data}}
	}
	if f, ok := c.flights[id]; ok {
		return source{flight: f}
	}
	if el, ok := c.disk[id]; ok {
		c.diskList.MoveToFront(el)
		return source{disk: el.Value.(diskEntry)}
	}
	return source{flight: c.fetchBlockLocked(id)}
}

// fetchBlock fetches one block from the object store, whatever the disk
// holds.
func (c *Cache) fetchBlock(id blockID) *flight {
	c.mu.Lock()
	defer c.mu.Unlock()
	if f, ok := c.flights[id]; ok {
		return f
	}
	return c.fetchBlockLocked(id)
}

func (c *Cache) fetchBlockLocked(id blockID) *flight {
	flights := c.takeOff(id.key, id.n, 1)
	// The load does not belong to the caller that happened to start it:
	// others may be waiting for it when that caller gives up.
	go c.fetch(id.key, id.n, flights)
	return flights[0]
}

// takeOff registers the flights of count blocks from block n on. The
// caller holds mu and fetches them.
func (c *Cache) takeOff(key string, n, count int64) []*flight {
	flights := make([]*flight, count)
	for i := range flights {
		flights[i] = &flight{done: make(chan struct{})}
		c.flights[blockID{key, n + int64(i)}] = flights[i]
	}
	return flights
}

// land ends a flight.
func (c *Cache) land(id blockID, f *flight, data []byte, err error) {
	f.data, f.err = data, err
	c.mu.Lock()
	delete(c.flights, id)
	if err == nil {
		c.insert(id, data)
	}
	c.mu.Unlock()
	close(f.done)
}

// fetch reads adjacent blocks, from block n on, from the object store with
// one request, and lands each as soon as it has arrived.
func (c *Cache) fetch(key string, n int64, flights []*flight) {
	bs := c.opts.BlockSize
	ctx, cancel := context.WithTimeout(c.ctx, fetchTimeout)
	defer cancel()
	c.misses.Add(int64(len(flights)))
	fail := func(from int, err error) {
		for i := from; i < len(flights); i++ {
			c.land(blockID{key, n + int64(i)}, flights[i], nil, err)
		}
	}
	rc, err := c.store.GetRange(ctx, key, n*bs, int64(len(flights))*bs)
	if err != nil {
		fail(0, fmt.Errorf("blockcache: %w", err))
		return
	}
	defer rc.Close()
	for i, f := range flights {
		id := blockID{key, n + int64(i)}
		// A whole block stays in the cache with the buffer it was read
		// into; any other outcome gives the buffer back.
		buf, _ := c.scratch.Get().(*[]byte)
		if buf == nil {
			b := make([]byte, bs)
			buf = &b
		}
		data := *buf
		got, err := io.ReadFull(rc, data)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			c.scratch.Put(buf)
			fail(i, fmt.Errorf("blockcache: read %s at block %d: %w", key, id.n, err))
			return
		}
		if got == 0 {
			c.scratch.Put(buf)
			fail(i, fmt.Errorf("blockcache: %s has no block %d", key, id.n))
			return
		}
		// The last block of an object is short. It gets memory of its
		// own size: the cache counts the bytes of a block, so a short
		// block that kept a whole one would cost what is not counted.
		if got < len(data) {
			short := make([]byte, got)
			copy(short, data)
			data = short
			c.scratch.Put(buf)
		}
		c.land(id, f, data, nil)
		if int64(got) < bs {
			fail(i+1, fmt.Errorf("blockcache: %s has no block %d", key, id.n+1))
			return
		}
	}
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

// The chunks of a file of the disk tier are checked against their CRC-32C,
// so that a damaged file is fetched again instead of being served.
var crcTable = crc32.MakeTable(crc32.Castagnoli)

var errShortBlock = errors.New("blockcache: the block ends before the range")

// readDisk fills p with the bytes of a block on disk from an offset on. It
// reads and checks only the chunks that hold them.
func (c *Cache) readDisk(id blockID, e diskEntry, p []byte, offset int64) error {
	if offset+int64(len(p)) > e.size {
		return errShortBlock
	}
	f, err := os.Open(c.path(id))
	if err != nil {
		return err
	}
	defer f.Close()
	first, last := offset/diskChunk, (offset+int64(len(p))-1)/diskChunk
	start, end := first*diskChunk, min((last+1)*diskChunk, e.size)
	buf := p
	if start != offset || end != offset+int64(len(p)) {
		buf = make([]byte, end-start)
	}
	if _, err := f.ReadAt(buf, start); err != nil {
		return err
	}
	for n := first; n <= last; n++ {
		chunk := buf[n*diskChunk-start : min((n+1)*diskChunk, e.size)-start]
		if crc32.Checksum(chunk, crcTable) != e.sums[n] {
			return errors.New("blockcache: checksum mismatch")
		}
	}
	if &buf[0] != &p[0] {
		copy(p, buf[offset-start:])
	}
	return nil
}

func (c *Cache) writeDisk(e memEntry) error {
	path := c.path(e.id)
	tmp := path + ".tmp"
	sums := make([]uint32, 0, (len(e.data)+diskChunk-1)/diskChunk)
	for chunk := range slices.Chunk(e.data, diskChunk) {
		sums = append(sums, crc32.Checksum(chunk, crcTable))
	}
	if err := os.WriteFile(tmp, e.data, 0o600); err != nil {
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
		c.disk[e.id] = c.diskList.PushFront(diskEntry{e.id, int64(len(e.data)), sums})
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
