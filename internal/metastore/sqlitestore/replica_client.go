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
	"sync"
	"sync/atomic"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/objstore"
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

// listing is what a replica directory holds.
type listing struct {
	// files are the files of every level, without the level 0 files
	// that cannot be read: those behind a gap.
	files []*ltx.FileInfo
	// last is the last transaction that can be read.
	last ltx.TXID
	// sealed is whether the file after it is a seal.
	sealed bool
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
	var l listing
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
	prefix := litestream.LTXDir(c.root) + "/"
	for obj, err := range c.store.List(ctx, prefix) {
		if err != nil {
			return nil, err
		}
		level, err := strconv.Atoi(path.Base(path.Dir(obj.Key)))
		if err != nil {
			continue
		}
		minTXID, maxTXID, err := ltx.ParseFilename(path.Base(obj.Key))
		if err != nil {
			continue
		}
		if obj.Size == 0 {
			seals[minTXID] = true
			continue
		}
		seen[obj.Key] = true
		add(level, &ltx.FileInfo{
			Level:     level,
			MinTXID:   minTXID,
			MaxTXID:   maxTXID,
			Size:      obj.Size,
			CreatedAt: obj.LastModified.UTC(),
		})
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
	key := litestream.LTXFilePath(c.root, level, minTXID, maxTXID)
	if up := c.waiting(key); up != nil {
		data := up.data[min(max(offset, 0), int64(len(up.data))):]
		if size > 0 {
			data = data[:min(size, int64(len(data)))]
		}
		return io.NopCloser(bytes.NewReader(data)), nil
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
func seal(ctx context.Context, store objstore.Store, root string) error {
	c := newReplicaClient(store, root, slog.New(slog.DiscardHandler))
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
		key := litestream.LTXFilePath(c.root, info.Level, info.MinTXID, info.MaxTXID)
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
