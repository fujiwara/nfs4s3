// Package nfs4s3 is an NFSv4.1 and NFSv4.2 server that keeps everything in S3.
package nfs4s3

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"time"

	"github.com/alecthomas/kong"

	"github.com/fujiwara/nfs4s3/internal/blockcache"
	"github.com/fujiwara/nfs4s3/internal/fusefs"
	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/internal/nfs4"
	"github.com/fujiwara/nfs4s3/internal/objstore"
	"github.com/fujiwara/nfs4s3/internal/vfs"
)

// aliveInterval is how often a server says in S3 that it is alive. A start
// waits three of them for a server that was killed.
const aliveInterval = 5 * time.Second

// CLI is the command line of nfs4s3.
type CLI struct {
	// aliveInterval replaces the constant in tests, and guardWait how
	// long a start waits for a server to show that it is alive.
	aliveInterval, guardWait time.Duration

	Bucket           string `help:"S3 bucket that holds the file system." env:"NFS4S3_BUCKET"`
	FSID             string `name:"fs-id" help:"ID of the file system, which is its key prefix in the bucket." env:"NFS4S3_FS_ID"`
	Region           string `help:"AWS region of the bucket. Default: from the AWS configuration." env:"NFS4S3_REGION"`
	Endpoint         string `help:"Endpoint URL of an S3 compatible server." env:"NFS4S3_ENDPOINT"`
	PathStyle        bool   `help:"Use path-style addressing, which most S3 compatible servers need." env:"NFS4S3_PATH_STYLE"`
	S3MaxConnections int    `name:"s3-max-connections" help:"How many connections to S3 there may be at a time. Requests that find them all in use wait. 0 is the default of the AWS SDK, which is 2048." default:"128" env:"NFS4S3_S3_MAX_CONNECTIONS"`
	Dir              string `help:"Local directory for the working copy of the metadata. Its content is replaced at every start. Default: a directory per file system in the user's cache directory." env:"NFS4S3_DIR" type:"path"`
	Takeover         bool   `help:"Take the file system over although its server is alive, which stops that server. Without it, a command that needs the file system for itself fails when it finds the server alive; one that stopped or was killed is always replaced." env:"NFS4S3_TAKEOVER"`
	LogLevel         string `help:"Log level." default:"info" enum:"debug,info,warn,error" env:"NFS4S3_LOG_LEVEL"`
	LogFormat        string `help:"Log format. Logs go to the standard error output." default:"json" enum:"json,text" env:"NFS4S3_LOG_FORMAT"`

	Init    InitCmd    `cmd:"" help:"Create an empty file system."`
	Serve   ServeCmd   `cmd:"" help:"Serve the file system over NFSv4.1 and NFSv4.2."`
	GC      GCCmd      `cmd:"" name:"gc" help:"Run the garbage collection once, without serving. Takes the file system over: a server that serves it stops."`
	Fsck    FsckCmd    `cmd:"" help:"Check the consistency of the file system. Reads a snapshot, so a running server is not disturbed."`
	Version VersionCmd `cmd:"" help:"Show the version."`
}

// InitCmd creates a file system.
type InitCmd struct {
	RootUID  uint32 `name:"root-uid" help:"Owner of the root directory." default:"0"`
	RootGID  uint32 `name:"root-gid" help:"Group of the root directory." default:"0"`
	RootMode string `help:"Mode of the root directory, in octal." default:"0755"`
}

