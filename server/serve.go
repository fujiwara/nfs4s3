// Package server is a server of a file system on stores that its caller
// opens: the metrics, the admin endpoint, the file system, NFS or FUSE, and
// the stop. The command nfs4s3 is this with S3 and SQLite; a command on other
// stores is this with its own. The package does not import an
// implementation of a store.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"path/filepath"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/fujiwara/nfs4s3/blockcache"
	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/segment"
	"github.com/fujiwara/nfs4s3/vfs"
)

// Stores are what holds a file system.
type Stores struct {
	// Meta holds the metadata. Serve closes it.
	Meta metastore.Store
	// Objects holds the data.
	Objects objstore.Store
	// MetaStats, if set, returns the counts of the metadata store, for
	// the metrics and for the health check. Without it the server never
	// reports itself as unhealthy.
	MetaStats func() MetaStats
}

// MetaStats are the counts of a metadata store.
type MetaStats struct {
	// Commits counts the groups of batches that were persisted, and
	// Batches the batches in them.
	Commits, Batches uint64
	// SyncRetries counts the attempts to persist that failed and were
	// made again.
	SyncRetries uint64
	// PendingSince is when the commit in progress began, or zero when
	// none is.
	PendingSince time.Time
}

// Env is what Serve gives to what its caller brings: the function that opens
// the stores, and the front end.
type Env struct {
	// Logger is the logger of the server.
	Logger *slog.Logger
	// Fenced is to be called when the metadata store finds, other than
	// in a request of the server, that another writer has taken the
	// file system over. The server then stops. It is nil for a command
	// that does not serve.
	Fenced func()
	// ObserveRequest, ObserveAttempt and ObserveCommit measure: the
	// requests to the object store (objstore.NewObserved), the HTTP
	// requests of the S3 client, and the commits of the metadata store
	// with the batches in them. They are nil when no metrics are
	// exported.
	ObserveRequest func(objstore.Request)
	ObserveAttempt func(objstore.Attempt)
	ObserveCommit  func(batches int, d time.Duration)

	// Meter, if not nil, is where a store registers metrics of its own.
	// It is nil when no metrics are exported.
	Meter metric.Meter

	waiting func(status func() string, promote func()) error
	// metrics is nil when no metrics are exported.
	metrics *metrics
}

// Waiting says that the server waits before it opens the stores, as a
// standby does, until promote is called. If there is an admin endpoint, it
// is served from now on: /healthz answers with the status, and POST /promote
// calls promote.
func (e *Env) Waiting(status func() string, promote func()) error {
	if e.waiting == nil {
		return nil
	}
	return e.waiting(status, promote)
}

// ErrStopped is what the function that opens the stores returns when the
// context ended while it waited to be told to open them. Serve then returns
// without an error.
var ErrStopped = errors.New("stopped while waiting")

