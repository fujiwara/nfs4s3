// Package nfs4s3 is an NFSv4.1 and NFSv4.2 server that keeps everything in S3.
package nfs4s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"time"

	"github.com/alecthomas/kong"
	"go.opentelemetry.io/otel/metric"

	"github.com/fujiwara/nfs4s3/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/objstore/s3store"
	"github.com/fujiwara/nfs4s3/server"
	"github.com/fujiwara/nfs4s3/vfs"
)

// CLI is the command line of nfs4s3.
type CLI struct {
	Bucket           string        `help:"S3 bucket that holds the file system." env:"NFS4S3_BUCKET"`
	FSID             string        `name:"fs-id" help:"ID of the file system, which is its key prefix in the bucket." env:"NFS4S3_FS_ID"`
	Region           string        `help:"AWS region of the bucket. Default: from the AWS configuration." env:"NFS4S3_REGION"`
	Endpoint         string        `help:"Endpoint URL of an S3 compatible server." env:"NFS4S3_ENDPOINT"`
	PathStyle        bool          `help:"Use path-style addressing, which most S3 compatible servers need." env:"NFS4S3_PATH_STYLE"`
	S3IdleTimeout    time.Duration `name:"s3-idle-timeout" help:"How long a connection to S3 that no request uses is kept for the next one. Shorter than the time after which the server closes such a connection, which is 6s for AWS S3." default:"5s" env:"NFS4S3_S3_IDLE_TIMEOUT"`
	S3MaxConnections int           `name:"s3-max-connections" help:"How many connections to S3 there may be at a time. Requests that find them all in use wait. 0 is the default of the AWS SDK, which is 2048." default:"128" env:"NFS4S3_S3_MAX_CONNECTIONS"`
	Dir              string        `help:"Local directory for the working copy of the metadata. Its content is replaced at every start. Default: a directory per file system in the user's cache directory." env:"NFS4S3_DIR" type:"path"`
	Takeover         bool          `help:"Take the file system over although its server has not stopped, which stops it if it still runs. Without it, a command that needs the file system for itself fails when the server before it left without stopping, unless that was on this node (--node-id) and its process is gone." env:"NFS4S3_TAKEOVER"`
	NodeID           string        `name:"node-id" help:"A name for where this server runs, such as a UUID kept on the host. A server that was killed can be started again where the name is the same, without --takeover: there the start can see that the process is gone. Default: the name of the host." env:"NFS4S3_NODE_ID"`
	LogLevel         string        `help:"Log level." default:"info" enum:"debug,info,warn,error" env:"NFS4S3_LOG_LEVEL"`
	LogFormat        string        `help:"Log format. Logs go to the standard error output." default:"json" enum:"json,text" env:"NFS4S3_LOG_FORMAT"`

	Init     InitCmd     `cmd:"" help:"Create an empty file system."`
	Serve    ServeCmd    `cmd:"" help:"Serve the file system over NFSv4.1 and NFSv4.2."`
	GC       GCCmd       `cmd:"" name:"gc" help:"Run the garbage collection once, without serving. Takes the file system over: a server that serves it stops."`
	Fsck     FsckCmd     `cmd:"" help:"Check the consistency of the file system. Reads a copy of the metadata as it is in S3, so a running server is not disturbed."`
	Quota    QuotaCmd    `cmd:"" help:"Count what the file system, the users and the groups use, and limit it."`
	Snapshot SnapshotCmd `cmd:"" help:"Make, list, delete and restore snapshots of the file system, and prune a copy of the bucket."`
	Version  VersionCmd  `cmd:"" help:"Show the version."`
}

// InitCmd creates a file system.
type InitCmd struct {
	RootUID  uint32 `name:"root-uid" help:"Owner of the root directory." default:"0"`
	RootGID  uint32 `name:"root-gid" help:"Group of the root directory." default:"0"`
	RootMode string `help:"Mode of the root directory, in octal." default:"0755"`
	Quota    bool   `help:"Count what the file system, the users and the groups use, so that it can be limited (quota set). A file system that was made without counts with quota init."`
}

// ServeCmd serves a file system that is in S3, with its metadata in SQLite.
type ServeCmd struct {
	server.Options `embed:""`

	CommitPipeline  int           `help:"How many uploads of metadata may be on their way to S3 at a time. With 1, a change waits for the upload that is under way before its own begins." default:"1" env:"NFS4S3_COMMIT_PIPELINE"`
	Standby         bool          `help:"Do not serve yet: follow the server that has the file system, keeping a copy of its metadata, and take over when told to, by SIGUSR1 or by POST /promote on the admin endpoint. The server that is replaced stops." env:"NFS4S3_STANDBY"`
	StandbyInterval time.Duration `help:"How often a standby looks for changes of the metadata." default:"5s" env:"NFS4S3_STANDBY_INTERVAL"`

	// onStandby, if set, is called when the server stands by.
	onStandby func(*sqlitestore.Follower)
}

