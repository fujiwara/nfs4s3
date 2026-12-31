package sqlitestore

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/objstore"
)

// claimAttempts bounds how often a writer retries to replace the head while
// other writers are replacing it too.
const claimAttempts = 16

// head is the object that names the writer of a store. Whoever replaced it
// last is the only writer whose commits count.
//
// Every writer generation replicates into a directory of its own, so that
// nothing a fenced writer still does (uploads, compaction, retention) can
// touch the files of its successor.
type head struct {
	// Generation counts the writers that have claimed the store.
	Generation uint64 `json:"generation"`

	// Writer is a random ID of the process that wrote the head.
	Writer string `json:"writer"`

	// Data is the generation whose directory holds the current replica,
	// or zero while there is none. It lags behind Generation while a new
	// writer is still copying the database into its own directory.
	Data uint64 `json:"data"`

	// Chain are the directories that the one of Data continues, the
	// oldest first: the replica is what they hold up to their last
	// transactions, and then what the directory of Data holds. A writer
	// that takes over does not copy the database into its directory; it
	// goes on after the last transaction of the directory before, and
	// cuts the chain once its own directory has a snapshot.
	Chain []link `json:"chain,omitempty"`
}

func (h head) equal(o head) bool {
	return h.Generation == o.Generation && h.Writer == o.Writer && h.Data == o.Data && slices.Equal(h.Chain, o.Chain)
}

// link is a directory that another continues.
type link struct {
	Generation uint64 `json:"generation"`
	// Last is the last transaction that is read from it. What it holds
	// beyond was not acknowledged.
	Last uint64 `json:"last"`
}

func headKey(prefix string) string {
	return prefix + "/writer"
}

func generationsRoot(prefix string) string {
	return prefix + "/gen/"
}

// generationRoot is the replica directory of one writer generation.
func generationRoot(prefix string, generation uint64) string {
	return fmt.Sprintf("%s%016x", generationsRoot(prefix), generation)
}

func newWriterID() string {
	var b [16]byte
	// crypto/rand.Read never fails.
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func readHead(ctx context.Context, store objstore.Store, key string) (h head, etag string, found bool, err error) {
	rc, info, err := store.Get(ctx, key)
	if errors.Is(err, objstore.ErrNotFound) {
		return head{}, "", false, nil
	}
	if err != nil {
		return head{}, "", false, fmt.Errorf("sqlitestore: read head: %w", err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		return head{}, "", false, fmt.Errorf("sqlitestore: read head: %w", err)
	}
	if err := json.Unmarshal(data, &h); err != nil {
		return head{}, "", false, fmt.Errorf("sqlitestore: parse head %s: %w", key, err)
	}
	return h, info.ETag, true, nil
}

func writeHead(ctx context.Context, store objstore.Store, key string, h head, opts objstore.PutOptions) (string, error) {
	data, err := json.Marshal(h)
	if err != nil {
		return "", err
	}
	return store.Put(ctx, key, bytes.NewReader(data), opts)
}

// headWriteAttempts bounds how often a write of the head is sent again
// after a failure that left the head as it was.
const headWriteAttempts = 5

// putHead writes the head under a condition, and finds out what became of
// a write that failed.
//
// A conditional write is not sent again by the object store client when its
// outcome is unknown, such as when the reply was lost: the second attempt
// would fail its condition if the first was carried out. Here that can be
// told apart, because a head names its writer: after a failure the head is
// read. If it is the one that was written, the write was carried out. If
// the condition still holds, it was not, and it is sent again. Otherwise
// another writer replaced the head, which is ErrPreconditionFailed.
func putHead(ctx context.Context, store objstore.Store, key string, h head, opts objstore.PutOptions) (string, error) {
	var err error
	for range headWriteAttempts {
		var etag string
		if etag, err = writeHead(ctx, store, key, h, opts); err == nil {
			return etag, nil
		}
		if ctx.Err() != nil {
			return "", err
		}
		cur, curETag, found, readErr := readHead(ctx, store, key)
		if readErr != nil {
			return "", fmt.Errorf("%w (and then: %w)", err, readErr)
		}
		if found && cur.equal(h) {
			return curETag, nil
		}
		if errors.Is(err, objstore.ErrPreconditionFailed) {
			return "", err
		}
		if found != !opts.IfNoneMatch || curETag != opts.IfMatch {
			return "", fmt.Errorf("%w: the head was replaced after a write of it failed: %w", objstore.ErrPreconditionFailed, err)
		}
	}
	return "", err
}

// claimHead makes this process the writer: it replaces the head with the
// next generation, keeping the pointer to the current replica. From then on
// the previous writer fails its check after every sync.
func claimHead(ctx context.Context, store objstore.Store, key string) (h head, etag string, err error) {
	writer := newWriterID()
	for range claimAttempts {
		cur, curETag, found, err := readHead(ctx, store, key)
		if err != nil {
			return head{}, "", err
		}
		h = head{Generation: cur.Generation + 1, Writer: writer, Data: cur.Data, Chain: cur.Chain}
		opts := objstore.PutOptions{IfNoneMatch: true}
		if found {
			opts = objstore.PutOptions{IfMatch: curETag}
		}
		etag, err = putHead(ctx, store, key, h, opts)
		if err == nil {
			return h, etag, nil
		}
		if !errors.Is(err, objstore.ErrPreconditionFailed) {
			return head{}, "", fmt.Errorf("sqlitestore: claim head: %w", err)
		}
		// Another writer replaced the head in between. Claim on top of it.
	}
	return head{}, "", fmt.Errorf("sqlitestore: claim head: gave up after %d attempts", claimAttempts)
}

// publishHead points the head at the directory of this writer, which
// continues the directories of chain. It fails with ErrFenced when another
// writer has claimed the store since claimHead.
func publishHead(ctx context.Context, store objstore.Store, key string, h head, chain []link, etag string) (head, string, error) {
	h.Data = h.Generation
	h.Chain = chain
	newETag, err := putHead(ctx, store, key, h, objstore.PutOptions{IfMatch: etag})
	if errors.Is(err, objstore.ErrPreconditionFailed) {
		return head{}, "", fmt.Errorf("%w: %w", metastore.ErrFenced, err)
	}
	if err != nil {
		return head{}, "", fmt.Errorf("sqlitestore: publish head: %w", err)
	}
	return h, newETag, nil
}

// removeOtherGenerations deletes the replica directories of the generations
// before keep, except for their seals: a writer of one of them that is still
// running, however long ago it was replaced, must go on failing at its next
// upload. A seal is an empty object, and there is one per start.
//
// A directory of a later generation is that of a process that claimed the
// store after this one, which may be the writer by now: it is not this
// one's to remove. See models/takeover.qnt.
func removeOtherGenerations(ctx context.Context, store objstore.Store, prefix string, keep uint64) (files int, size int64, err error) {
	root := generationsRoot(prefix)
	for obj, err := range store.List(ctx, root) {
		if err != nil {
			return files, size, err
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(obj.Key, root), "/")
		generation, perr := strconv.ParseUint(name, 16, 64)
		if perr != nil || generation >= keep || isSeal(obj) {
			continue
		}
		if err := store.Delete(ctx, obj.Key); err != nil {
			return files, size, err
		}
		files++
		size += obj.Size
	}
	return files, size, nil
}
