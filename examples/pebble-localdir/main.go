// Command pebble-localdir serves a file system that is on the local disk:
// the metadata in Pebble, the data in files of a directory. It is an
// example of a server on other stores than the ones of nfs4s3, built from
// the packages of nfs4s3 (see ADR 0048 there).
package main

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
	"syscall"
	"time"

	"github.com/alecthomas/kong"

	"github.com/fujiwara/nfs4s3/examples/pebble-localdir/dirstore"
	"github.com/fujiwara/nfs4s3/examples/pebble-localdir/pebblestore"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/server"
	"github.com/fujiwara/nfs4s3/vfs"
)

// CLI is the command line.
type CLI struct {
	Dir       string `help:"Directory that holds the file system: the metadata below meta/, the data below data/, a cache below cache/." required:"" type:"path" env:"PEBBLE_LOCALDIR_DIR"`
	FSID      string `name:"fs-id" help:"ID of the file system, which is the prefix of its keys." default:"fs" env:"PEBBLE_LOCALDIR_FS_ID"`
	Takeover  bool   `help:"Take the file system from a process that has it open, which then stops. Without it, a command fails while another has the file system."`
	LogLevel  string `help:"Log level." default:"info" enum:"debug,info,warn,error"`
	LogFormat string `help:"Log format." default:"json" enum:"json,text"`

	Init struct {
		RootUID  uint32 `name:"root-uid" help:"Owner of the root directory." default:"0"`
		RootGID  uint32 `name:"root-gid" help:"Group of the root directory." default:"0"`
		RootMode string `help:"Mode of the root directory, in octal." default:"0755"`
	} `cmd:"" help:"Create an empty file system."`
	Serve struct {
		// The flags of nfs4s3 serve that do not depend on the stores.
		server.Options `embed:""`
	} `cmd:"" help:"Serve the file system over NFSv4.1 and NFSv4.2, or mount it through FUSE."`
	GC struct {
		RepackThreshold float64 `help:"Segments of which less than this share is still in use are rewritten. 0 disables rewriting." default:"0.5"`
	} `cmd:"" name:"gc" help:"Run the garbage collection once, without serving."`
	Fsck struct {
		VerifyData bool `help:"Read every segment that is in use and verify its checksums."`
	} `cmd:"" help:"Check the consistency of the file system. Needs the file system for itself."`

	// out receives the reports of gc and fsck. Default: standard output.
	out io.Writer
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var cli CLI
	kctx := kong.Parse(&cli,
		kong.Name("pebble-localdir"),
		kong.Description("An NFSv4.1 and NFSv4.2 server that keeps everything on the local disk. An example of nfs4s3 on other stores."),
	)
	if err := cli.run(ctx, kctx.Command()); err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}
}

func (cli *CLI) run(ctx context.Context, command string) error {
	logger, err := server.NewLogger(os.Stderr, cli.LogLevel, cli.LogFormat)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)
	if cli.out == nil {
		cli.out = os.Stdout
	}
	switch command {
	case "init":
		return cli.init(ctx, logger)
	case "serve":
		return cli.serve(ctx, logger)
	case "gc":
		return cli.gc(ctx, logger)
	case "fsck":
		return cli.fsck(ctx, logger)
	}
	return fmt.Errorf("unknown command %q", command)
}

// openMeta becomes the writer of the metadata. The environment is that of
// server.Serve, or an empty one for a command that does not serve.
func (cli *CLI) openMeta(ctx context.Context, env *server.Env, lazy time.Duration) (*pebblestore.Store, error) {
	meta, err := pebblestore.Open(ctx, pebblestore.Options{
		Dir:          filepath.Join(cli.Dir, "meta"),
		Takeover:     cli.Takeover,
		OnFenced:     env.Fenced,
		OnCommit:     env.ObserveCommit,
		LazyInterval: lazy,
		Logger:       env.Logger,
	})
	if errors.Is(err, pebblestore.ErrInUse) {
		return nil, fmt.Errorf("%w; stop it, or take the file system from it with --takeover", err)
	}
	return meta, err
}

func (cli *CLI) openObjects() (*dirstore.Store, error) {
	return dirstore.Open(filepath.Join(cli.Dir, "data"))
}

