package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/pprof"
	"strconv"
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

// quotaKeeper has the quotas of a file system.
type quotaKeeper interface {
	Quotas(ctx context.Context) ([]vfs.Quota, error)
	QuotaOf(ctx context.Context, s vfs.Subject) (vfs.Quota, error)
	SetLimits(ctx context.Context, s vfs.Subject, l vfs.Limits) error
}

// QuotaInfo is what a subject uses and may use, as the admin endpoint
// describes it. A limit of zero is none.
type QuotaInfo struct {
	// Subject is "fs", "user:UID" or "group:GID".
	Subject        string `json:"subject"`
	Bytes          int64  `json:"bytes"`
	Inodes         int64  `json:"inodes"`
	LimitBytes     uint64 `json:"limit_bytes"`
	LimitInodes    uint64 `json:"limit_inodes"`
	LimitSnapshots uint32 `json:"limit_snapshots,omitempty"`
	// The rates are for whoever asks, in a second: bytes read, bytes
	// written, operations.
	ReadRate  uint64 `json:"read_rate,omitempty"`
	WriteRate uint64 `json:"write_rate,omitempty"`
	OpsRate   uint64 `json:"ops_rate,omitempty"`
}

func quotaInfo(q vfs.Quota) QuotaInfo {
	return QuotaInfo{
		Subject: q.Subject.Name(), Bytes: q.Usage.Bytes, Inodes: q.Usage.Inodes,
		LimitBytes: q.Limits.Bytes, LimitInodes: q.Limits.Inodes, LimitSnapshots: q.Limits.Snapshots,
		ReadRate: q.Limits.ReadRate, WriteRate: q.Limits.WriteRate, OpsRate: q.Limits.OpsRate,
	}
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

	// quotaMu is held while the limits of a subject are changed.
	quotaMu sync.Mutex

	mu sync.Mutex
	// pending returns when the metadata commit in progress began, or
	// zero. Nil until the server has the file system.
	pending func() time.Time
	// gc runs the garbage collection.
	gc func(ctx context.Context) (vfs.GCStats, error)
	// snapshots makes and deletes snapshots.
	snapshots snapshotter
	// quotas has what is used and the limits.
	quotas quotaKeeper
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
func (a *admin) setServing(pending func() time.Time, gc func(ctx context.Context) (vfs.GCStats, error), snapshots snapshotter, quotas quotaKeeper) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pending, a.gc, a.snapshots, a.quotas = pending, gc, snapshots, quotas
}

// quotaKeeper returns what has the quotas, or answers that there is no
// file system.
func (a *admin) quotaKeeper(w http.ResponseWriter) quotaKeeper {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.quotas == nil {
		http.Error(w, "a standby has no file system", http.StatusConflict)
	}
	return a.quotas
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
	mux.HandleFunc("GET /quotas", a.listQuotas)
	mux.HandleFunc("PUT /quotas/{subject}", a.setQuota)
	mux.HandleFunc("DELETE /quotas/{subject}", a.deleteQuota)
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
	case errors.Is(err, vfs.ErrQuota):
		// As many snapshots as the file system may have.
		code = http.StatusConflict
	}
	http.Error(w, err.Error(), code)
}

// quotaError answers with what went wrong with a quota.
func quotaError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, vfs.ErrInvalid):
		code = http.StatusBadRequest
	case errors.Is(err, vfs.ErrNoQuota), errors.Is(err, vfs.ErrReadOnly):
		// A file system that does not count, or the view of a
		// snapshot.
		code = http.StatusConflict
	}
	http.Error(w, err.Error(), code)
}

// listQuotas answers with every subject that uses something or has limits
// that were set.
func (a *admin) listQuotas(w http.ResponseWriter, r *http.Request) {
	k := a.quotaKeeper(w)
	if k == nil {
		return
	}
	quotas, err := k.Quotas(r.Context())
	if err != nil {
		quotaError(w, err)
		return
	}
	infos := make([]QuotaInfo, 0, len(quotas))
	for _, q := range quotas {
		infos = append(infos, quotaInfo(q))
	}
	writeJSON(w, infos)
}

// setQuota sets the limits of a subject that the parameters bytes, inodes,
// snapshots, read-rate, write-rate and ops-rate name, and leaves its others. Zero takes a limit away. It
// answers with the subject as it is then.
func (a *admin) setQuota(w http.ResponseWriter, r *http.Request) {
	a.changeQuota(w, r, func(l *vfs.Limits) error {
		query := r.URL.Query()
		for name, into := range map[string]func(uint64){
			"bytes":      func(n uint64) { l.Bytes = n },
			"inodes":     func(n uint64) { l.Inodes = n },
			"snapshots":  func(n uint64) { l.Snapshots = uint32(n) },
			"read-rate":  func(n uint64) { l.ReadRate = n },
			"write-rate": func(n uint64) { l.WriteRate = n },
			"ops-rate":   func(n uint64) { l.OpsRate = n },
		} {
			if !query.Has(name) {
				continue
			}
			bits := 64
			if name == "snapshots" {
				bits = 32
			}
			n, err := strconv.ParseUint(query.Get(name), 10, bits)
			if err != nil {
				return fmt.Errorf("%w: %s is not a number", vfs.ErrInvalid, name)
			}
			into(n)
		}
		return nil
	})
}

// deleteQuota takes the limits of a subject away.
func (a *admin) deleteQuota(w http.ResponseWriter, r *http.Request) {
	a.changeQuota(w, r, func(l *vfs.Limits) error {
		*l = vfs.Limits{}
		return nil
	})
}

func (a *admin) changeQuota(w http.ResponseWriter, r *http.Request, change func(*vfs.Limits) error) {
	k := a.quotaKeeper(w)
	if k == nil {
		return
	}
	subject, err := vfs.ParseSubject(r.PathValue("subject"))
	if err != nil {
		quotaError(w, err)
		return
	}
	// One change of the limits at a time: each starts from what is set.
	a.quotaMu.Lock()
	defer a.quotaMu.Unlock()
	q, err := k.QuotaOf(r.Context(), subject)
	if err == nil {
		err = change(&q.Limits)
	}
	if err == nil {
		err = k.SetLimits(r.Context(), subject, q.Limits)
	}
	if err != nil {
		quotaError(w, err)
		return
	}
	writeJSON(w, quotaInfo(q))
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
