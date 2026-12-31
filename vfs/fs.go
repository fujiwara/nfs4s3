// Package vfs implements a POSIX file system on the metadata store and the
// object store. It knows nothing about NFS: the NFS layer calls this API
// and maps its errors.
package vfs

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fujiwara/nfs4s3/blockcache"
	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/segment"
)

const (
	formatVersion = 1

	// identitySize is the length of the identity of a file system: its
	// numeric ID and the key of its file handles.
	identitySize = 8 + 32

	// inoBatch is how many inode numbers are reserved by one commit.
	inoBatch = 1024

	// lockStripes is the number of inode locks. An inode uses the lock
	// its number hashes to.
	lockStripes = 256

	// squashedID replaces the IDs of root when root squash is on.
	squashedID = 65534

	scanPageSize = 1024
)

// Async says which changes are acknowledged before they are in S3.
type Async int

const (
	// AsyncDefault is what Options.Async says, for a caller that does not
	// say (Cred.Async). In Options.Async it is AsyncNone.
	AsyncDefault Async = iota
	// AsyncNone acknowledges a change when it is in S3.
	AsyncNone
	// AsyncNamespace acknowledges the changes of names and attributes
	// (create, remove, rename, link, set attributes) before they are in
	// S3. A crash takes back the latest of them. Data that was written
	// synchronously or committed is in S3 when that returns, and with it
	// every change made before.
	AsyncNamespace
	// AsyncAll acknowledges synchronous writes and commits of data early
	// too: a crash loses the data that the background flush has not
	// reached, whatever the client asked for.
	AsyncAll
)

// Options configure Open. Zero fields take the defaults.
type Options struct {
	// Async says which changes are acknowledged before they are in S3,
	// for the callers that do not say themselves (Cred.Async). Anything
	// but AsyncNone needs a metadata store that is a metastore.Lazy.
	Async Async

	// FSID is the file system ID, which is the key prefix of the file
	// system in the bucket and is recorded in every segment.
	FSID string

	// Limiter says what the subjects of the quotas may use. Default:
	// the limits that were set with SetLimits. It is asked only in a
	// file system that counts.
	Limiter Limiter

	// InlineThreshold is the size up to which written data is stored in
	// the metadata store instead of a segment. Default 4 KiB.
	InlineThreshold int

	// InlineLimit is how much data of one file may gather in the metadata
	// store before it is moved to a segment in the background. Default
	// 1 MiB; negative never moves it.
	InlineLimit int64

	// SegmentTargetSize is the size at which a flush starts a new segment.
	// Default 32 MiB.
	SegmentTargetSize int64

	// BufferLimit bounds the buffered writes. Above half of it, the
	// buffers are flushed in the background; above all of it, writes
	// that would only be buffered fail with ErrBusy. Default 256 MiB.
	BufferLimit int64

	// Uploaders is the number of segments uploaded at a time. Default 4.
	Uploaders int

	// GroupCommitWindow is how long an uploader waits for the data of
	// more flushes before it uploads a segment. Zero does not wait: a
	// segment then holds what queued up while all uploaders were busy.
	GroupCommitWindow time.Duration

	// ObserveWait, if set, is called with the time an operation waited
	// for a lock: inode_read and inode_write are the locks that order the
	// changes of an inode, file_flush is the one that lets a file be
	// flushed by one operation at a time.
	ObserveWait func(lock string, d time.Duration)

	// Cache, if set, serves the reads of segments.
	Cache *blockcache.Cache

	// ReadAhead is how far ahead of a sequential read segments are loaded
	// into the cache. Default 32 MiB; negative disables. It has no effect
	// without a cache.
	ReadAhead int64

	// FlushInterval is how long written data may stay in the buffer
	// before it is flushed in the background. Default 5 seconds; negative
	// disables the background flush.
	FlushInterval time.Duration

	// GCInterval is how often the garbage collection runs in the
	// background. Default 10 minutes; negative disables it.
	GCInterval time.Duration

	// GC configures the garbage collection in the background. The zero
	// value takes the defaults: a grace time of an hour, a stray age of
	// a day, a repack threshold of one half, and a limit of 1 GiB per
	// run.
	GC GCOptions

	// DisableRootSquash keeps UID 0 and GID 0 as they are. By default
	// they are replaced by 65534.
	DisableRootSquash bool

	// Now is the clock. Default time.Now.
	Now func() time.Time

	// TempDir is where the metadata of a snapshot is written before it
	// is uploaded. Default: the directory for temporary files of the
	// system.
	TempDir string

	// Logger receives the errors of background work. Nil discards them.
	Logger *slog.Logger
}

