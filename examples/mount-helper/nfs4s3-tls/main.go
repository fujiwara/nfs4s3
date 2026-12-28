// Command nfs4s3-tls serves one file system over NFS behind TLS, and gives
// each connection what the mount helper of its client asked for: who the
// requests act as, whether they may write, and which changes are answered
// before they are in S3. It is the server of the example in
// examples/mount-helper; mount.nfs4s3 is its client.
//
// It serves a file system that `nfs4s3 init` created, from the same bucket
// with the same ID, and has the flags of `nfs4s3 serve`.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/alecthomas/kong"

	"github.com/fujiwara/nfs4s3/examples/mount-helper/handshake"
	"github.com/fujiwara/nfs4s3/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/nfs4"
	"github.com/fujiwara/nfs4s3/objstore/s3store"
	"github.com/fujiwara/nfs4s3/server"
)

type CLI struct {
	Bucket    string `help:"S3 bucket that holds the file system." required:"" env:"NFS4S3_BUCKET"`
	FSID      string `name:"fs-id" help:"ID of the file system, which is its key prefix in the bucket." required:"" env:"NFS4S3_FS_ID"`
	Region    string `help:"AWS region of the bucket. Default: from the AWS configuration." env:"NFS4S3_REGION"`
	Endpoint  string `help:"Endpoint URL of an S3 compatible server." env:"NFS4S3_ENDPOINT"`
	PathStyle bool   `help:"Use path-style addressing, which most S3 compatible servers need." env:"NFS4S3_PATH_STYLE"`
	Dir       string `help:"Local directory for the working copy of the metadata and for the cache." required:"" type:"path" env:"NFS4S3_DIR"`

	TLSCert  string `name:"tls-cert" help:"Certificate of the server, in PEM, with those that lead to its authority." required:"" type:"existingfile" env:"NFS4S3_TLS_CERT"`
	LogLevel string `help:"Log level." default:"info" enum:"debug,info,warn,error" env:"NFS4S3_LOG_LEVEL"`

	TLSKey string `name:"tls-key" help:"Private key of the certificate, in PEM." required:"" type:"existingfile" env:"NFS4S3_TLS_KEY"`

	server.Options `embed:""`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var cli CLI
	kong.Parse(&cli, kong.Name("nfs4s3-tls"))
	var level slog.Level
	_ = level.UnmarshalText([]byte(cli.LogLevel))
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	if err := cli.run(ctx, logger); err != nil {
		logger.Error(err.Error())
		os.Exit(1)
	}
}

func (cli *CLI) run(ctx context.Context, logger *slog.Logger) error {
	cert, err := tls.LoadX509KeyPair(cli.TLSCert, cli.TLSKey)
	if err != nil {
		return err
	}
	opts := cli.Options
	opts.FSID, opts.Bucket, opts.Dir, opts.Logger = cli.FSID, cli.Bucket, cli.Dir, logger
	if opts.AsyncInterval <= 0 {
		return errors.New("--async-interval must be positive: a mount may ask for changes that do not wait")
	}
	opts.Frontend = server.NFS{
		Listen: func() (net.Listener, error) {
			return tls.Listen("tcp", cli.Listen, &tls.Config{Certificates: []tls.Certificate{cert}})
		},
		// Called for every connection before its first request, with a
		// time limit of the NFS server: a peer that says nothing is
		// closed. The first read does the TLS handshake.
		Export: func(conn net.Conn) (*nfs4.Export, error) {
			hello, export, err := handshake.Accept(conn, cli.allow)
			if err != nil {
				logger.Warn("connection refused", "remote", conn.RemoteAddr().String(), "error", err.Error())
				return nil, err
			}
			logger.Info("connection", "remote", conn.RemoteAddr().String(), "hello", hello)
			return export, nil
		},
	}
	return server.Serve(ctx, opts, func(ctx context.Context, env *server.Env) (*server.Stores, error) {
		objs, err := s3store.New(ctx, s3store.Config{
			Bucket:       cli.Bucket,
			Region:       cli.Region,
			Endpoint:     cli.Endpoint,
			UsePathStyle: cli.PathStyle,
			OnAttempt:    env.ObserveAttempt,
		})
		if err != nil {
			return nil, err
		}
		// The metadata store empties its directory, so it gets one
		// that nothing else uses.
		dir := filepath.Join(cli.Dir, "meta")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		meta, err := sqlitestore.Open(ctx, sqlitestore.Options{
			ObjectStore: objs,
			Prefix:      cli.FSID + "/meta",
			Dir:         dir,
			OnFenced:    env.Fenced,
			OnCommit:    env.ObserveCommit,
			Logger:      env.Logger,
			Note:        true,
			Guard:       true,

			GroupCommitWindow: opts.GroupCommitWindow,
			// Always, and not only with --async: a mount may ask for
			// changes that do not wait where the others do, and
			// without this every change waits whatever it asks.
			LazyInterval: opts.AsyncInterval,
		})
		if err != nil {
			return nil, fmt.Errorf("open the metadata store: %w", err)
		}
		return &server.Stores{
			Meta:      meta,
			Objects:   objs,
			MetaStats: func() server.MetaStats { return server.MetaStats(meta.Stats()) },
		}, nil
	})
}

// allow is where a server that does not believe every client would look at
// the hello. This one refuses only what it cannot do.
func (cli *CLI) allow(h handshake.Hello) error {
	if h.Async == "all" && cli.FlushInterval <= 0 {
		return errors.New("async=all needs a server with a flush interval: nothing else uploads the writes")
	}
	return nil
}
