package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	prombridge "go.opentelemetry.io/contrib/bridges/prometheus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"

	"github.com/fujiwara/nfs4s3/blockcache"
	"github.com/fujiwara/nfs4s3/fusefs"
	"github.com/fujiwara/nfs4s3/nfs4"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/vfs"
)

// MeterName is the instrumentation scope of the metrics of the server.
const MeterName = "github.com/fujiwara/nfs4s3"

// otlpConfigured reports whether the environment asks for metrics to be
// exported with OTLP, in the variables that OpenTelemetry defines.
func otlpConfigured() (bool, error) {
	if os.Getenv("OTEL_SDK_DISABLED") == "true" || os.Getenv("OTEL_METRICS_EXPORTER") == "none" {
		return false, nil
	}
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" && os.Getenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT") == "" {
		return false, nil
	}
	if v := os.Getenv("OTEL_METRICS_EXPORTER"); v != "" && v != "otlp" {
		return false, fmt.Errorf("OTEL_METRICS_EXPORTER=%s is not supported: only otlp and none are", v)
	}
	protocol := os.Getenv("OTEL_EXPORTER_OTLP_METRICS_PROTOCOL")
	if protocol == "" {
		protocol = os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL")
	}
	if protocol != "" && protocol != "http/protobuf" {
		return false, fmt.Errorf("the OTLP protocol %s is not supported: only http/protobuf is", protocol)
	}
	return true, nil
}

// newMeterProvider returns the provider that exports the metrics, or nil
// when nothing asks for them. The exporter is configured by the
// OTEL_EXPORTER_OTLP_* variables of the environment. The reader, if any,
// is an additional one, for tests.
func newMeterProvider(ctx context.Context, o Options) (*sdkmetric.MeterProvider, error) {
	reader := o.MetricReader
	export, err := otlpConfigured()
	if err != nil {
		return nil, err
	}
	if !export && reader == nil {
		return nil, nil
	}
	// The environment (OTEL_SERVICE_NAME, OTEL_RESOURCE_ATTRIBUTES) wins
	// over what is set here.
	res, err := resource.New(ctx,
		resource.WithAttributes(
			attribute.String("service.name", "nfs4s3"),
			attribute.String("nfs4s3.bucket", o.Bucket),
			attribute.String("nfs4s3.fs_id", o.FSID),
		),
		resource.WithHost(),
		resource.WithFromEnv(),
	)
	if err != nil && !errors.Is(err, resource.ErrPartialResource) {
		return nil, err
	}
	opts := []sdkmetric.Option{sdkmetric.WithResource(res)}
	if export {
		exp, err := otlpmetrichttp.New(ctx)
		if err != nil {
			return nil, fmt.Errorf("OTLP exporter: %w", err)
		}
		// Litestream and the Go runtime register their metrics with
		// the default registry of Prometheus; the bridge exports
		// them along with ours.
		opts = append(opts, sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exp, sdkmetric.WithProducer(prombridge.NewMetricProducer()))))
	}
	if reader != nil {
		opts = append(opts, sdkmetric.WithReader(reader))
	}
	return sdkmetric.NewMeterProvider(opts...), nil
}

// metrics are the instruments of a server.
type metrics struct {
	meter metric.Meter

	nfsOps      metric.Int64Counter
	nfsDuration metric.Float64Histogram
	s3Requests  metric.Int64Counter
	s3Duration  metric.Float64Histogram
	s3Attempts  metric.Int64Counter
	s3Attempt   metric.Float64Histogram
	metaCommit  metric.Float64Histogram
	lockWait    metric.Float64Histogram
}

// durationBuckets are in seconds, from a millisecond to eight seconds.
var durationBuckets = func() []float64 {
	b := make([]float64, 14)
	for i := range b {
		b[i] = 0.001 * float64(uint(1)<<i)
	}
	return b
}()