func (o *Options) setDefaults() error {
	if o.FSID == "" {
		return errors.New("vfs: file system ID is required")
	}
	if o.InlineThreshold == 0 {
		o.InlineThreshold = 4 << 10
	}
	if o.InlineThreshold < 0 || o.InlineThreshold > MaxExtentSize {
		return fmt.Errorf("vfs: invalid inline threshold %d", o.InlineThreshold)
	}
	if o.InlineLimit == 0 {
		o.InlineLimit = 1 << 20
	}
	if o.SegmentTargetSize == 0 {
		o.SegmentTargetSize = 32 << 20
	}
	if o.BufferLimit == 0 {
		o.BufferLimit = 256 << 20
	}
	if o.Uploaders == 0 {
		o.Uploaders = 4
	}
	if o.ReadAhead == 0 {
		o.ReadAhead = 32 << 20
	}
	if o.BufferLimit < 0 || o.Uploaders < 0 || o.GroupCommitWindow < 0 {
		return errors.New("vfs: negative option")
	}
	if o.FlushInterval == 0 {
		o.FlushInterval = 5 * time.Second
	}
	if o.GCInterval == 0 {
		o.GCInterval = 10 * time.Minute
	}
	if o.GC == (GCOptions{}) {
		o.GC = DefaultGCOptions()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	return nil
}

// DefaultGCOptions returns the settings of the garbage collection in the
// background.
func DefaultGCOptions() GCOptions {
	return GCOptions{
		Grace:           time.Hour,
		StrayAge:        24 * time.Hour,
		RepackThreshold: 0.5,
		RepackLimit:     1 << 30,
		MergeBelow:      1 << 20,
	}
}

// MkfsOptions describe the root directory of a new file system.
type MkfsOptions struct {
	UID  uint32
	GID  uint32
	Mode uint32 // default 0755
	// Quota makes the file system count what is used, so that it can be
	// limited (quota.go). InitQuota does the same later.
	Quota bool
}

// Mkfs creates an empty file system in the metadata store. It fails with
// ErrExist if there already is one.
func Mkfs(ctx context.Context, meta metastore.Store, opts MkfsOptions) error {
	if err := checkRestored(ctx, meta); err != nil {
		return err
	}
	v, err := meta.Get(ctx, keyFormat)
	if err != nil {
		return err
	}
	if v != nil {
		return fmt.Errorf("%w: the metadata store already holds a file system", ErrExist)
	}
	if opts.Mode == 0 {
		opts.Mode = 0o755
	}
	now := time.Now().UnixNano()
	root := &inode{
		Ino:        RootIno,
		Type:       TypeDirectory,
		Mode:       opts.Mode & modeAll,
		UID:        opts.UID,
		GID:        opts.GID,
		Nlink:      2,
		Generation: newGeneration(),
		Atime:      now,
		Mtime:      now,
		Ctime:      now,
		Change:     uint64(now),
		Parent:     RootIno,
	}
	var b metastore.Batch
	b.Put(keyFormat, []byte{formatVersion})
	b.Put(keyNextIno, binary.BigEndian.AppendUint64(nil, RootIno+1))
	identity := make([]byte, identitySize)
	// crypto/rand.Read never fails.
	_, _ = rand.Read(identity)
	b.Put(keyIdentity, identity)
	b.Put(inodeKey(RootIno), root.encode())
	if opts.Quota {
		b.Put(keyQuota, []byte{1})
		for _, s := range subjectsOf(root.UID, root.GID) {
			b.Add(quotaKey(quotaInodes, s), 1)
		}
	}
	return meta.Commit(ctx, &b)
}

func newGeneration() uint32 {
	var b [4]byte
	// crypto/rand.Read never fails.
	_, _ = rand.Read(b[:])
	return binary.BigEndian.Uint32(b[:])
}

// FS is a file system. It is safe for concurrent use.
//
// A change to an inode is made under the lock of that inode, and the lock is
// held until the change has been persisted. Readers take the same lock, so
// they never see a state that could still be lost.
//
// With Options.Async, or for a caller with Cred.Async, the changes of names
// and attributes are not persisted when the lock is let go: what a reader
// sees may then be lost in a crash, all of it from some change on. A caller
// that waits can read such a state; what it changes itself is in S3 when it
// is answered, with every change before it.
type FS struct {
	meta metastore.Store
	// lazy is meta when it can acknowledge changes early, or nil.
	lazy metastore.Lazy
	// early says that a change was acknowledged early, or may be at any
	// moment: it is set before the first of them is committed, and stays.
	// Without it nobody has to ask the store whether one is on its way.
	early atomic.Bool
	// syncer is meta when its readers see changes before they are in S3,
	// or nil.
	syncer metastore.Syncer
	objs   objstore.Store
	opts   Options

	id      uint64
	handles *HandleCodec

	locks [lockStripes]sync.RWMutex

	// renameMu serializes the renames that move an entry to another
	// directory, so that the check for loops stays valid.
	renameMu sync.Mutex

	// Copies of inoBatch and scanPageSize, which tests lower.
	inoBatch     uint64
	scanPageSize int

	inoMu    sync.Mutex
	nextIno  uint64
	inoLimit uint64

	lastChange atomic.Uint64

	// truncations counts the changes of file sizes by SetAttr.
	truncations atomic.Uint64

	// holds counts, per inode, those who have the file open.
	holdMu sync.Mutex
	holds  map[uint64]int

	bufMu    sync.Mutex
	bufs     map[uint64]*fileBuf
	buffered atomic.Int64
	// room tells those who wait for the buffer to shrink.
	room broadcast

	packer *packer
	// flushNow wakes the background flush before its time.
	flushNow chan struct{}

	// Where the sequential reads of files have got to.
	raMu    sync.Mutex
	ra      map[uint64]*readState
	raSlots chan struct{}

	// What files have gathered inline, to be moved to segments.
	inlMu        sync.Mutex
	inl          map[uint64]*inlineState
	outlineSlots chan struct{}

	// flights tells the GC which segments it must leave alone.
	flights *flights
	// quota is what the file system counts and limits (quota.go).
	quota quota
	// pacer makes those wait who go faster than their limits allow.
	pacer pacer

	// view says that the file system is a view of the snapshot viewID:
	// it changes nothing.
	view   bool
	viewID SnapshotID

	// snapMu is held while a snapshot is made or deleted.
	snapMu sync.Mutex
	// snapshotStep, if set, is told how far the making or the deleting
	// of a snapshot is, and ends it with the error it returns. With
	// snapshotCrash, what there is of the snapshot is then left as it
	// is, as when the server goes away. For tests.
	snapshotStep  func(step string) error
	snapshotCrash bool

	// gcMu serializes the runs of the GC and guards gcDead: when each
	// unreferenced segment was first seen so.
	gcMu   sync.Mutex
	gcDead map[segment.ID]time.Time
	// gcBeforeScan, if set, runs when a run of the GC is about to read
	// the records of the segments. Tests use it.
	gcBeforeScan func()
	// gcDuringScan, if set, runs when a run of the GC reaches the extents
	// of a file.
	gcDuringScan func(ino uint64)
	gcStats      atomic.Pointer[GCStats]
	gcTotals     gcTotals

	// refusedWrites counts the writes that found the buffer full.
	refusedWrites atomic.Uint64

	bg   context.Context
	stop func()
	wg   sync.WaitGroup
	// bgMu guards bgClosed: whether Close has begun, after which no
	// background work may start.
	bgMu     sync.Mutex
	bgClosed bool
}

// spawn starts background work that Close waits for, and reports whether it
// did: not once Close has begun, which may already be waiting. Operations
// of clients can still run then, and a WaitGroup must not gain work while
// it is waited for at zero.
func (fs *FS) spawn(work func()) bool {
	fs.bgMu.Lock()
	defer fs.bgMu.Unlock()
	if fs.bgClosed {
		return false
	}
	fs.wg.Go(work)
	return true
}

// Open opens the file system that Mkfs created in the metadata store.
func Open(ctx context.Context, meta metastore.Store, objs objstore.Store, opts Options) (*FS, error) {
	if err := opts.setDefaults(); err != nil {
		return nil, err
	}
	if opts.Async == AsyncDefault {
		opts.Async = AsyncNone
	}
	lazy, _ := meta.(metastore.Lazy)
	if opts.Async != AsyncNone && lazy == nil {
		return nil, errors.New("vfs: the metadata store cannot acknowledge changes before they are persisted")
	}
	// A store without it has every change in S3 when a reader sees it.
	syncer, _ := meta.(metastore.Syncer)
	if err := checkRestored(ctx, meta); err != nil {
		return nil, err
	}
	v, err := meta.Get(ctx, keyFormat)
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, ErrNotFormatted
	}
	if len(v) != 1 || v[0] != formatVersion {
		return nil, fmt.Errorf("vfs: unsupported format version %v", v)
	}
	identity, err := meta.Get(ctx, keyIdentity)
	if err != nil {
		return nil, err
	}
	if len(identity) != identitySize {
		return nil, fmt.Errorf("%w: identity of the file system", ErrCorrupt)
	}
	id := binary.BigEndian.Uint64(identity)
	handles, err := NewHandleCodec(id, identity[8:])
	if err != nil {
		return nil, err
	}
	fs := &FS{
		meta: meta, objs: objs, opts: opts,
		id: id, handles: handles,
		bufs:     make(map[uint64]*fileBuf),
		holds:    make(map[uint64]int),
		inoBatch: inoBatch, scanPageSize: scanPageSize,
		flushNow:     make(chan struct{}, 1),
		ra:           make(map[uint64]*readState),
		raSlots:      make(chan struct{}, readAheadSlots),
		inl:          make(map[uint64]*inlineState),
		outlineSlots: make(chan struct{}, outlineSlots),
		lazy:         lazy,
		syncer:       syncer,
		flights:      newFlights(),
	}
	// The view of a snapshot has the objects of a file system that is
	// not its own, and must leave them alone.
	if v, err := meta.Get(ctx, keyView); err != nil {
		return nil, err
	} else if v != nil {
		if fs.viewID, err = parseSnapshotKey(string(v)); err != nil {
			return nil, fmt.Errorf("%w: snapshot of the view", ErrCorrupt)
		}
		fs.view, fs.objs = true, readOnlyObjects{objs}
	}
	if err := fs.openQuota(ctx); err != nil {
		return nil, err
	}
	fs.packer = newPacker(fs, opts.Uploaders, opts.GroupCommitWindow)
	// A snapshot that the server before left half made keeps the garbage
	// collection from deleting. A run of it tries again.
	if !fs.view {
		if err := fs.cleanSnapshots(ctx); err != nil && !errors.Is(err, metastore.ErrReadOnly) {
			opts.Logger.Warn("could not take away an unfinished snapshot", "error", err)
		}
	}
	fs.bg, fs.stop = context.WithCancel(context.Background())
	fs.wg.Go(func() { fs.flushLoop(fs.bg) })
	if opts.GCInterval > 0 && !fs.view {
		fs.wg.Go(func() { fs.gcLoop(fs.bg) })
	}
	return fs, nil
}