func (cli *CLI) init(ctx context.Context, logger *slog.Logger) (err error) {
	mode, err := strconv.ParseUint(cli.Init.RootMode, 8, 32)
	if err != nil || mode > 0o7777 {
		return fmt.Errorf("invalid --root-mode %q", cli.Init.RootMode)
	}
	meta, err := cli.openMeta(ctx, &server.Env{Logger: logger}, 0)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, meta.Close(context.WithoutCancel(ctx))) }()
	if err := vfs.Mkfs(ctx, meta, vfs.MkfsOptions{UID: cli.Init.RootUID, GID: cli.Init.RootGID, Mode: uint32(mode)}); err != nil {
		return err
	}
	logger.Info("created the file system", "dir", cli.Dir, "fs-id", cli.FSID)
	return nil
}

func (cli *CLI) serve(ctx context.Context, logger *slog.Logger) error {
	opts := cli.Serve.Options
	opts.FSID, opts.Bucket, opts.Logger = cli.FSID, cli.Dir, logger
	opts.Dir = cli.Dir // the cache of data goes below cache/
	if opts.Snapshot != "" {
		// The store cannot show itself at one moment, so there are none.
		return errors.New("--snapshot: a file system of this command has no snapshots")
	}
	// With --async the metadata store acknowledges before the disk has
	// the change, for as long as the flag says.
	var lazy time.Duration
	if opts.Async != "" && opts.Async != "none" {
		lazy = opts.AsyncInterval
	}
	return server.Serve(ctx, opts, func(ctx context.Context, env *server.Env) (*server.Stores, error) {
		meta, err := cli.openMeta(ctx, env, lazy)
		if err != nil {
			return nil, err
		}
		dir, err := cli.openObjects()
		if err != nil {
			meta.Close(context.WithoutCancel(ctx))
			return nil, err
		}
		var objs objstore.Store = dir
		if env.ObserveRequest != nil {
			objs = objstore.NewObserved(dir, env.ObserveRequest)
		}
		return &server.Stores{
			Meta:    meta,
			Objects: objs,
			MetaStats: func() server.MetaStats {
				st := meta.Stats()
				return server.MetaStats{Commits: st.Commits, Batches: st.Commits, PendingSince: st.PendingSince}
			},
		}, nil
	})
}

// gc runs the garbage collection until it finds nothing more to do. Nothing
// else has the file system meanwhile, so it does not wait before it deletes.
func (cli *CLI) gc(ctx context.Context, logger *slog.Logger) (err error) {
	shutdown := context.WithoutCancel(ctx)
	meta, err := cli.openMeta(ctx, &server.Env{Logger: logger}, 0)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, meta.Close(shutdown)) }()
	objs, err := cli.openObjects()
	if err != nil {
		return err
	}
	fs, err := vfs.Open(ctx, meta, objs, vfs.Options{FSID: cli.FSID, FlushInterval: -1, GCInterval: -1, Logger: logger})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, fs.Close(shutdown)) }()
	opts := vfs.GCOptions{RepackThreshold: cli.GC.RepackThreshold, MergeBelow: vfs.DefaultGCOptions().MergeBelow}
	// A run leaves the segments it repacked for the next one to delete.
	for range 5 {
		stats, err := fs.GC(ctx, opts)
		if err != nil {
			return err
		}
		fmt.Fprintln(cli.out, stats)
		if stats.DeletedSegments == 0 && stats.DeletedStrays == 0 && stats.RepackedSegments == 0 && stats.MergedSegments == 0 {
			break
		}
	}
	return nil
}

// errInconsistent is the error of fsck when it found problems.
var errInconsistent = errors.New("the file system is inconsistent")

// fsck checks the file system. Pebble has one process, and there is no
// snapshot to read beside a server: the check opens the store as a writer.
func (cli *CLI) fsck(ctx context.Context, logger *slog.Logger) (err error) {
	meta, err := cli.openMeta(ctx, &server.Env{Logger: logger}, 0)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, meta.Close(context.WithoutCancel(ctx))) }()
	objs, err := cli.openObjects()
	if err != nil {
		return err
	}
	report, err := vfs.Check(ctx, meta, objs, vfs.CheckOptions{FSID: cli.FSID, VerifyData: cli.Fsck.VerifyData})
	if err != nil {
		return err
	}
	for _, p := range report.Problems {
		fmt.Fprintln(cli.out, "problem:", p)
	}
	fmt.Fprintln(cli.out, report)
	if !report.OK() {
		return fmt.Errorf("%w: %d problems", errInconsistent, len(report.Problems))
	}
	return nil
}
