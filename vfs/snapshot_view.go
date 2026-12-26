package vfs

import (
	"context"
	"io"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/segment"
)

// A view of a snapshot is the file system as the snapshot has it, served
// while the file system itself goes on: a metadata store of its own, which
// is loaded from the metadata of the snapshot and belongs to no file
// system, and the segments where they are. It changes nothing in the
// object store: the file system that Open returns for it refuses every
// change, collects no garbage and makes no snapshots.
//
// The snapshot keeps the segments. Deleting it while a view of it is
// served takes them away from the view, whose reads then fail.

// keyView names the snapshot that a metadata store is a view of.
var keyView = []byte{kindConfig, 'v', 'i', 'e', 'w'}

// viewRestoring is what keyRestoring holds while a view is loaded, so that
// a file system whose restore did not finish is not taken for one.
func viewRestoring(id segment.ID) []byte { return []byte("view " + id.String()) }

// ViewOptions are the options of LoadSnapshotView.
type ViewOptions struct {
	// FSID is the ID of the file system that the snapshot is of.
	FSID string
	// TempDir is where the metadata of the snapshot is kept while it is
	// loaded. Default: the directory for temporary files of the system.
	TempDir string
}

// ViewStats is what LoadSnapshotView did.
type ViewStats struct {
	// Loaded is false when the store had the view already.
	Loaded   bool
	Keys     uint64 // of the metadata
	Segments int    // that the snapshot needs
}

// LoadSnapshotView makes a metadata store a view of a snapshot: Open then
// returns the file system as the snapshot has it, read-only. The store is
// one of its own, empty or left by an earlier call, and not that of the
// file system; it need not be durable. A store that is the view of this
// snapshot already is left as it is, without a look at the object store,
// and one whose loading did not finish is loaded again.
//
// The view is not the file system to its clients: it has an identity of
// its own, so that both can be mounted by one client.
func LoadSnapshotView(ctx context.Context, meta metastore.Store, objs objstore.Store, id segment.ID, opts ViewOptions) (ViewStats, error) {
	stats, err := restoreSnapshot(ctx, meta, objs, id, RestoreOptions{FSID: opts.FSID, TempDir: opts.TempDir}, true)
	return ViewStats{Loaded: stats.Keys != 0, Keys: stats.Keys, Segments: stats.Segments}, err
}

// View returns the snapshot that the file system is a view of, if it is
// one. Such a file system refuses every change.
func (fs *FS) View() (segment.ID, bool) { return fs.viewID, fs.view }

// readOnly reports whether a change by cred is refused whatever the modes
// allow.
func (fs *FS) readOnly(cred Cred) bool { return cred.ReadOnly || fs.view }

// readOnlyObjects is an object store that refuses every change. A view has
// the objects of a file system that is not its own.
type readOnlyObjects struct{ objstore.Store }

func (readOnlyObjects) Put(context.Context, string, io.Reader, objstore.PutOptions) (string, error) {
	return "", ErrReadOnly
}

func (readOnlyObjects) Copy(context.Context, string, string) error { return ErrReadOnly }

func (readOnlyObjects) Delete(context.Context, string) error { return ErrReadOnly }