// Close flushes the buffered writes and stops the background work. It does
// not close the stores or the cache.
func (fs *FS) Close(ctx context.Context) error {
	fs.bgMu.Lock()
	fs.bgClosed = true
	fs.bgMu.Unlock()
	fs.stop()
	fs.wg.Wait()
	err := fs.Sync(ctx)
	fs.packer.close()
	return err
}

// ID returns the numeric ID of the file system, which was chosen at random
// when it was created.
func (fs *FS) ID() uint64 { return fs.id }

// Handles returns the codec of the file handles of the file system.
func (fs *FS) Handles() *HandleCodec { return fs.handles }

func (fs *FS) now() int64 {
	return fs.opts.Now().UnixNano()
}

// nextChange returns a new value for a change attribute. Values grow across
// the whole file system, and across restarts as long as the clock does, so a
// client never sees the same value for two different states of an inode.
func (fs *FS) nextChange() uint64 {
	now := uint64(fs.now())
	for {
		last := fs.lastChange.Load()
		next := max(last+1, now)
		if fs.lastChange.CompareAndSwap(last, next) {
			return next
		}
	}
}

// touch marks an inode as changed now.
func (fs *FS) touch(n *inode) {
	n.Ctime = fs.now()
	n.Change = max(n.Change+1, fs.nextChange())
}

