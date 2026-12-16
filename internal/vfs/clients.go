package vfs

import (
	"context"
	"crypto/sha256"

	"github.com/fujiwara/nfs4s3/internal/metastore"
)

// The file system keeps a set of client records for the server on top of
// it: the names of the clients that may hold state, which is what a server
// needs to know after a restart to let them reclaim it. A record is the
// name and nothing else.

func clientKey(name []byte) []byte {
	sum := sha256.Sum256(name)
	return append([]byte{kindClient}, sum[:16]...)
}

// PutClientRecord durably records a client.
func (fs *FS) PutClientRecord(ctx context.Context, name []byte) error {
	var b metastore.Batch
	b.Put(clientKey(name), name)
	return fs.meta.Commit(ctx, &b)
}

// DeleteClientRecord durably removes the record of a client, if there is
// one.
func (fs *FS) DeleteClientRecord(ctx context.Context, name []byte) error {
	var b metastore.Batch
	b.Delete(clientKey(name))
	return fs.meta.Commit(ctx, &b)
}

// ClientRecords returns the recorded clients.
func (fs *FS) ClientRecords(ctx context.Context) ([][]byte, error) {
	var names [][]byte
	err := fs.scan(ctx, []byte{kindClient}, nil, func(kv metastore.KV) (bool, error) {
		names = append(names, kv.Value)
		return true, nil
	})
	return names, err
}