// ServeCmd serves a file system.
type ServeCmd struct {
	FuseMount     string        `name:"fuse-mount" help:"Mount the file system at this directory through FUSE, on this host, instead of serving NFS. Needs fusermount3." placeholder:"DIR" env:"NFS4S3_FUSE_MOUNT"`
	Listen        string        `help:"Address to listen on." default:"0.0.0.0:2049" env:"NFS4S3_LISTEN"`
	NoRootSquash  bool          `help:"Do not map UID 0 and GID 0 to 65534." env:"NFS4S3_NO_ROOT_SQUASH"`
	FlushInterval time.Duration `help:"How long written data may stay in memory before it is uploaded." default:"5s" env:"NFS4S3_FLUSH_INTERVAL"`
	LeaseTime     time.Duration `help:"How long a client keeps its state without contact, and how long clients may reclaim state after a restart." default:"90s" env:"NFS4S3_LEASE_TIME"`

	Async         string        `help:"Which changes are acknowledged before they are in S3, where a crash loses the latest of them. namespace: creating, removing, renaming and changing attributes, which reach S3 within --async-interval; fsync still waits for S3. all: also writes and fsync, which reach S3 within --flush-interval." enum:"none,namespace,all" default:"none" env:"NFS4S3_ASYNC"`
	AsyncInterval time.Duration `help:"With --async, how long a change of the namespace may wait for its upload." default:"1s" env:"NFS4S3_ASYNC_INTERVAL"`

	BufferLimit       Size          `help:"Memory for written data that is not uploaded yet. Above half of it uploads start early; above all of it clients are told to wait." default:"256MiB" env:"NFS4S3_BUFFER_LIMIT"`
	CommitPipeline    int           `help:"How many uploads of metadata may be on their way to S3 at a time. With 1, a change waits for the upload that is under way before its own begins." default:"1" env:"NFS4S3_COMMIT_PIPELINE"`
	GroupCommitWindow time.Duration `help:"How long to wait for more changes before uploading, so that they share requests to S3. Adds that much latency to every change." default:"0s" env:"NFS4S3_GROUP_COMMIT_WINDOW"`
	CacheMemory       Size          `help:"Memory for the cache of data read from S3. 0 disables the cache." default:"256MiB" env:"NFS4S3_CACHE_MEMORY"`
	CacheDisk         Size          `help:"Disk space, below --dir, for the cache of data read from S3. 0 keeps the cache in memory only." default:"1GiB" env:"NFS4S3_CACHE_DISK"`
	ReadAhead         Size          `help:"How far ahead of a sequential read data is fetched from S3. 0 disables it." default:"32MiB" env:"NFS4S3_READ_AHEAD"`

	GCInterval      time.Duration `name:"gc-interval" help:"How often the garbage collection runs. 0 disables it." default:"10m" env:"NFS4S3_GC_INTERVAL"`
	GCGrace         time.Duration `name:"gc-grace" help:"How long a segment that nothing refers to is kept before it is deleted." default:"1h" env:"NFS4S3_GC_GRACE"`
	GCStrayAge      time.Duration `name:"gc-stray-age" help:"How old an object that the metadata does not know must be before it is deleted." default:"24h" env:"NFS4S3_GC_STRAY_AGE"`
	RepackThreshold float64       `help:"Segments of which less than this share is still in use are rewritten. 0 disables rewriting." default:"0.5" env:"NFS4S3_REPACK_THRESHOLD"`
	GCMergeBelow    Size          `name:"gc-merge-below" help:"Segments with less data in use than this are copied together into larger ones, so that files written one by one do not take a request to S3 each to read. 0 disables it." default:"1MiB" env:"NFS4S3_GC_MERGE_BELOW"`

	Standby         bool          `help:"Do not serve yet: follow the server that has the file system, keeping a copy of its metadata, and take over when told to, by SIGUSR1 or by POST /promote on the admin endpoint. The server that is replaced stops." env:"NFS4S3_STANDBY"`
	StandbyInterval time.Duration `help:"How often a standby looks for changes of the metadata." default:"5s" env:"NFS4S3_STANDBY_INTERVAL"`

	AdminListen     string        `help:"Address for the HTTP endpoint with /healthz, POST /gc and POST /promote. Not served when empty. It has no authentication: keep it off public networks." env:"NFS4S3_ADMIN_LISTEN"`
	AdminPprof      bool          `name:"admin-pprof" help:"Serve the profiles of the Go runtime on the admin endpoint, below /debug/pprof/: where the memory and the CPU time go." env:"NFS4S3_ADMIN_PPROF"`
	ShutdownTimeout time.Duration `help:"How long requests in progress get to finish and to be answered when the server is stopped. Their clients would send them again to the next server, which fails for a rename, a remove or a link that was done. 0 closes the connections at once." default:"10s" env:"NFS4S3_SHUTDOWN_TIMEOUT"`
	HealthStall     time.Duration `help:"How long a change may wait for S3 before /healthz reports the server as unhealthy." default:"30s" env:"NFS4S3_HEALTH_STALL"`
	SegmentSize     Size          `help:"Size at which a segment, the unit of upload of file data, is closed." default:"32MiB" env:"NFS4S3_SEGMENT_SIZE"`
	Capacity        Size          `help:"The size the file system reports to clients (df). It limits nothing: S3 has no limit to report, and a store with one fails writes on its own. Set it to what the store behind an S3 compatible server holds." default:"1PiB" env:"NFS4S3_CAPACITY"`
	InlineThreshold Size          `help:"Data up to this size is stored with the metadata instead of in a segment: at the head of a file, and anywhere when the writer waits for S3 (not with --async all)." default:"4KiB" env:"NFS4S3_INLINE_THRESHOLD"`
	InlineLimit     Size          `help:"How much data of one file may gather with the metadata before it is moved to a segment. 0 never moves it." default:"1MiB" env:"NFS4S3_INLINE_LIMIT"`

	// onStandby, if set, is called when the server stands by.
	onStandby func(*sqlitestore.Follower)
	// onListen, if set, is called with the address the server listens on.
	// onAdminListen is the same for the admin endpoint.
	onAdminListen func(net.Addr)
	// metricReader, if set, reads the metrics, whether or not they are
	// exported.
	metricReader sdkmetric.Reader
	onListen     func(net.Addr)
	// onMount, if set, is called with the directory once it is mounted.
	onMount func(string)
}