// touchModified marks the content of an inode as changed now.
func (fs *FS) touchModified(n *inode) {
	fs.touch(n)
	n.Mtime = n.Ctime
}

func (fs *FS) squash(cred Cred) Cred {
	if fs.opts.DisableRootSquash {
		return cred
	}
	if cred.UID == 0 {
		cred.UID = squashedID
	}
	if cred.GID == 0 {
		cred.GID = squashedID
	}
	if slices.Contains(cred.Groups, 0) {
		groups := make([]uint32, len(cred.Groups))
		for i, g := range cred.Groups {
			if g == 0 {
				g = squashedID
			}
			groups[i] = g
		}
		cred.Groups = groups
	}
	return cred
}

func stripe(ino uint64) int {
	// Spread sequential inode numbers over the stripes.
	return int((ino * 0x9e3779b97f4a7c15) >> 56 % lockStripes)
}

// lock takes the write locks of the inodes, in a fixed order so that
// operations on several inodes cannot deadlock. It returns the unlock
// function.
func (fs *FS) lock(inos ...uint64) func() {
	if fs.opts.ObserveWait != nil {
		defer fs.observeWait("inode_write", time.Now())
	}
	stripes := make([]int, 0, len(inos))
	for _, ino := range inos {
		stripes = append(stripes, stripe(ino))
	}
	slices.Sort(stripes)
	stripes = slices.Compact(stripes)
	for _, s := range stripes {
		fs.locks[s].Lock()
	}
	return func() {
		for _, s := range slices.Backward(stripes) {
			fs.locks[s].Unlock()
		}
	}
}

