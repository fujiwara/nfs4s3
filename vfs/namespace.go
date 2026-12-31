package vfs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/segment"
)

// retries bounds how often an operation starts over because an entry it
// looked up changed before it could lock the inodes involved.
const retries = 16

// GetAttr returns the attributes of an inode.
func (fs *FS) GetAttr(ctx context.Context, ino uint64) (Attr, error) {
	defer fs.rlock(ino)()
	n, err := fs.getInode(ctx, ino)
	if err != nil {
		return Attr{}, err
	}
	return fs.visibleAttr(n), nil
}

// Access returns which of the access bits in mask the credentials have on an
// inode.
func (fs *FS) Access(ctx context.Context, cred Cred, ino uint64, mask uint32) (uint32, error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return 0, err
	}
	defer fs.rlock(ino)()
	n, err := fs.getInode(ctx, ino)
	if err != nil {
		return 0, err
	}
	return permits(cred, n, mask), nil
}

// Lookup returns the attributes of the entry name in a directory.
func (fs *FS) Lookup(ctx context.Context, cred Cred, dir uint64, name string) (Attr, error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return Attr{}, err
	}
	if err := validName(name); err != nil {
		return Attr{}, err
	}
	child, err := fs.lookup(ctx, cred, dir, name)
	if err != nil {
		return Attr{}, err
	}
	attr, err := fs.GetAttr(ctx, child)
	if errors.Is(err, ErrStale) {
		// Removed after the lookup.
		return Attr{}, ErrNotExist
	}
	return attr, err
}

func (fs *FS) lookup(ctx context.Context, cred Cred, dir uint64, name string) (uint64, error) {
	defer fs.rlock(dir)()
	d, err := fs.getDir(ctx, dir)
	if err != nil {
		return 0, err
	}
	if err := checkAccess(cred, d, AccessExecute); err != nil {
		return 0, err
	}
	de, found, err := fs.getDirent(ctx, dir, name)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, ErrNotExist
	}
	return de.Ino, nil
}

// LookupParent returns the attributes of the parent of a directory. The
// parent of the root is the root.
func (fs *FS) LookupParent(ctx context.Context, cred Cred, dir uint64) (Attr, error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return Attr{}, err
	}
	parent, err := func() (uint64, error) {
		defer fs.rlock(dir)()
		d, err := fs.getDir(ctx, dir)
		if err != nil {
			return 0, err
		}
		if err := checkAccess(cred, d, AccessExecute); err != nil {
			return 0, err
		}
		return d.Parent, nil
	}()
	if err != nil {
		return Attr{}, err
	}
	return fs.GetAttr(ctx, parent)
}

// LookupParentWithin is LookupParent for a caller that may see nothing
// above the directory root: the parent of root, and of a directory that is
// not below root, is not there (ErrNotExist). A directory is not below root
// when it was moved out after the caller learned of it.
//
// It holds off the renames that move a directory to another one, so that
// what it finds below root is below root when it answers.
func (fs *FS) LookupParentWithin(ctx context.Context, cred Cred, dir, root uint64) (Attr, error) {
	fs.renameMu.Lock()
	defer fs.renameMu.Unlock()
	if dir == root {
		return Attr{}, ErrNotExist
	}
	// A file has no parent: say so before looking for its ancestors.
	d, err := func() (*inode, error) {
		defer fs.rlock(dir)()
		return fs.getDir(ctx, dir)
	}()
	if err != nil {
		return Attr{}, err
	}
	if d.Role != RolePlain {
		// The directory of the named attributes of a file: its
		// parent is the file, which the caller opened it from.
		return fs.LookupParent(ctx, cred, dir)
	}
	inside, err := fs.isInside(ctx, dir, root)
	if err != nil {
		return Attr{}, err
	}
	if !inside {
		return Attr{}, ErrNotExist
	}
	return fs.LookupParent(ctx, cred, dir)
}

// ReadLink returns the target of a symbolic link.
func (fs *FS) ReadLink(ctx context.Context, ino uint64) (string, error) {
	defer fs.rlock(ino)()
	n, err := fs.getInode(ctx, ino)
	if err != nil {
		return "", err
	}
	if n.Type != TypeSymlink {
		return "", ErrNotSymlink
	}
	return n.Target, nil
}

// Create creates a regular file. When the name already exists, it fails with
// ErrExist if exclusive is set, and otherwise returns the attributes of the
// existing entry with created false, whatever its type.
func (fs *FS) Create(ctx context.Context, cred Cred, dir uint64, name string, mode uint32, exclusive bool) (attr Attr, created bool, cinfo ChangeInfo, err error) {
	return fs.create(ctx, cred, dir, name, &inode{Type: TypeRegular, Mode: mode}, exclusive)
}

