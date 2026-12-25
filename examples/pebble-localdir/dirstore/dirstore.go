// Package dirstore implements objstore.Store on a directory of a local file
// system. It is an example of an object store that is not S3.
//
// An object is a file below objects/, at the path its key names. It is
// written to a file below tmp/ first, which is written to the disk and then
// given its name: by a link, which fails when the name is taken, for a write
// that must not replace an object, and by a rename for the others. So an
// object is there in full or not at all, also after a crash, and an object
// is never changed in place.
//
// A key is a path of names divided by "/". A key cannot be the beginning of
// another ("a" and "a/b"), which S3 allows and a directory does not.
package dirstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/fujiwara/nfs4s3/objstore"
)

// Store is an objstore.Store in a directory.
type Store struct {
	objects string
	tmp     string
	// replace is held by the writes that replace an object, so that
	// one with IfMatch compares and replaces in one step. It orders
	// the writes of this process only.
	replace sync.Mutex
}

var _ objstore.Store = (*Store)(nil)

// Open returns the store in the directory, which it creates when it does
// not exist. Files that writes left behind when their process was killed
// are removed: only one process uses a directory, as only one serves a
// file system.
func Open(dir string) (*Store, error) {
	s := &Store{objects: filepath.Join(dir, "objects"), tmp: filepath.Join(dir, "tmp")}
	if err := os.RemoveAll(s.tmp); err != nil {
		return nil, fmt.Errorf("dirstore: %w", err)
	}
	for _, d := range []string{s.objects, s.tmp} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fmt.Errorf("dirstore: %w", err)
		}
	}
	return s, nil
}

// path returns the file of a key.
func (s *Store) path(key string) (string, error) {
	if key == "" {
		return "", errors.New("dirstore: empty key")
	}
	for name := range strings.SplitSeq(key, "/") {
		if name == "" || name == "." || name == ".." || strings.ContainsRune(name, 0) {
			return "", fmt.Errorf("dirstore: key %q cannot be a path", key)
		}
	}
	return filepath.Join(s.objects, filepath.FromSlash(key)), nil
}

// info describes the file of an object. The ETag names the file and when it
// was written: every write makes a new file.
func info(key string, fi fs.FileInfo) objstore.ObjectInfo {
	var ino uint64
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		ino = st.Ino
	}
	return objstore.ObjectInfo{
		Key:          key,
		Size:         fi.Size(),
		ETag:         fmt.Sprintf(`"%x-%x-%x"`, ino, fi.ModTime().UnixNano(), fi.Size()),
		LastModified: fi.ModTime(),
	}
}

// notFound makes the errors of a missing object one.
func notFound(err error) error {
	// ENOTDIR: a name on the way is a file.
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return objstore.ErrNotFound
	}
	return fmt.Errorf("dirstore: %w", err)
}

// stat returns the file of an object that exists.
func stat(path string) (fs.FileInfo, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, notFound(err)
	}
	if !fi.Mode().IsRegular() {
		return nil, objstore.ErrNotFound
	}
	return fi, nil
}

// syncDir writes a directory to the disk: the names in it.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// mkdirs creates the directories of a file below objects/ and writes the
// new names to the disk.
func (s *Store) mkdirs(path string) error {
	var made []string
	for dir := filepath.Dir(path); dir != s.objects; dir = filepath.Dir(dir) {
		if _, err := os.Stat(dir); err == nil {
			break
		}
		made = append(made, dir)
	}
	if len(made) == 0 {
		return nil
	}
	if err := os.MkdirAll(made[0], 0o700); err != nil {
		return err
	}
	for _, dir := range made {
		if err := syncDir(filepath.Dir(dir)); err != nil {
			return err
		}
	}
	return nil
}