// Serve serves a file system through a front end, which is NFS, a FUSE mount
// or the one of the options, until the context ends or the front end returns. It calls open for the stores, after it has set up the
// metrics, and closes the metadata store when it returns.
//
// What the stores must do is in the packages objstore and metastore.
func Serve(ctx context.Context, opts Options, open func(context.Context, *Env) (*Stores, error)) (err error) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	if opts.FSID == "" {
		return errors.New("the ID of the file system is required")
	}
	if opts.GCGrace < 0 || opts.GCStrayAge < 0 || opts.RepackThreshold < 0 || opts.RepackThreshold > 1 {
		return errors.New("the times of the garbage collection must not be negative, and the repack threshold must be between 0 and 1")
	}
	// Zero stands for the default.
	if opts.LeaseTime != 0 && opts.LeaseTime < time.Second {
		return errors.New("the lease time must be at least a second")
	}
	if f, ok := opts.Frontend.(*NFS); ok && f != nil {
		opts.Frontend = *f
	}
	// What can be said before the file system is taken from another
	// server is said here.
	if err := opts.check(); err != nil {
		return err
	}
	async := map[string]vfs.Async{"namespace": vfs.AsyncNamespace, "all": vfs.AsyncAll}[opts.Async]
	var snapshot segment.ID
	if opts.Snapshot != "" {
		if snapshot, err = segment.ParseID(opts.Snapshot); err != nil {
			return fmt.Errorf("--snapshot %q: not the ID of a snapshot", opts.Snapshot)
		}
		if async != vfs.AsyncNone {
			return errors.New("--async is for a file system that is written: a snapshot is not")
		}
	}
	if async != vfs.AsyncNone {
		if opts.AsyncInterval <= 0 {
			return errors.New("--async-interval must be positive")
		}
		if async == vfs.AsyncAll && opts.FlushInterval <= 0 {
			return errors.New("--async=all needs a positive --flush-interval: nothing else uploads the writes")
		}
	}
	// Shutting down takes requests to S3, which must not be cut short
	// by the signal that asked for it.
	shutdown := context.WithoutCancel(ctx)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// A server that lost the file system to another one can only stop.
	// The metadata store notices even when no request is being served.
	fenced := func() { cancel(metastore.ErrFenced) }
	env := &Env{Logger: logger, Fenced: fenced}
	// Metrics are measured when the environment says where to send them.
	var m *metrics
	provider, err := newMeterProvider(ctx, opts)
	if err != nil {
		return err
	}
	if provider != nil {
		otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
			logger.Warn("metrics", "error", err)
		}))
		defer func() {
			// Send what was measured last.
			flush, cancel := context.WithTimeout(shutdown, 5*time.Second)
			defer cancel()
			if serr := provider.Shutdown(flush); serr != nil {
				logger.Warn("the last metrics were not exported", "error", serr)
			}
		}()
		if m, err = newMetrics(provider); err != nil {
			return err
		}
		logger.Info("exporting metrics")
		env.Meter, env.metrics = m.meter, m
		env.ObserveRequest, env.ObserveAttempt, env.ObserveCommit = m.observeS3, m.observeAttempt, m.observeCommit
	}
	// The admin endpoint of a standby is there before the file system.
	var adm *admin
	listenAdmin := func() (func(), error) {
		al, lerr := net.Listen("tcp", opts.AdminListen)
		if lerr != nil {
			return nil, lerr
		}
		adm = &admin{stall: opts.HealthStall, profiling: opts.AdminPprof}
		adminDone := make(chan error, 1)
		go func() { adminDone <- adm.serve(ctx, al) }()
		logger.Info("serving the admin endpoint", "listen", al.Addr().String())
		if opts.OnAdminListen != nil {
			opts.OnAdminListen(al.Addr())
		}
		return func() {
			cancel(nil)
			if aerr := <-adminDone; aerr != nil {
				err = errors.Join(err, fmt.Errorf("admin endpoint: %w", aerr))
			}
		}, nil
	}
	// One that open started stops after the stores are closed.
	var stopEarlyAdmin func()
	defer func() {
		if stopEarlyAdmin != nil {
			stopEarlyAdmin()
		}
	}()
	env.waiting = func(status func() string, promote func()) error {
		if opts.AdminListen == "" {
			return nil
		}
		if adm == nil {
			stop, err := listenAdmin()
			if err != nil {
				return err
			}
			stopEarlyAdmin = stop
		}
		adm.setWaiting(status, promote)
		return nil
	}
	stores, err := open(ctx, env)
	if errors.Is(err, ErrStopped) {
		logger.Info("shutting down")
		return nil
	}
	if err != nil {
		return err
	}
	meta, objs := stores.Meta, stores.Objects
	defer func() {
		err = errors.Join(err, meta.Close(shutdown))
	}()
	if opts.Snapshot != "" {
		// The metadata store is one for the view, which the file
		// system then is: one that holds a file system is refused.
		start := time.Now()
		stats, err := vfs.LoadSnapshotView(ctx, meta, objs, snapshot, vfs.ViewOptions{FSID: opts.FSID, TempDir: opts.Dir})
		if err != nil {
			return fmt.Errorf("snapshot %s: %w", snapshot, err)
		}
		if stats.Loaded {
			logger.Info("loaded the metadata of the snapshot", "snapshot", snapshot.String(),
				"keys", stats.Keys, "segments", stats.Segments, "seconds", time.Since(start).Seconds())
		}
		logger.Info("serving a snapshot: read-only, and nothing in the object store is changed", "snapshot", snapshot.String())
	}
	flush := opts.FlushInterval
	if flush <= 0 {
		flush = -1
	}
	cache, err := openCache(objs, opts, logger)
	if err != nil {
		return err
	}
	if cache != nil {
		defer cache.Close()
	}
	inlineLimit := int64(opts.InlineLimit)
	if inlineLimit <= 0 {
		inlineLimit = -1
	}
	readAhead := int64(opts.ReadAhead)
	if readAhead <= 0 {
		readAhead = -1
	}
	gcInterval := opts.GCInterval
	if gcInterval <= 0 {
		gcInterval = -1
	}
	gcOpts := vfs.GCOptions{
		Grace:           opts.GCGrace,
		StrayAge:        opts.GCStrayAge,
		RepackThreshold: opts.RepackThreshold,
		RepackLimit:     vfs.DefaultGCOptions().RepackLimit,
		MergeBelow:      int64(opts.GCMergeBelow),
	}
	var observeWait func(string, time.Duration)
	if m != nil {
		observeWait = m.observeLockWait
	}
	if async != vfs.AsyncNone {
		logger.Warn("changes are acknowledged before they are in S3: a crash loses the latest of them",
			"async", opts.Async, "async_interval", opts.AsyncInterval.String(), "flush_interval", opts.FlushInterval.String())
	}
	fs, err := vfs.Open(ctx, meta, objs, vfs.Options{
		Async:       async,
		FSID:        opts.FSID,
		ObserveWait: observeWait,
		// With FUSE the kernel has checked who may do what.
		DisableRootSquash: opts.NoRootSquash || opts.FuseMount != "",
		GCInterval:        gcInterval,
		SegmentTargetSize: int64(opts.SegmentSize),
		Capacity:          uint64(opts.Capacity),
		Limiter:           opts.Limiter,
		InlineThreshold:   int(opts.InlineThreshold),
		InlineLimit:       inlineLimit,
		GC:                gcOpts,
		FlushInterval:     flush,
		BufferLimit:       int64(opts.BufferLimit),
		GroupCommitWindow: opts.GroupCommitWindow,
		Cache:             cache,
		ReadAhead:         readAhead,
		Logger:            logger,
		// The metadata of a snapshot, until it is uploaded.
		TempDir: opts.Dir,
	})
	if errors.Is(err, vfs.ErrNotFormatted) {
		return fmt.Errorf("%w; create it with the init command", err)
	}
	if err != nil {
		return err
	}
	defer func() {
		// Persist what clients have written but not committed.
		if cerr := fs.Close(shutdown); cerr != nil && !errors.Is(cerr, metastore.ErrFenced) {
			err = errors.Join(err, fmt.Errorf("flush: %w", cerr))
		}
	}()

	if m != nil {
		if err := m.watch(fs, stores.MetaStats, cache); err != nil {
			return err
		}
	}
	if opts.AdminListen != "" {
		if adm == nil {
			stop, err := listenAdmin()
			if err != nil {
				return err
			}
			defer stop()
		}
		adm.setServing(
			func() time.Time {
				if stores.MetaStats == nil {
					return time.Time{}
				}
				return stores.MetaStats().PendingSince
			},
			func(ctx context.Context) (vfs.GCStats, error) { return fs.GC(ctx, gcOpts) },
			fs, fs,
		)
	}
	// Where the file system is, for the log.
	where := []any{"fs-id", opts.FSID}
	if opts.Bucket != "" {
		where = []any{"bucket", opts.Bucket, "fs-id", opts.FSID}
	}
	var front Frontend
	switch f := opts.Frontend.(type) {
	case NFS:
		f.opts, f.where = opts, where
		front = f
	case nil:
		if opts.FuseMount != "" {
			front = fuseFrontend{opts: opts, where: where}
		} else {
			front = NFS{opts: opts, where: where}
		}
	default:
		front = f
	}
	// Being asked to stop while still starting is not a failure.
	if err := front.Serve(ctx, fs, env); err != nil && !(errors.Is(err, context.Canceled) && ctx.Err() != nil) {
		return err
	}
	if cause := context.Cause(ctx); errors.Is(cause, metastore.ErrFenced) {
		return fmt.Errorf("another server has taken over the file system: %w", cause)
	}
	logger.Info("shutting down")
	return nil
}

// openCache creates the cache of the data read from the object store, or
// returns nil when it is turned off.
func openCache(objs objstore.Store, opts Options, logger *slog.Logger) (*blockcache.Cache, error) {
	if opts.CacheMemory <= 0 {
		return nil, nil
	}
	o := blockcache.Options{
		MemoryBytes: int64(opts.CacheMemory),
		DiskBytes:   int64(opts.CacheDisk),
		Logger:      logger,
	}
	if o.DiskBytes > 0 {
		if opts.Dir == "" {
			return nil, errors.New("a cache on disk needs a local directory")
		}
		o.Dir = filepath.Join(opts.Dir, "cache")
	}
	return blockcache.New(objs, o)
}