// CreateExclusive creates a regular file for a request that carries a
// verifier, which makes the request safe to repeat: when the name exists and
// is a file that a request with the same verifier created, that file is the
// result. The verifier is stored with the file, so this also holds when the
// first request was served before a restart. Any other existing name fails
// with ErrExist.
func (fs *FS) CreateExclusive(ctx context.Context, cred Cred, dir uint64, name string, mode uint32, verifier [VerifierSize]byte) (Attr, ChangeInfo, error) {
	attr, _, cinfo, err := fs.create(ctx, cred, dir, name, &inode{Type: TypeRegular, Mode: mode, Verifier: verifier[:]}, true)
	return attr, cinfo, err
}

// Mkdir creates a directory.
func (fs *FS) Mkdir(ctx context.Context, cred Cred, dir uint64, name string, mode uint32) (Attr, ChangeInfo, error) {
	attr, _, cinfo, err := fs.create(ctx, cred, dir, name, &inode{Type: TypeDirectory, Mode: mode}, true)
	return attr, cinfo, err
}

// Symlink creates a symbolic link to target.
func (fs *FS) Symlink(ctx context.Context, cred Cred, dir uint64, name, target string) (Attr, ChangeInfo, error) {
	if target == "" {
		return Attr{}, ChangeInfo{}, ErrInvalid
	}
	n := &inode{Type: TypeSymlink, Mode: 0o777, Target: target, Size: uint64(len(target))}
	attr, _, cinfo, err := fs.create(ctx, cred, dir, name, n, true)
	return attr, cinfo, err
}

// Mknod creates a FIFO, a socket or a device file.
func (fs *FS) Mknod(ctx context.Context, cred Cred, dir uint64, name string, typ FileType, mode uint32, rdev uint64) (Attr, ChangeInfo, error) {
	switch typ {
	case TypeFIFO, TypeSocket, TypeCharDevice, TypeBlockDevice:
	default:
		return Attr{}, ChangeInfo{}, ErrInvalid
	}
	attr, _, cinfo, err := fs.create(ctx, cred, dir, name, &inode{Type: typ, Mode: mode, Rdev: rdev}, true)
	return attr, cinfo, err
}

func (fs *FS) create(ctx context.Context, cred Cred, dir uint64, name string, n *inode, exclusive bool) (Attr, bool, ChangeInfo, error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return Attr{}, false, ChangeInfo{}, err
	}
	if fs.readOnly(cred) {
		return Attr{}, false, ChangeInfo{}, ErrReadOnly
	}
	if err := validName(name); err != nil {
		return Attr{}, false, ChangeInfo{}, err
	}
	if result, done, err := fs.onceResult(ctx); err != nil {
		return Attr{}, false, ChangeInfo{}, err
	} else if done {
		attr, cinfo, err := fs.onceCreated(ctx, result)
		return attr, true, cinfo, err
	}
	// Reserve the number before taking the lock: it may need a commit.
	ino, err := fs.allocIno(ctx)
	if err != nil {
		return Attr{}, false, ChangeInfo{}, err
	}

	unlock := fs.lock(dir, ino)
	locked := true
	defer func() {
		if locked {
			unlock()
		}
	}()
	d, err := fs.getDir(ctx, dir)
	if err != nil {
		return Attr{}, false, ChangeInfo{}, err
	}
	// Search permission is needed to find out whether the name exists.
	if err := checkAccess(cred, d, AccessExecute); err != nil {
		return Attr{}, false, ChangeInfo{}, err
	}
	if de, found, err := fs.getDirent(ctx, dir, name); err != nil {
		return Attr{}, false, ChangeInfo{}, err
	} else if found {
		if exclusive {
			if n.Verifier == nil {
				return Attr{}, false, ChangeInfo{}, ErrExist
			}
			existing, err := fs.getInode(ctx, de.Ino)
			if errors.Is(err, ErrStale) {
				err = ErrExist
			}
			if err != nil {
				return Attr{}, false, ChangeInfo{}, err
			}
			if existing.Type != TypeRegular || !bytes.Equal(existing.Verifier, n.Verifier) {
				return Attr{}, false, ChangeInfo{}, ErrExist
			}
			return existing.attr(), true, ChangeInfo{Before: d.Change, After: d.Change}, nil
		}
		unlock()
		locked = false
		attr, err := fs.GetAttr(ctx, de.Ino)
		return attr, false, ChangeInfo{Before: d.Change, After: d.Change}, err
	}
	if err := checkAccess(cred, d, AccessWrite); err != nil {
		return Attr{}, false, ChangeInfo{}, err
	}
	switch d.Role {
	case RoleAttrDir:
		if err := fs.newNamedAttr(ctx, d, n); err != nil {
			return Attr{}, false, ChangeInfo{}, err
		}
	case RoleNamedAttr:
		return Attr{}, false, ChangeInfo{}, ErrNotDir
	}

	now := fs.now()
	n.Ino = ino
	n.Mode &= modeAll
	n.UID = cred.UID
	n.GID = cred.GID
	n.Nlink = 1
	n.Generation = newGeneration()
	n.Atime, n.Mtime, n.Ctime = now, now, now
	n.Change = fs.nextChange()
	if d.Mode&ModeSetGID != 0 {
		// Entries of a set-group-ID directory belong to its group, and
		// its subdirectories pass that on.
		n.GID = d.GID
		if n.Type == TypeDirectory {
			n.Mode |= ModeSetGID
		}
	}
	if n.Type != TypeDirectory && !cred.isRoot() && !cred.inGroup(n.GID) {
		n.Mode &^= ModeSetGID
	}
	if n.Type == TypeDirectory {
		if d.Nlink >= MaxLinks {
			return Attr{}, false, ChangeInfo{}, ErrTooManyLink
		}
		n.Nlink = 2
		n.Parent = dir
		d.Nlink++
	}
	if n.Role == RoleNamedAttr {
		n.governs = d.governs
	}
	cinfo := ChangeInfo{Before: d.Change}
	fs.touchModified(d)
	cinfo.After = d.Change

	release, err := fs.takeFor(ctx, n)
	if err != nil {
		return Attr{}, false, ChangeInfo{}, err
	}
	defer release()
	var b metastore.Batch
	fs.putInode(&b, n)
	fs.putInode(&b, d)
	b.Put(direntKey(dir, name), dirent{Ino: ino, Type: n.Type}.encode())
	if err := putOnce(ctx, &b, encodeOnceCreate(n, cinfo)); err != nil {
		return Attr{}, false, ChangeInfo{}, err
	}
	if err := fs.commitLazy(ctx, cred, &b); err != nil {
		return Attr{}, false, ChangeInfo{}, err
	}
	return n.attr(), true, cinfo, nil
}