// write writes a temporary file from body and to the disk, and returns
// its name.
func (s *Store) write(body io.Reader) (_ string, err error) {
	f, err := os.CreateTemp(s.tmp, "put-*")
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	// From another file this copies inside the kernel.
	if _, err := io.Copy(f, body); err != nil {
		return "", err
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	return f.Name(), f.Close()
}

// Put implements objstore.Store.
func (s *Store) Put(ctx context.Context, key string, body io.Reader, opts objstore.PutOptions) (string, error) {
	if opts.IfNoneMatch && opts.IfMatch != "" {
		return "", errors.New("dirstore: IfNoneMatch and IfMatch are mutually exclusive")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path, err := s.path(key)
	if err != nil {
		return "", err
	}
	tmp, err := s.write(body)
	if err != nil {
		return "", fmt.Errorf("dirstore: put %s: %w", key, err)
	}
	defer os.Remove(tmp) // a name that was not renamed away
	if err := s.name(tmp, path, opts); err != nil {
		if errors.Is(err, objstore.ErrPreconditionFailed) || errors.Is(err, objstore.ErrNotFound) {
			return "", err
		}
		return "", fmt.Errorf("dirstore: put %s: %w", key, err)
	}
	fi, err := os.Stat(tmpOr(path, tmp, opts))
	if err != nil {
		return "", fmt.Errorf("dirstore: put %s: %w", key, err)
	}
	return info(key, fi).ETag, nil
}

// tmpOr returns where the file that was written can be looked at without
// finding the one of a later write: after a link the temporary name is
// still its own.
func tmpOr(path, tmp string, opts objstore.PutOptions) string {
	if opts.IfNoneMatch {
		return tmp
	}
	return path
}

// name gives a file that was written its name, and writes the name to the
// disk.
func (s *Store) name(tmp, path string, opts objstore.PutOptions) error {
	if err := s.mkdirs(path); err != nil {
		return err
	}
	switch {
	case opts.IfNoneMatch:
		if err := os.Link(tmp, path); errors.Is(err, fs.ErrExist) {
			return objstore.ErrPreconditionFailed
		} else if err != nil {
			return err
		}
	case opts.IfMatch != "":
		s.replace.Lock()
		defer s.replace.Unlock()
		fi, err := stat(path)
		if errors.Is(err, objstore.ErrNotFound) || err == nil && info("", fi).ETag != opts.IfMatch {
			return objstore.ErrPreconditionFailed
		}
		if err != nil {
			return err
		}
		if err := os.Rename(tmp, path); err != nil {
			return err
		}
	default:
		s.replace.Lock()
		defer s.replace.Unlock()
		if err := os.Rename(tmp, path); err != nil {
			return err
		}
	}
	return syncDir(filepath.Dir(path))
}

// Get implements objstore.Store.
func (s *Store) Get(ctx context.Context, key string) (io.ReadCloser, objstore.ObjectInfo, error) {
	f, fi, err := s.open(ctx, key)
	if err != nil {
		return nil, objstore.ObjectInfo{}, err
	}
	return f, info(key, fi), nil
}

// open opens the file of an object.
func (s *Store) open(ctx context.Context, key string) (*os.File, fs.FileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	path, err := s.path(key)
	if err != nil {
		return nil, nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, notFound(err)
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = objstore.ErrNotFound
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

// rangeReader reads a part of a file and closes the file.
type rangeReader struct {
	*io.SectionReader
	f *os.File
}

func (r rangeReader) Close() error { return r.f.Close() }

// GetRange implements objstore.Store.
func (s *Store) GetRange(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	if offset < 0 || length < 0 {
		return nil, fmt.Errorf("dirstore: invalid range %d+%d", offset, length)
	}
	f, _, err := s.open(ctx, key)
	if err != nil {
		return nil, err
	}
	// A range past the end is cut short by the end of the file.
	return rangeReader{io.NewSectionReader(f, offset, length), f}, nil
}

// Head implements objstore.Store.
func (s *Store) Head(ctx context.Context, key string) (objstore.ObjectInfo, error) {
	if err := ctx.Err(); err != nil {
		return objstore.ObjectInfo{}, err
	}
	path, err := s.path(key)
	if err != nil {
		return objstore.ObjectInfo{}, err
	}
	fi, err := stat(path)
	if err != nil {
		return objstore.ObjectInfo{}, err
	}
	return info(key, fi), nil
}

// Copy implements objstore.Store. The data does not leave the kernel, and
// on a file system that can share blocks it is not copied at all.
func (s *Store) Copy(ctx context.Context, src, dst string) error {
	f, _, err := s.open(ctx, src)
	if err != nil {
		return err
	}
	defer f.Close()
	path, err := s.path(dst)
	if err != nil {
		return err
	}
	tmp, err := s.write(f)
	if err != nil {
		return fmt.Errorf("dirstore: copy %s: %w", src, err)
	}
	defer os.Remove(tmp)
	if err := s.name(tmp, path, objstore.PutOptions{}); err != nil {
		return fmt.Errorf("dirstore: copy %s to %s: %w", src, dst, err)
	}
	return nil
}

// Delete implements objstore.Store. The directories stay: a write may be
// about to put a file into one.
func (s *Store) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := s.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		if errors.Is(notFound(err), objstore.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("dirstore: delete %s: %w", key, err)
	}
	return syncDir(filepath.Dir(path))
}

// List implements objstore.Store. The order of the keys is not the order
// in which directories are walked ("a.b" is before "a/b"), so the keys are
// gathered and sorted.
func (s *Store) List(ctx context.Context, prefix string) iter.Seq2[objstore.ObjectInfo, error] {
	return func(yield func(objstore.ObjectInfo, error) bool) {
		// The directory that holds everything with the prefix.
		dir := s.objects
		if i := strings.LastIndex(prefix, "/"); i >= 0 {
			dir = filepath.Join(s.objects, filepath.FromSlash(prefix[:i]))
		}
		var found []objstore.ObjectInfo
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				// Deleted while the walk was on its way to it.
				if errors.Is(notFound(err), objstore.ErrNotFound) {
					return nil
				}
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			rel, err := filepath.Rel(s.objects, path)
			if err != nil {
				return err
			}
			key := filepath.ToSlash(rel)
			if d.IsDir() {
				// Neither holds the prefix nor is held by it.
				if path != dir && !strings.HasPrefix(key+"/", prefix) && !strings.HasPrefix(prefix, key+"/") {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() || !strings.HasPrefix(key, prefix) {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				if errors.Is(notFound(err), objstore.ErrNotFound) {
					return nil
				}
				return err
			}
			found = append(found, info(key, fi))
			return nil
		})
		if err != nil {
			yield(objstore.ObjectInfo{}, fmt.Errorf("dirstore: list %s: %w", prefix, err))
			return
		}
		slices.SortFunc(found, func(a, b objstore.ObjectInfo) int { return strings.Compare(a.Key, b.Key) })
		for _, o := range found {
			if !yield(o, nil) {
				return
			}
		}
	}
}
