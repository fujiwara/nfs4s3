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
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"

	"github.com/fujiwara/nfs4s3/internal/objstore"
)

const replicaClientType = "nfs4s3"

// replicaClient stores the LTX files of Litestream in an objstore.Store.
//
// Only one writer ever writes below root, because each writer generation has
// its own. Level 0 files are still written with If-None-Match as a second
// line of defense: such a file holds one transaction and is never rewritten.
// Higher levels and snapshots may be, when Litestream retries a compaction.
type replicaClient struct {
	store  objstore.Store
	root   string
	logger *slog.Logger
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
		if err != nil || minTXID < seek {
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