// Link adds the entry name in a directory for an existing inode.
func (fs *FS) Link(ctx context.Context, cred Cred, ino, dir uint64, name string) (ChangeInfo, error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return ChangeInfo{}, err
	}
	if fs.readOnly(cred) {
		return ChangeInfo{}, ErrReadOnly
	}
	if err := validName(name); err != nil {
		return ChangeInfo{}, err
	}
	if result, done, err := fs.onceResult(ctx); err != nil {
		return ChangeInfo{}, err
	} else if done {
		changes, err := decodeOnceChanges(result, 1)
		if err != nil {
			return ChangeInfo{}, err
		}
		return changes[0], nil
	}
	defer fs.lock(ino, dir)()
	d, err := fs.getDir(ctx, dir)
	if err != nil {
		return ChangeInfo{}, err
	}
	n, err := fs.getInode(ctx, ino)
	if err != nil {
		return ChangeInfo{}, err
	}
	if n.Type == TypeDirectory {
		return ChangeInfo{}, ErrPerm
	}
	// A named attribute has one name, in the directory of its file.
	if n.Role != RolePlain || d.Role != RolePlain {
		return ChangeInfo{}, ErrCrossDevice
	}
	if err := checkAccess(cred, d, AccessWrite|AccessExecute); err != nil {
		return ChangeInfo{}, err
	}
	if _, found, err := fs.getDirent(ctx, dir, name); err != nil {
		return ChangeInfo{}, err
	} else if found {
		return ChangeInfo{}, ErrExist
	}
	var b metastore.Batch
	if n.Nlink == 0 {
		// Removed, and only kept for those who have it open; or made
		// without a name, which the kernel tells apart for a mount of
		// its own and no client of NFS can ask for.
		if !cred.Checked || !fs.held(ino) {
			return ChangeInfo{}, ErrNotExist
		}
		b.Delete(orphanKey(ino))
	}
	if n.Nlink >= MaxLinks {
		return ChangeInfo{}, ErrTooManyLink
	}
	n.Nlink++
	fs.touch(n)
	cinfo := ChangeInfo{Before: d.Change}
	fs.touchModified(d)
	cinfo.After = d.Change

	fs.putInode(&b, n)
	fs.putInode(&b, d)
	b.Put(direntKey(dir, name), dirent{Ino: ino, Type: n.Type}.encode())
	if err := putOnce(ctx, &b, appendChangeInfo(nil, cinfo)); err != nil {
		return ChangeInfo{}, err
	}
	if err := fs.commitLazy(ctx, cred, &b); err != nil {
		return ChangeInfo{}, err
	}
	return cinfo, nil
}

// lockEntries looks up the given entries and locks their directories and the
// inodes they name. Because the inodes are only known after the lookup, it
// looks the entries up again under the locks and starts over if one changed.
// A missing entry is reported with found false.
type entryRef struct {
	dir  uint64
	name string
}

type lockedEntry struct {
	dirent
	found bool
	// attrs are the directory of named attributes of the inode and the
	// attributes in it: they go away with the inode, under their locks.
	attrs []uint64
}

func (e lockedEntry) same(o lockedEntry) bool {
	return e.dirent == o.dirent && e.found == o.found && slices.Equal(e.attrs, o.attrs)
}

