// Package fusefs serves a file system of the vfs package through FUSE, on
// the host the process runs on.
//
// The node of the kernel is the inode, and nothing is kept but which files
// are open. The kernel checks who may do what (default_permissions); a file
// is committed when it is synced or closed.
package fusefs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fuse"

	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/vfs"
)

// Options are the settings of a mount.
type Options struct {
	// Timeout is how long the kernel keeps attributes without asking
	// again. Nothing but the mount changes the file system, but the
	// server changes what a file occupies when it stores its writes,
	// which the kernel is not told.
	Timeout time.Duration
	// Source is what the mount shows as its device, in the list of
	// mounts and in df. Default "nfs4s3".
	Source string
	// NoWritebackCache: the kernel does not gather the writes of
	// programs in its page cache before it sends them. Every write is
	// then a request that is answered before the write returns, so
	// nothing that a program wrote is unknown here, and each costs a
	// request.
	NoWritebackCache bool
	// Debug logs every request.
	Debug bool
	// Logger gets the changes of the namespace that fail.
	Logger *slog.Logger
	// OnFenced is called when another process has taken the file system
	// over: nothing can be written any more.
	OnFenced func()
}

// FS is the FUSE side of a vfs.FS.
type FS struct {
	fuse.RawFileSystem
	vfs     *vfs.FS
	timeout time.Duration
	opts    Options
	// requests counts what the kernel has asked.
	requests atomic.Int64

	// dirs has the directories that are open, see OpenDir.
	dirsMu sync.Mutex
	dirs   map[uint64]*openDir

	// sent has the times that the kernel sent for a file and that its
	// next sync applies again, see sentTimes.
	sentMu sync.Mutex
	sent   map[uint64]sentTimes

	// server is set before the first request is read.
	server *fuse.Server

	// arrived is called at the start of every read and write, in tests.
	arrived atomic.Pointer[func(write bool)]
}

// sentTimes are the times of the writes of a file as the kernel sent them.
//
// The kernel keeps the times of the writes that it gathers and sends them
// in a request of their own, before it asks for a sync of the file or to
// close it; the data it sends without waiting, so the times can arrive
// before the last of it. A write that arrives is given the time of the
// server's clock, which is later than the one that the kernel shows. So the
// times are kept until the sync, and given to the writes once more there:
// by then the kernel has sent what belongs to all of them.
//
// A write that went past the page cache has no time of the kernel: it
// forgets them.
type sentTimes struct {
	mtime time.Time
	ctime *time.Time
	// owed: the inode does not have these times yet, and no buffered
	// write carries them. They came for a file that is open for writing
	// while nothing of it was buffered: its data is on the way, or was
	// stored before. The next sync or close of the file stores them, with
	// the data if there is any; a commit for them alone, here, would be
	// one more wait for S3 for every file that is written and closed.
	owed bool
}

// maxSentTimes is how many files have such times kept. Those of a file that
// is never synced stay; beyond this, those that the inode or a buffered
// write has as well are forgotten, and the files have the times of the
// server's clock. Times that are owed are not forgotten, and at this number
// no more are taken: they are stored when they arrive.
const maxSentTimes = 4096

// keepTimes keeps the times that the kernel sent for a file, and says
// whether it could.
func (f *FS) keepTimes(ino uint64, t sentTimes) bool {
	f.sentMu.Lock()
	defer f.sentMu.Unlock()
	if f.sent == nil {
		f.sent = make(map[uint64]sentTimes)
	}
	if _, known := f.sent[ino]; !known && len(f.sent) >= maxSentTimes {
		for ino, t := range f.sent {
			if !t.owed {
				delete(f.sent, ino)
			}
		}
		if len(f.sent) >= maxSentTimes {
			return false
		}
	}
	f.sent[ino] = t
	return true
}

// takeTimes returns the times that are kept for a file, and forgets them.
func (f *FS) takeTimes(ino uint64) (sentTimes, bool) {
	f.sentMu.Lock()
	defer f.sentMu.Unlock()
	t, ok := f.sent[ino]
	delete(f.sent, ino)
	return t, ok
}

// forgetTimes drops the times that are kept for a file: something later
// than them has given the file its times.
func (f *FS) forgetTimes(ino uint64) {
	f.takeTimes(ino)
}

// settle gives a file the times that are kept for it: to its buffered
// writes, or, where they are owed and there are no such writes, to the
// inode.
func (f *FS) settle(ctx context.Context, ino uint64) error {
	t, ok := f.takeTimes(ino)
	if !ok || f.vfs.SetWriteTime(ino, t.mtime, t.ctime) {
		return nil
	}
	return f.store(ctx, ino, t)
}

// store sets the times that are owed to a file, in a commit of their own.
func (f *FS) store(ctx context.Context, ino uint64, t sentTimes) error {
	if !t.owed {
		return nil
	}
	_, err := f.vfs.SetAttr(ctx, vfs.Cred{}, ino, vfs.SetAttr{Mtime: &t.mtime, Ctime: t.ctime})
	if errors.Is(err, vfs.ErrStale) {
		// Removed, with the last program that had it open gone.
		return nil
	}
	if err != nil {
		// For the next attempt, unless later ones have come.
		f.sentMu.Lock()
		if _, later := f.sent[ino]; !later {
			f.sent[ino] = t
		}
		f.sentMu.Unlock()
	}
	return err
}

// settleAll stores the times that are owed to any file: the mount ends.
func (f *FS) settleAll(ctx context.Context) {
	f.sentMu.Lock()
	var owed []uint64
	for ino, t := range f.sent {
		if t.owed {
			owed = append(owed, ino)
		}
	}
	f.sentMu.Unlock()
	for _, ino := range owed {
		if err := f.settle(ctx, ino); err != nil && f.opts.Logger != nil {
			f.opts.Logger.Warn("fuse: the times of a file were not stored", "inode", ino, "error", err)
		}
	}
}

// sync is what a sync of a file and its closing do: the writes get the
// times that the kernel sent for them, and are committed.
func (f *FS) sync(ctx context.Context, ino uint64) error {
	if err := f.settle(ctx, ino); err != nil {
		return err
	}
	return f.vfs.Commit(ctx, vfs.Cred{}, ino)
}

