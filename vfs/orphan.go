package vfs

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/fujiwara/nfs4s3/metastore"
)

func orphanKey(ino uint64) []byte {
	return binary.BigEndian.AppendUint64([]byte{kindOrphan}, ino)
}

func (fs *FS) held(ino uint64) bool {
	fs.holdMu.Lock()
	defer fs.holdMu.Unlock()
	return fs.holds[ino] > 0
}

// Hold marks a file as open. Until the matching Release, removing its last
// name leaves the file in place, with a link count of zero, so that it can
// still be read and written. It returns ErrStale if the file is gone.
func (fs *FS) Hold(ctx context.Context, ino uint64) error {
	// The lock keeps a removal from deciding while the hold is taken.
	defer fs.rlock(ino)()
	if _, err := fs.getInode(ctx, ino); err != nil {
		return err
	}
	fs.holdMu.Lock()
	fs.holds[ino]++
	fs.holdMu.Unlock()
	return nil
}

// CreateUnnamed creates a regular file that has no name, for a temporary
// file (O_TMPFILE), with the owner and the group a file created in dir
// would get. It is held as by Hold: the matching Release deletes it, unless
// Link has given it a name by then. A file left without a name when the
// process stops is deleted by ReclaimOrphans.
func (fs *FS) CreateUnnamed(ctx context.Context, cred Cred, dir uint64, mode uint32) (Attr, error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return Attr{}, err
	}
	if fs.readOnly(cred) {
		return Attr{}, ErrReadOnly
	}
	// Reserve the number before taking the lock: it may need a commit.
	ino, err := fs.allocIno(ctx)
	if err != nil {
		return Attr{}, err
	}
	defer fs.lock(dir, ino)()
	d, err := fs.getDir(ctx, dir)
	if err != nil {
		return Attr{}, err
	}
	if d.Role != RolePlain {
		return Attr{}, ErrInvalid
	}
	if err := checkAccess(cred, d, AccessWrite|AccessExecute); err != nil {
		return Attr{}, err
	}
	now := fs.now()
	n := &inode{
		Ino: ino, Type: TypeRegular, Mode: mode & modeAll, UID: cred.UID, GID: cred.GID,
		Generation: newGeneration(), Atime: now, Mtime: now, Ctime: now, Change: fs.nextChange(),
	}
	if d.Mode&ModeSetGID != 0 {
		n.GID = d.GID
	}
	if !cred.isRoot() && !cred.inGroup(n.GID) {
		n.Mode &^= ModeSetGID
	}
	release, err := fs.takeFor(ctx, n)
	if err != nil {
		return Attr{}, err
	}
	defer release()
	var b metastore.Batch
	fs.putInode(&b, n)
	// The mark lets a restart find it.
	b.Put(orphanKey(ino), []byte{1})
	if err := fs.commitLazy(ctx, cred, &b); err != nil {
		return Attr{}, err
	}
	fs.holdMu.Lock()
	fs.holds[ino]++
	fs.holdMu.Unlock()
	return n.attr(), nil
}

// Release ends a Hold. The last one deletes the file if it has no name
// left.
func (fs *FS) Release(ctx context.Context, ino uint64) error {
	fs.holdMu.Lock()
	switch n := fs.holds[ino]; {
	case n > 1:
		fs.holds[ino] = n - 1
	case n == 1:
		delete(fs.holds, ino)
	}
	last := fs.holds[ino] == 0
	fs.holdMu.Unlock()
	if !last {
		return nil
	}

	unlock, err := fs.lockWithNamedAttrs(ctx, ino)
	if err != nil {
		return err
	}
	defer unlock()
	if fs.held(ino) {
		// Opened again meanwhile.
		return nil
	}
	n, err := fs.getInode(ctx, ino)
	if errors.Is(err, ErrStale) {
		return nil
	}
	if err != nil {
		return err
	}
	if n.Nlink > 0 {
		return nil
	}
	var b metastore.Batch
	if err := fs.deleteInode(ctx, &b, n); err != nil {
		return err
	}
	b.Delete(orphanKey(ino))
	return fs.meta.Commit(ctx, &b)
}

// ReclaimOrphans deletes the files that were removed while open and never
// released, because the server stopped first. Files that are held are left
// to their Release. It is for whoever holds files to call it, once after a
// start, when those who had files open before had their chance to open
// them again.
func (fs *FS) ReclaimOrphans(ctx context.Context) error {
	var inos []uint64
	err := fs.scan(ctx, []byte{kindOrphan}, nil, func(kv metastore.KV) (bool, error) {
		if len(kv.Key) != 9 {
			return false, fmt.Errorf("%w: orphan key", ErrCorrupt)
		}
		inos = append(inos, binary.BigEndian.Uint64(kv.Key[1:]))
		return true, nil
	})
	if err != nil {
		return err
	}
	for _, ino := range inos {
		if err := fs.reclaimOrphan(ctx, ino); err != nil {
			return err
		}
	}
	return nil
}

func (fs *FS) reclaimOrphan(ctx context.Context, ino uint64) error {
	unlock, err := fs.lockWithNamedAttrs(ctx, ino)
	if err != nil {
		return err
	}
	defer unlock()
	if fs.held(ino) {
		return nil
	}
	var b metastore.Batch
	n, err := fs.getInode(ctx, ino)
	switch {
	case errors.Is(err, ErrStale):
	case err != nil:
		return err
	case n.Nlink == 0:
		if err := fs.deleteInode(ctx, &b, n); err != nil {
			return err
		}
	}
	b.Delete(orphanKey(ino))
	return fs.meta.Commit(ctx, &b)
}
