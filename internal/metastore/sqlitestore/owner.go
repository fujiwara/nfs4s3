package sqlitestore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/fujiwara/nfs4s3/internal/objstore"
)

// A writer leaves a note in the object store that says where it runs, and
// takes it back when it stops. A process that is about to claim the store
// and finds the note of the writer that the head names does not claim:
// that is what keeps a server that was started by mistake from taking a
// file system away from the one that serves it.
//
// It is no part of what makes a takeover safe: a process that claims in
// spite of the note fences the writer, as before. The note only keeps
// some claims from being made.

// owner is the note of a writer.
type owner struct {
	Writer string `json:"writer"`
	// Node names where the process runs: what the one who starts the
	// servers gave it, or the name of the host. Only processes of one
	// node can tell whether another of them is gone.
	Node string `json:"node"`
	PID  int    `json:"pid"`
	// Boot names the boot of the host, where the system tells: after
	// another boot the process is gone, whoever has its ID now.
	Boot string `json:"boot,omitempty"`
	// Started is when the process claimed the store.
	Started time.Time `json:"started"`
}

// InUseError is the error of a start that found the note of the writer.
type InUseError struct {
	Node    string
	PID     int
	Started time.Time
}

func (e *InUseError) Error() string {
	return fmt.Sprintf("sqlitestore: the store is in use by process %d on the node %s, which started at %s",
		e.PID, e.Node, e.Started.Format(time.RFC3339))
}

func ownerRoot(prefix string) string {
	return prefix + "/owner/"
}

func ownerKey(prefix string, generation uint64) string {
	return fmt.Sprintf("%s%016x", ownerRoot(prefix), generation)
}

// writers are the writers of the stores that this process has open and
// has left notes for. A note with the ID of this process that is of none
// of them is of a process that had the ID before, or of a store that was
// closed and could not take its note back.
var writers sync.Map

// thisOwner is the note of this process as the writer, on the node of
// that name, or of the name of the host when it has none.
func thisOwner(writer, node string) owner {
	if node == "" {
		var err error
		if node, err = os.Hostname(); err != nil {
			node = "unknown"
		}
	}
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return owner{
		Writer: writer, Node: node, PID: os.Getpid(), Boot: strings.TrimSpace(string(boot)),
		Started: time.Now().UTC().Truncate(time.Second),
	}
}

func readOwner(ctx context.Context, store objstore.Store, key string) (o owner, found bool, err error) {
	r, _, err := store.Get(ctx, key)
	if errors.Is(err, objstore.ErrNotFound) {
		return owner{}, false, nil
	}
	if err != nil {
		return owner{}, false, err
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		return owner{}, false, err
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return owner{}, false, fmt.Errorf("sqlitestore: %s: %w", key, err)
	}
	return o, true, nil
}

func writeOwner(ctx context.Context, store objstore.Store, key string, o owner) error {
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	_, err = store.Put(ctx, key, strings.NewReader(string(b)), objstore.PutOptions{})
	return err
}

// gone reports whether the process of a note is known to have ended, which
// only a process of its node can know.
func (o owner) gone(node string) bool {
	me := thisOwner("", node)
	switch {
	case o.Node != me.Node:
		return false
	case o.Boot != me.Boot:
		return true
	case o.PID == me.PID:
		_, open := writers.Load(o.Writer)
		return !open
	}
	// No such process. One that may not be signalled is there.
	return errors.Is(syscall.Kill(o.PID, 0), syscall.ESRCH)
}

// inUse returns an InUseError when the writer that the head names has left
// its note and is not known to have ended.
//
// A writer that stopped took its note back. One that was killed did not:
// on its own node the next start sees that the process is gone, and
// anywhere else the note stands until someone starts without looking.
func inUse(ctx context.Context, store objstore.Store, prefix, node string) error {
	h, _, found, err := readHead(ctx, store, headKey(prefix))
	if err != nil || !found {
		return err
	}
	o, found, err := readOwner(ctx, store, ownerKey(prefix, h.Generation))
	if err != nil || !found || o.Writer != h.Writer || o.gone(node) {
		return err
	}
	return &InUseError{Node: o.Node, PID: o.PID, Started: o.Started}
}

// removeOtherOwners deletes the notes of the writers of the generations
// before keep, which did not take them back because they were killed or
// replaced.
func removeOtherOwners(ctx context.Context, store objstore.Store, prefix string, keep uint64) error {
	root := ownerRoot(prefix)
	for obj, err := range store.List(ctx, root) {
		if err != nil {
			return err
		}
		generation, perr := strconv.ParseUint(strings.TrimPrefix(obj.Key, root), 16, 64)
		if perr != nil || generation >= keep {
			continue
		}
		if err := store.Delete(ctx, obj.Key); err != nil {
			return err
		}
	}
	return nil
}
