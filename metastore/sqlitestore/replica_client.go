package sqlitestore

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/objstore"
)

const replicaClientType = "nfs4s3"

// replicaClient stores the LTX files of Litestream in an objstore.Store.
//
// Only one writer ever writes below root, because each writer generation has
// its own. A level 0 file holds one transaction, is named after it, and is
// never rewritten, so it is created with If-None-Match. That is what stops a
// writer that was replaced: the process that takes over creates the next
// level 0 file itself, empty, before it restores (see seal).
//
// Higher levels and snapshots may be rewritten, when Litestream retries a
// compaction, so nothing stops a replaced writer there.
//
// With a pipeline, WriteLTXFile returns for a level 0 file before the file is
// in the store: the upload goes on in the background, is tried until it is
// through, and the caller learns of it through the uploads it passed in the
// context. Up to as many are on their way as the pipeline has slots, so they
// arrive in any order. Until one has arrived, the client answers for it as if
// it had: Litestream is not to upload it again.
type replicaClient struct {
	store  objstore.Store
	root   string
	logger *slog.Logger
	// links are the directories that root continues, the oldest first.
	// Their files are listed and read as if they were in root, up to the
	// last transaction of each; nothing is written to them or deleted
	// from them.
	links []chainLink
	// after is the last transaction of the directories that root
	// continues, for a client that does not list them: the files of
	// root begin with the transaction after it.
	after ltx.TXID
	// seen is the last listing: it tells where a file is.
	seen *listing
	// spill is a local directory for the files that are too large to be
	// read into memory, or empty.
	spill string

	// What a pipeline needs, set by startPipeline.
	pipeline atomic.Bool
	slots    chan struct{}
	stop     <-chan struct{}
	retry    time.Duration

	mu      sync.Mutex
	pending map[string]*upload

	// final, if set, is what the directory holds for good: it is sealed,
	// and nothing that can be read is added to it. Listings are answered
	// from it.
	final *listing

	// What a follower needs, set by startReadAhead: see fetchAhead.
	ahead     context.Context
	fetched   map[string]*fetch
	next      []*ltx.FileInfo
	taken     ltx.TXID
	fetchSlot chan struct{}
}

// chainLink is a directory that another continues.
type chainLink struct {
	root string
	last ltx.TXID
}

// chainLinks are the links of a head as a client takes them.
func chainLinks(prefix string, chain []link) []chainLink {
	var links []chainLink
	for _, l := range chain {
		links = append(links, chainLink{root: generationRoot(prefix, l.Generation), last: ltx.TXID(l.Last)})
	}
	return links
}

// headClient reads the replica that a head names.
func headClient(store objstore.Store, prefix string, h head, logger *slog.Logger) *replicaClient {
	c := newReplicaClient(store, generationRoot(prefix, h.Data), logger)
	c.links = chainLinks(prefix, h.Chain)
	return c
}

// fetch is a level 0 file that is read ahead of its use.
type fetch struct {
	done chan struct{}
	data []byte
	err  error
}

const (
	// readAheadFiles is how many level 0 files a follower holds ahead
	// of the one it applies, and readAheadRequests how many it reads at
	// a time.
	readAheadFiles    = 64
	readAheadRequests = 16
)

// startReadAhead makes the client read level 0 files before they are asked
// for, until ctx ends: those after the transaction that the follower has
// applied already.
//
// A follower applies the files of the writer one after the other, and each
// is a request. One at a time, it keeps up with as many commits a second as
// a request takes, and what it is behind when it takes over costs a request
// for each commit. The files are small, so the next ones are read at the
// same time and kept in memory.
func (c *replicaClient) startReadAhead(ctx context.Context, applied ltx.TXID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ahead = ctx
	c.taken = applied
	c.fetched = make(map[string]*fetch)
	c.fetchSlot = make(chan struct{}, readAheadRequests)
}

// fetchAhead notes the level 0 files that a listing found, in their order,
// and begins to read the first of them.
func (c *replicaClient) fetchAhead(infos []*ltx.FileInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ahead == nil {
		return
	}
	c.next = c.next[:0]
	listed := make(map[string]bool, len(infos))
	for _, info := range infos {
		// The last file that was applied is listed again.
		if info.MaxTXID <= c.taken || info.Size > maxBufferedLTX {
			continue
		}
		c.next = append(c.next, info)
		listed[c.keyOf(0, info.MinTXID, info.MaxTXID)] = true
	}
	for key := range c.fetched {
		if !listed[key] {
			delete(c.fetched, key)
		}
	}
	c.fillAhead()
}

