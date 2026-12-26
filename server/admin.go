package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/pprof"
	"sync"
	"time"

	"github.com/fujiwara/nfs4s3/segment"
	"github.com/fujiwara/nfs4s3/vfs"
)

// snapshotter makes and deletes the snapshots of a file system.
type snapshotter interface {
	CreateSnapshot(ctx context.Context, name string) (vfs.Snapshot, error)
	Snapshots(ctx context.Context) ([]vfs.Snapshot, error)
	DeleteSnapshot(ctx context.Context, id segment.ID) error
}

// SnapshotInfo is a snapshot as the admin endpoint describes it.
type SnapshotInfo struct {
	ID           string    `json:"id"`
	Name         string    `json:"name,omitempty"`
	Time         time.Time `json:"time"`
	MetaBytes    int64     `json:"meta_bytes"`
	Segments     int       `json:"segments"`
	SegmentBytes uint64    `json:"segment_bytes"`
}

func snapshotInfo(s vfs.Snapshot) SnapshotInfo {
	return SnapshotInfo{ID: s.ID.String(), Name: s.Name, Time: s.Time.UTC(), MetaBytes: s.MetaBytes, Segments: s.Segments, SegmentBytes: s.SegmentBytes}
}

// admin serves the health check, the trigger of the garbage collection and
// the snapshots over HTTP. For a standby it starts before the server has the file system:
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
	// snapshots makes and deletes snapshots.
	snapshots snapshotter
	// waiting says what a server that waits for its stores, as a standby
	// does, has, and promote tells it to take them. Nil in a server that
	// did not wait.
	waiting func() string
	promote func()
}

// setWaiting tells that the server waits to be told to take the file system.
func (a *admin) setWaiting(status func() string, promote func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.waiting, a.promote = status, promote
}

// setServing tells that the server has the file system.
func (a *admin) setServing(pending func() time.Time, gc func(ctx context.Context) (vfs.GCStats, error), snapshots snapshotter) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pending, a.gc, a.snapshots = pending, gc, snapshots
}

// snapshotter returns what makes snapshots, or answers that there is no
// file system.
func (a *admin) snapshotter(w http.ResponseWriter) snapshotter {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.snapshots == nil {
		http.Error(w, "a standby has no file system", http.StatusConflict)
	}
	return a.snapshots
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
	mux.HandleFunc("GET /snapshots", a.listSnapshots)
	mux.HandleFunc("POST /snapshots", a.createSnapshot)
	mux.HandleFunc("DELETE /snapshots/{id}", a.deleteSnapshot)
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
		waiting := a.waiting
		a.mu.Unlock()
		if waiting == nil {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, waiting())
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
	if errors.Is(err, vfs.ErrReadOnly) {
		http.Error(w, "the view of a snapshot collects no garbage", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	fmt.Fprintln(w, stats)
}

// snapshotError answers with what went wrong with a snapshot.
func snapshotError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, vfs.ErrInvalid):
		code = http.StatusBadRequest
	case errors.Is(err, vfs.ErrNoSnapshot):
		code = http.StatusNotFound
	case errors.Is(err, vfs.ErrNoSnapshots):
		code = http.StatusNotImplemented
	case errors.Is(err, vfs.ErrReadOnly):
		// The view of a snapshot.
		code = http.StatusConflict
	}
	http.Error(w, err.Error(), code)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// createSnapshot makes a snapshot, named by the parameter name, and answers
// when it is complete.
func (a *admin) createSnapshot(w http.ResponseWriter, r *http.Request) {
	s := a.snapshotter(w)
	if s == nil {
		return
	}
	snap, err := s.CreateSnapshot(r.Context(), r.URL.Query().Get("name"))
	if err != nil {
		snapshotError(w, err)
		return
	}
	writeJSON(w, snapshotInfo(snap))
}

func (a *admin) listSnapshots(w http.ResponseWriter, r *http.Request) {
	s := a.snapshotter(w)
	if s == nil {
		return
	}
	snaps, err := s.Snapshots(r.Context())
	if err != nil {
		snapshotError(w, err)
		return
	}
	infos := make([]SnapshotInfo, 0, len(snaps))
	for _, snap := range snaps {
		infos = append(infos, snapshotInfo(snap))
	}
	writeJSON(w, infos)
}

func (a *admin) deleteSnapshot(w http.ResponseWriter, r *http.Request) {
	s := a.snapshotter(w)
	if s == nil {
		return
	}
	id, err := segment.ParseID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "not the ID of a snapshot", http.StatusBadRequest)
		return
	}
	if err := s.DeleteSnapshot(r.Context(), id); err != nil {
		snapshotError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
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
