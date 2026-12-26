package vfs

import "errors"

// Errors returned by the file system. They correspond to POSIX error
// numbers; the NFS layer maps them to its own status codes.
var (
	ErrNotExist    = errors.New("vfs: no such file or directory")      // ENOENT
	ErrExist       = errors.New("vfs: file exists")                    // EEXIST
	ErrNotDir      = errors.New("vfs: not a directory")                // ENOTDIR
	ErrIsDir       = errors.New("vfs: is a directory")                 // EISDIR
	ErrNotEmpty    = errors.New("vfs: directory not empty")            // ENOTEMPTY
	ErrAccess      = errors.New("vfs: permission denied")              // EACCES
	ErrPerm        = errors.New("vfs: operation not permitted")        // EPERM
	ErrInvalid     = errors.New("vfs: invalid argument")               // EINVAL
	ErrNameTooLong = errors.New("vfs: file name too long")             // ENAMETOOLONG
	ErrTooManyLink = errors.New("vfs: too many links")                 // EMLINK
	ErrFileTooBig  = errors.New("vfs: file too large")                 // EFBIG
	ErrNoSpace     = errors.New("vfs: no space left")                  // ENOSPC
	ErrQuota       = errors.New("vfs: quota exceeded")                 // EDQUOT
	ErrNoXattr     = errors.New("vfs: no such extended attribute")     // ENODATA
	ErrXattrTooBig = errors.New("vfs: extended attribute too large")   // E2BIG
	ErrCrossDevice = errors.New("vfs: not in the same directory tree") // EXDEV
	ErrReadOnly    = errors.New("vfs: read-only file system")          // EROFS
	ErrStale       = errors.New("vfs: stale file handle")              // ESTALE
	ErrBadHandle   = errors.New("vfs: malformed file handle")          // EBADHANDLE
	ErrNotSymlink  = errors.New("vfs: not a symbolic link")            // EINVAL for readlink
	ErrBadCookie   = errors.New("vfs: invalid directory cookie")       // NFS4ERR_BAD_COOKIE
	// ErrBusy asks the caller to try again later: more writes are
	// buffered than the file system may hold.
	ErrBusy = errors.New("vfs: too many buffered writes")
	// ErrUnavailable wraps a failure of the object store that a later
	// attempt may not meet again.
	ErrUnavailable = errors.New("vfs: object store unavailable")

	ErrNotFormatted = errors.New("vfs: metadata store holds no file system")
	ErrCorrupt      = errors.New("vfs: corrupt metadata")
)