// GCCmd runs the garbage collection.
type GCCmd struct {
	RepackThreshold float64       `help:"Segments of which less than this share is still in use are rewritten. 0 disables rewriting." default:"0.5"`
	StrayAge        time.Duration `help:"How old an object that the metadata does not know must be before it is deleted." default:"0s"`
	MergeBelow      Size          `help:"Segments with less data in use than this are copied together into larger ones. 0 disables it." default:"1MiB"`

	// out receives the summary. Default: standard output.
	out io.Writer
}

// FsckCmd checks a file system.
type FsckCmd struct {
	VerifyData bool `help:"Download every segment that is in use and verify its checksums, instead of only checking that it exists."`

	// out receives the report. Default: standard output.
	out io.Writer
}

// VersionCmd prints the version.
type VersionCmd struct{}

// Run runs the command line in os.Args.
func Run(ctx context.Context) error {
	return RunArgs(ctx, os.Args[1:])
}

// RunArgs runs a command line.
func RunArgs(ctx context.Context, args []string) error {
	var cli CLI
	parser, err := kong.New(&cli,
		kong.Name("nfs4s3"),
		kong.Description("An NFSv4.1 and NFSv4.2 server that keeps everything in S3."),
	)
	if err != nil {
		return err
	}
	kctx, err := parser.Parse(args)
	if err != nil {
		return err
	}
	return cli.run(ctx, kctx.Command())
}

// NewLogger returns a logger that writes to w in the format "json" or
// "text", from the level on. An empty format is JSON, an empty level is
// info.
func NewLogger(w io.Writer, level, format string) (*slog.Logger, error) {
	var l slog.Level
	if level != "" {
		if err := l.UnmarshalText([]byte(level)); err != nil {
			return nil, err
		}
	}
	opts := &slog.HandlerOptions{Level: l}
	switch format {
	case "", "json":
		return slog.New(slog.NewJSONHandler(w, opts)), nil
	case "text":
		return slog.New(slog.NewTextHandler(w, opts)), nil
	}
	return nil, fmt.Errorf("unknown log format %q", format)
}