// openDir is a directory that programs have open, and what it was when
// the first of them opened it.
type openDir struct {
	opens int
	attr  vfs.Attr
}

// Mount is a file system mounted at a directory.
type Mount struct {
	dir    string
	fs     *FS
	server *fuse.Server
	done   chan struct{}
}

// New mounts fs at dir and serves it. The file system must have been
// opened without root squashing: the kernel has checked every request.
func New(fs *vfs.FS, dir string, opts Options) (*Mount, error) {
	// What a process that died left behind: a mount nobody answers for.
	if _, err := os.Stat(dir); errors.Is(err, syscall.ENOTCONN) {
		_ = unmountLazily(dir)
	}
	// Nobody has a file open yet: what was removed while open, or was
	// never given a name, before the last process stopped can go.
	if err := fs.ReclaimOrphans(context.Background()); err != nil {
		return nil, err
	}
	f := &FS{RawFileSystem: fuse.NewDefaultRawFileSystem(), vfs: fs, timeout: opts.Timeout, opts: opts, dirs: make(map[uint64]*openDir)}
	caps := uint64(capabilities)
	if opts.NoWritebackCache {
		caps &^= fuse.CAP_WRITEBACK_CACHE
	}
	options := []string{"default_permissions"}
	if _, view := fs.View(); view {
		// The view of a snapshot changes nothing: the kernel says so
		// before it asks.
		options = append(options, "ro")
	}
	server, err := fuse.NewServer(f, dir, &fuse.MountOptions{
		// Others than the one who mounts: only root may allow them,
		// unless /etc/fuse.conf says otherwise.
		AllowOther: os.Geteuid() == 0,
		FsName:     cmp.Or(opts.Source, "nfs4s3"),
		Name:       "nfs4s3",
		MaxWrite:   1 << 20,
		// A read is answered from memory, and there is no file to splice
		// from. The library tries all the same: it gets a pipe, makes it
		// as large as the reply and writes the header into it before it
		// finds that out, and says so in the log when a reply of 1 MiB
		// with its header is more than a pipe can be.
		DisableSplice: true,
		// The kernel checks the mode bits, the owner and the sticky bit
		// before it asks.
		Options:           options,
		ExtraCapabilities: caps,
		Debug:             opts.Debug,
	})
	if err != nil {
		// The library passes on what fusermount3 ended with, and no more.
		return nil, fmt.Errorf("mounting at %s through FUSE: %s (it takes fusermount3, the device /dev/fuse and the right to mount there)", dir, strings.TrimSpace(err.Error()))
	}
	f.server = server
	m := &Mount{dir: dir, fs: f, server: server, done: make(chan struct{})}
	go func() {
		server.Serve()
		close(m.done)
	}()
	if err := server.WaitMount(); err != nil {
		_ = server.Unmount()
		return nil, err
	}
	if err := setReadAhead(bdiDir, dir, readAheadKiB); err != nil && opts.Logger != nil {
		// Only root may. The mount works without it; a file that is
		// read in order is read in more requests.
		opts.Logger.Info("the kernel reads ahead on the mount as far as it does by default", "error", err)
	}
	return m, nil
}

// Done is closed when the mount is gone, whoever unmounted it.
func (m *Mount) Done() <-chan struct{} { return m.done }

// Requests returns how many requests the kernel has made.
func (m *Mount) Requests() int64 { return m.fs.requests.Load() }

// Close unmounts. While files are open the directory is detached instead,
// and the requests for those files are answered for as long as wait.
func (m *Mount) Close(wait time.Duration) error {
	select {
	case <-m.done:
		return nil
	default:
	}
	if err := m.server.Unmount(); err != nil {
		if lerr := unmountLazily(m.dir); lerr != nil {
			return fmt.Errorf("unmount %s: %w", m.dir, errors.Join(err, lerr))
		}
	}
	select {
	case <-m.done:
	case <-time.After(wait):
	}
	m.fs.settleAll(context.Background())
	return nil
}

func unmountLazily(dir string) error {
	var err error
	for _, name := range []string{"fusermount3", "fusermount"} {
		if err = exec.Command(name, "-u", "-z", dir).Run(); err == nil {
			return nil
		}
	}
	return err
}

func (f *FS) String() string { return "nfs4s3" }

// status is the errno of an error of the file system layer.
func status(err error) fuse.Status {
	switch {
	case err == nil:
		return fuse.OK
	case errors.Is(err, vfs.ErrNotExist):
		return fuse.ENOENT
	case errors.Is(err, vfs.ErrExist):
		return fuse.Status(syscall.EEXIST)
	case errors.Is(err, vfs.ErrNotDir):
		return fuse.ENOTDIR
	case errors.Is(err, vfs.ErrIsDir):
		return fuse.EISDIR
	case errors.Is(err, vfs.ErrNotEmpty):
		return fuse.Status(syscall.ENOTEMPTY)
	case errors.Is(err, vfs.ErrAccess):
		return fuse.EACCES
	case errors.Is(err, vfs.ErrPerm):
		return fuse.EPERM
	case errors.Is(err, vfs.ErrInvalid), errors.Is(err, vfs.ErrNotSymlink):
		return fuse.EINVAL
	case errors.Is(err, vfs.ErrNameTooLong):
		return fuse.Status(syscall.ENAMETOOLONG)
	case errors.Is(err, vfs.ErrTooManyLink):
		return fuse.Status(syscall.EMLINK)
	case errors.Is(err, vfs.ErrFileTooBig):
		return fuse.Status(syscall.EFBIG)
	case errors.Is(err, vfs.ErrNoSpace):
		return fuse.Status(syscall.ENOSPC)
	case errors.Is(err, vfs.ErrQuota):
		return fuse.Status(syscall.EDQUOT)
	case errors.Is(err, vfs.ErrNoXattr):
		return fuse.ENOATTR
	case errors.Is(err, vfs.ErrXattrTooBig):
		return fuse.Status(syscall.E2BIG)
	case errors.Is(err, vfs.ErrCrossDevice):
		return fuse.EXDEV
	case errors.Is(err, vfs.ErrStale):
		return fuse.Status(syscall.ESTALE)
	case errors.Is(err, vfs.ErrNoData):
		return fuse.Status(syscall.ENXIO)
	case errors.Is(err, errNotSupported):
		return fuse.Status(syscall.EOPNOTSUPP)
	case errors.Is(err, context.Canceled):
		return fuse.EINTR
	}
	return fuse.EIO
}