func newMetrics(provider metric.MeterProvider) (*metrics, error) {
	m := &metrics{meter: provider.Meter(MeterName)}
	var errs []error
	counter := func(name, desc, unit string) metric.Int64Counter {
		c, err := m.meter.Int64Counter(name, metric.WithDescription(desc), metric.WithUnit(unit))
		errs = append(errs, err)
		return c
	}
	duration := func(name, desc string) metric.Float64Histogram {
		h, err := m.meter.Float64Histogram(name, metric.WithDescription(desc), metric.WithUnit("s"),
			metric.WithExplicitBucketBoundaries(durationBuckets...))
		errs = append(errs, err)
		return h
	}
	m.nfsOps = counter("nfs4s3.nfs.operations",
		"NFSv4 operations, by operation and status (nfsstat4; 0 is success, 10008 is NFS4ERR_DELAY).", "{operation}")
	m.nfsDuration = duration("nfs4s3.nfs.operation.duration",
		"Time to execute an NFSv4 operation. COMMIT, and the operations that change metadata, include the wait for S3.")
	m.s3Requests = counter("nfs4s3.s3.requests",
		"Requests to the object store as the server makes them, by operation and result. Retries inside the SDK are not counted, and a multipart upload counts as one put.", "{request}")
	m.s3Duration = duration("nfs4s3.s3.request.duration",
		"Time of a request to the object store, by operation and, for uploads and downloads, by size: the bound the object or the range is under (64KiB, 1MiB, 16MiB, more). For downloads, the time until the response began.")
	m.s3Attempts = counter("nfs4s3.s3.attempts",
		"HTTP requests to S3: every attempt of the SDK, by operation of the S3 API, by HTTP status (error without a response) and by whether it is a retry. A status of 503 or 429 is throttling.", "{request}")
	m.s3Attempt = duration("nfs4s3.s3.attempt.duration",
		"Time of an HTTP request to S3 until its response began or it failed, by operation of the S3 API.")
	m.metaCommit = duration("nfs4s3.meta.commit.duration",
		"Time to persist a group of metadata changes in the object store.")
	m.lockWait = duration("nfs4s3.lock.wait.duration",
		"Time an operation waited for a lock inside the server, by lock: inode_read and inode_write order the changes of an inode, file_flush lets one operation at a time flush a file. A flush holds inode_write while it waits for S3.")
	return m, errors.Join(errs...)
}

// The requests are counted when the caller is gone, too.
var background = context.Background()

func (m *metrics) observeNFS(op, detail string, status uint32, d time.Duration) {
	opAttr := attribute.String("op", op)
	m.nfsOps.Add(background, 1, metric.WithAttributes(opAttr, attribute.String("status", strconv.FormatUint(uint64(status), 10))))
	if op == "WRITE" && detail != "" {
		m.nfsDuration.Record(background, d.Seconds(), metric.WithAttributes(opAttr, attribute.String("stable", detail)))
		return
	}
	m.nfsDuration.Record(background, d.Seconds(), metric.WithAttributes(opAttr))
}

func (m *metrics) observeLockWait(lock string, d time.Duration) {
	m.lockWait.Record(background, d.Seconds(), metric.WithAttributes(attribute.String("lock", lock)))
}

// sizeClass names the size of what a request wrote or asked for, by the
// bound it is under. The time of a request depends on it, and the classes
// keep apart the small objects of the metadata from the segments.
func sizeClass(size int64) string {
	switch {
	case size < 0:
		return ""
	case size <= 64<<10:
		return "64KiB"
	case size <= 1<<20:
		return "1MiB"
	case size <= 16<<20:
		return "16MiB"
	}
	return "more"
}

