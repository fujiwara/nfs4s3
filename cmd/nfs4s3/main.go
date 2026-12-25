package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"

	app "github.com/fujiwara/nfs4s3"
	"github.com/fujiwara/nfs4s3/server"
)

func main() {
	// Until the flags are read, and for what goes wrong while reading
	// them: JSON on the standard error output, as later.
	if logger, err := server.NewLogger(os.Stderr, "", ""); err == nil {
		slog.SetDefault(logger)
	}
	ctx, stop := signal.NotifyContext(context.Background(), signals()...)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	return app.Run(ctx)
}