// GCCmd runs the garbage collection.
type GCCmd struct {
	RepackThreshold float64       `help:"Segments of which less than this share is still in use are rewritten. 0 disables rewriting." default:"0.5"`
	StrayAge        time.Duration `help:"How old an object that the metadata does not know must be before it is deleted." default:"0s"`
	MergeBelow      server.Size   `help:"Segments with less data in use than this are copied together into larger ones. 0 disables it." default:"1MiB"`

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

func (cli *CLI) run(ctx context.Context, command string) error {
	if command == "version" {
		fmt.Println("nfs4s3", Version)
		return nil
	}
	logger, err := server.NewLogger(os.Stderr, cli.LogLevel, cli.LogFormat)
	if err != nil {
		return err
	}
	// For what does not get the logger handed: libraries that log to
	// the default one, and the package log.
	slog.SetDefault(logger)

	// These ask the server, and need nothing else.
	switch command {
	case "quota init":
		return cli.quotaInit(ctx, logger)
	case "quota list":
		return cli.quotaList(ctx)
	case "quota set <subject>":
		return cli.quotaSet(ctx)
	case "quota delete <subject>":
		return cli.quotaDelete(ctx)
	case "snapshot create":
		return cli.snapshotCreate(ctx)
	case "snapshot delete <id>":
		return cli.snapshotDelete(ctx)
	}
	if cli.Bucket == "" || cli.FSID == "" {
		return errors.New("--bucket and --fs-id are required")
	}
	switch command {
	case "snapshot list":
		return cli.snapshotList(ctx)
	case "snapshot diff <from> <to>":
		return cli.snapshotDiff(ctx)
	case "snapshot restore <id>":
		return cli.snapshotRestore(ctx, logger)
	case "snapshot prune":
		return cli.snapshotPrune(ctx)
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
		return fmt.Errorf("the file system is served by process %d on the node %s since %s: stop that server, or, if it does not run any more, start with --takeover",
			inUse.PID, inUse.Node, inUse.Started.Local().Format(time.RFC3339))
	}
	return fmt.Errorf("open the metadata store: %w", err)
}

// openStores opens the object store and the metadata store of the file
// system. Opening the metadata store takes it over from a process that has
// it open and is not alive, and with --takeover from any.
func (cli *CLI) openStores(ctx context.Context, logger *slog.Logger) (objstore.Store, *sqlitestore.Store, error) {
	objs, opts, err := cli.storeOptions(ctx, &server.Env{Logger: logger})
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
// metadata store. The environment says who is told what: that of Serve, or
// an empty one for a command that does not serve.
func (cli *CLI) storeOptions(ctx context.Context, env *server.Env) (objstore.Store, sqlitestore.Options, error) {
	var none sqlitestore.Options
	if cli.Serve.GroupCommitWindow < 0 {
		return nil, none, errors.New("the group commit window must not be negative")
	}
	s3, err := cli.openObjects(ctx, env.ObserveAttempt)
	if err != nil {
		return nil, none, err
	}
	var objs objstore.Store = s3
	if env.ObserveRequest != nil {
		objs = objstore.NewObserved(s3, env.ObserveRequest)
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
		OnFenced:    env.Fenced,
		OnCommit:    env.ObserveCommit,
		Logger:      env.Logger,

		Note:  true,
		Guard: !cli.Takeover,
		Node:  cli.NodeID,

		GroupCommitWindow: cli.Serve.GroupCommitWindow,
		Pipeline:          cli.Serve.CommitPipeline,
		LazyInterval:      lazy,
	}, nil
}

// standBy follows the server that has the file system until it is told to
// take over, and then becomes the writer of the metadata store. It returns
// server.ErrStopped when the server is stopped before that.
func (cli *CLI) standBy(ctx context.Context, opts sqlitestore.Options, env *server.Env) (*sqlitestore.Store, error) {
	logger := env.Logger
	f, err := sqlitestore.Follow(opts, cli.Serve.StandbyInterval)
	if err != nil {
		return nil, err
	}
	if env.Meter != nil {
		unwatch, err := watchStandby(env.Meter, f)
		if err != nil {
			f.Close()
			return nil, err
		}
		defer unwatch()
	}
	promote := make(chan struct{}, 1)
	// The admin endpoint of a standby is there before the file system:
	// it says what the standby follows, and tells it to take over.
	err = env.Waiting(
		func() string {
			st := f.Status()
			return fmt.Sprintf("standby generation=%d restored=%t txid=%d", st.Generation, st.Restored, st.TXID)
		},
		func() {
			select {
			case promote <- struct{}{}:
			default:
			}
		},
	)
	if err != nil {
		f.Close()
		return nil, err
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
		return nil, server.ErrStopped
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

// watchStandby registers the metrics of a server that stands by, and
// returns what removes them when it takes over.
func watchStandby(meter metric.Meter, f *sqlitestore.Follower) (func(), error) {
	generation, err1 := meter.Int64ObservableGauge("nfs4s3.standby.generation",
		metric.WithDescription("The generation of the metadata that the standby follows, or 0."), metric.WithUnit("1"))
	restored, err2 := meter.Int64ObservableGauge("nfs4s3.standby.restored",
		metric.WithDescription("1 when the standby has a copy of the metadata of that generation."), metric.WithUnit("1"))
	txid, err3 := meter.Int64ObservableGauge("nfs4s3.standby.txid",
		metric.WithDescription("The last transaction of the metadata that the standby applied."), metric.WithUnit("1"))
	if err := errors.Join(err1, err2, err3); err != nil {
		return nil, err
	}
	reg, err := meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		st := f.Status()
		o.ObserveInt64(generation, int64(st.Generation))
		if st.Restored {
			o.ObserveInt64(restored, 1)
		} else {
			o.ObserveInt64(restored, 0)
		}
		o.ObserveInt64(txid, int64(st.TXID))
		return nil
	}, generation, restored, txid)
	if err != nil {
		return nil, err
	}
	return func() { _ = reg.Unregister() }, nil
}

// openObjects opens the bucket. onAttempt, if not nil, is told about every
// HTTP request.
func (cli *CLI) openObjects(ctx context.Context, onAttempt func(objstore.Attempt)) (*s3store.Store, error) {
	if cli.S3IdleTimeout < 0 {
		return nil, errors.New("--s3-idle-timeout must not be negative")
	}
	if cli.S3MaxConnections < 0 {
		return nil, errors.New("--s3-max-connections must not be negative")
	}
	return s3store.New(ctx, s3store.Config{
		Bucket:         cli.Bucket,
		Region:         cli.Region,
		Endpoint:       cli.Endpoint,
		UsePathStyle:   cli.PathStyle,
		MaxConnections: cli.S3MaxConnections,
		IdleTimeout:    cli.S3IdleTimeout,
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

func (cli *CLI) init(ctx context.Context, logger *slog.Logger) (err error) {
	mode, err := strconv.ParseUint(cli.Init.RootMode, 8, 32)
	if err != nil || mode > 0o7777 {
		return fmt.Errorf("invalid --root-mode %q", cli.Init.RootMode)
	}
	_, meta, err := cli.openStores(ctx, logger)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, meta.Close(context.WithoutCancel(ctx)))
	}()
	if err := vfs.Mkfs(ctx, meta, vfs.MkfsOptions{UID: cli.Init.RootUID, GID: cli.Init.RootGID, Mode: uint32(mode), Quota: cli.Init.Quota}); err != nil {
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
	objs, meta, err := cli.openStores(ctx, logger)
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

// serve serves the file system in the bucket, with its metadata in SQLite.
func (cli *CLI) serve(ctx context.Context, logger *slog.Logger) error {
	opts := cli.Serve.Options
	opts.FSID, opts.Bucket, opts.Logger = cli.FSID, cli.Bucket, logger
	dir, err := cli.localDir()
	if err != nil {
		return err
	}
	opts.Dir = dir
	if opts.Snapshot != "" {
		return cli.serveSnapshot(ctx, opts)
	}
	return server.Serve(ctx, opts, func(ctx context.Context, env *server.Env) (*server.Stores, error) {
		objs, storeOpts, err := cli.storeOptions(ctx, env)
		if err != nil {
			return nil, err
		}
		var meta *sqlitestore.Store
		if cli.Serve.Standby {
			if meta, err = cli.standBy(ctx, storeOpts, env); err != nil {
				return nil, err
			}
		} else if meta, err = sqlitestore.Open(ctx, storeOpts); err != nil {
			return nil, openError(err)
		}
		return &server.Stores{
			Meta:      meta,
			Objects:   objs,
			MetaStats: func() server.MetaStats { return server.MetaStats(meta.Stats()) },
		}, nil
	})
}

// serveSnapshot serves a snapshot of the file system in the bucket: its
// metadata in a file of the local directory, which is loaded once and kept,
// and the segments where they are. It is not the server of the file system,
// and does not look for one.
func (cli *CLI) serveSnapshot(ctx context.Context, opts server.Options) error {
	id, err := vfs.ParseSnapshotID(opts.Snapshot)
	if err != nil {
		return fmt.Errorf("--snapshot: %w", err)
	}
	if cli.Serve.Standby || cli.Takeover {
		return errors.New("--standby and --takeover are for the server of the file system: a snapshot is served beside it")
	}
	// A directory of its own, for the metadata and for the cache on
	// disk: the server of the file system may run on this host with the
	// same --dir.
	opts.Dir = filepath.Join(opts.Dir, "snapshots", id.Key())
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return err
	}
	return server.Serve(ctx, opts, func(ctx context.Context, env *server.Env) (*server.Stores, error) {
		s3, err := cli.openObjects(ctx, env.ObserveAttempt)
		if err != nil {
			return nil, err
		}
		var objs objstore.Store = s3
		if env.ObserveRequest != nil {
			objs = objstore.NewObserved(s3, env.ObserveRequest)
		}
		meta, err := sqlitestore.OpenLocal(ctx, filepath.Join(opts.Dir, "meta"))
		if errors.Is(err, sqlitestore.ErrInUse) {
			return nil, fmt.Errorf("snapshot %s is served by another process with this --dir: %w", id, err)
		}
		if err != nil {
			return nil, err
		}
		return &server.Stores{Meta: meta, Objects: objs}, nil
	})
}
