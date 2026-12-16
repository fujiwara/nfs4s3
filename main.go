// Package nfs4s3 is an NFSv4.1 server that keeps everything in S3.
package nfs4s3

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/alecthomas/kong"

	"github.com/fujiwara/nfs4s3/internal/metastore"
	"github.com/fujiwara/nfs4s3/internal/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/internal/nfs4"
	"github.com/fujiwara/nfs4s3/internal/objstore"
	"github.com/fujiwara/nfs4s3/internal/vfs"
)

// CLI is the command line of nfs4s3.
type CLI struct {
	Bucket    string `help:"S3 bucket that holds the file system." env:"NFS4S3_BUCKET"`
	FSID      string `name:"fs-id" help:"ID of the file system, which is its key prefix in the bucket." env:"NFS4S3_FS_ID"`
	Region    string `help:"AWS region of the bucket. Default: from the AWS configuration." env:"NFS4S3_REGION"`
	Endpoint  string `help:"Endpoint URL of an S3 compatible server." env:"NFS4S3_ENDPOINT"`
	PathStyle bool   `help:"Use path-style addressing, which most S3 compatible servers need." env:"NFS4S3_PATH_STYLE"`
	Dir       string `help:"Local directory for the working copy of the metadata. Its content is replaced at every start. Default: a directory per file system in the user's cache directory." env:"NFS4S3_DIR" type:"path"`
	LogLevel  string `help:"Log level." default:"info" enum:"debug,info,warn,error" env:"NFS4S3_LOG_LEVEL"`
	LogFormat string `help:"Log format." default:"text" enum:"text,json" env:"NFS4S3_LOG_FORMAT"`

	Init    InitCmd    `cmd:"" help:"Create an empty file system."`
	Serve   ServeCmd   `cmd:"" help:"Serve the file system over NFSv4.1."`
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
	Listen        string        `help:"Address to listen on." default:"0.0.0.0:2049" env:"NFS4S3_LISTEN"`
	NoRootSquash  bool          `help:"Do not map UID 0 and GID 0 to 65534." env:"NFS4S3_NO_ROOT_SQUASH"`
	FlushInterval time.Duration `help:"How long written data may stay in memory before it is uploaded." default:"5s" env:"NFS4S3_FLUSH_INTERVAL"`
	LeaseTime     time.Duration `help:"How long a client keeps its state without contact, and how long clients may reclaim state after a restart." default:"90s" env:"NFS4S3_LEASE_TIME"`

	// onListen, if set, is called with the address the server listens on.
	onListen func(net.Addr)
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
		kong.Description("An NFSv4.1 server that keeps everything in S3."),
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
	var level slog.Level
	if err := level.UnmarshalText([]byte(cli.LogLevel)); err != nil {
		return err
	}
	var handler slog.Handler = slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})
	if cli.LogFormat == "json" {
		handler = slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level})
	}
	logger := slog.New(handler)

	if cli.Bucket == "" || cli.FSID == "" {
		return errors.New("--bucket and --fs-id are required")
	}
	switch command {
	case "init":
		return cli.init(ctx, logger)
	case "serve":
		return cli.serve(ctx, logger)
	}
	return fmt.Errorf("unknown command %q", command)
}

// openStores opens the object store and the metadata store of the file
// system. Opening the metadata store takes it over from any other process
// that has it open.
func (cli *CLI) openStores(ctx context.Context, logger *slog.Logger, onFenced func()) (objstore.Store, metastore.Store, error) {
	objs, err := objstore.NewS3(ctx, objstore.S3Config{
		Bucket:       cli.Bucket,
		Region:       cli.Region,
		Endpoint:     cli.Endpoint,
		UsePathStyle: cli.PathStyle,
	})
	if err != nil {
		return nil, nil, err
	}
	dir := cli.Dir
	if dir == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return nil, nil, fmt.Errorf("no default for --dir: %w", err)
		}
		dir = filepath.Join(cache, "nfs4s3", cli.FSID)
	}
	// The metadata store empties its directory, so give it one that
	// nothing else uses.
	dir = filepath.Join(dir, "meta")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, err
	}
	meta, err := sqlitestore.Open(ctx, sqlitestore.Options{
		ObjectStore: objs,
		Prefix:      cli.FSID + "/meta",
		Dir:         dir,
		OnFenced:    onFenced,
		Logger:      logger,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("open the metadata store: %w", err)
	}
	return objs, meta, nil
}

func (cli *CLI) init(ctx context.Context, logger *slog.Logger) (err error) {
	mode, err := strconv.ParseUint(cli.Init.RootMode, 8, 32)
	if err != nil || mode > 0o7777 {
		return fmt.Errorf("invalid --root-mode %q", cli.Init.RootMode)
	}
	_, meta, err := cli.openStores(ctx, logger, nil)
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

func (cli *CLI) serve(ctx context.Context, logger *slog.Logger) (err error) {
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
	objs, meta, err := cli.openStores(ctx, logger, fenced)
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
	fs, err := vfs.Open(ctx, meta, objs, vfs.Options{
		FSID:              cli.FSID,
		DisableRootSquash: cli.Serve.NoRootSquash,
		FlushInterval:     flush,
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

	srv := nfs4.NewServer(fs, nfs4.Config{
		LeaseTime: cli.Serve.LeaseTime,
		Logger:    logger,
		OnFenced:  func(error) { fenced() },
	})
	l, err := net.Listen("tcp", cli.Serve.Listen)
	if err != nil {
		return err
	}
	logger.Info("serving", "listen", l.Addr().String(), "bucket", cli.Bucket, "fs-id", cli.FSID)
	if cli.Serve.onListen != nil {
		cli.Serve.onListen(l.Addr())
	}
	if err := srv.Serve(ctx, l); err != nil {
		return err
	}
	if cause := context.Cause(ctx); errors.Is(cause, metastore.ErrFenced) {
		return fmt.Errorf("another server has taken over the file system: %w", cause)
	}
	logger.Info("shutting down")
	return nil
}