func (fs *FS) rlock(ino uint64) func() {
	l := &fs.locks[stripe(ino)]
	if fs.opts.ObserveWait != nil {
		defer fs.observeWait("inode_read", time.Now())
	}
	l.RLock()
	return l.RUnlock
}

func (fs *FS) observeWait(lock string, since time.Time) {
	fs.opts.ObserveWait(lock, time.Since(since))
}

// getInode reads an inode. It returns ErrStale when there is none, which is
// what a handle to a removed file must yield.
//
// A named attribute and its directory come with the file they belong to,
// which decides the access to them. That file is read without its lock: a
// change of its mode that happens at the same time counts or does not.
func (fs *FS) getInode(ctx context.Context, ino uint64) (*inode, error) {
	n, err := fs.storedInode(ctx, ino)
	if err != nil || n.Role == RolePlain {
		return n, err
	}
	if n.governs, err = fs.storedInode(ctx, n.Parent); err != nil {
		return nil, err
	}
	return n, nil
}

// storedInode reads an inode as it is stored.
func (fs *FS) storedInode(ctx context.Context, ino uint64) (*inode, error) {
	v, err := fs.meta.Get(ctx, inodeKey(ino))
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, ErrStale
	}
	return decodeInode(ino, v)
}

func (fs *FS) getDir(ctx context.Context, ino uint64) (*inode, error) {
	n, err := fs.getInode(ctx, ino)
	if err != nil {
		return nil, err
	}
	if n.Type != TypeDirectory {
		return nil, ErrNotDir
	}
	return n, nil
}

func (fs *FS) getDirent(ctx context.Context, dir uint64, name string) (dirent, bool, error) {
	v, err := fs.meta.Get(ctx, direntKey(dir, name))
	if err != nil || v == nil {
		return dirent{}, false, err
	}
	d, err := decodeDirent(v)
	return d, err == nil, err
}