// fillAhead begins to read the next files, up to as many as are held. The
// caller holds mu.
func (c *replicaClient) fillAhead() {
	for len(c.next) > 0 && len(c.fetched) < readAheadFiles {
		info := c.next[0]
		c.next = c.next[1:]
		key := c.keyOf(0, info.MinTXID, info.MaxTXID)
		// A listing names what is held already, and what was taken
		// since.
		if _, ok := c.fetched[key]; ok || info.MaxTXID <= c.taken {
			continue
		}
		f := &fetch{done: make(chan struct{})}
		c.fetched[key] = f
		go func() {
			defer close(f.done)
			select {
			case c.fetchSlot <- struct{}{}:
				defer func() { <-c.fetchSlot }()
			case <-c.ahead.Done():
				f.err = c.ahead.Err()
				return
			}
			rc, _, err := c.store.Get(c.ahead, key)
			if err != nil {
				f.err = err
				return
			}
			defer rc.Close()
			f.data, f.err = io.ReadAll(rc)
		}()
	}
}

// takeAhead returns a level 0 file that was read ahead, or nil: then it is
// read as any file.
func (c *replicaClient) takeAhead(ctx context.Context, key string, maxTXID ltx.TXID) []byte {
	c.mu.Lock()
	f := c.fetched[key]
	if f != nil {
		delete(c.fetched, key)
		c.taken = max(c.taken, maxTXID)
		c.fillAhead()
	}
	c.mu.Unlock()
	if f == nil {
		return nil
	}
	select {
	case <-f.done:
	case <-ctx.Done():
		return nil
	}
	if f.err != nil {
		return nil
	}
	return f.data
}

// upload is a level 0 file on its way to the store.
type upload struct {
	key  string
	info ltx.FileInfo
	data []byte
	// done is closed when the upload is over, and err is set by then:
	// nil, ErrPreconditionFailed if something else is in its place, or
	// what the last attempt failed with when the client was stopped.
	done chan struct{}
	err  error
}

// uploads is what one sync wrote, see Store.sync.
type uploads struct {
	mu      sync.Mutex
	created int       // level 0 files, created only if they did not exist
	other   int       // what else was written
	pending []*upload // those of created that are still on their way
}

func (u *uploads) add(level int, up *upload) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if level != 0 {
		u.other++
		return
	}
	u.created++
	if up != nil {
		u.pending = append(u.pending, up)
	}
}

type uploadsKey struct{}

func withUploads(ctx context.Context, u *uploads) context.Context {
	return context.WithValue(ctx, uploadsKey{}, u)
}

var _ litestream.ReplicaClient = (*replicaClient)(nil)

func newReplicaClient(store objstore.Store, root string, logger *slog.Logger) *replicaClient {
	return &replicaClient{store: store, root: root, logger: logger, pending: make(map[string]*upload)}
}

func (c *replicaClient) Type() string { return replicaClientType }

func (c *replicaClient) Init(ctx context.Context) error { return nil }

func (c *replicaClient) SetLogger(logger *slog.Logger) { c.logger = logger }

// startPipeline lets up to n level 0 files be on their way at a time. They
// are given up when stop is closed.
func (c *replicaClient) startPipeline(n int, retry time.Duration, stop <-chan struct{}) {
	c.slots = make(chan struct{}, n)
	c.stop = stop
	c.retry = retry
	c.pipeline.Store(true)
}

// listing is what a replica directory holds, with the directories that it
// continues.
type listing struct {
	// files are the files of every level, without the level 0 files
	// that cannot be read: those behind a gap.
	files []*ltx.FileInfo
	// last is the last transaction that can be read.
	last ltx.TXID
	// sealed is whether the file after it is a seal.
	sealed bool
	// elsewhere are the files that are in a directory of the chain, by
	// their path below a directory, with that directory.
	elsewhere map[string]string
	// snapshot is whether the directory itself, without those of the
	// chain, holds a snapshot: then it holds everything.
	snapshot bool
}