func (cli *CLI) run(ctx context.Context, command string) error {
	if command == "version" {
		fmt.Println("nfs4s3", Version)
		return nil
	}
	logger, err := NewLogger(os.Stderr, cli.LogLevel, cli.LogFormat)
	if err != nil {
		return err
	}
	// For what does not get the logger handed: libraries that log to
	// the default one, and the package log.
	slog.SetDefault(logger)

	if cli.Bucket == "" || cli.FSID == "" {
		return errors.New("--bucket and --fs-id are required")
	}
	switch command {
	case "init":
		return cli.init(ctx, logger)
	case "serve":
		return cli.serve(ctx, logger)
	case "fsck":
		return cli.fsck(ctx, logger)
	case "gc":
		return cli.gc(ctx, logger)
	}
	return fmt.Errorf("unknown command %q", command)
}

// openError is the error of a command that could not open the metadata
// store.
func openError(err error) error {
	if inUse := (*sqlitestore.InUseError)(nil); errors.As(err, &inUse) {
		return fmt.Errorf("the file system is served by process %d on %s since %s: stop that server, or take the file system over with --takeover",
			inUse.PID, inUse.Host, inUse.Started.Local().Format(time.RFC3339))
	}
	return fmt.Errorf("open the metadata store: %w", err)
}

// openStores opens the object store and the metadata store of the file
// system. Opening the metadata store takes it over from a process that has
// it open and is not alive, and with --takeover from any.
func (cli *CLI) openStores(ctx context.Context, logger *slog.Logger, onFenced func(), m *metrics) (objstore.Store, *sqlitestore.Store, error) {
	objs, opts, err := cli.storeOptions(ctx, logger, onFenced, m)
	if err != nil {
		return nil, nil, err
	}
	meta, err := sqlitestore.Open(ctx, opts)
	if err != nil {
		return nil, nil, openError(err)
	}
	return objs, meta, nil
}

// storeOptions opens the bucket and returns it with the options of the
// metadata store.
func (cli *CLI) storeOptions(ctx context.Context, logger *slog.Logger, onFenced func(), m *metrics) (objstore.Store, sqlitestore.Options, error) {
	var none sqlitestore.Options
	if cli.Serve.GroupCommitWindow < 0 {
		return nil, none, errors.New("the group commit window must not be negative")
	}
	var onAttempt func(objstore.Attempt)
	if m != nil {
		onAttempt = m.observeAttempt
	}
	s3, err := cli.openObjects(ctx, onAttempt)
	if err != nil {
		return nil, none, err
	}
	var objs objstore.Store = s3
	var onCommit func(int, time.Duration)
	if m != nil {
		objs = objstore.NewObserved(s3, m.observeS3)
		onCommit = m.observeCommit
	}
	dir, err := cli.localDir()
	if err != nil {
		return nil, none, err
	}
	// The metadata store empties its directory, so give it one that
	// nothing else uses.
	dir = filepath.Join(dir, "meta")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, none, err
	}
	var lazy time.Duration
	if cli.Serve.Async != "" && cli.Serve.Async != "none" {
		lazy = cli.Serve.AsyncInterval
	}
	return objs, sqlitestore.Options{
		ObjectStore: objs,
		Prefix:      cli.FSID + "/meta",
		Dir:         dir,
		OnFenced:    onFenced,
		OnCommit:    onCommit,
		Logger:      logger,

		AliveInterval: cmp.Or(cli.aliveInterval, aliveInterval),
		Guard:         !cli.Takeover,
		GuardWait:     cli.guardWait,

		GroupCommitWindow: cli.Serve.GroupCommitWindow,
		Pipeline:          cli.Serve.CommitPipeline,
		LazyInterval:      lazy,
	}, nil
}

// errStandbyStopped is why standBy returns when the server is stopped before
// it was told to take over.
var errStandbyStopped = errors.New("stopped while standing by")