func (fs *FS) lockEntries(ctx context.Context, refs ...entryRef) ([]lockedEntry, func(), error) {
	entries := make([]lockedEntry, len(refs))
	read := func() ([]lockedEntry, error) {
		got := make([]lockedEntry, len(refs))
		for i, ref := range refs {
			de, found, err := fs.getDirent(ctx, ref.dir, ref.name)
			if err != nil {
				return nil, err
			}
			got[i] = lockedEntry{dirent: de, found: found}
			if found {
				if got[i].attrs, err = fs.namedAttrInos(ctx, de.Ino); err != nil {
					return nil, err
				}
			}
		}
		return got, nil
	}
	for range retries {
		var err error
		if entries, err = read(); err != nil {
			return nil, nil, err
		}
		inos := make([]uint64, 0, 2*len(refs))
		for i, ref := range refs {
			inos = append(inos, ref.dir)
			if entries[i].found {
				inos = append(inos, entries[i].Ino)
				inos = append(inos, entries[i].attrs...)
			}
		}
		unlock := fs.lock(inos...)
		again, err := read()
		if err != nil {
			unlock()
			return nil, nil, err
		}
		same := true
		for i := range entries {
			same = same && entries[i].same(again[i])
		}
		if same {
			return entries, unlock, nil
		}
		unlock()
	}
	return nil, nil, fmt.Errorf("vfs: directory entries kept changing")
}

// Remove removes the entry name from a directory. The entry may be a file or
// an empty directory.
func (fs *FS) Remove(ctx context.Context, cred Cred, dir uint64, name string) (ChangeInfo, error) {
	return fs.remove(ctx, cred, dir, name, removeAny)
}

// Unlink is Remove for what is not a directory: a directory is ErrIsDir.
func (fs *FS) Unlink(ctx context.Context, cred Cred, dir uint64, name string) (ChangeInfo, error) {
	return fs.remove(ctx, cred, dir, name, removeNonDir)
}

// Rmdir is Remove for a directory: anything else is ErrNotDir.
func (fs *FS) Rmdir(ctx context.Context, cred Cred, dir uint64, name string) (ChangeInfo, error) {
	return fs.remove(ctx, cred, dir, name, removeDir)
}

// What Remove may remove.
const (
	removeAny = iota
	removeNonDir
	removeDir
)

func (fs *FS) remove(ctx context.Context, cred Cred, dir uint64, name string, what int) (ChangeInfo, error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return ChangeInfo{}, err
	}
	if fs.readOnly(cred) {
		return ChangeInfo{}, ErrReadOnly
	}
	if err := validName(name); err != nil {
		return ChangeInfo{}, err
	}
	if result, done, err := fs.onceResult(ctx); err != nil {
		return ChangeInfo{}, err
	} else if done {
		changes, err := decodeOnceChanges(result, 1)
		if err != nil {
			return ChangeInfo{}, err
		}
		return changes[0], nil
	}
	entries, unlock, err := fs.lockEntries(ctx, entryRef{dir, name})
	if err != nil {
		return ChangeInfo{}, err
	}
	defer unlock()
	d, err := fs.getDir(ctx, dir)
	if err != nil {
		return ChangeInfo{}, err
	}
	if err := checkAccess(cred, d, AccessExecute); err != nil {
		return ChangeInfo{}, err
	}
	if !entries[0].found {
		return ChangeInfo{}, ErrNotExist
	}
	if err := checkAccess(cred, d, AccessWrite); err != nil {
		return ChangeInfo{}, err
	}
	n, err := fs.getInode(ctx, entries[0].Ino)
	if err != nil {
		return ChangeInfo{}, err
	}
	if err := checkSticky(cred, d, n); err != nil {
		return ChangeInfo{}, err
	}
	switch isDir := n.Type == TypeDirectory; {
	case what == removeNonDir && isDir:
		return ChangeInfo{}, ErrIsDir
	case what == removeDir && !isDir:
		return ChangeInfo{}, ErrNotDir
	}

	var b metastore.Batch
	b.Delete(direntKey(dir, name))
	if err := fs.unlink(ctx, &b, d, n); err != nil {
		return ChangeInfo{}, err
	}
	cinfo := ChangeInfo{Before: d.Change}
	fs.touchModified(d)
	cinfo.After = d.Change
	fs.putInode(&b, d)
	if err := putOnce(ctx, &b, appendChangeInfo(nil, cinfo)); err != nil {
		return ChangeInfo{}, err
	}
	if err := fs.commitLazy(ctx, cred, &b); err != nil {
		return ChangeInfo{}, err
	}
	return cinfo, nil
}

// unlink adds to the batch what dropping one link to n from the directory d
// takes: the inode goes away with its last link. The caller writes d.
func (fs *FS) unlink(ctx context.Context, b *metastore.Batch, d, n *inode) error {
	if n.Type == TypeDirectory {
		empty, err := fs.isEmptyDir(ctx, n.Ino)
		if err != nil {
			return err
		}
		if !empty {
			return ErrNotEmpty
		}
		d.Nlink--
		return fs.deleteInode(ctx, b, n)
	}
	n.Nlink--
	if n.Nlink > 0 {
		fs.touch(n)
		fs.putInode(b, n)
		return nil
	}
	if fs.held(n.Ino) && n.Role == RolePlain {
		// Someone has the file open: it lives on without a name until
		// they are done. The mark lets a restart find it.
		fs.touch(n)
		fs.putInode(b, n)
		b.Put(orphanKey(n.Ino), []byte{1})
		return nil
	}
	return fs.deleteInode(ctx, b, n)
}

