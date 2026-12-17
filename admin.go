package nfs4s3

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/fujiwara/nfs4s3/internal/vfs"
)

// admin serves the health check and the trigger of the garbage collection
// over HTTP.
type admin struct {
	// pending returns when the metadata commit in progress began, or
	// zero.
	pending func() time.Time
	// stall is how long a commit may be pending before the server calls
	// itself unhealthy.
	stall time.Duration
	// gc runs the garbage collection.
	gc func(ctx context.Context) (vfs.GCStats, error)
}

func (a *admin) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.healthz)
	mux.HandleFunc("POST /gc", a.runGC)
	return mux
}

// healthz answers 200 while the server can persist changes, and 503 when a
// commit has been waiting for the object store for too long. A server in
// that state still answers reads from its cache, and writes with "try
// again".
func (a *admin) healthz(w http.ResponseWriter, r *http.Request) {
	if since := a.pending(); !since.IsZero() {
		if waited := time.Since(since); waited > a.stall {
			http.Error(w, fmt.Sprintf("a commit has been waiting for the object store for %s", waited.Round(time.Second)), http.StatusServiceUnavailable)
			return
		}
	}
	fmt.Fprintln(w, "ok")
}

func (a *admin) runGC(w http.ResponseWriter, r *http.Request) {
	stats, err := a.gc(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	fmt.Fprintln(w, stats)
}

// serve answers requests until the context ends.
func (a *admin) serve(ctx context.Context, l net.Listener) error {
	srv := &http.Server{Handler: a.handler(), ReadHeaderTimeout: 10 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	err := srv.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		<-done
		return nil
	}
	return err
}