// standBy follows the server that has the file system until it is told to
// take over, and then becomes the writer of the metadata store.
func (cli *CLI) standBy(ctx context.Context, logger *slog.Logger, opts sqlitestore.Options, a *admin, m *metrics) (*sqlitestore.Store, error) {
	f, err := sqlitestore.Follow(opts, cli.Serve.StandbyInterval)
	if err != nil {
		return nil, err
	}
	if m != nil {
		unwatch, err := m.watchStandby(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		defer unwatch()
	}
	promote := make(chan struct{}, 1)
	if a != nil {
		a.mu.Lock()
		a.following = f.Status
		a.promote = func() {
			select {
			case promote <- struct{}{}:
			default:
			}
		}
		a.mu.Unlock()
	}
	sig := make(chan os.Signal, 1)
	if signals := promoteSignals(); len(signals) > 0 {
		signal.Notify(sig, signals...)
		defer signal.Stop(sig)
	}
	logger.Info("standing by", "interval", cli.Serve.StandbyInterval.String())
	if cli.Serve.onStandby != nil {
		cli.Serve.onStandby(f)
	}
	select {
	case <-ctx.Done():
		f.Close()
		return nil, errStandbyStopped
	case <-sig:
		logger.Info("told to take over by a signal")
	case <-promote:
		logger.Info("told to take over by the admin endpoint")
	}
	start := time.Now()
	st := f.Status()
	meta, err := f.Promote(ctx)
	if err != nil {
		return nil, fmt.Errorf("take over the metadata store: %w", err)
	}
	logger.Info("took over the metadata store", "seconds", time.Since(start).Seconds(), "followed-generation", st.Generation, "followed-txid", st.TXID)
	return meta, nil
}

// openObjects opens the bucket. onAttempt, if not nil, is told about every
// HTTP request.
func (cli *CLI) openObjects(ctx context.Context, onAttempt func(objstore.Attempt)) (*objstore.S3, error) {
	if cli.S3MaxConnections < 0 {
		return nil, errors.New("--s3-max-connections must not be negative")
	}
	return objstore.NewS3(ctx, objstore.S3Config{
		Bucket:         cli.Bucket,
		Region:         cli.Region,
		Endpoint:       cli.Endpoint,
		UsePathStyle:   cli.PathStyle,
		MaxConnections: cli.S3MaxConnections,
		OnAttempt:      onAttempt,
	})
}

// localDir returns the directory for the local files of the file system,
// all of which can be made again from the bucket.
func (cli *CLI) localDir() (string, error) {
	if cli.Dir != "" {
		return cli.Dir, nil
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("no default for --dir: %w", err)
	}
	return filepath.Join(cache, "nfs4s3", cli.FSID), nil
}

// openCache creates the cache of the data read from the object store, or
// returns nil when it is turned off.
func (cli *CLI) openCache(objs objstore.Store, logger *slog.Logger) (*blockcache.Cache, error) {
	if cli.Serve.CacheMemory <= 0 {
		return nil, nil
	}
	opts := blockcache.Options{
		MemoryBytes: int64(cli.Serve.CacheMemory),
		DiskBytes:   int64(cli.Serve.CacheDisk),
		Logger:      logger,
	}
	if opts.DiskBytes > 0 {
		dir, err := cli.localDir()
		if err != nil {
			return nil, err
		}
		opts.Dir = filepath.Join(dir, "cache")
	}
	return blockcache.New(objs, opts)
}

func (cli *CLI) init(ctx context.Context, logger *slog.Logger) (err error) {
	mode, err := strconv.ParseUint(cli.Init.RootMode, 8, 32)
	if err != nil || mode > 0o7777 {
		return fmt.Errorf("invalid --root-mode %q", cli.Init.RootMode)
	}
	_, meta, err := cli.openStores(ctx, logger, nil, nil)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, meta.Close(context.WithoutCancel(ctx)))
	}()
	if err := vfs.Mkfs(ctx, meta, vfs.MkfsOptions{UID: cli.Init.RootUID, GID: cli.Init.RootGID, Mode: uint32(mode)}); err != nil {
		return err
	}
	logger.Info("created the file system", "bucket", cli.Bucket, "fs-id", cli.FSID)
	return nil
}

