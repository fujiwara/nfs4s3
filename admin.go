package nfs4s3

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/fujiwara/nfs4s3/internal/blockcache"
	"github.com/fujiwara/nfs4s3/internal/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/internal/nfs4"
	"github.com/fujiwara/nfs4s3/internal/objstore"
	"github.com/fujiwara/nfs4s3/internal/vfs"
)

// metrics are the Prometheus metrics of a server.
type metrics struct {
	registry *prometheus.Registry

	nfsOps      *prometheus.CounterVec
	nfsDuration *prometheus.HistogramVec
	s3Requests  *prometheus.CounterVec
	s3Duration  *prometheus.HistogramVec
	metaCommit  prometheus.Histogram
}

// From a millisecond to eight seconds.
var durationBuckets = prometheus.ExponentialBuckets(0.001, 2, 14)

func newMetrics() *metrics {
	m := &metrics{
		registry: prometheus.NewRegistry(),
		nfsOps: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "nfs4s3_nfs_operations_total",
			Help: "NFSv4.1 operations, by operation and status (nfsstat4; 0 is success, 10008 is NFS4ERR_DELAY).",
		}, []string{"op", "status"}),
		nfsDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "nfs4s3_nfs_operation_duration_seconds",
			Help:    "Time to execute an NFSv4.1 operation. COMMIT, and the operations that change metadata, include the wait for S3.",
			Buckets: durationBuckets,
		}, []string{"op"}),
		s3Requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "nfs4s3_s3_requests_total",
			Help: "Requests to the object store as the server makes them, by operation and result. Retries inside the SDK are not counted, and a multipart upload counts as one put.",
		}, []string{"op", "result"}),
		s3Duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "nfs4s3_s3_request_duration_seconds",
			Help:    "Time of a request to the object store. For downloads, the time until the response began.",
			Buckets: durationBuckets,
		}, []string{"op"}),
		metaCommit: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "nfs4s3_meta_commit_duration_seconds",
			Help:    "Time to persist a group of metadata changes in the object store.",
			Buckets: durationBuckets,
		}),
	}
	m.registry.MustRegister(m.nfsOps, m.nfsDuration, m.s3Requests, m.s3Duration, m.metaCommit)
	return m
}

func (m *metrics) observeNFS(op string, status uint32, d time.Duration) {
	m.nfsOps.WithLabelValues(op, strconv.FormatUint(uint64(status), 10)).Inc()
	m.nfsDuration.WithLabelValues(op).Observe(d.Seconds())
}

func (m *metrics) observeS3(op objstore.Op, d time.Duration, err error) {
	result := "ok"
	switch {
	case err == nil:
	case errors.Is(err, objstore.ErrNotFound):
		result = "not_found"
	case errors.Is(err, objstore.ErrPreconditionFailed):
		result = "precondition_failed"
	case errors.Is(err, context.Canceled):
		result = "canceled"
	default:
		result = "error"
	}
	m.s3Requests.WithLabelValues(op.String(), result).Inc()
	m.s3Duration.WithLabelValues(op.String()).Observe(d.Seconds())
}

func (m *metrics) observeCommit(batches int, d time.Duration) {
	m.metaCommit.Observe(d.Seconds())
}

func (m *metrics) gauge(name, help string, value func() float64) {
	m.registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: name, Help: help}, value))
}

func (m *metrics) counter(name, help string, value func() float64) {
	m.registry.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{Name: name, Help: help}, value))
}

