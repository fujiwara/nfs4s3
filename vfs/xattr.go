package vfs

import (
	"context"
	"strings"

	"github.com/fujiwara/nfs4s3/metastore"
)

// Limits of extended attributes. Those of a name and of a value are the
// ones of Linux. The number bounds what one inode can put into the
// metadata; a client of Linux takes a list of names of 64 KiB, which is
// fewer than that when the names are long.
const (
	MaxXattrName  = 255
	MaxXattrValue = 64 << 10
	MaxXattrs     = 1024
)

// XattrMode says what SetXattr does when the attribute exists or does not.
type XattrMode int

const (
	XattrEither  XattrMode = iota // create or replace
	XattrCreate                   // fail with ErrExist when it exists
	XattrReplace                  // fail with ErrNoXattr when it does not
)

const xattrVersion = 1

// Extended attributes are pairs of a name and a value of a regular file or
// of a directory, kept in the metadata, a key each. They are user data: the
// server gives them no meaning. Reading them takes the right to read the
// file, changing them the right to write it.
//
// System attributes are kept beside them, apart: attributes that are not
// for every user who may write the file, such as the access control list
// that a file server keeps for its own clients. Only a front end that has
// had the caller checked uses them, by the functions with System in their
// name, which take no credentials. A name of the attributes of users never
// reaches one: a system attribute is stored under its name behind a byte
// that no such name may have.

// systemXattr marks the stored name of a system attribute. A name with this
// byte in it is refused as the name of an attribute of a user.
const systemXattr = "\x00"

func validXattrName(name string) error {
	if name == "" || strings.IndexByte(name, 0) >= 0 {
		return ErrInvalid
	}
	if len(name) > MaxXattrName {
		return ErrNameTooLong
	}
	return nil
}

// validSystemXattrName is validXattrName for a system attribute, whose
// stored name is one byte longer.
func validSystemXattrName(name string) error {
	if err := validXattrName(name); err != nil {
		return err
	}
	if len(name) > MaxXattrName-len(systemXattr) {
		return ErrNameTooLong
	}
	return nil
}

// xattrInode returns an inode that can have extended attributes, checked
// for the access.
func (fs *FS) xattrInode(ctx context.Context, cred Cred, ino uint64, mask uint32) (*inode, error) {
	n, err := fs.getInode(ctx, ino)
	if err != nil {
		return nil, err
	}
	// As Linux has it for attributes of users: on other kinds of files
	// the mode says nothing about who may change the file.
	// A named attribute has none of its own.
	if n.Type != TypeRegular && n.Type != TypeDirectory || n.Role != RolePlain {
		return nil, ErrPerm
	}
	if err := checkAccess(cred, n, mask); err != nil {
		return nil, err
	}
	return n, nil
}

// GetXattr returns the value of an extended attribute.
func (fs *FS) GetXattr(ctx context.Context, cred Cred, ino uint64, name string) ([]byte, error) {
	if err := validXattrName(name); err != nil {
		return nil, err
	}
	return fs.getXattr(ctx, cred, ino, name)
}

// getXattr returns the value of the attribute that is stored under a name.
func (fs *FS) getXattr(ctx context.Context, cred Cred, ino uint64, name string) ([]byte, error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return nil, err
	}
	defer fs.rlock(ino)()
	if _, err := fs.xattrInode(ctx, cred, ino, AccessRead); err != nil {
		return nil, err
	}
	v, err := fs.meta.Get(ctx, xattrKey(ino, name))
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, ErrNoXattr
	}
	if len(v) == 0 || v[0] != xattrVersion {
		return nil, ErrCorrupt
	}
	return v[1:], nil
}

// ListXattrs returns the names of the extended attributes of an inode, in
// the order of their bytes.
func (fs *FS) ListXattrs(ctx context.Context, cred Cred, ino uint64) ([]string, error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return nil, err
	}
	defer fs.rlock(ino)()
	n, err := fs.xattrInode(ctx, cred, ino, AccessRead)
	if err != nil {
		return nil, err
	}
	if n.Xattrs == 0 {
		return nil, nil
	}
	return fs.xattrNames(ctx, ino, false)
}

// xattrNames returns the names of the attributes of users of an inode, or
// of its system attributes, in the order of their bytes.
func (fs *FS) xattrNames(ctx context.Context, ino uint64, system bool) ([]string, error) {
	prefix := xattrPrefix(ino)
	var names []string
	err := fs.scan(ctx, prefix, nil, func(kv metastore.KV) (bool, error) {
		name := string(kv.Key[len(prefix):])
		if rest, ok := strings.CutPrefix(name, systemXattr); ok == system {
			names = append(names, rest)
		}
		return true, nil
	})
	return names, err
}

// GetSystemXattr returns the value of a system attribute.
func (fs *FS) GetSystemXattr(ctx context.Context, ino uint64, name string) ([]byte, error) {
	if err := validSystemXattrName(name); err != nil {
		return nil, err
	}
	return fs.getXattr(ctx, Cred{Checked: true}, ino, systemXattr+name)
}

// ListSystemXattrs returns the names of the system attributes of an inode.
func (fs *FS) ListSystemXattrs(ctx context.Context, ino uint64) ([]string, error) {
	defer fs.rlock(ino)()
	n, err := fs.xattrInode(ctx, Cred{Checked: true}, ino, AccessRead)
	if err != nil || n.Xattrs == 0 {
		return nil, err
	}
	return fs.xattrNames(ctx, ino, true)
}

