package nfs4s3

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/pprof"
	"sync"
	"time"

	"github.com/fujiwara/nfs4s3/internal/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/internal/vfs"
)

// admin serves the health check and the trigger of the garbage collection
// over HTTP. For a standby it starts before the server has the file system:
// until setServing is called it reports what the standby follows, and POST
// /promote tells it to take over.
type admin struct {
	// stall is how long a commit may be pending before the server calls
	// itself unhealthy.
	stall time.Duration
	// profiling adds the profiles of the Go runtime below /debug/pprof/.
	profiling bool

	mu sync.Mutex
	// pending returns when the metadata commit in progress began, or
	// zero. Nil until the server has the file system.
	pending func() time.Time
	// gc runs the garbage collection.
	gc func(ctx context.Context) (vfs.GCStats, error)
	// following describes what a standby has, and promote tells it to
	// take over. Nil in a server that did not start as a standby.
	following func() sqlitestore.FollowerStatus
	promote   func()
}

// setServing tells that the server has the file system.
func (a *admin) setServing(pending func() time.Time, gc func(ctx context.Context) (vfs.GCStats, error)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pending, a.gc = pending, gc
}

func (a *admin) state() (pending func() time.Time, gc func(ctx context.Context) (vfs.GCStats, error)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.pending, a.gc
}

func (a *admin) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.healthz)
	mux.HandleFunc("POST /gc", a.runGC)
	mux.HandleFunc("POST /promote", a.runPromote)
	if a.profiling {
		mux.HandleFunc("/debug/pprof/", pprof.Index)
		mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
		mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
		mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
		mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	}
	return mux
}

// healthz answers 200 while the server can persist changes, and 503 when a
// commit has been waiting for the object store for too long. A server in
// that state still answers reads from its cache, and writes with "try
// again".
//
// A standby answers 200 and says what it follows. It does not serve NFS.
func (a *admin) healthz(w http.ResponseWriter, r *http.Request) {
	pending, _ := a.state()
	if pending == nil {
		a.mu.Lock()
		following := a.following
		a.mu.Unlock()
		if following == nil {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		st := following()
		fmt.Fprintf(w, "standby generation=%d restored=%t txid=%d\n", st.Generation, st.Restored, st.TXID)
		return
	}
	if since := pending(); !since.IsZero() {
		if waited := time.Since(since); waited > a.stall {
			http.Error(w, fmt.Sprintf("a commit has been waiting for the object store for %s", waited.Round(time.Second)), http.StatusServiceUnavailable)
			return
		}
	}
	fmt.Fprintln(w, "ok")
}

func (a *admin) runGC(w http.ResponseWriter, r *http.Request) {
	_, gc := a.state()
	if gc == nil {
		http.Error(w, "a standby has no file system", http.StatusConflict)
		return
	}
	stats, err := gc(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	fmt.Fprintln(w, stats)
}

// runPromote tells a standby to take over. It answers before that is done:
// /healthz says "ok" once the server has the file system.
func (a *admin) runPromote(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	promote := a.promote
	if a.pending != nil {
		promote = nil
	}
	a.mu.Unlock()
	if promote == nil {
		http.Error(w, "not a standby", http.StatusConflict)
		return
	}
	promote()
	w.WriteHeader(http.StatusAccepted)
	fmt.Fprintln(w, "taking over")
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