// gc runs the garbage collection until it finds nothing more to do. It
// opens the file system as a server does, so no server can serve it
// meanwhile, and nothing is being read or written: the collection does not
// have to wait before it deletes.
func (cli *CLI) gc(ctx context.Context, logger *slog.Logger) (err error) {
	out := cli.GC.out
	if out == nil {
		out = os.Stdout
	}
	if cli.GC.RepackThreshold < 0 || cli.GC.RepackThreshold > 1 || cli.GC.StrayAge < 0 {
		return errors.New("the repack threshold must be between 0 and 1, and the stray age must not be negative")
	}
	shutdown := context.WithoutCancel(ctx)
	objs, meta, err := cli.openStores(ctx, logger, nil, nil)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, meta.Close(shutdown))
	}()
	fs, err := vfs.Open(ctx, meta, objs, vfs.Options{
		FSID:          cli.FSID,
		FlushInterval: -1,
		GCInterval:    -1,
		Logger:        logger,
	})
	if errors.Is(err, vfs.ErrNotFormatted) {
		return fmt.Errorf("%w; create it with the init command", err)
	}
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, fs.Close(shutdown))
	}()
	opts := vfs.GCOptions{RepackThreshold: cli.GC.RepackThreshold, StrayAge: cli.GC.StrayAge, MergeBelow: int64(cli.GC.MergeBelow)}
	// A run leaves the segments it repacked for the next one to delete.
	for range 5 {
		stats, err := fs.GC(ctx, opts)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, stats)
		if stats.DeletedSegments == 0 && stats.DeletedStrays == 0 && stats.RepackedSegments == 0 && stats.MergedSegments == 0 {
			break
		}
	}
	return nil
}

// ErrInconsistent is returned by the fsck command when it found problems.
var ErrInconsistent = errors.New("the file system is inconsistent")

// fsck checks the file system as its last commit left it. It reads a
// snapshot of the metadata, and so neither takes the file system away from a
// running server nor sees a state in the middle of a change.
func (cli *CLI) fsck(ctx context.Context, logger *slog.Logger) error {
	out := cli.Fsck.out
	if out == nil {
		out = os.Stdout
	}
	objs, err := cli.openObjects(ctx, nil)
	if err != nil {
		return err
	}
	dir, err := cli.localDir()
	if err != nil {
		return err
	}
	dir = filepath.Join(dir, "fsck")
	defer os.RemoveAll(dir)
	meta, err := sqlitestore.OpenSnapshot(ctx, sqlitestore.Options{
		ObjectStore: objs,
		Prefix:      cli.FSID + "/meta",
		Dir:         dir,
		Logger:      logger,
	})
	if errors.Is(err, sqlitestore.ErrEmpty) {
		return fmt.Errorf("%w; create it with the init command", vfs.ErrNotFormatted)
	}
	if err != nil {
		return fmt.Errorf("read the metadata store: %w", err)
	}
	defer meta.Close(context.WithoutCancel(ctx))
	report, err := vfs.Check(ctx, meta, objs, vfs.CheckOptions{FSID: cli.FSID, VerifyData: cli.Fsck.VerifyData})
	if err != nil {
		return err
	}
	for _, p := range report.Problems {
		fmt.Fprintln(out, "problem:", p)
	}
	fmt.Fprintln(out, report)
	if !report.OK() {
		return fmt.Errorf("%w: %d problems", ErrInconsistent, len(report.Problems))
	}
	return nil
}