func (fs *FS) putInode(b *metastore.Batch, n *inode) {
	b.Put(inodeKey(n.Ino), n.encode())
	fs.count(b, n, false)
}

// asyncOf returns which changes of a caller are acknowledged before they
// are in S3: what the caller says, or else what Options.Async says. With a
// metadata store that cannot acknowledge early, every change waits.
func (fs *FS) asyncOf(cred Cred) Async {
	if cred.Async == AsyncDefault || fs.lazy == nil {
		return fs.opts.Async
	}
	return cred.Async
}

// commitLazy commits a change of names or attributes: one that is
// acknowledged before it is in S3 unless its caller waits (asyncOf).
func (fs *FS) commitLazy(ctx context.Context, cred Cred, b *metastore.Batch) error {
	if fs.asyncOf(cred) != AsyncNone {
		return fs.commitEarly(ctx, b)
	}
	return fs.meta.Commit(ctx, b)
}

// commitEarly commits a change and returns when it is applied. The mark
// is set first: whoever is answered after this change and does not find
// the mark was not behind it.
func (fs *FS) commitEarly(ctx context.Context, b *metastore.Batch) error {
	fs.early.Store(true)
	return fs.lazy.CommitLazy(ctx, b)
}

// persisted waits until every change that was acknowledged early is in S3.
func (fs *FS) persisted(ctx context.Context) error {
	if fs.early.Load() {
		return fs.lazy.Sync(ctx)
	}
	return nil
}

// durable waits until every change that a reader of the metadata can see
// by now is in S3. It is for those who read without the locks that the
// ones who change hold until their commit has returned, and then do what a
// restart cannot take back: see models/gc.qnt, WaitDurable.
func (fs *FS) durable(ctx context.Context) error {
	if fs.syncer != nil {
		return fs.syncer.Sync(ctx)
	}
	return nil
}

// allocIno returns an unused inode number. Numbers are reserved in batches,
// so a crash leaves gaps but never hands out a number twice.
func (fs *FS) allocIno(ctx context.Context) (uint64, error) {
	fs.inoMu.Lock()
	defer fs.inoMu.Unlock()
	if fs.nextIno == fs.inoLimit {
		v, err := fs.meta.Get(ctx, keyNextIno)
		if err != nil {
			return 0, err
		}
		if len(v) != 8 {
			return 0, fmt.Errorf("%w: inode counter", ErrCorrupt)
		}
		next := binary.BigEndian.Uint64(v)
		var b metastore.Batch
		b.Put(keyNextIno, binary.BigEndian.AppendUint64(nil, next+fs.inoBatch))
		if err := fs.meta.Commit(ctx, &b); err != nil {
			return 0, err
		}
		fs.nextIno, fs.inoLimit = next, next+fs.inoBatch
	}
	ino := fs.nextIno
	fs.nextIno++
	return ino, nil
}

// scan calls fn for the entries with the prefix from start on, page by page,
// until fn returns false.
func (fs *FS) scan(ctx context.Context, prefix, start []byte, fn func(kv metastore.KV) (bool, error)) error {
	return fs.scanPaged(ctx, prefix, start, fs.scanPageSize, fn)
}

// scanPaged is scan with a first page of the given size, for a caller that
// expects to stop after a few keys: the store reads a whole page whatever
// fn makes of it. The pages grow from there.
func (fs *FS) scanPaged(ctx context.Context, prefix, start []byte, page int, fn func(kv metastore.KV) (bool, error)) error {
	for {
		page = min(page, fs.scanPageSize)
		kvs, err := fs.meta.Scan(ctx, prefix, start, page)
		if err != nil {
			return err
		}
		for _, kv := range kvs {
			more, err := fn(kv)
			if err != nil || !more {
				return err
			}
		}
		if len(kvs) < page {
			return nil
		}
		start = append(slices.Clone(kvs[len(kvs)-1].Key), 0)
		page *= 4
	}
}