func (m *metrics) observeS3(r objstore.Request) {
	result := "ok"
	switch err := r.Err; {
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
	opAttr := attribute.String("op", r.Op.String())
	m.s3Requests.Add(background, 1, metric.WithAttributes(opAttr, attribute.String("result", result)))
	attrs := []attribute.KeyValue{opAttr}
	if class := sizeClass(r.Size); class != "" {
		attrs = append(attrs, attribute.String("size", class))
	}
	m.s3Duration.Record(background, r.Duration.Seconds(), metric.WithAttributes(attrs...))
}

// observeAttempt counts one HTTP request of the S3 client.
func (m *metrics) observeAttempt(a objstore.Attempt) {
	status := "error"
	if a.Status != 0 {
		status = strconv.Itoa(a.Status)
	}
	op := a.Operation
	if op == "" {
		op = "unknown"
	}
	opAttr := attribute.String("operation", op)
	m.s3Attempts.Add(background, 1, metric.WithAttributes(opAttr, attribute.String("status", status), attribute.Bool("retry", a.Number > 1)))
	m.s3Attempt.Record(background, a.Duration.Seconds(), metric.WithAttributes(opAttr))
}

func (m *metrics) observeCommit(batches int, d time.Duration) {
	m.metaCommit.Record(background, d.Seconds())
}

// watch adds the metrics that are read from the parts of the server
// whenever metrics are collected. The cache may be nil.
func (m *metrics) watch(fs *vfs.FS, metaStats func() MetaStats, cache *blockcache.Cache) error {
	var errs []error
	var instruments []metric.Observable
	// What a collection reads: the state of each part, once.
	type state struct {
		fs    vfs.Stats
		meta  MetaStats
		cache blockcache.Stats
	}
	var observers []func(metric.Observer, *state)

	gauge := func(name, desc, unit string, value func(*state) int64) {
		g, err := m.meter.Int64ObservableGauge(name, metric.WithDescription(desc), metric.WithUnit(unit))
		errs = append(errs, err)
		instruments = append(instruments, g)
		observers = append(observers, func(o metric.Observer, s *state) { o.ObserveInt64(g, value(s)) })
	}
	counter := func(name, desc, unit string, value func(*state) uint64) {
		c, err := m.meter.Int64ObservableCounter(name, metric.WithDescription(desc), metric.WithUnit(unit))
		errs = append(errs, err)
		instruments = append(instruments, c)
		observers = append(observers, func(o metric.Observer, s *state) { o.ObserveInt64(c, int64(value(s))) })
	}
	gauge("nfs4s3.write_buffer.size", "Written data that is not persisted yet.", "By", func(s *state) int64 { return int64(s.fs.BufferedBytes) })
	gauge("nfs4s3.write_buffer.limit", "The most written data that may wait to be persisted.", "By", func(s *state) int64 { return int64(s.fs.BufferLimit) })
	counter("nfs4s3.rate.waits", "Operations that waited because their caller went faster than its limits allow.", "{operation}", func(s *state) uint64 { return s.fs.RateWaits })
	counter("nfs4s3.rate.waited", "How long operations waited because their callers went faster than their limits allow.", "ms", func(s *state) uint64 { return uint64(s.fs.RateWaited.Milliseconds()) })
	counter("nfs4s3.write.refused", "Writes that clients were told to repeat because the write buffer was full.", "{write}", func(s *state) uint64 { return s.fs.RefusedWrites })

	if cache != nil {
		blocks, err := m.meter.Int64ObservableCounter("nfs4s3.cache.blocks",
			metric.WithDescription("Blocks of segments that reads asked the cache for, by where they came from."), metric.WithUnit("{block}"))
		errs = append(errs, err)
		instruments = append(instruments, blocks)
		source := func(v string) metric.MeasurementOption { return metric.WithAttributes(attribute.String("source", v)) }
		memory, disk, s3 := source("memory"), source("disk"), source("s3")
		observers = append(observers, func(o metric.Observer, s *state) {
			o.ObserveInt64(blocks, int64(s.cache.MemoryHits), memory)
			o.ObserveInt64(blocks, int64(s.cache.DiskHits), disk)
			o.ObserveInt64(blocks, int64(s.cache.Misses), s3)
		})
	}

	// A metadata store that does not count has none of these.
	if metaStats != nil {
		counter("nfs4s3.meta.commits", "Groups of metadata changes persisted in the object store.", "{commit}", func(s *state) uint64 { return s.meta.Commits })
		counter("nfs4s3.meta.batches", "Metadata changes persisted in the object store. Divided by the commits, this is how many share one upload.", "{batch}", func(s *state) uint64 { return s.meta.Batches })
		counter("nfs4s3.meta.sync_retries", "Uploads of metadata that failed and were tried again.", "{retry}", func(s *state) uint64 { return s.meta.SyncRetries })
		pending, err := m.meter.Float64ObservableGauge("nfs4s3.meta.commit.pending",
			metric.WithDescription("How long the commit in progress has been waiting for the object store, or 0. While it grows, every change of the file system waits."), metric.WithUnit("s"))
		errs = append(errs, err)
		instruments = append(instruments, pending)
		observers = append(observers, func(o metric.Observer, s *state) {
			var waited float64
			if since := s.meta.PendingSince; !since.IsZero() {
				waited = time.Since(since).Seconds()
			}
			o.ObserveFloat64(pending, waited)
		})
	}

	counter("nfs4s3.gc.runs", "Runs of the garbage collection that completed.", "{run}", func(s *state) uint64 { return s.fs.GCRuns })
	counter("nfs4s3.gc.failures", "Runs of the garbage collection that failed.", "{run}", func(s *state) uint64 { return s.fs.GCFailures })
	gauge("nfs4s3.gc.last_run", "When the last run of the garbage collection completed, in seconds since the Unix epoch, or 0.", "s", func(s *state) int64 {
		if t := s.fs.GCLastRun; !t.IsZero() {
			return t.Unix()
		}
		return 0
	})
	counter("nfs4s3.gc.deleted.segments", "Unreferenced segments deleted.", "{segment}", func(s *state) uint64 { return s.fs.DeletedSegments })
	counter("nfs4s3.gc.deleted.size", "Data bytes of the unreferenced segments deleted.", "By", func(s *state) uint64 { return s.fs.DeletedBytes })
	counter("nfs4s3.gc.deleted.strays", "Objects deleted that the metadata did not know.", "{object}", func(s *state) uint64 { return s.fs.DeletedStrays })
	counter("nfs4s3.gc.repacked.segments", "Sparse segments rewritten.", "{segment}", func(s *state) uint64 { return s.fs.RepackedSegments })
	counter("nfs4s3.gc.repacked.size", "Bytes copied into new segments.", "By", func(s *state) uint64 { return s.fs.RepackedBytes })
	counter("nfs4s3.gc.merged.segments", "Small segments copied together into larger ones.", "{segment}", func(s *state) uint64 { return s.fs.MergedSegments })
	counter("nfs4s3.gc.merged.size", "Bytes of small segments copied into larger ones.", "By", func(s *state) uint64 { return s.fs.MergedBytes })

	// What the last run of the garbage collection saw. These are as old
	// as that run.
	const asOf = ", as of the last run of the garbage collection."
	gauge("nfs4s3.segments", "Segments"+asOf, "{segment}", func(s *state) int64 { return int64(s.fs.GCLast.Segments) })
	gauge("nfs4s3.segments.size", "Data bytes in the segments"+asOf, "By", func(s *state) int64 { return int64(s.fs.GCLast.SegmentBytes) })
	gauge("nfs4s3.segments.live_size", "Data bytes in the segments that files refer to"+asOf, "By", func(s *state) int64 { return int64(s.fs.GCLast.LiveBytes) })
	gauge("nfs4s3.segments.waiting", "Unreferenced segments waiting for the grace time"+asOf, "{segment}", func(s *state) int64 { return int64(s.fs.GCLast.WaitingSegments) })
	gauge("nfs4s3.extents", "Extents of all files"+asOf, "{extent}", func(s *state) int64 { return int64(s.fs.GCLast.Extents) })
	gauge("nfs4s3.file.extents.max", "Extents of the most fragmented file"+asOf, "{extent}", func(s *state) int64 { return int64(s.fs.GCLast.MaxExtents) })
	byRatio, err := m.meter.Int64ObservableGauge("nfs4s3.segments.by_live_ratio",
		metric.WithDescription("Segments by the share of their bytes that files refer to, in steps of a tenth"+asOf+" 1.0 is fully used."), metric.WithUnit("{segment}"))
	errs = append(errs, err)
	instruments = append(instruments, byRatio)
	var ratios [len(vfs.GCStats{}.LiveRatio)]metric.MeasurementOption
	for i := range ratios {
		ratios[i] = metric.WithAttributes(attribute.String("ratio", fmt.Sprintf("%.1f", float64(i)/10)))
	}
	observers = append(observers, func(o metric.Observer, s *state) {
		for i, n := range s.fs.GCLast.LiveRatio {
			o.ObserveInt64(byRatio, int64(n), ratios[i])
		}
	})

	if err := errors.Join(errs...); err != nil {
		return err
	}
	_, err = m.meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s := state{fs: fs.Stats()}
		if metaStats != nil {
			s.meta = metaStats()
		}
		if cache != nil {
			s.cache = cache.Stats()
		}
		for _, observe := range observers {
			observe(o, &s)
		}
		return nil
	}, instruments...)
	return err
}