// SetSystemXattr sets a system attribute, and returns the change of the
// inode.
func (fs *FS) SetSystemXattr(ctx context.Context, ino uint64, name string, value []byte, mode XattrMode) (ChangeInfo, error) {
	if err := validSystemXattrName(name); err != nil {
		return ChangeInfo{}, err
	}
	return fs.setXattr(ctx, Cred{Checked: true}, ino, systemXattr+name, value, mode)
}

// RemoveSystemXattr removes a system attribute, and returns the change of
// the inode.
func (fs *FS) RemoveSystemXattr(ctx context.Context, ino uint64, name string) (ChangeInfo, error) {
	if err := validSystemXattrName(name); err != nil {
		return ChangeInfo{}, err
	}
	return fs.removeXattr(ctx, Cred{Checked: true}, ino, systemXattr+name)
}

// SetXattr sets an extended attribute, and returns the change of the inode.
func (fs *FS) SetXattr(ctx context.Context, cred Cred, ino uint64, name string, value []byte, mode XattrMode) (ChangeInfo, error) {
	if err := validXattrName(name); err != nil {
		return ChangeInfo{}, err
	}
	return fs.setXattr(ctx, cred, ino, name, value, mode)
}

func (fs *FS) setXattr(ctx context.Context, cred Cred, ino uint64, name string, value []byte, mode XattrMode) (ChangeInfo, error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return ChangeInfo{}, err
	}
	if fs.readOnly(cred) {
		return ChangeInfo{}, ErrReadOnly
	}
	if len(value) > MaxXattrValue {
		return ChangeInfo{}, ErrXattrTooBig
	}
	if cinfo, done, err := fs.onceChange(ctx); err != nil || done {
		return cinfo, err
	}
	defer fs.lock(ino)()
	n, err := fs.xattrInode(ctx, cred, ino, AccessWrite)
	if err != nil {
		return ChangeInfo{}, err
	}
	key := xattrKey(ino, name)
	old, err := fs.meta.Get(ctx, key)
	if err != nil {
		return ChangeInfo{}, err
	}
	switch {
	case old != nil && mode == XattrCreate:
		return ChangeInfo{}, ErrExist
	case old == nil && mode == XattrReplace:
		return ChangeInfo{}, ErrNoXattr
	case old == nil && n.Xattrs >= MaxXattrs:
		return ChangeInfo{}, ErrNoSpace
	}
	if old == nil {
		n.Xattrs++
	}
	var b metastore.Batch
	b.Put(key, append([]byte{xattrVersion}, value...))
	return fs.commitXattr(ctx, cred, &b, n)
}

// RemoveXattr removes an extended attribute, and returns the change of the
// inode.
func (fs *FS) RemoveXattr(ctx context.Context, cred Cred, ino uint64, name string) (ChangeInfo, error) {
	if err := validXattrName(name); err != nil {
		return ChangeInfo{}, err
	}
	return fs.removeXattr(ctx, cred, ino, name)
}

func (fs *FS) removeXattr(ctx context.Context, cred Cred, ino uint64, name string) (ChangeInfo, error) {
	cred = fs.squash(cred)
	if err := fs.pace(ctx, cred, notDrawn, notDrawn); err != nil {
		return ChangeInfo{}, err
	}
	if fs.readOnly(cred) {
		return ChangeInfo{}, ErrReadOnly
	}
	if cinfo, done, err := fs.onceChange(ctx); err != nil || done {
		return cinfo, err
	}
	defer fs.lock(ino)()
	n, err := fs.xattrInode(ctx, cred, ino, AccessWrite)
	if err != nil {
		return ChangeInfo{}, err
	}
	key := xattrKey(ino, name)
	old, err := fs.meta.Get(ctx, key)
	if err != nil {
		return ChangeInfo{}, err
	}
	if old == nil {
		return ChangeInfo{}, ErrNoXattr
	}
	n.Xattrs--
	var b metastore.Batch
	b.Delete(key)
	return fs.commitXattr(ctx, cred, &b, n)
}

// commitXattr commits a change of the attributes of an inode: it changes
// the inode, as a change of its mode does, and not its data.
func (fs *FS) commitXattr(ctx context.Context, cred Cred, b *metastore.Batch, n *inode) (ChangeInfo, error) {
	cinfo := ChangeInfo{Before: n.Change}
	fs.touch(n)
	cinfo.After = n.Change
	fs.putInode(b, n)
	if err := putOnce(ctx, b, appendChangeInfo(nil, cinfo)); err != nil {
		return ChangeInfo{}, err
	}
	if err := fs.commitLazy(ctx, cred, b); err != nil {
		return ChangeInfo{}, err
	}
	return cinfo, nil
}

// onceChange returns the result of the operation that ctx names when it is
// a replay of one that was carried out.
func (fs *FS) onceChange(ctx context.Context) (ChangeInfo, bool, error) {
	result, done, err := fs.onceResult(ctx)
	if err != nil || !done {
		return ChangeInfo{}, false, err
	}
	changes, err := decodeOnceChanges(result, 1)
	if err != nil {
		return ChangeInfo{}, false, err
	}
	return changes[0], true, nil
}

// removeXattrs adds the removal of the extended attributes of an inode
// that is deleted to the batch.
func (fs *FS) removeXattrs(ctx context.Context, b *metastore.Batch, n *inode) error {
	if n.Xattrs == 0 {
		return nil
	}
	return fs.scan(ctx, xattrPrefix(n.Ino), nil, func(kv metastore.KV) (bool, error) {
		b.Delete(kv.Key)
		return true, nil
	})
}