// deleteInode adds the removal of an inode and what it holds to the batch.
func (fs *FS) deleteInode(ctx context.Context, b *metastore.Batch, n *inode) error {
	b.Delete(inodeKey(n.Ino))
	fs.count(b, n, true)
	if err := fs.removeXattrs(ctx, b, n); err != nil {
		return err
	}
	if err := fs.removeNamedAttrs(ctx, b, n); err != nil {
		return err
	}
	if n.Type == TypeRegular {
		// Writes still buffered for the file are discarded by their
		// flush, which finds the inode gone.
		return fs.removeExtents(ctx, b, n, 0)
	}
	return nil
}

func (fs *FS) isEmptyDir(ctx context.Context, ino uint64) (bool, error) {
	kvs, err := fs.meta.Scan(ctx, direntPrefix(ino), nil, 1)
	return len(kvs) == 0, err
}

// flushBeforeReplacing flushes the buffered writes of a file that a rename
// is about to put in the place of another, so that the commit of the flush
// comes before the commit of the rename. That is how a program saves a
// document; without it a crash could leave the name with a file that has
// lost its data, and the old file gone (models/save.qnt).
//
// It is called without the locks of the rename, which a flush takes itself.
// What is written to the file after it has looked is not waited for: that
// write was not finished when the rename was asked for.
func (fs *FS) flushBeforeReplacing(ctx context.Context, from, to entryRef) error {
	moved, found, err := fs.getDirent(ctx, from.dir, from.name)
	if err != nil || !found || moved.Type != TypeRegular {
		return err
	}
	replaced, found, err := fs.getDirent(ctx, to.dir, to.name)
	if err != nil || !found || replaced.Ino == moved.Ino {
		return err
	}
	return fs.flushFile(ctx, moved.Ino, false)
}

// Rename moves an entry, replacing an existing entry of a compatible type at
// the destination.
func (fs *FS) Rename(ctx context.Context, cred Cred, srcDir uint64, srcName string, dstDir uint64, dstName string) (src, dst ChangeInfo, err error) {
	return fs.rename(ctx, cred, srcDir, srcName, dstDir, dstName, false)
}

// RenameNoReplace moves an entry to a name that is free: when the
// destination exists it is ErrExist, also when both names are links to the
// same file. The look and the move are one step: no entry that appears
// meanwhile is replaced.
func (fs *FS) RenameNoReplace(ctx context.Context, cred Cred, srcDir uint64, srcName string, dstDir uint64, dstName string) (src, dst ChangeInfo, err error) {
	return fs.rename(ctx, cred, srcDir, srcName, dstDir, dstName, true)
}

