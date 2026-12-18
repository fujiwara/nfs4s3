package sqlitestore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path"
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
type replicaClient struct {
	store  objstore.Store
	root   string
	logger *slog.Logger
}

// uploads counts what one sync wrote, see Store.sync.
type uploads struct {
	created atomic.Int64 // level 0 files, created only if they did not exist
	other   atomic.Int64
}

type uploadsKey struct{}

func withUploads(ctx context.Context, u *uploads) context.Context {
	return context.WithValue(ctx, uploadsKey{}, u)
}

var _ litestream.ReplicaClient = (*replicaClient)(nil)

func newReplicaClient(store objstore.Store, root string, logger *slog.Logger) *replicaClient {
	return &replicaClient{store: store, root: root, logger: logger}
}

func (c *replicaClient) Type() string { return replicaClientType }

func (c *replicaClient) Init(ctx context.Context) error { return nil }

func (c *replicaClient) SetLogger(logger *slog.Logger) { c.logger = logger }

func (c *replicaClient) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	var infos []*ltx.FileInfo
	for obj, err := range c.store.List(ctx, litestream.LTXLevelDir(c.root, level)+"/") {
		if err != nil {
			return nil, err
		}
		minTXID, maxTXID, err := ltx.ParseFilename(path.Base(obj.Key))
		if err != nil || minTXID < seek || obj.Size == 0 {
			// An empty object is a seal.
			continue
		}
		infos = append(infos, &ltx.FileInfo{
			Level:     level,
			MinTXID:   minTXID,
			MaxTXID:   maxTXID,
			Size:      obj.Size,
			CreatedAt: obj.LastModified.UTC(),
		})
	}
	return ltx.NewFileInfoSliceIterator(infos), nil
}

func (c *replicaClient) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	key := litestream.LTXFilePath(c.root, level, minTXID, maxTXID)
	var rc io.ReadCloser
	var err error
	if offset == 0 && size <= 0 {
		rc, _, err = c.store.Get(ctx, key)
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

	_, err = c.store.Put(ctx, key, bytes.NewReader(data), objstore.PutOptions{IfNoneMatch: level == 0})
	if errors.Is(err, objstore.ErrPreconditionFailed) && c.sameContent(ctx, key, data) {
		// Our own earlier attempt reached the store although it was
		// reported as failed.
		err = nil
	}
	if err != nil {
		return nil, err
	}
	if u, ok := ctx.Value(uploadsKey{}).(*uploads); ok {
		if level == 0 {
			u.created.Add(1)
		} else {
			u.other.Add(1)
		}
	}
	c.logger.Debug("ltx file written", "key", key, "size", len(data))
	return &ltx.FileInfo{
		Level:     level,
		MinTXID:   minTXID,
		MaxTXID:   maxTXID,
		Size:      int64(len(data)),
		CreatedAt: time.UnixMilli(hdr.Timestamp).UTC(),
	}, nil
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
// The next file is the one after the last transaction in the directory, at
// any level. If the writer creates it first, the seal fails and is tried
// after that file. A seal that is there already, left by a process that
// stopped before it became the writer, does as well.
func seal(ctx context.Context, store objstore.Store, root string) error {
	var last error
	for range sealAttempts {
		var maxTXID, sealed ltx.TXID
		for obj, err := range store.List(ctx, litestream.LTXDir(root)+"/") {
			if err != nil {
				return fmt.Errorf("sqlitestore: list %s: %w", root, err)
			}
			minTXID, txID, err := ltx.ParseFilename(path.Base(obj.Key))
			if err != nil {
				continue
			}
			if obj.Size == 0 {
				sealed = minTXID
			} else {
				maxTXID = max(maxTXID, txID)
			}
		}
		switch {
		case maxTXID == 0 && sealed != 0:
			// Only the seal is left: a later writer has restored from
			// here, published, and removed the directory.
			return fmt.Errorf("%w: the replica %s was removed", metastore.ErrFenced, root)
		case maxTXID == 0:
			return fmt.Errorf("sqlitestore: seal %s: the replica holds no files", root)
		case sealed > maxTXID:
			return nil
		case sealed != 0:
			return fmt.Errorf("sqlitestore: seal %s: transaction %s is beyond the seal at %s", root, maxTXID, sealed)
		}
		key := litestream.LTXFilePath(root, 0, maxTXID+1, maxTXID+1)
		_, err := store.Put(ctx, key, bytes.NewReader(nil), objstore.PutOptions{IfNoneMatch: true})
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
