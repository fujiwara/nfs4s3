package vfs

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/fujiwara/nfs4s3/metastore"
)

// MaxNamedAttrs is how many named attributes one inode can have. It bounds
// the commit that deletes an inode, which deletes them all.
const MaxNamedAttrs = 1024

// Named attributes are those of NFSv4 (OPENATTR): an inode has a directory
// that no listing shows, and each attribute is a regular file in it, of any
// size, that is opened, read, written and locked like a file. They are kept
// as inodes of their own: a directory with the role of an attribute
// directory, which the inode names, and files with the role of an
// attribute. Both name the inode they belong to as their parent, which
// decides who may use them (see permits).
//
// An attribute directory holds nothing but attributes: no directory, no
// link, and no name that moves in or out. The attributes are deleted in the
// commit that deletes their inode, so each of them is locked for it.

// OpenAttr returns the directory of the named attributes of an inode. When
// there is none, it is made if create is set, which takes the right to
// change the attributes; otherwise the result is ErrNotExist.
func (fs *FS) OpenAttr(ctx context.Context, cred Cred, ino uint64, create bool) (Attr, error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return Attr{}, err
	}
	if create && fs.readOnly(cred) {
		return Attr{}, ErrReadOnly
	}
	dir, err := func() (uint64, error) {
		defer fs.rlock(ino)()
		n, err := fs.getInode(ctx, ino)
		if err != nil {
			return 0, err
		}
		if n.Role != RolePlain {
			// An attribute has no attributes.
			return 0, ErrInvalid
		}
		return n.AttrDir, nil
	}()
	if err != nil {
		return Attr{}, err
	}
	if dir == 0 {
		if !create {
			return Attr{}, ErrNotExist
		}
		return fs.createAttrDir(ctx, cred, ino)
	}
	attr, err := fs.GetAttr(ctx, dir)
	if errors.Is(err, ErrStale) {
		// The inode was deleted since.
		return Attr{}, ErrNotExist
	}
	return attr, err
}

func (fs *FS) createAttrDir(ctx context.Context, cred Cred, ino uint64) (Attr, error) {
	// Reserve the number before taking the lock: it may need a commit.
	dir, err := fs.allocIno(ctx)
	if err != nil {
		return Attr{}, err
	}
	defer fs.lock(ino, dir)()
	n, err := fs.getInode(ctx, ino)
	if err != nil {
		return Attr{}, err
	}
	if n.Role != RolePlain {
		return Attr{}, ErrInvalid
	}
	if n.AttrDir != 0 {
		// Someone else made it meanwhile.
		d, err := fs.getInode(ctx, n.AttrDir)
		if err != nil {
			return Attr{}, err
		}
		return d.attr(), nil
	}
	now := fs.now()
	d := &inode{
		Ino: dir, Type: TypeDirectory, Role: RoleAttrDir, Parent: ino,
		// What a client sees; the access goes by the inode.
		Mode: 0o700, UID: n.UID, GID: n.GID,
		Nlink: 2, Generation: newGeneration(),
		Atime: now, Mtime: now, Ctime: now,
		Change:  fs.nextChange(),
		governs: n,
	}
	if err := checkAccess(cred, d, AccessWrite); err != nil {
		return Attr{}, err
	}
	n.AttrDir = dir
	fs.touch(n)
	release, err := fs.takeFor(ctx, d)
	if err != nil {
		return Attr{}, err
	}
	defer release()
	var b metastore.Batch
	fs.putInode(&b, d)
	fs.putInode(&b, n)
	if err := fs.commitLazy(ctx, cred, &b); err != nil {
		return Attr{}, err
	}
	return d.attr(), nil
}

// newNamedAttr makes n, which is about to get a name in the attribute
// directory d, a named attribute.
func (fs *FS) newNamedAttr(ctx context.Context, d, n *inode) error {
	if n.Type != TypeRegular {
		return ErrPerm
	}
	kvs, err := fs.meta.Scan(ctx, direntPrefix(d.Ino), nil, MaxNamedAttrs)
	if err != nil {
		return err
	}
	if len(kvs) >= MaxNamedAttrs {
		return ErrNoSpace
	}
	n.Role = RoleNamedAttr
	n.Parent = d.Parent
	return nil
}

// namedAttrInos returns the attribute directory of an inode and the
// attributes in it, in the order of the numbers, or nil when the inode has
// no directory or is gone.
func (fs *FS) namedAttrInos(ctx context.Context, ino uint64) ([]uint64, error) {
	n, err := fs.storedInode(ctx, ino)
	if errors.Is(err, ErrStale) {
		return nil, nil
	}
	if err != nil || n.AttrDir == 0 {
		return nil, err
	}
	inos := []uint64{n.AttrDir}
	err = fs.scan(ctx, direntPrefix(n.AttrDir), nil, func(kv metastore.KV) (bool, error) {
		de, err := decodeDirent(kv.Value)
		if err != nil {
			return false, err
		}
		inos = append(inos, de.Ino)
		return true, nil
	})
	slices.Sort(inos)
	return inos, err
}

// lockWithNamedAttrs locks an inode, its attribute directory and its
// attributes. They are only known after a look at the inode, so it looks
// again under the locks and starts over when they changed.
func (fs *FS) lockWithNamedAttrs(ctx context.Context, ino uint64) (func(), error) {
	for range retries {
		attrs, err := fs.namedAttrInos(ctx, ino)
		if err != nil {
			return nil, err
		}
		unlock := fs.lock(append([]uint64{ino}, attrs...)...)
		again, err := fs.namedAttrInos(ctx, ino)
		if err == nil && slices.Equal(attrs, again) {
			return unlock, nil
		}
		unlock()
		if err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("vfs: the named attributes of inode %d kept changing", ino)
}

// removeNamedAttrs adds the removal of the named attributes of an inode
// that is deleted, and of their directory, to the batch. The caller holds
// their locks. An attribute that someone has open goes as well: what it is
// an attribute of is gone.
func (fs *FS) removeNamedAttrs(ctx context.Context, b *metastore.Batch, n *inode) error {
	if n.AttrDir == 0 {
		return nil
	}
	b.Delete(inodeKey(n.AttrDir))
	if fs.quota.enabled {
		// Counted like any inode, so read for what it counts.
		dir, err := fs.storedInode(ctx, n.AttrDir)
		if err != nil {
			return err
		}
		fs.count(b, dir, true)
	}
	return fs.scan(ctx, direntPrefix(n.AttrDir), nil, func(kv metastore.KV) (bool, error) {
		de, err := decodeDirent(kv.Value)
		if err != nil {
			return false, err
		}
		attr, err := fs.storedInode(ctx, de.Ino)
		if err != nil {
			return false, err
		}
		b.Delete(kv.Key)
		b.Delete(inodeKey(attr.Ino))
		fs.count(b, attr, true)
		return true, fs.removeExtents(ctx, b, attr, 0)
	})
}