func (fs *FS) rename(ctx context.Context, cred Cred, srcDir uint64, srcName string, dstDir uint64, dstName string, noReplace bool) (src, dst ChangeInfo, err error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return ChangeInfo{}, ChangeInfo{}, err
	}
	if fs.readOnly(cred) {
		return src, dst, ErrReadOnly
	}
	if err := validName(srcName); err != nil {
		return src, dst, err
	}
	if err := validName(dstName); err != nil {
		return src, dst, err
	}
	if result, done, err := fs.onceResult(ctx); err != nil {
		return src, dst, err
	} else if done {
		changes, err := decodeOnceChanges(result, 2)
		if err != nil {
			return src, dst, err
		}
		return changes[0], changes[1], nil
	}
	if !noReplace {
		if err := fs.flushBeforeReplacing(ctx, entryRef{srcDir, srcName}, entryRef{dstDir, dstName}); err != nil {
			return src, dst, err
		}
	}
	if srcDir != dstDir {
		fs.renameMu.Lock()
		defer fs.renameMu.Unlock()
	}
	entries, unlock, err := fs.lockEntries(ctx, entryRef{srcDir, srcName}, entryRef{dstDir, dstName})
	if err != nil {
		return src, dst, err
	}
	defer unlock()

	sd, err := fs.getDir(ctx, srcDir)
	if err != nil {
		return src, dst, err
	}
	dd := sd
	if dstDir != srcDir {
		if dd, err = fs.getDir(ctx, dstDir); err != nil {
			return src, dst, err
		}
	}
	// A named attribute stays with its file, and nothing else gets among
	// the attributes.
	if (sd.Role != RolePlain || dd.Role != RolePlain) && sd != dd {
		return src, dst, ErrCrossDevice
	}
	if err := checkAccess(cred, sd, AccessExecute); err != nil {
		return src, dst, err
	}
	if !entries[0].found {
		return src, dst, ErrNotExist
	}
	if err := checkAccess(cred, sd, AccessWrite); err != nil {
		return src, dst, err
	}
	if err := checkAccess(cred, dd, AccessWrite|AccessExecute); err != nil {
		return src, dst, err
	}
	n, err := fs.getInode(ctx, entries[0].Ino)
	if err != nil {
		return src, dst, err
	}
	if err := checkSticky(cred, sd, n); err != nil {
		return src, dst, err
	}
	if noReplace && entries[1].found {
		return src, dst, ErrExist
	}
	if entries[1].found && entries[1].Ino == n.Ino {
		// Both names are links to the same inode: nothing to do.
		src = ChangeInfo{Before: sd.Change, After: sd.Change}
		dst = ChangeInfo{Before: dd.Change, After: dd.Change}
		return src, dst, nil
	}
	movesDir := n.Type == TypeDirectory && srcDir != dstDir
	if movesDir {
		// Moving a directory rewrites its "..", which needs write
		// permission on it.
		if err := checkAccess(cred, n, AccessWrite); err != nil {
			return src, dst, err
		}
		if inside, err := fs.isInside(ctx, dstDir, n.Ino); err != nil {
			return src, dst, err
		} else if inside {
			return src, dst, ErrInvalid
		}
		if dd.Nlink >= MaxLinks {
			return src, dst, ErrTooManyLink
		}
	}

	var b metastore.Batch
	if entries[1].found {
		victim, err := fs.getInode(ctx, entries[1].Ino)
		if err != nil {
			return src, dst, err
		}
		if err := checkSticky(cred, dd, victim); err != nil {
			return src, dst, err
		}
		switch {
		case n.Type == TypeDirectory && victim.Type != TypeDirectory:
			return src, dst, ErrNotDir
		case n.Type != TypeDirectory && victim.Type == TypeDirectory:
			return src, dst, ErrIsDir
		}
		if err := fs.unlink(ctx, &b, dd, victim); err != nil {
			return src, dst, err
		}
	}
	b.Delete(direntKey(srcDir, srcName))
	b.Put(direntKey(dstDir, dstName), dirent{Ino: n.Ino, Type: n.Type}.encode())
	if movesDir {
		n.Parent = dstDir
		sd.Nlink--
		dd.Nlink++
	}
	fs.touch(n)
	fs.putInode(&b, n)
	before := ChangeInfo{Before: sd.Change}
	fs.touchModified(sd)
	before.After = sd.Change
	fs.putInode(&b, sd)
	after := before
	if dd != sd {
		after = ChangeInfo{Before: dd.Change}
		fs.touchModified(dd)
		after.After = dd.Change
		fs.putInode(&b, dd)
	}
	if err := putOnce(ctx, &b, appendChangeInfo(appendChangeInfo(nil, before), after)); err != nil {
		return src, dst, err
	}
	if err := fs.commitLazy(ctx, cred, &b); err != nil {
		return src, dst, err
	}
	return before, after, nil
}

// isInside reports whether the directory dir is ancestor, or is below it.
// The caller holds renameMu, so no parent pointer changes meanwhile.
func (fs *FS) isInside(ctx context.Context, dir, ancestor uint64) (bool, error) {
	for {
		if dir == ancestor {
			return true, nil
		}
		if dir == RootIno {
			return false, nil
		}
		d, err := fs.getDir(ctx, dir)
		if err != nil {
			return false, err
		}
		dir = d.Parent
	}
}