func (cli *CLI) serve(ctx context.Context, logger *slog.Logger) (err error) {
	if cli.Serve.GCGrace < 0 || cli.Serve.GCStrayAge < 0 || cli.Serve.RepackThreshold < 0 || cli.Serve.RepackThreshold > 1 {
		return errors.New("the times of the garbage collection must not be negative, and the repack threshold must be between 0 and 1")
	}
	// Zero stands for the default.
	if cli.Serve.LeaseTime != 0 && cli.Serve.LeaseTime < time.Second {
		return errors.New("the lease time must be at least a second")
	}
	// Shutting down takes requests to S3, which must not be cut short
	// by the signal that asked for it.
	shutdown := context.WithoutCancel(ctx)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// A server that lost the file system to another one can only stop.
	// The metadata store notices even when no request is being served.
	fenced := func() { cancel(metastore.ErrFenced) }
	// Metrics are measured when the environment says where to send them.
	var m *metrics
	provider, err := cli.newMeterProvider(ctx, cli.Serve.metricReader)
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
	}
	// The admin endpoint of a standby is there before the file system.
	var adm *admin
	listenAdmin := func() (func(), error) {
		al, lerr := net.Listen("tcp", cli.Serve.AdminListen)
		if lerr != nil {
			return nil, lerr
		}
		adm = &admin{stall: cli.Serve.HealthStall, profiling: cli.Serve.AdminPprof}
		adminDone := make(chan error, 1)
		go func() { adminDone <- adm.serve(ctx, al) }()
		logger.Info("serving the admin endpoint", "listen", al.Addr().String())
		if cli.Serve.onAdminListen != nil {
			cli.Serve.onAdminListen(al.Addr())
		}
		return func() {
			cancel(nil)
			if aerr := <-adminDone; aerr != nil {
				err = errors.Join(err, fmt.Errorf("admin endpoint: %w", aerr))
			}
		}, nil
	}
	objs, storeOpts, err := cli.storeOptions(ctx, logger, fenced, m)
	if err != nil {
		return err
	}
	var meta *sqlitestore.Store
	if cli.Serve.Standby {
		if cli.Serve.AdminListen != "" {
			stop, err := listenAdmin()
			if err != nil {
				return err
			}
			defer stop()
		}
		meta, err = cli.standBy(ctx, logger, storeOpts, adm, m)
		if errors.Is(err, errStandbyStopped) {
			logger.Info("shutting down")
			return nil
		}
	} else if meta, err = sqlitestore.Open(ctx, storeOpts); err != nil {
		err = openError(err)
	}
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, meta.Close(shutdown))
	}()
	flush := cli.Serve.FlushInterval
	if flush <= 0 {
		flush = -1
	}
	cache, err := cli.openCache(objs, logger)
	if err != nil {
		return err
	}
	if cache != nil {
		defer cache.Close()
	}
	inlineLimit := int64(cli.Serve.InlineLimit)
	if inlineLimit <= 0 {
		inlineLimit = -1
	}
	readAhead := int64(cli.Serve.ReadAhead)
	if readAhead <= 0 {
		readAhead = -1
	}
	gcInterval := cli.Serve.GCInterval
	if gcInterval <= 0 {
		gcInterval = -1
	}
	gcOpts := vfs.GCOptions{
		Grace:           cli.Serve.GCGrace,
		StrayAge:        cli.Serve.GCStrayAge,
		RepackThreshold: cli.Serve.RepackThreshold,
		RepackLimit:     vfs.DefaultGCOptions().RepackLimit,
		MergeBelow:      int64(cli.Serve.GCMergeBelow),
	}
	var observeWait func(string, time.Duration)
	if m != nil {
		observeWait = m.observeLockWait
	}
	async := map[string]vfs.Async{"namespace": vfs.AsyncNamespace, "all": vfs.AsyncAll}[cli.Serve.Async]
	if async != vfs.AsyncNone {
		if cli.Serve.AsyncInterval <= 0 {
			return errors.New("--async-interval must be positive")
		}
		if async == vfs.AsyncAll && cli.Serve.FlushInterval <= 0 {
			return errors.New("--async=all needs a positive --flush-interval: nothing else uploads the writes")
		}
		logger.Warn("changes are acknowledged before they are in S3: a crash loses the latest of them",
			"async", cli.Serve.Async, "async_interval", cli.Serve.AsyncInterval.String(), "flush_interval", cli.Serve.FlushInterval.String())
	}
	fs, err := vfs.Open(ctx, meta, objs, vfs.Options{
		Async:       async,
		FSID:        cli.FSID,
		ObserveWait: observeWait,
		// With FUSE the kernel has checked who may do what.
		DisableRootSquash: cli.Serve.NoRootSquash || cli.Serve.FuseMount != "",
		GCInterval:        gcInterval,
		SegmentTargetSize: int64(cli.Serve.SegmentSize),
		Capacity:          uint64(cli.Serve.Capacity),
		InlineThreshold:   int(cli.Serve.InlineThreshold),
		InlineLimit:       inlineLimit,
		GC:                gcOpts,
		FlushInterval:     flush,
		BufferLimit:       int64(cli.Serve.BufferLimit),
		GroupCommitWindow: cli.Serve.GroupCommitWindow,
		Cache:             cache,
		ReadAhead:         readAhead,
		Logger:            logger,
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

	cfg := nfs4.Config{
		LeaseTime:    cli.Serve.LeaseTime,
		DrainTimeout: cli.Serve.ShutdownTimeout,
		Logger:       logger,
		OnFenced:     func(error) { fenced() },
	}
	if m != nil {
		cfg.Observe = m.observeNFS
	}
	srv := nfs4.NewServer(fs, cfg)
	if m != nil {
		if err := m.watch(fs, srv, meta, cache); err != nil {
			return err
		}
	}
	if cli.Serve.AdminListen != "" {
		if adm == nil {
			stop, err := listenAdmin()
			if err != nil {
				return err
			}
			defer stop()
		}
		adm.setServing(
			func() time.Time { return meta.Stats().PendingSince },
			func(ctx context.Context) (vfs.GCStats, error) { return fs.GC(ctx, gcOpts) },
		)
	}
	if cli.Serve.FuseMount != "" {
		mounted, err := fusefs.New(fs, cli.Serve.FuseMount, fusefs.Options{
			Timeout:  time.Second,
			Logger:   logger,
			OnFenced: fenced,
		})
		if err != nil {
			return fmt.Errorf("fuse: %w", err)
		}
		logger.Info("mounted", "dir", cli.Serve.FuseMount, "bucket", cli.Bucket, "fs-id", cli.FSID)
		if cli.Serve.onMount != nil {
			cli.Serve.onMount(cli.Serve.FuseMount)
		}
		select {
		case <-ctx.Done():
		case <-mounted.Done():
			logger.Info("unmounted", "dir", cli.Serve.FuseMount)
		}
		if err := mounted.Close(cli.Serve.ShutdownTimeout); err != nil {
			logger.Warn("unmounting failed", "error", err)
		}
		if cause := context.Cause(ctx); errors.Is(cause, metastore.ErrFenced) {
			return fmt.Errorf("another server has taken over the file system: %w", cause)
		}
		logger.Info("shutting down")
		return nil
	}
	l, err := net.Listen("tcp", cli.Serve.Listen)
	if err != nil {
		return err
	}
	logger.Info("serving", "listen", l.Addr().String(), "bucket", cli.Bucket, "fs-id", cli.FSID)
	if cli.Serve.onListen != nil {
		cli.Serve.onListen(l.Addr())
	}
	// Being asked to stop while still starting is not a failure.
	if err := srv.Serve(ctx, l); err != nil && !(errors.Is(err, context.Canceled) && ctx.Err() != nil) {
		return err
	}
	if cause := context.Cause(ctx); errors.Is(cause, metastore.ErrFenced) {
		return fmt.Errorf("another server has taken over the file system: %w", cause)
	}
	logger.Info("shutting down")
	return nil
}