func boolValue(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// watch adds the metrics that are read from the parts of the server when
// they are asked for. The cache may be nil.
func (m *metrics) watch(fs *vfs.FS, srv *nfs4.Server, meta *sqlitestore.Store, cache *blockcache.Cache) {
	m.gauge("nfs4s3_nfs_clients", "Clients with a confirmed client ID.", func() float64 { return float64(srv.Stats().Clients) })
	m.gauge("nfs4s3_nfs_sessions", "Sessions.", func() float64 { return float64(srv.Stats().Sessions) })
	m.gauge("nfs4s3_nfs_opens", "Open states.", func() float64 { return float64(srv.Stats().Opens) })
	m.gauge("nfs4s3_nfs_locks", "Lock states: lock owners with byte-range locks on a file.", func() float64 { return float64(srv.Stats().Locks) })
	m.gauge("nfs4s3_nfs_grace", "1 while the server is in its grace period.", func() float64 { return boolValue(srv.Stats().Grace) })

	m.gauge("nfs4s3_write_buffer_bytes", "Written data that is not persisted yet.", func() float64 { return float64(fs.Stats().BufferedBytes) })
	m.gauge("nfs4s3_write_buffer_limit_bytes", "The most written data that may wait to be persisted.", func() float64 { return float64(fs.Stats().BufferLimit) })
	m.counter("nfs4s3_write_refused_total", "Writes that clients were told to repeat because the write buffer was full.", func() float64 { return float64(fs.Stats().RefusedWrites) })

	if cache != nil {
		m.registry.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{
			Name: "nfs4s3_cache_blocks_total", Help: "Blocks of segments that reads asked the cache for, by where they came from.",
			ConstLabels: prometheus.Labels{"source": "memory"},
		}, func() float64 { return float64(cache.Stats().MemoryHits) }))
		m.registry.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{
			Name: "nfs4s3_cache_blocks_total", Help: "Blocks of segments that reads asked the cache for, by where they came from.",
			ConstLabels: prometheus.Labels{"source": "disk"},
		}, func() float64 { return float64(cache.Stats().DiskHits) }))
		m.registry.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{
			Name: "nfs4s3_cache_blocks_total", Help: "Blocks of segments that reads asked the cache for, by where they came from.",
			ConstLabels: prometheus.Labels{"source": "s3"},
		}, func() float64 { return float64(cache.Stats().Misses) }))
	}

	m.counter("nfs4s3_meta_commits_total", "Groups of metadata changes persisted in the object store.", func() float64 { return float64(meta.Stats().Commits) })
	m.counter("nfs4s3_meta_batches_total", "Metadata changes persisted in the object store. Divided by the commits, this is how many share one upload.", func() float64 { return float64(meta.Stats().Batches) })
	m.counter("nfs4s3_meta_sync_retries_total", "Uploads of metadata that failed and were tried again.", func() float64 { return float64(meta.Stats().SyncRetries) })
	m.gauge("nfs4s3_meta_commit_pending_seconds", "How long the commit in progress has been waiting for the object store, or 0. While it grows, every change of the file system waits.", func() float64 {
		if since := meta.Stats().PendingSince; !since.IsZero() {
			return time.Since(since).Seconds()
		}
		return 0
	})

	m.counter("nfs4s3_gc_runs_total", "Runs of the garbage collection that completed.", func() float64 { return float64(fs.Stats().GCRuns) })
	m.counter("nfs4s3_gc_failures_total", "Runs of the garbage collection that failed.", func() float64 { return float64(fs.Stats().GCFailures) })
	m.gauge("nfs4s3_gc_last_run_timestamp_seconds", "When the last run of the garbage collection completed, or 0.", func() float64 {
		if t := fs.Stats().GCLastRun; !t.IsZero() {
			return float64(t.UnixNano()) / 1e9
		}
		return 0
	})
	m.counter("nfs4s3_gc_deleted_segments_total", "Unreferenced segments deleted.", func() float64 { return float64(fs.Stats().DeletedSegments) })
	m.counter("nfs4s3_gc_deleted_bytes_total", "Data bytes of the unreferenced segments deleted.", func() float64 { return float64(fs.Stats().DeletedBytes) })
	m.counter("nfs4s3_gc_deleted_strays_total", "Objects deleted that the metadata did not know.", func() float64 { return float64(fs.Stats().DeletedStrays) })
	m.counter("nfs4s3_gc_repacked_segments_total", "Sparse segments rewritten.", func() float64 { return float64(fs.Stats().RepackedSegments) })
	m.counter("nfs4s3_gc_repacked_bytes_total", "Bytes copied into new segments.", func() float64 { return float64(fs.Stats().RepackedBytes) })

	// What the last run of the garbage collection saw. These are as old
	// as that run.
	m.gauge("nfs4s3_segments", "Segments, as of the last run of the garbage collection.", func() float64 { return float64(fs.Stats().GCLast.Segments) })
	m.gauge("nfs4s3_segment_bytes", "Data bytes in the segments, as of the last run of the garbage collection.", func() float64 { return float64(fs.Stats().GCLast.SegmentBytes) })
	m.gauge("nfs4s3_segment_live_bytes", "Data bytes in the segments that files refer to, as of the last run of the garbage collection.", func() float64 { return float64(fs.Stats().GCLast.LiveBytes) })
	m.gauge("nfs4s3_segments_waiting", "Unreferenced segments waiting for the grace time, as of the last run of the garbage collection.", func() float64 { return float64(fs.Stats().GCLast.WaitingSegments) })
	m.gauge("nfs4s3_extents", "Extents of all files, as of the last run of the garbage collection.", func() float64 { return float64(fs.Stats().GCLast.Extents) })
	m.gauge("nfs4s3_file_extents_max", "Extents of the most fragmented file, as of the last run of the garbage collection.", func() float64 { return float64(fs.Stats().GCLast.MaxExtents) })
	for i := range len(vfs.GCStats{}.LiveRatio) {
		m.registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name:        "nfs4s3_segments_by_live_ratio",
			Help:        "Segments by the share of their bytes that files refer to, in steps of a tenth, as of the last run of the garbage collection. 1.0 is fully used.",
			ConstLabels: prometheus.Labels{"ratio": fmt.Sprintf("%.1f", float64(i)/10)},
		}, func() float64 { return float64(fs.Stats().GCLast.LiveRatio[i]) }))
	}
}

// admin serves the metrics, the health check and the trigger of the
// garbage collection over HTTP.
type admin struct {
	metrics *metrics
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
	mux.Handle("GET /metrics", promhttp.HandlerFor(
		// Litestream registers its metrics, and the Go runtime its
		// own, with the default registry.
		prometheus.Gatherers{a.metrics.registry, prometheus.DefaultGatherer},
		promhttp.HandlerOpts{},
	))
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