// SetAttr changes attributes of an inode and returns the new attributes.
func (fs *FS) SetAttr(ctx context.Context, cred Cred, ino uint64, sa SetAttr) (Attr, error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return Attr{}, err
	}
	if fs.readOnly(cred) {
		return Attr{}, ErrReadOnly
	}
	if sa.Size != nil && *sa.Size > MaxFileSize {
		return Attr{}, ErrFileTooBig
	}
	// Keep flushes of the file out while its size or its modification
	// time changes: a flush sets both.
	var buf *fileBuf
	if sa.Size != nil || sa.Mtime != nil || sa.MtimeNow {
		if buf = fs.lockBuffer(ino, false); buf != nil {
			defer fs.unlockBuffer(ino, buf)
		}
	}
	defer fs.lock(ino)()
	n, err := fs.getInode(ctx, ino)
	if err != nil {
		return Attr{}, err
	}
	owner := cred.isRoot() || cred.UID == n.UID
	var b metastore.Batch

	// Also when the owner and the group stay what they are, as on Linux.
	chown := sa.UID != nil || sa.GID != nil
	if (sa.UID != nil || sa.GID != nil) && !owner {
		// Also when the values are those the file has.
		return Attr{}, ErrPerm
	}
	if sa.UID != nil && *sa.UID != n.UID && !cred.isRoot() {
		return Attr{}, ErrPerm
	}
	if sa.GID != nil && *sa.GID != n.GID && !cred.isRoot() && !(cred.UID == n.UID && cred.inGroup(*sa.GID)) {
		return Attr{}, ErrPerm
	}
	if sa.Mode != nil && !owner {
		return Attr{}, ErrPerm
	}
	if (sa.Atime != nil || sa.Mtime != nil) && !owner {
		return Attr{}, ErrPerm
	}
	if (sa.AtimeNow || sa.MtimeNow) && !owner {
		if err := checkAccess(cred, n, AccessWrite); err != nil {
			return Attr{}, err
		}
	}
	if sa.Size != nil {
		switch n.Type {
		case TypeRegular:
		case TypeDirectory:
			return Attr{}, ErrIsDir
		default:
			return Attr{}, ErrInvalid
		}
		if cred.UID != n.UID {
			if err := checkAccess(cred, n, AccessWrite); err != nil {
				return Attr{}, err
			}
		}
	}

	if sa.UID != nil {
		n.UID = *sa.UID
	}
	if sa.GID != nil {
		n.GID = *sa.GID
	}
	// What the file holds goes to the new owner, who may be at a limit.
	release, err := fs.takeFor(ctx, n)
	if err != nil {
		return Attr{}, err
	}
	defer release()
	if chown && n.Type != TypeDirectory {
		n.Mode = clearSetID(n.Mode)
	}
	if sa.Mode != nil {
		n.Mode = *sa.Mode & modeAll
		if !cred.isRoot() && !cred.inGroup(n.GID) {
			n.Mode &^= ModeSetGID
		}
	}
	now := fs.now()
	if sa.Size != nil {
		if buf != nil {
			fs.truncateBuffer(buf, *sa.Size)
		}
		// Tell the reads that copied the buffer of a file before
		// this to start over; see Read. Counting after the buffer
		// was cut is what makes that complete: a read that sees the
		// new count also sees the new buffer. Counted first, a read
		// could take the new count with the old buffer, and lay
		// data from before the truncation over the file after it.
		fs.truncations.Add(1)
		if *sa.Size < n.Size {
			if err := fs.removeExtents(ctx, &b, n, *sa.Size); err != nil {
				return Attr{}, err
			}
		}
		n.Size = *sa.Size
		n.Mtime = now
		if !cred.isRoot() {
			n.Mode = clearSetID(n.Mode)
		}
	}
	switch {
	case sa.Atime != nil:
		n.Atime = sa.Atime.UnixNano()
	case sa.AtimeNow:
		n.Atime = now
	}
	switch {
	case sa.Mtime != nil:
		n.Mtime = sa.Mtime.UnixNano()
	case sa.MtimeNow:
		n.Mtime = now
	}
	if buf != nil && (sa.Size != nil || sa.Mtime != nil || sa.MtimeNow) {
		// The modification time set here is later than the buffered
		// writes, so their flush must leave it alone.
		buf.mu.Lock()
		buf.mtime = false
		buf.mu.Unlock()
	}
	fs.touch(n)
	if sa.Ctime != nil {
		n.Ctime = sa.Ctime.UnixNano()
		fs.setBufferedChangeTime(ino, n.Ctime)
	}
	fs.putInode(&b, n)
	if err := fs.commitLazy(ctx, cred, &b); err != nil {
		return Attr{}, err
	}
	return fs.visibleAttr(n), nil
}

// clearSetID drops the set-user-ID bit, and the set-group-ID bit if the file
// is group-executable, as a write or a change of owner must.
func clearSetID(mode uint32) uint32 {
	mode &^= ModeSetUID
	if mode&0o010 != 0 {
		mode &^= ModeSetGID
	}
	return mode
}

// ReadDir lists a directory. It returns up to limit entries that follow the
// entry with the given cookie, or the first ones for cookie 0, and whether
// the listing is complete. "." and ".." are not listed.
func (fs *FS) ReadDir(ctx context.Context, cred Cred, dir uint64, cookie uint64, limit int) ([]DirEntry, bool, error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return nil, false, err
	}
	if limit <= 0 {
		return nil, false, ErrInvalid
	}
	if cookie > maxNameHash {
		return nil, false, ErrBadCookie
	}
	defer fs.rlock(dir)()
	d, err := fs.getDir(ctx, dir)
	if err != nil {
		return nil, false, err
	}
	if err := checkAccess(cred, d, AccessRead); err != nil {
		return nil, false, err
	}

	// Entries are ordered by the hash of their name, and the cookie of an
	// entry is that hash, so the listing resumes at the next hash.
	prefix := direntPrefix(dir)
	var start []byte
	if cookie >= minNameHash {
		start = direntHashPrefix(dir, cookie+1)
	}
	kvs, err := fs.meta.Scan(ctx, prefix, start, limit+1)
	if err != nil {
		return nil, false, err
	}
	eof := len(kvs) <= limit
	if !eof {
		// Names whose hashes collide share a cookie, so they must not be
		// split across two calls. Give the group that straddles the
		// limit to the next call.
		boundary := kvs[limit].Key[:17]
		end := limit
		for end > 0 && bytes.Equal(kvs[end-1].Key[:17], boundary) {
			end--
		}
		if end == 0 {
			// The group alone exceeds the limit: return all of it.
			hash := binary.BigEndian.Uint64(boundary[9:])
			if kvs, err = fs.meta.Scan(ctx, direntHashPrefix(dir, hash), nil, scanPageSize); err != nil {
				return nil, false, err
			}
			more, err := fs.meta.Scan(ctx, prefix, direntHashPrefix(dir, hash+1), 1)
			if err != nil {
				return nil, false, err
			}
			eof = len(more) == 0
		} else {
			kvs = kvs[:end]
		}
	}

	entries := make([]DirEntry, 0, len(kvs))
	for _, kv := range kvs {
		hash, name, ok := parseDirentKey(kv.Key)
		if !ok {
			return nil, false, fmt.Errorf("%w: directory entry key", ErrCorrupt)
		}
		de, err := decodeDirent(kv.Value)
		if err != nil {
			return nil, false, err
		}
		entries = append(entries, DirEntry{Name: name, Ino: de.Ino, Type: de.Type, Cookie: hash})
	}
	return entries, eof, nil
}