// keyOf is the key of a file: in the directory of the chain where the last
// listing found it, or else in the own directory. The caller holds mu.
func (c *replicaClient) keyOf(level int, minTXID, maxTXID ltx.TXID) string {
	l := c.seen
	if c.final != nil {
		l = c.final
	}
	if l != nil {
		if root, ok := l.elsewhere[litestream.LTXFilePath("", level, minTXID, maxTXID)]; ok {
			return litestream.LTXFilePath(root, level, minTXID, maxTXID)
		}
	}
	return litestream.LTXFilePath(c.root, level, minTXID, maxTXID)
}

// key is keyOf for a caller that does not hold mu.
func (c *replicaClient) key(level int, minTXID, maxTXID ltx.TXID) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.keyOf(level, minTXID, maxTXID)
}

// list reads a replica directory.
//
// Level 0 files can arrive out of order (see the pipeline), and a writer can
// stop with one missing in the middle. What comes after the gap was not
// acknowledged, because a commit waits for the files before its own; and it
// cannot be read, because the missing one never comes: the process that
// takes over seals its place. So those files are left out. An empty object
// is a seal and no file.
func (c *replicaClient) list(ctx context.Context) (*listing, error) {
	if c.final != nil {
		return c.final, nil
	}
	l := listing{last: c.after}
	var level0 []*ltx.FileInfo
	seals := make(map[ltx.TXID]bool)
	seen := make(map[string]bool)
	add := func(level int, info *ltx.FileInfo) {
		if level != 0 {
			l.files = append(l.files, info)
			l.last = max(l.last, info.MaxTXID)
			return
		}
		level0 = append(level0, info)
	}
	scan := func(root string, own bool, last ltx.TXID) error {
		prefix := litestream.LTXDir(root) + "/"
		for obj, err := range c.store.List(ctx, prefix) {
			if err != nil {
				return err
			}
			level, err := strconv.Atoi(path.Base(path.Dir(obj.Key)))
			if err != nil {
				continue
			}
			minTXID, maxTXID, err := ltx.ParseFilename(path.Base(obj.Key))
			if err != nil {
				continue
			}
			switch {
			case obj.Size == 0:
				if own {
					seals[minTXID] = true
				}
				continue
			case own:
				seen[obj.Key] = true
				l.snapshot = l.snapshot || level == litestream.SnapshotLevel
			case maxTXID > last:
				// Not acknowledged, and the directory that
				// continues this one has other transactions
				// in its place.
				continue
			default:
				if l.elsewhere == nil {
					l.elsewhere = make(map[string]string)
				}
				l.elsewhere[litestream.LTXFilePath("", level, minTXID, maxTXID)] = root
			}
			add(level, &ltx.FileInfo{
				Level:     level,
				MinTXID:   minTXID,
				MaxTXID:   maxTXID,
				Size:      obj.Size,
				CreatedAt: obj.LastModified.UTC(),
			})
		}
		return nil
	}
	// The directories of the chain are listed every time: the writer of
	// one, as long as it does not know that it was replaced, compacts
	// and removes what it compacted.
	for _, link := range c.links {
		if err := scan(link.root, false, link.last); err != nil {
			return nil, err
		}
	}
	if err := scan(c.root, true, 0); err != nil {
		return nil, err
	}
	// What is on its way counts as there, for the writer itself.
	c.mu.Lock()
	for key, up := range c.pending {
		if !seen[key] {
			info := up.info
			add(0, &info)
		}
	}
	c.mu.Unlock()

	slices.SortFunc(level0, func(a, b *ltx.FileInfo) int { return cmp.Compare(a.MinTXID, b.MinTXID) })
	for _, info := range level0 {
		if info.MinTXID > l.last+1 {
			break
		}
		l.files = append(l.files, info)
		l.last = max(l.last, info.MaxTXID)
	}
	l.sealed = seals[l.last+1]
	c.mu.Lock()
	c.seen = &l
	c.mu.Unlock()
	return &l, nil
}

func (c *replicaClient) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	l, err := c.list(ctx)
	if err != nil {
		return nil, err
	}
	var infos []*ltx.FileInfo
	for _, info := range l.files {
		if info.Level == level && info.MinTXID >= seek {
			infos = append(infos, info)
		}
	}
	slices.SortFunc(infos, func(a, b *ltx.FileInfo) int {
		return cmp.Or(cmp.Compare(a.MinTXID, b.MinTXID), cmp.Compare(a.MaxTXID, b.MaxTXID))
	})
	if level == 0 {
		c.fetchAhead(infos)
	}
	return ltx.NewFileInfoSliceIterator(infos), nil
}