// do runs an operation. NFS tells a client to come again while the object
// store is out of reach or the write buffer is full; here the caller waits.
//
// An interrupt ends only that wait. An operation under way is not given up
// for one: a program in Go signals its own threads all the time, and a
// close that fails with EINTR is an error to it.
func (f *FS) do(cancel <-chan struct{}, op func(ctx context.Context) error) fuse.Status {
	f.requests.Add(1)
	// A request that waits because its user goes too fast is given up
	// when the kernel says so: its process got a signal.
	ctx := vfs.WithInterrupt(context.Background(), cancel)
	for {
		// Taken before the attempt: room made during it is not missed.
		room := f.vfs.BufferRoom()
		err := op(ctx)
		if errors.Is(err, metastore.ErrFenced) && f.opts.OnFenced != nil {
			f.opts.OnFenced()
		}
		if !errors.Is(err, vfs.ErrBusy) && !errors.Is(err, vfs.ErrUnavailable) {
			st := status(err)
			// An error that has no errno of its own: the program
			// gets EIO, and the log says what it was.
			if st == fuse.EIO && f.opts.Logger != nil && !errors.Is(err, metastore.ErrFenced) {
				f.opts.Logger.Error("fuse: operation failed", "error", err)
			}
			return st
		}
		select {
		case <-cancel:
			return fuse.EINTR
		case <-room:
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// failed logs a change of the namespace that failed.
func (f *FS) failed(op string, st fuse.Status, args ...any) fuse.Status {
	if st != fuse.OK && f.opts.Logger != nil {
		f.opts.Logger.Warn("fuse: "+op, append([]any{"status", st.String()}, args...)...)
	}
	return st
}

// cred is who asks. The kernel has checked what they may do, so it names
// only the owner of what is created.
func (f *FS) cred(h *fuse.InHeader) vfs.Cred {
	return vfs.Cred{UID: h.Uid, GID: h.Gid, Checked: true}
}

// caller says who a request of an open file comes from, for the limits of
// how fast a user may go: the file system is asked with the rights of the
// opener. A write that the kernel had in its cache comes from the kernel,
// which is the user 0.
func (f *FS) caller(ctx context.Context, h *fuse.InHeader) context.Context {
	return vfs.WithCaller(ctx, h.Uid, h.Gid)
}

// killSetID clears the set-ID bits of a file that someone without the
// privilege to keep them has changed.
//
// The bit of the group goes as Linux lets it go: when the group may
// execute the file, and otherwise, where the bit means something else,
// when the one who changed the file is neither root nor of its group. Of
// their groups the kernel names one, so a member by another group loses
// the bit too.
func (f *FS) killSetID(ctx context.Context, h *fuse.InHeader, ino uint64) error {
	a, err := f.vfs.GetAttr(ctx, ino)
	if err != nil || a.Mode&0o6000 == 0 {
		return err
	}
	m := a.Mode &^ 0o4000
	if m&0o010 != 0 || h.Uid != 0 && h.Gid != a.GID {
		m &^= 0o2000
	}
	_, err = f.vfs.SetAttr(ctx, vfs.Cred{}, ino, vfs.SetAttr{Mode: &m})
	return err
}

// changedBy clears the set-ID bits after a change of the content that
// comes without a word of the kernel about them, unless root made it.
func (f *FS) changedBy(ctx context.Context, h *fuse.InHeader, ino uint64) error {
	if h.Uid == 0 {
		return nil
	}
	return f.killSetID(ctx, h, ino)
}

func mode(a vfs.Attr) uint32 {
	m := a.Mode & 0o7777
	switch a.Type {
	case vfs.TypeRegular:
		m |= syscall.S_IFREG
	case vfs.TypeDirectory:
		m |= syscall.S_IFDIR
	case vfs.TypeSymlink:
		m |= syscall.S_IFLNK
	case vfs.TypeFIFO:
		m |= syscall.S_IFIFO
	case vfs.TypeSocket:
		m |= syscall.S_IFSOCK
	case vfs.TypeCharDevice:
		m |= syscall.S_IFCHR
	case vfs.TypeBlockDevice:
		m |= syscall.S_IFBLK
	}
	return m
}

func fill(out *fuse.Attr, a vfs.Attr) {
	out.Ino = a.Ino
	out.Size = a.Size
	out.Blocks = (a.Used + 511) / 512
	out.Blksize = 1 << 20
	out.Mode = mode(a)
	out.Nlink = a.Nlink
	out.Uid, out.Gid = a.UID, a.GID
	out.Rdev = uint32(a.Rdev)
	out.Atime, out.Atimensec = uint64(a.Atime.Unix()), uint32(a.Atime.Nanosecond())
	out.Mtime, out.Mtimensec = uint64(a.Mtime.Unix()), uint32(a.Mtime.Nanosecond())
	out.Ctime, out.Ctimensec = uint64(a.Ctime.Unix()), uint32(a.Ctime.Nanosecond())
}

// nameTimeout is how long the kernel keeps a name without asking again:
// which inode it is, or that there is none. A name changes only by a
// request that came through the mount, and the kernel then knows. So the
// time only bounds how long a mistake in that would last.
const nameTimeout = time.Hour

func (f *FS) entry(out *fuse.EntryOut, a vfs.Attr) {
	out.NodeId = a.Ino
	out.Generation = uint64(a.Generation)
	out.SetEntryTimeout(nameTimeout)
	out.SetAttrTimeout(f.attrTimeout(a))
	fill(&out.Attr, a)
}

// attrTimeout is how long the kernel may keep these attributes. Those of
// a file with a set-ID bit it does not keep: a write, an allocation or a
// copy by somebody else clears the bits here, and the kernel, which does
// not ask for the mode again after one of those, would go on showing them.
func (f *FS) attrTimeout(a vfs.Attr) time.Duration {
	if a.Type == vfs.TypeRegular && a.Mode&(syscall.S_ISUID|syscall.S_ISGID) != 0 {
		return 0
	}
	return f.timeout
}

func (f *FS) Lookup(cancel <-chan struct{}, h *fuse.InHeader, name string, out *fuse.EntryOut) fuse.Status {
	return f.do(cancel, func(ctx context.Context) error {
		var a vfs.Attr
		var err error
		switch name {
		case ".":
			// The kernel asks so for a node that it no longer knows
			// and has a file handle of.
			a, err = f.vfs.GetAttr(ctx, h.NodeId)
		case "..":
			a, err = f.vfs.LookupParent(ctx, f.cred(h), h.NodeId)
		default:
			a, err = f.vfs.Lookup(ctx, f.cred(h), h.NodeId, name)
			if errors.Is(err, vfs.ErrNotExist) {
				// No node: the kernel keeps that the name is
				// not there. A program that looks before it
				// creates a file asks several times.
				*out = fuse.EntryOut{}
				out.SetEntryTimeout(nameTimeout)
				return nil
			}
		}
		if err == nil {
			f.entry(out, a)
		}
		return err
	})
}

// Forget has nothing to forget: a node is an inode, and what is open is
// counted by Open and Release.
func (f *FS) Forget(nodeid, nlookup uint64) {}

func (f *FS) GetAttr(cancel <-chan struct{}, in *fuse.GetAttrIn, out *fuse.AttrOut) fuse.Status {
	return f.do(cancel, func(ctx context.Context) error {
		a, err := f.vfs.GetAttr(ctx, in.NodeId)
		if errors.Is(err, vfs.ErrStale) {
			// A directory that was removed is gone at once, and
			// a program that has it open may still ask what it
			// is: what it was, with no link.
			f.dirsMu.Lock()
			d := f.dirs[in.NodeId]
			if d != nil {
				a, err = d.attr, nil
				a.Nlink = 0
			}
			f.dirsMu.Unlock()
		}
		if err == nil {
			out.SetTimeout(f.attrTimeout(a))
			fill(&out.Attr, a)
		}
		return err
	})
}

// storable is the time nearest to t that an inode can hold: it counts the
// nanoseconds in 64 bits, which is the years 1678 to 2262. The kernel
// cannot be told so, and asks for any.
func storable(t time.Time) time.Time {
	if earliest := time.Unix(0, math.MinInt64); t.Before(earliest) {
		return earliest
	}
	if latest := time.Unix(0, math.MaxInt64); t.After(latest) {
		return latest
	}
	return t
}

func (f *FS) SetAttr(cancel <-chan struct{}, in *fuse.SetAttrIn, out *fuse.AttrOut) fuse.Status {
	var sa vfs.SetAttr
	if m, ok := in.GetMode(); ok {
		m &= 0o7777
		sa.Mode = &m
	}
	if u, ok := in.GetUID(); ok {
		sa.UID = &u
	}
	if g, ok := in.GetGID(); ok {
		sa.GID = &g
	}
	if s, ok := in.GetSize(); ok {
		sa.Size = &s
	}
	if in.Valid&fuse.FATTR_ATIME_NOW != 0 {
		sa.AtimeNow = true
	} else if t, ok := in.GetATime(); ok {
		t = storable(t)
		sa.Atime = &t
	}
	if in.Valid&fuse.FATTR_MTIME_NOW != 0 {
		sa.MtimeNow = true
	} else if t, ok := in.GetMTime(); ok {
		t = storable(t)
		sa.Mtime = &t
	}
	if in.Valid&fuse.FATTR_CTIME != 0 {
		// The kernel keeps the change time of a file whose writes it
		// gathers, and goes on showing its own. What it sends is
		// stored, so that the next mount shows the same.
		t := storable(time.Unix(int64(in.Ctime), int64(in.Ctimensec)))
		sa.Ctime = &t
	}
	return f.do(cancel, func(ctx context.Context) error {
		var a vfs.Attr
		var err error
		switch ofWrites := sa.Mtime != nil && timeOfWrites(in.Valid); {
		case ofWrites && f.vfs.SetWriteTime(in.NodeId, *sa.Mtime, sa.Ctime):
			// The kernel keeps the time of the writes it has
			// gathered and sends it before it asks for a sync, and
			// when it writes them out. It goes to S3 with those
			// writes, and not in a commit of its own before them.
			f.keepTimes(in.NodeId, sentTimes{mtime: *sa.Mtime, ctime: sa.Ctime})
			a, err = f.vfs.GetAttr(ctx, in.NodeId)
		case ofWrites && f.openForWriting(in.Valid) && f.keepTimes(in.NodeId, sentTimes{mtime: *sa.Mtime, ctime: sa.Ctime, owed: true}):
			// The times of writes that are not here: the data
			// comes after them, or was stored before. They are
			// stored at the sync or the close that the kernel
			// sends them for, and are what the file shows until
			// then.
			if a, err = f.vfs.GetAttr(ctx, in.NodeId); err != nil {
				f.forgetTimes(in.NodeId)
				break
			}
			a.Mtime = *sa.Mtime
			if sa.Ctime != nil {
				a.Ctime = *sa.Ctime
			}
		default:
			// What was kept is forgotten: the time of the server,
			// or the one that is set here, is the later one.
			kept, _ := f.takeTimes(in.NodeId)
			if ofWrites {
				f.keepTimes(in.NodeId, sentTimes{mtime: *sa.Mtime, ctime: sa.Ctime})
			} else if sa.Mtime == nil && !sa.MtimeNow && sa.Size == nil {
				// Unless they were owed, and this change leaves
				// the modification time as it is.
				if err = f.store(ctx, in.NodeId, kept); err != nil {
					return err
				}
			}
			if onlyTimes(in.Valid) {
				// The kernel sends the change time of a file
				// that it has just removed, for every file. A
				// change of the times waits for a flush of the
				// file that is under way, which is until S3 has
				// it: not for a file that is gone.
				_, err = f.vfs.GetAttr(ctx, in.NodeId)
			}
			if err == nil {
				a, err = f.vfs.SetAttr(ctx, f.cred(&in.InHeader), in.NodeId, sa)
			}
		}
		if err == nil && in.Valid&fuse.FATTR_KILL_SUIDGID != 0 {
			if err = f.killSetID(ctx, &in.InHeader, in.NodeId); err == nil {
				a, err = f.vfs.GetAttr(ctx, in.NodeId)
			}
		}
		if errors.Is(err, vfs.ErrStale) && onlyTimes(in.Valid) {
			// The kernel keeps the times of an inode and writes
			// them later, also those of an inode that was
			// removed in between. There is nothing left to hold
			// them, and nothing was lost: an error here would be
			// the result of the sync of the file system.
			f.dirsMu.Lock()
			d := f.dirs[in.NodeId]
			f.dirsMu.Unlock()
			a, err = vfs.Attr{Ino: in.NodeId, Type: vfs.TypeRegular}, nil
			if d != nil {
				a = d.attr
				a.Nlink = 0
			}
		}
		if err == nil {
			out.SetTimeout(f.attrTimeout(a))
			fill(&out.Attr, a)
		}
		return err
	})
}

// timeOfWrites says whether a change of attributes is the modification time
// alone, as the kernel sends the time of the writes that it gathered.
func timeOfWrites(valid uint32) bool {
	const beside = fuse.FATTR_CTIME | fuse.FATTR_FH | fuse.FATTR_LOCKOWNER
	return valid&fuse.FATTR_MTIME != 0 && valid&^(fuse.FATTR_MTIME|beside) == 0
}

// openForWriting says whether the kernel sent a change of the times for a
// file that a program has open for writing: it then names an open file with
// the times that it keeps for its gathered writes. The kernel asks for a
// sync of that file, or closes it, after such a request or later. Without
// the write-back cache it keeps no times, and a request in this form is one
// of a program.
func (f *FS) openForWriting(valid uint32) bool {
	return valid&fuse.FATTR_FH != 0 && !f.opts.NoWritebackCache
}

// onlyTimes says whether a change of attributes changes nothing but times.
func onlyTimes(valid uint32) bool {
	const times = fuse.FATTR_ATIME | fuse.FATTR_MTIME | fuse.FATTR_CTIME | fuse.FATTR_ATIME_NOW | fuse.FATTR_MTIME_NOW
	const beside = fuse.FATTR_FH | fuse.FATTR_LOCKOWNER
	return valid&times != 0 && valid&^(times|beside) == 0
}

func (f *FS) Mknod(cancel <-chan struct{}, in *fuse.MknodIn, name string, out *fuse.EntryOut) fuse.Status {
	return f.do(cancel, func(ctx context.Context) error {
		var a vfs.Attr
		var err error
		c := f.cred(&in.InHeader)
		switch in.Mode & syscall.S_IFMT {
		case syscall.S_IFREG, 0:
			a, _, _, err = f.vfs.Create(ctx, c, in.NodeId, name, in.Mode&0o7777, true)
		case syscall.S_IFIFO:
			a, _, err = f.vfs.Mknod(ctx, c, in.NodeId, name, vfs.TypeFIFO, in.Mode&0o7777, 0)
		case syscall.S_IFSOCK:
			a, _, err = f.vfs.Mknod(ctx, c, in.NodeId, name, vfs.TypeSocket, in.Mode&0o7777, 0)
		case syscall.S_IFCHR:
			a, _, err = f.vfs.Mknod(ctx, c, in.NodeId, name, vfs.TypeCharDevice, in.Mode&0o7777, uint64(in.Rdev))
		case syscall.S_IFBLK:
			a, _, err = f.vfs.Mknod(ctx, c, in.NodeId, name, vfs.TypeBlockDevice, in.Mode&0o7777, uint64(in.Rdev))
		default:
			return vfs.ErrInvalid
		}
		if err == nil {
			f.entry(out, a)
		}
		return err
	})
}

func (f *FS) Mkdir(cancel <-chan struct{}, in *fuse.MkdirIn, name string, out *fuse.EntryOut) fuse.Status {
	return f.do(cancel, func(ctx context.Context) error {
		a, _, err := f.vfs.Mkdir(ctx, f.cred(&in.InHeader), in.NodeId, name, in.Mode&0o7777)
		if err == nil {
			f.entry(out, a)
		}
		return err
	})
}

func (f *FS) Unlink(cancel <-chan struct{}, h *fuse.InHeader, name string) fuse.Status {
	return f.failed("unlink", f.do(cancel, func(ctx context.Context) error {
		_, err := f.vfs.Unlink(ctx, f.cred(h), h.NodeId, name)
		return err
	}), "dir", h.NodeId, "name", name)
}

func (f *FS) Rmdir(cancel <-chan struct{}, h *fuse.InHeader, name string) fuse.Status {
	return f.failed("rmdir", f.do(cancel, func(ctx context.Context) error {
		_, err := f.vfs.Rmdir(ctx, f.cred(h), h.NodeId, name)
		return err
	}), "dir", h.NodeId, "name", name)
}

// renameNoReplace is RENAME_NOREPLACE of renameat2(2).
const renameNoReplace = 1

func (f *FS) Rename(cancel <-chan struct{}, in *fuse.RenameIn, oldName, newName string) fuse.Status {
	rename := f.vfs.Rename
	switch in.Flags {
	case 0:
	case renameNoReplace:
		rename = f.vfs.RenameNoReplace
	default:
		// RENAME_EXCHANGE and RENAME_WHITEOUT: the file system layer
		// has neither.
		return f.failed("rename with flags", fuse.EINVAL, "flags", in.Flags, "name", oldName, "to_name", newName)
	}
	return f.failed("rename", f.do(cancel, func(ctx context.Context) error {
		_, _, err := rename(ctx, f.cred(&in.InHeader), in.NodeId, oldName, in.Newdir, newName)
		return err
	}), "dir", in.NodeId, "name", oldName, "to_dir", in.Newdir, "to_name", newName)
}

func (f *FS) Link(cancel <-chan struct{}, in *fuse.LinkIn, name string, out *fuse.EntryOut) fuse.Status {
	return f.do(cancel, func(ctx context.Context) error {
		if _, err := f.vfs.Link(ctx, f.cred(&in.InHeader), in.Oldnodeid, in.NodeId, name); err != nil {
			return err
		}
		a, err := f.vfs.GetAttr(ctx, in.Oldnodeid)
		if err == nil {
			f.entry(out, a)
		}
		return err
	})
}

func (f *FS) Symlink(cancel <-chan struct{}, h *fuse.InHeader, target, name string, out *fuse.EntryOut) fuse.Status {
	return f.do(cancel, func(ctx context.Context) error {
		a, _, err := f.vfs.Symlink(ctx, f.cred(h), h.NodeId, name, target)
		if err == nil {
			f.entry(out, a)
		}
		return err
	})
}

func (f *FS) Readlink(cancel <-chan struct{}, h *fuse.InHeader) (out []byte, st fuse.Status) {
	st = f.do(cancel, func(ctx context.Context) error {
		target, err := f.vfs.ReadLink(ctx, h.NodeId)
		out = []byte(target)
		return err
	})
	return out, st
}

func (f *FS) Access(cancel <-chan struct{}, in *fuse.AccessIn) fuse.Status {
	return f.do(cancel, func(ctx context.Context) error {
		want := in.Mask & 7
		got, err := f.vfs.Access(ctx, f.cred(&in.InHeader), in.NodeId, want)
		if err == nil && got&want != want {
			return vfs.ErrAccess
		}
		return err
	})
}

// open marks the file as open, after a check of what the flags ask for.
func (f *FS) open(ctx context.Context, c vfs.Cred, ino uint64, flags uint32, check bool) error {
	if check {
		var want uint32
		switch flags & syscall.O_ACCMODE {
		case syscall.O_RDONLY:
			want = vfs.AccessRead
		case syscall.O_WRONLY:
			want = vfs.AccessWrite
		default:
			want = vfs.AccessRead | vfs.AccessWrite
		}
		got, err := f.vfs.Access(ctx, c, ino, want)
		if err != nil {
			return err
		}
		if got&want != want {
			return vfs.ErrAccess
		}
	}
	return f.vfs.Hold(ctx, ino)
}

func (f *FS) Create(cancel <-chan struct{}, in *fuse.CreateIn, name string, out *fuse.CreateOut) fuse.Status {
	return f.do(cancel, func(ctx context.Context) error {
		c := f.cred(&in.InHeader)
		a, created, _, err := f.vfs.Create(ctx, c, in.NodeId, name, in.Mode&0o7777, in.Flags&syscall.O_EXCL != 0)
		if err != nil {
			return err
		}
		// The one who creates a file may open it as asked, whatever
		// the mode of the file.
		if err := f.open(ctx, c, a.Ino, in.Flags, !created); err != nil {
			return err
		}
		if !created && in.Flags&syscall.O_TRUNC != 0 {
			var zero uint64
			if a, err = f.vfs.SetAttr(ctx, c, a.Ino, vfs.SetAttr{Size: &zero}); err != nil {
				_ = f.vfs.Release(ctx, a.Ino)
				return err
			}
		}
		f.entry(&out.EntryOut, a)
		return nil
	})
}

// Tmpfile creates a file without a name (O_TMPFILE), open from the start.
// The kernel gives it a name with Link, or lets it go with Release.
func (f *FS) Tmpfile(cancel <-chan struct{}, in *fuse.CreateIn, out *fuse.CreateOut) fuse.Status {
	return f.do(cancel, func(ctx context.Context) error {
		a, err := f.vfs.CreateUnnamed(ctx, f.cred(&in.InHeader), in.NodeId, in.Mode&0o7777)
		if err == nil {
			f.entry(&out.EntryOut, a)
		}
		return err
	})
}

func (f *FS) Open(cancel <-chan struct{}, in *fuse.OpenIn, out *fuse.OpenOut) fuse.Status {
	// Nothing but the mount changes a file: what the kernel has of it
	// from an earlier open is still right.
	out.OpenFlags = fuse.FOPEN_KEEP_CACHE
	return f.do(cancel, func(ctx context.Context) error {
		if err := f.open(ctx, f.cred(&in.InHeader), in.NodeId, in.Flags, true); err != nil {
			return err
		}
		if in.Mode&fuse.OPEN_KILL_SUIDGID != 0 {
			if err := f.killSetID(ctx, &in.InHeader, in.NodeId); err != nil {
				_ = f.vfs.Release(ctx, in.NodeId)
				return err
			}
		}
		return nil
	})
}

func (f *FS) Release(cancel <-chan struct{}, in *fuse.ReleaseIn) {
	// A file that was mapped is written out after its last close, and
	// its times come then, with no sync after them.
	if err := f.settle(context.Background(), in.NodeId); err != nil && f.opts.Logger != nil {
		f.opts.Logger.Warn("fuse: the times of a file were not stored", "inode", in.NodeId, "error", err)
	}
	_ = f.vfs.Release(context.Background(), in.NodeId)
}

func (f *FS) Read(cancel <-chan struct{}, in *fuse.ReadIn, buf []byte) (res fuse.ReadResult, st fuse.Status) {
	if hook := f.arrived.Load(); hook != nil {
		(*hook)(false)
	}
	st = f.do(cancel, func(ctx context.Context) error {
		// The file is open: whether its opener may read was checked then.
		data, _, err := f.vfs.Read(f.caller(ctx, &in.InHeader), vfs.Cred{}, in.NodeId, in.Offset, int(in.Size))
		res = fuse.ReadResultData(data)
		return err
	})
	return res, st
}

func (f *FS) Write(cancel <-chan struct{}, in *fuse.WriteIn, data []byte) (n uint32, st fuse.Status) {
	if hook := f.arrived.Load(); hook != nil {
		(*hook)(true)
	}
	st = f.do(cancel, func(ctx context.Context) error {
		if in.WriteFlags&fuse.WRITE_CACHE == 0 {
			f.forgetTimes(in.NodeId)
		}
		if err := f.vfs.Write(f.caller(ctx, &in.InHeader), vfs.Cred{}, in.NodeId, in.Offset, data, false); err != nil {
			return err
		}
		if in.WriteFlags&fuse.WRITE_KILL_SUIDGID != 0 {
			if err := f.killSetID(ctx, &in.InHeader, in.NodeId); err != nil {
				return err
			}
		}
		if in.WriteFlags&fuse.WRITE_CACHE == 0 && in.Flags&openDirect != 0 {
			// A write that went past the page cache. The kernel
			// drops the pages it has of that range when such a
			// write returns to the program, and not when one
			// that the program did not wait for is answered: a
			// page that was read while it was under way would
			// stay, with what was there before. So they are
			// dropped here, before the answer: what is read
			// from now on is what was written.
			//
			// Only for a file that was opened for direct I/O. The
			// kernel also sends a write without the flag for a
			// file with a set-ID bit, from the pages of its
			// cache, which it keeps locked until the answer:
			// dropping them here would wait for the answer.
			if st := f.server.InodeNotify(in.NodeId, int64(in.Offset), int64(len(data))); st != fuse.OK && st != fuse.ENOENT {
				return syscall.Errno(st)
			}
		}
		return nil
	})
	if st == fuse.OK {
		n = uint32(len(data))
	}
	return n, st
}

// Flush is a close: what was written is committed, as a client of NFS does.
func (f *FS) Flush(cancel <-chan struct{}, in *fuse.FlushIn) fuse.Status {
	return f.do(cancel, func(ctx context.Context) error { return f.sync(ctx, in.NodeId) })
}

func (f *FS) Fsync(cancel <-chan struct{}, in *fuse.FsyncIn) fuse.Status {
	return f.do(cancel, func(ctx context.Context) error { return f.sync(ctx, in.NodeId) })
}

// FsyncDir has nothing to do: a change of a directory is committed when it
// is answered.
func (f *FS) FsyncDir(cancel <-chan struct{}, in *fuse.FsyncIn) fuse.Status { return fuse.OK }

func (f *FS) Fallocate(cancel <-chan struct{}, in *fuse.FallocateIn) fuse.Status {
	const keepSize, punchHole = 1, 2
	return f.do(cancel, func(ctx context.Context) error {
		c := vfs.Cred{}
		var err error
		switch in.Mode {
		case 0:
			err = f.vfs.Allocate(ctx, c, in.NodeId, in.Offset, in.Length)
		case keepSize | punchHole:
			err = f.vfs.Deallocate(ctx, c, in.NodeId, in.Offset, in.Length)
		default:
			return errNotSupported
		}
		if err == nil {
			err = f.changedBy(ctx, &in.InHeader, in.NodeId)
		}
		return err
	})
}

var errNotSupported = errors.New("fusefs: not supported")

func (f *FS) Lseek(cancel <-chan struct{}, in *fuse.LseekIn, out *fuse.LseekOut) fuse.Status {
	const seekData, seekHole = 3, 4
	if in.Whence != seekData && in.Whence != seekHole {
		return fuse.EINVAL
	}
	return f.do(cancel, func(ctx context.Context) error {
		pos, _, err := f.vfs.Seek(f.caller(ctx, &in.InHeader), vfs.Cred{}, in.NodeId, in.Offset, in.Whence == seekHole)
		out.Offset = pos
		return err
	})
}

func (f *FS) CopyFileRange(cancel <-chan struct{}, in *fuse.CopyFileRangeIn) (n uint32, st fuse.Status) {
	st = f.do(cancel, func(ctx context.Context) error {
		// One answer has 32 bits for what was copied.
		count := min(in.Len, 1<<30)
		done, err := f.vfs.Copy(f.caller(ctx, &in.InHeader), vfs.Cred{}, in.NodeId, in.OffIn, in.NodeIdOut, in.OffOut, count)
		n = uint32(done)
		if err == nil {
			err = f.changedBy(ctx, &in.InHeader, in.NodeIdOut)
		}
		return err
	})
	return n, st
}

func (f *FS) OpenDir(cancel <-chan struct{}, in *fuse.OpenIn, out *fuse.OpenOut) fuse.Status {
	return f.do(cancel, func(ctx context.Context) error {
		got, err := f.vfs.Access(ctx, f.cred(&in.InHeader), in.NodeId, vfs.AccessRead)
		if err == nil && got&vfs.AccessRead == 0 {
			return vfs.ErrAccess
		}
		if err != nil {
			return err
		}
		a, err := f.vfs.GetAttr(ctx, in.NodeId)
		if err != nil {
			return err
		}
		f.dirsMu.Lock()
		defer f.dirsMu.Unlock()
		d := f.dirs[in.NodeId]
		if d == nil {
			d = &openDir{attr: a}
			f.dirs[in.NodeId] = d
		}
		d.opens++
		return nil
	})
}

func (f *FS) ReleaseDir(in *fuse.ReleaseIn) {
	f.dirsMu.Lock()
	defer f.dirsMu.Unlock()
	if d := f.dirs[in.NodeId]; d != nil {
		if d.opens--; d.opens == 0 {
			delete(f.dirs, in.NodeId)
		}
	}
}

// dots lists "." and "..", which the VFS does not: a listing has them at
// the offsets 1 and 2, below every cookie of the VFS. It returns the cookie
// to go on from, and false when the answer is full.
func (f *FS) dots(ctx context.Context, in *fuse.ReadIn, add func(fuse.DirEntry) bool) (uint64, bool) {
	if in.Offset >= dotDotOffset {
		return in.Offset, true
	}
	if in.Offset < dotOffset && !add(fuse.DirEntry{Mode: syscall.S_IFDIR, Name: ".", Ino: in.NodeId, Off: dotOffset}) {
		return 0, false
	}
	parent := in.NodeId
	if a, err := f.vfs.LookupParent(ctx, vfs.Cred{}, in.NodeId); err == nil {
		parent = a.Ino
	}
	return 0, add(fuse.DirEntry{Mode: syscall.S_IFDIR, Name: "..", Ino: parent, Off: dotDotOffset})
}

const dotOffset, dotDotOffset = 1, 2

func (f *FS) ReadDir(cancel <-chan struct{}, in *fuse.ReadIn, out *fuse.DirEntryList) fuse.Status {
	return f.do(cancel, func(ctx context.Context) error {
		cookie, ok := f.dots(ctx, in, out.AddDirEntry)
		if !ok {
			return nil
		}
		for {
			entries, eof, err := f.vfs.ReadDir(ctx, f.cred(&in.InHeader), in.NodeId, cookie, 256)
			if err != nil {
				return err
			}
			for _, e := range entries {
				typ := mode(vfs.Attr{Type: e.Type})
				if !out.AddDirEntry(fuse.DirEntry{Mode: typ, Name: e.Name, Ino: e.Ino, Off: e.Cookie}) {
					return nil
				}
				cookie = e.Cookie
			}
			if eof || len(entries) == 0 {
				return nil
			}
		}
	})
}

// ReadDirPlus lists with the attributes, which saves a program that looks
// at every file of a directory a request for each.
func (f *FS) ReadDirPlus(cancel <-chan struct{}, in *fuse.ReadIn, out *fuse.DirEntryList) fuse.Status {
	return f.do(cancel, func(ctx context.Context) error {
		// The kernel looks up neither of the two, so they come
		// without attributes.
		cookie, ok := f.dots(ctx, in, func(e fuse.DirEntry) bool { return out.AddDirLookupEntry(e) != nil })
		if !ok {
			return nil
		}
		for {
			entries, eof, err := f.vfs.ReadDir(ctx, f.cred(&in.InHeader), in.NodeId, cookie, 256)
			if err != nil {
				return err
			}
			for _, e := range entries {
				a, err := f.vfs.GetAttr(ctx, e.Ino)
				if errors.Is(err, vfs.ErrStale) {
					// Removed since it was listed.
					cookie = e.Cookie
					continue
				}
				if err != nil {
					return err
				}
				entry := out.AddDirLookupEntry(fuse.DirEntry{Mode: mode(a), Name: e.Name, Ino: e.Ino, Off: e.Cookie})
				if entry == nil {
					return nil
				}
				f.entry(entry, a)
				cookie = e.Cookie
			}
			if eof || len(entries) == 0 {
				return nil
			}
		}
	})
}

func (f *FS) StatFs(cancel <-chan struct{}, h *fuse.InHeader, out *fuse.StatfsOut) fuse.Status {
	return f.do(cancel, func(ctx context.Context) error {
		// The kernel says who asks: they see what their quotas leave.
		cred := f.cred(h)
		s, err := f.vfs.StatFSFor(ctx, &cred)
		if err != nil {
			return err
		}
		const block = 4096
		out.Bsize, out.Frsize = block, block
		out.Blocks = s.BytesTotal / block
		out.Bfree, out.Bavail = s.BytesFree/block, s.BytesFree/block
		out.Files, out.Ffree = s.FilesTotal, s.FilesFree
		out.NameLen = 255
		return nil
	})
}

// xattrName is the name of an extended attribute as the file system layer
// has it. One of the user namespace is without its prefix, as a client of
// NFS sends it. Beside those there are the system attributes, which are
// kept apart from them, and of which one name is taken.
func xattrName(name string) (rest string, system bool, err error) {
	if name == xattrNTACL {
		return name, true, nil
	}
	rest, ok := strings.CutPrefix(name, xattrUser)
	if !ok || rest == "" {
		return "", false, errNotSupported
	}
	return rest, false, nil
}

const xattrUser = "user."

// xattrNTACL is where Samba keeps the access control list of Windows of a
// file. The kernel lets only a privileged process set an attribute of the
// security namespace. The other names of that namespace mean something to
// the kernel (capabilities, labels), and are not taken.
const xattrNTACL = "security.NTACL"

func (f *FS) GetXAttr(cancel <-chan struct{}, h *fuse.InHeader, name string, dest []byte) (n uint32, st fuse.Status) {
	st = f.do(cancel, func(ctx context.Context) error {
		name, system, err := xattrName(name)
		if err != nil {
			return err
		}
		var v []byte
		if system {
			v, err = f.vfs.GetSystemXattr(ctx, h.NodeId, name)
		} else {
			v, err = f.vfs.GetXattr(ctx, f.cred(h), h.NodeId, name)
		}
		if err != nil {
			return err
		}
		n = uint32(len(v))
		if len(dest) == 0 {
			return nil
		}
		if len(v) > len(dest) {
			return errRange
		}
		copy(dest, v)
		return nil
	})
	if st == fuse.EIO && n > 0 {
		st = fuse.ERANGE
	}
	return n, st
}

var errRange = errors.New("fusefs: buffer too small")

func (f *FS) ListXAttr(cancel <-chan struct{}, h *fuse.InHeader, dest []byte) (n uint32, st fuse.Status) {
	st = f.do(cancel, func(ctx context.Context) error {
		names, err := f.vfs.ListXattrs(ctx, f.cred(h), h.NodeId)
		if err != nil {
			return err
		}
		system, err := f.vfs.ListSystemXattrs(ctx, h.NodeId)
		if err != nil {
			return err
		}
		var all []byte
		for _, name := range names {
			all = append(all, xattrUser...)
			all = append(all, name...)
			all = append(all, 0)
		}
		for _, name := range system {
			all = append(all, name...)
			all = append(all, 0)
		}
		n = uint32(len(all))
		if len(dest) == 0 {
			return nil
		}
		if len(all) > len(dest) {
			return errRange
		}
		copy(dest, all)
		return nil
	})
	if st == fuse.EIO && n > 0 {
		st = fuse.ERANGE
	}
	return n, st
}

func (f *FS) SetXAttr(cancel <-chan struct{}, in *fuse.SetXAttrIn, name string, data []byte) fuse.Status {
	const create, replace = 1, 2
	m := vfs.XattrEither
	switch in.Flags {
	case create:
		m = vfs.XattrCreate
	case replace:
		m = vfs.XattrReplace
	}
	return f.do(cancel, func(ctx context.Context) error {
		name, system, err := xattrName(name)
		if err != nil {
			return err
		}
		if system {
			_, err = f.vfs.SetSystemXattr(ctx, in.NodeId, name, data, m)
		} else {
			_, err = f.vfs.SetXattr(ctx, f.cred(&in.InHeader), in.NodeId, name, data, m)
		}
		return err
	})
}

func (f *FS) RemoveXAttr(cancel <-chan struct{}, h *fuse.InHeader, name string) fuse.Status {
	return f.do(cancel, func(ctx context.Context) error {
		name, system, err := xattrName(name)
		if err != nil {
			return err
		}
		if system {
			_, err = f.vfs.RemoveSystemXattr(ctx, h.NodeId, name)
		} else {
			_, err = f.vfs.RemoveXattr(ctx, f.cred(h), h.NodeId, name)
		}
		return err
	})
}