// removeExtents adds to the batch the removal of everything a file holds
// from offset on, and the accounting of the segment bytes that frees. The
// caller puts the inode, if it stays.
func (fs *FS) removeExtents(ctx context.Context, b *metastore.Batch, n *inode, offset uint64) error {
	old, err := fs.extentsFrom(ctx, n.Ino, offset, MaxFileSize)
	if err != nil {
		return err
	}
	n.addUsed(fs.replaceExtents(b, n.Ino, old, cutExtents(old, []byteRange{{offset, MaxFileSize}})))
	return nil
}

// replaceExtents adds to the batch the replacement of the extents old by the
// extents kept, which are what is left of them, plus new ones. It returns
// by how many bytes that changes what the file holds, for its inode.
func (fs *FS) replaceExtents(b *metastore.Batch, ino uint64, old, kept []*extent, added ...*extent) (used int64) {
	for _, e := range old {
		used -= int64(e.Length)
	}
	for _, e := range kept {
		used += int64(e.Length)
	}
	for _, e := range added {
		used += int64(e.Length)
	}
	// An extent that is kept whole is left as it is in the store: kept
	// then holds the extent of old itself.
	whole := make(map[*extent]struct{})
	isOld := make(map[*extent]struct{}, len(old))
	for _, e := range old {
		isOld[e] = struct{}{}
	}
	for _, e := range kept {
		if _, ok := isOld[e]; ok {
			whole[e] = struct{}{}
		}
	}
	for _, e := range old {
		if _, ok := whole[e]; !ok {
			b.Delete(extentKey(ino, e.Offset))
		}
	}
	for _, e := range kept {
		if _, ok := whole[e]; !ok {
			b.Put(extentKey(ino, e.Offset), e.encode())
		}
	}
	for _, e := range added {
		b.Put(extentKey(ino, e.Offset), e.encode())
	}
	// Record how many bytes of each segment are no longer referenced.
	// Every batch writes a key of its own, so concurrent changes to
	// extents of the same segment do not have to update one counter.
	before, after := segmentBytes(old), segmentBytes(kept)
	freeID := segment.NewID()
	for id, n := range before {
		if freed := n - after[id]; freed > 0 {
			b.Put(segmentFreeKey(id, freeID), encodeSegmentFree(freed))
		}
	}
	return used
}

// extentScanPage is the first page of a scan for the extents of a range: a
// read of a file written in large pieces finds its extents in it.
const extentScanPage = 16

// extentsUnder returns the extents of a file that overlap any of the
// ranges, which are sorted and free of overlaps, in order. It does not look
// at what lies between ranges that are far apart, as those of random writes
// to a large file are.
func (fs *FS) extentsUnder(ctx context.Context, ino uint64, ranges []byteRange) ([]*extent, error) {
	var extents []*extent
	for i := 0; i < len(ranges); {
		lo, hi := ranges[i].Start, ranges[i].End
		// A scan starts MaxExtentSize before its range anyway.
		for i++; i < len(ranges) && ranges[i].Start-hi <= MaxExtentSize; i++ {
			hi = ranges[i].End
		}
		found, err := fs.extentsFrom(ctx, ino, lo, hi)
		if err != nil {
			return nil, err
		}
		for _, e := range found {
			// An extent may reach from one group of ranges into the next.
			if len(extents) > 0 && e.Offset <= extents[len(extents)-1].Offset {
				continue
			}
			extents = append(extents, e)
		}
	}
	return extents, nil
}

// extentsFrom returns the extents of a file that overlap [start, end), in
// order.
func (fs *FS) extentsFrom(ctx context.Context, ino, start, end uint64) ([]*extent, error) {
	var from uint64
	if start >= MaxExtentSize {
		from = start - MaxExtentSize + 1
	}
	var extents []*extent
	err := fs.scanPaged(ctx, extentPrefix(ino), extentKey(ino, from), extentScanPage, func(kv metastore.KV) (bool, error) {
		offset, ok := parseExtentKey(kv.Key)
		if !ok {
			return false, fmt.Errorf("%w: extent key", ErrCorrupt)
		}
		if offset >= end {
			return false, nil
		}
		e, err := decodeExtent(offset, kv.Value)
		if err != nil {
			return false, err
		}
		if e.end() > start {
			extents = append(extents, e)
		}
		return true, nil
	})
	return extents, err
}