// waiting returns the upload of a key that is still on its way.
func (c *replicaClient) waiting(key string) *upload {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pending[key]
}

// maxBufferedLTX is the size up to which OpenLTXFile reads a file into
// memory. A larger one goes to the local disk.
const maxBufferedLTX = 1 << 20

// spillToDisk copies a file to the local disk and returns it from there. The
// local file has no name any more, so it goes when it is closed.
func spillToDisk(dir, key string, rc io.ReadCloser) (io.ReadCloser, error) {
	defer rc.Close()
	f, err := os.CreateTemp(dir, "ltx-*")
	if err != nil {
		return nil, fmt.Errorf("sqlitestore: keep ltx file %s: %w", key, err)
	}
	if err := os.Remove(f.Name()); err != nil {
		f.Close()
		return nil, fmt.Errorf("sqlitestore: keep ltx file %s: %w", key, err)
	}
	if _, err := io.Copy(f, rc); err != nil {
		f.Close()
		return nil, fmt.Errorf("read ltx file %s: %w", key, err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, fmt.Errorf("sqlitestore: keep ltx file %s: %w", key, err)
	}
	return f, nil
}

func (c *replicaClient) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	key := c.key(level, minTXID, maxTXID)
	if up := c.waiting(key); up != nil {
		data := up.data[min(max(offset, 0), int64(len(up.data))):]
		if size > 0 {
			data = data[:min(size, int64(len(data)))]
		}
		return io.NopCloser(bytes.NewReader(data)), nil
	}
	if level == 0 && offset == 0 && size <= 0 {
		if data := c.takeAhead(ctx, key, maxTXID); data != nil {
			return io.NopCloser(bytes.NewReader(data)), nil
		}
	}
	var rc io.ReadCloser
	var err error
	if offset == 0 && size <= 0 {
		var info objstore.ObjectInfo
		rc, info, err = c.store.Get(ctx, key)
		// A restore opens every file of its plan before it reads the
		// first, and a commit is a file: after many commits that is a
		// request held open for each of them, more than there are
		// connections. So take the file in and let the request go.
		switch {
		case err != nil:
		case info.Size <= maxBufferedLTX:
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return nil, fmt.Errorf("read ltx file %s: %w", key, err)
			}
			return io.NopCloser(bytes.NewReader(data)), nil
		case c.spill != "":
			return spillToDisk(c.spill, key, rc)
		}
	} else {
		if size <= 0 {
			size = math.MaxInt64 - offset
		}
		rc, err = c.store.GetRange(ctx, key, offset, size)
	}
	if errors.Is(err, objstore.ErrNotFound) {
		return nil, os.ErrNotExist
	}
	return rc, err
}

func (c *replicaClient) WriteLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	key := litestream.LTXFilePath(c.root, level, minTXID, maxTXID)
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read ltx file %s: %w", key, err)
	}
	hdr, _, err := ltx.PeekHeader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("peek ltx header of %s: %w", key, err)
	}

	info := &ltx.FileInfo{
		Level:     level,
		MinTXID:   minTXID,
		MaxTXID:   maxTXID,
		Size:      int64(len(data)),
		CreatedAt: time.UnixMilli(hdr.Timestamp).UTC(),
	}
	u, _ := ctx.Value(uploadsKey{}).(*uploads)
	if level == 0 && u != nil && c.pipeline.Load() {
		// Only a sync that waits for its uploads may leave them behind.
		up, err := c.start(ctx, key, info, data)
		if err != nil {
			return nil, err
		}
		u.add(level, up)
		return info, nil
	}
	if err := c.put(ctx, key, data, level == 0); err != nil {
		return nil, err
	}
	if u != nil {
		u.add(level, nil)
	}
	c.logger.Debug("ltx file written", "key", key, "size", len(data))
	return info, nil
}

func (c *replicaClient) put(ctx context.Context, key string, data []byte, create bool) error {
	_, err := c.store.Put(ctx, key, bytes.NewReader(data), objstore.PutOptions{IfNoneMatch: create})
	if errors.Is(err, objstore.ErrPreconditionFailed) && c.sameContent(ctx, key, data) {
		// Our own earlier attempt reached the store although it was
		// reported as failed.
		err = nil
	}
	return err
}