// Resolve returns the attributes of the inode a file handle names. It
// returns ErrStale when the inode is gone, or when the generation differs,
// which keeps a handle from ever naming another file than it was made for.
func (fs *FS) Resolve(ctx context.Context, ino uint64, generation uint32) (Attr, error) {
	attr, err := fs.GetAttr(ctx, ino)
	if err != nil {
		return Attr{}, err
	}
	if attr.Generation != generation {
		return Attr{}, ErrStale
	}
	return attr, nil
}

// StatFS describes the capacity of the file system.
type StatFS struct {
	BytesTotal uint64
	BytesFree  uint64
	FilesTotal uint64
	FilesFree  uint64
}

// UnlimitedBytes is the size that a file system without a limit reports:
// 4 EiB less a gibibyte. The object store tells no limit, and a size that
// could be one would be taken for one. Twice of it is still an offset in
// a file, which a program that tries to allocate more than is free needs,
// and so it is when a client has rounded it up to its blocks.
const UnlimitedBytes = 1<<62 - 1<<30

// StatFS returns the size of the file system and what is free of it.
// Without a limit the size is UnlimitedBytes, and what is used of it is
// the data in the segments as the last run of the garbage collection found
// it: nothing before the first.
//
// A file system that counts what is used reports that instead, and its
// limits, where it has them, as its size.
func (fs *FS) StatFS(ctx context.Context) (StatFS, error) {
	return fs.StatFSFor(ctx, nil)
}

// StatFSFor is StatFS for clients that are all one user and one group, as
// those of an export with fixed credentials: where the file system counts,
// the limits of that user and that group are its size too, so that the
// clients see what they have left.
func (fs *FS) StatFSFor(ctx context.Context, cred *Cred) (StatFS, error) {
	const files = 1 << 32
	st := StatFS{BytesTotal: UnlimitedBytes, BytesFree: fs.bytesFree(), FilesTotal: files, FilesFree: files}
	if !fs.quota.enabled {
		return st, nil
	}
	subjects := []Subject{{Kind: SubjectFS}}
	if cred != nil {
		subjects = append(subjects, Subject{SubjectUser, cred.UID}, Subject{SubjectGroup, cred.GID})
	}
	for i, s := range subjects {
		limits, err := fs.quota.limiter.Limits(ctx, s)
		if err != nil {
			return st, storeError(err)
		}
		if i > 0 && limits.Bytes == 0 && limits.Inodes == 0 {
			continue
		}
		used, err := usage(ctx, fs.meta, s)
		if err != nil {
			return st, storeError(err)
		}
		left := func(limit uint64, used int64) uint64 {
			return limit - min(limit, uint64(max(used, 0)))
		}
		switch {
		case limits.Bytes != 0:
			if i == 0 || limits.Bytes < st.BytesTotal {
				st.BytesTotal = limits.Bytes
			}
			st.BytesFree = min(st.BytesFree, left(limits.Bytes, used.Bytes))
		case i == 0:
			// Counted now, and not as the garbage collection found
			// it some time ago.
			st.BytesFree = left(st.BytesTotal, used.Bytes)
		}
		if limits.Inodes != 0 {
			if i == 0 || limits.Inodes < st.FilesTotal {
				st.FilesTotal = limits.Inodes
			}
			st.FilesFree = min(st.FilesFree, left(limits.Inodes, used.Inodes))
		}
	}
	st.BytesFree = min(st.BytesFree, st.BytesTotal)
	st.FilesFree = min(st.FilesFree, st.FilesTotal)
	return st, nil
}

func (fs *FS) bytesFree() uint64 {
	free := uint64(UnlimitedBytes)
	if last, ok := fs.LastGC(); ok {
		free -= min(free, last.SegmentBytes)
	}
	return free
}

// checkRestored fails when the metadata is in the middle of being replaced
// by that of a snapshot.
func checkRestored(ctx context.Context, meta metastore.Store) error {
	v, err := meta.Get(ctx, keyRestoring)
	if err != nil {
		return err
	}
	if v != nil {
		return fmt.Errorf("%w (snapshot %s)", ErrRestoring, shownSnapshot(v))
	}
	return nil
}
