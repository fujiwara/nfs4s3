package vfs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/fujiwara/nfs4s3/internal/metastore"
)

// The operations that are not idempotent (Remove, Rename, Link, Mkdir,
// Symlink, Mknod) can be made safe to request twice. A server on top of the
// file system that cannot tell whether a request of its client was carried
// out before, because it restarted since, names the request with a Once.
// The operation then stores its result in the commit of its change, and a
// second execution finds the result and changes nothing.
//
// Only an operation that changed something leaves a record. One that failed
// is executed again when it is requested again: it did nothing the first
// time, and nobody was told its result.

// Once names a request for an operation.
type Once struct {
	// ID is where the record of the operation is kept. A later
	// operation with the same ID replaces it, so the server reuses IDs
	// for requests of which only the last can come again.
	ID []byte
	// Tag tells the request from the others that used the ID. A record
	// with another tag is not of this request.
	Tag []byte
	// Replay says that the request may have been carried out already:
	// the operation looks for its record first. Without it the record
	// is only written, which costs no read.
	Replay bool
}

type onceKey struct{}

// WithOnce returns a context whose operations are named by o.
func WithOnce(ctx context.Context, o Once) context.Context {
	return context.WithValue(ctx, onceKey{}, &o)
}

func onceOf(ctx context.Context) *Once {
	o, _ := ctx.Value(onceKey{}).(*Once)
	return o
}

func onceRecordKey(id []byte) []byte {
	return append([]byte{kindOnce}, id...)
}

// maxOnceTag bounds a tag, whose length is stored in a byte.
const maxOnceTag = 255

// onceResult returns the stored result of the operation that ctx names, if
// the operation is a replay and was carried out before.
func (fs *FS) onceResult(ctx context.Context) ([]byte, bool, error) {
	o := onceOf(ctx)
	if o == nil || !o.Replay {
		return nil, false, nil
	}
	value, err := fs.meta.Get(ctx, onceRecordKey(o.ID))
	if err != nil || value == nil {
		return nil, false, err
	}
	if len(value) < 1 || len(value) < 1+int(value[0]) {
		return nil, false, fmt.Errorf("vfs: the record of a request cannot be decoded")
	}
	tag, result := value[1:1+int(value[0])], value[1+int(value[0]):]
	if !bytes.Equal(tag, o.Tag) {
		// Of an earlier request with the same ID.
		return nil, false, nil
	}
	return result, true, nil
}

// putOnce adds the record of the operation that ctx names to the batch that
// commits its change.
func putOnce(ctx context.Context, b *metastore.Batch, result []byte) error {
	o := onceOf(ctx)
	if o == nil {
		return nil
	}
	if len(o.Tag) > maxOnceTag {
		return fmt.Errorf("vfs: the tag of a request has %d bytes, more than %d", len(o.Tag), maxOnceTag)
	}
	value := make([]byte, 0, 1+len(o.Tag)+len(result))
	value = append(value, byte(len(o.Tag)))
	value = append(value, o.Tag...)
	value = append(value, result...)
	b.Put(onceRecordKey(o.ID), value)
	return nil
}

// OnceRecord is the stored record of a request: what WithOnce named it.
type OnceRecord struct {
	ID  []byte
	Tag []byte
}

// OnceRecords returns the records of all requests.
func (fs *FS) OnceRecords(ctx context.Context) ([]OnceRecord, error) {
	var records []OnceRecord
	err := fs.scan(ctx, []byte{kindOnce}, nil, func(kv metastore.KV) (bool, error) {
		if len(kv.Value) < 1 || len(kv.Value) < 1+int(kv.Value[0]) {
			return false, fmt.Errorf("vfs: the record of a request cannot be decoded")
		}
		records = append(records, OnceRecord{ID: kv.Key[1:], Tag: kv.Value[1 : 1+int(kv.Value[0])]})
		return true, nil
	})
	return records, err
}

// DeleteOnceRecords removes the records whose ID begins with one of the
// prefixes: those of requests that cannot come again.
func (fs *FS) DeleteOnceRecords(ctx context.Context, prefixes ...[]byte) error {
	var b metastore.Batch
	found := 0
	for _, prefix := range prefixes {
		err := fs.scan(ctx, onceRecordKey(prefix), nil, func(kv metastore.KV) (bool, error) {
			b.Delete(kv.Key)
			found++
			return true, nil
		})
		if err != nil {
			return err
		}
	}
	if found == 0 {
		return nil
	}
	return fs.meta.Commit(ctx, &b)
}

func appendChangeInfo(b []byte, c ChangeInfo) []byte {
	b = binary.BigEndian.AppendUint64(b, c.Before)
	return binary.BigEndian.AppendUint64(b, c.After)
}

const changeInfoSize = 16

func decodeChangeInfo(b []byte) ChangeInfo {
	return ChangeInfo{Before: binary.BigEndian.Uint64(b), After: binary.BigEndian.Uint64(b[8:])}
}

// decodeOnceChanges reads the stored result of an operation that returns n
// ChangeInfo.
func decodeOnceChanges(result []byte, n int) ([]ChangeInfo, error) {
	if len(result) != n*changeInfoSize {
		return nil, fmt.Errorf("vfs: the record of a request has %d bytes, want %d", len(result), n*changeInfoSize)
	}
	out := make([]ChangeInfo, n)
	for i := range out {
		out[i] = decodeChangeInfo(result[i*changeInfoSize:])
	}
	return out, nil
}

// The stored result of a create: the inode, enough of it to make a file
// handle, and the change of the directory.
const onceCreateSize = 8 + 4 + 1 + changeInfoSize

func encodeOnceCreate(n *inode, cinfo ChangeInfo) []byte {
	b := binary.BigEndian.AppendUint64(make([]byte, 0, onceCreateSize), n.Ino)
	b = binary.BigEndian.AppendUint32(b, n.Generation)
	b = append(b, byte(n.Type))
	return appendChangeInfo(b, cinfo)
}

// onceCreated returns what a create that was carried out before returned:
// the attributes of what it made, as they are now.
func (fs *FS) onceCreated(ctx context.Context, result []byte) (Attr, ChangeInfo, error) {
	if len(result) != onceCreateSize {
		return Attr{}, ChangeInfo{}, fmt.Errorf("vfs: the record of a request has %d bytes, want %d", len(result), onceCreateSize)
	}
	made := Attr{Ino: binary.BigEndian.Uint64(result), Generation: binary.BigEndian.Uint32(result[8:]), Type: FileType(result[12])}
	cinfo := decodeChangeInfo(result[13:])
	n, err := fs.getInode(ctx, made.Ino)
	if err == nil && n.Generation == made.Generation {
		return n.attr(), cinfo, nil
	}
	if err != nil && !errors.Is(err, ErrStale) {
		return Attr{}, ChangeInfo{}, err
	}
	// It was removed since. The request still made it.
	return made, cinfo, nil
}