// start begins the upload of a level 0 file and returns once it has a slot.
// A file that is on its way already is not uploaded twice.
func (c *replicaClient) start(ctx context.Context, key string, info *ltx.FileInfo, data []byte) (*upload, error) {
	if up := c.waiting(key); up != nil {
		return up, nil
	}
	select {
	case c.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.stop:
		return nil, metastore.ErrClosed
	}
	up := &upload{key: key, info: *info, data: data, done: make(chan struct{})}
	c.mu.Lock()
	c.pending[key] = up
	c.mu.Unlock()
	go func() {
		up.err = c.finish(up)
		c.mu.Lock()
		delete(c.pending, key)
		c.mu.Unlock()
		close(up.done)
		<-c.slots
	}()
	return up, nil
}

// finish uploads until the file is in the store, something else is in its
// place, or the client is stopped.
func (c *replicaClient) finish(up *upload) error {
	wait := c.retry
	for {
		err := c.put(context.Background(), up.key, up.data, true)
		if err == nil || errors.Is(err, objstore.ErrPreconditionFailed) {
			if err == nil {
				c.logger.Debug("ltx file written", "key", up.key, "size", len(up.data))
			}
			return err
		}
		c.logger.Warn("failed to upload a commit, retrying", "key", up.key, "error", err, "wait", wait)
		select {
		case <-c.stop:
			return fmt.Errorf("%w before the commit was persisted: %w", metastore.ErrClosed, err)
		case <-time.After(wait):
		}
		wait = min(2*wait, maxRetryInterval)
	}
}

func (c *replicaClient) sameContent(ctx context.Context, key string, data []byte) bool {
	rc, info, err := c.store.Get(ctx, key)
	if err != nil {
		return false
	}
	defer rc.Close()
	if info.Size != int64(len(data)) {
		return false
	}
	stored, err := io.ReadAll(rc)
	return err == nil && bytes.Equal(stored, data)
}

// sealAttempts bounds how often seal lists the directory again.
const sealAttempts = 10

// seal keeps the writer of a replica directory from adding to it: it creates
// the level 0 file that the writer would create next, empty. A commit of
// that writer then fails at its upload, with no need to look at the head.
//
// The next file is the one after the last transaction that can be read, see
// list. If the writer creates it first, the seal fails and is tried after
// that file. A seal that is there already, left by a process that stopped
// before it became the writer, does as well.
func seal(ctx context.Context, c *replicaClient) error {
	store, root := c.store, c.root
	var last error
	for range sealAttempts {
		l, err := c.list(ctx)
		if err != nil {
			return fmt.Errorf("sqlitestore: list %s: %w", root, err)
		}
		switch {
		case l.sealed:
			return nil
		case l.last == 0:
			// Not even a snapshot: a later writer has restored from
			// here, published, and removed the directory, or it
			// never held one.
			return fmt.Errorf("sqlitestore: seal %s: the replica holds no files", root)
		}
		key := litestream.LTXFilePath(root, 0, l.last+1, l.last+1)
		_, err = store.Put(ctx, key, bytes.NewReader(nil), objstore.PutOptions{IfNoneMatch: true})
		if err == nil {
			return nil
		}
		// Either the writer created the file first, or what became of
		// the request is unknown. The next listing tells.
		last = err
	}
	return fmt.Errorf("sqlitestore: seal %s: %w", root, last)
}

// isSeal reports whether an object below the generations is a seal.
func isSeal(obj objstore.ObjectInfo) bool {
	_, _, err := ltx.ParseFilename(path.Base(obj.Key))
	return err == nil && obj.Size == 0
}

func (c *replicaClient) DeleteLTXFiles(ctx context.Context, a []*ltx.FileInfo) error {
	for _, info := range a {
		key := c.key(info.Level, info.MinTXID, info.MaxTXID)
		if !strings.HasPrefix(key, c.root+"/") {
			// In a directory of the chain, which goes as a whole
			// when the chain is cut.
			continue
		}
		if up := c.waiting(key); up != nil {
			// Deleted now, it would arrive afterwards and stay.
			select {
			case <-up.done:
			case <-c.stop:
				return metastore.ErrClosed
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if err := c.store.Delete(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

func (c *replicaClient) DeleteAll(ctx context.Context) error {
	for obj, err := range c.store.List(ctx, c.root+"/") {
		if err != nil {
			return err
		}
		if err := c.store.Delete(ctx, obj.Key); err != nil {
			return err
		}
	}
	return nil
}