// watchFUSE registers the metrics of a FUSE mount.
func (m *metrics) watchFUSE(mounted *fusefs.Mount) error {
	requests, err := m.meter.Int64ObservableCounter("nfs4s3.fuse.requests",
		metric.WithDescription("Requests of the kernel to the FUSE mount."), metric.WithUnit("{request}"))
	if err != nil {
		return err
	}
	_, err = m.meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		o.ObserveInt64(requests, mounted.Requests())
		return nil
	}, requests)
	return err
}

// watchNFS registers the metrics that are read from the state of the NFS
// server. A server with another front end has none of them.
func (m *metrics) watchNFS(srv *nfs4.Server) error {
	var errs []error
	var instruments []metric.Observable
	var observers []func(metric.Observer, nfs4.Stats)
	gauge := func(name, desc, unit string, value func(nfs4.Stats) int64) {
		g, err := m.meter.Int64ObservableGauge(name, metric.WithDescription(desc), metric.WithUnit(unit))
		errs = append(errs, err)
		instruments = append(instruments, g)
		observers = append(observers, func(o metric.Observer, s nfs4.Stats) { o.ObserveInt64(g, value(s)) })
	}
	gauge("nfs4s3.nfs.clients", "Clients with a confirmed client ID.", "{client}", func(s nfs4.Stats) int64 { return int64(s.Clients) })
	gauge("nfs4s3.nfs.sessions", "Sessions.", "{session}", func(s nfs4.Stats) int64 { return int64(s.Sessions) })
	gauge("nfs4s3.nfs.opens", "Open states.", "{open}", func(s nfs4.Stats) int64 { return int64(s.Opens) })
	gauge("nfs4s3.nfs.locks", "Lock states: lock owners with byte-range locks on a file.", "{lock}", func(s nfs4.Stats) int64 { return int64(s.Locks) })
	gauge("nfs4s3.nfs.grace", "1 while the server is in its grace period.", "1", func(s nfs4.Stats) int64 {
		if s.Grace {
			return 1
		}
		return 0
	})
	if err := errors.Join(errs...); err != nil {
		return err
	}
	_, err := m.meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s := srv.Stats()
		for _, observe := range observers {
			observe(o, s)
		}
		return nil
	}, instruments...)
	return err
}
