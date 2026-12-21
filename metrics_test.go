package nfs4s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	colmetricpb "go.opentelemetry.io/proto/slim/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/proto"

	"github.com/fujiwara/nfs4s3/internal/objstore"
	"github.com/fujiwara/nfs4s3/internal/testutil/s3test"
)

// collectLines reads the metrics and returns them one value a line, as
// name{key="value",...} value, with _count appended for histograms.
func collectLines(t *testing.T, reader sdkmetric.Reader) string {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	var lines []string
	add := func(name string, attrs attribute.Set, value any) {
		var kv []string
		for _, a := range attrs.ToSlice() {
			kv = append(kv, fmt.Sprintf("%s=%q", a.Key, a.Value.Emit()))
		}
		lines = append(lines, fmt.Sprintf("%s{%s} %v", name, strings.Join(kv, ","), value))
	}
	for _, sm := range rm.ScopeMetrics {
		if sm.Scope.Name != meterName {
			t.Errorf("metrics of the scope %q", sm.Scope.Name)
		}
		for _, m := range sm.Metrics {
			if m.Description == "" || m.Unit == "" {
				t.Errorf("%s has no description or no unit", m.Name)
			}
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				if !d.IsMonotonic || d.Temporality != metricdata.CumulativeTemporality {
					t.Errorf("%s is not a cumulative counter", m.Name)
				}
				for _, p := range d.DataPoints {
					add(m.Name, p.Attributes, p.Value)
				}
			case metricdata.Gauge[int64]:
				for _, p := range d.DataPoints {
					add(m.Name, p.Attributes, p.Value)
				}
			case metricdata.Gauge[float64]:
				for _, p := range d.DataPoints {
					add(m.Name, p.Attributes, p.Value)
				}
			case metricdata.Histogram[float64]:
				if m.Unit != "s" {
					t.Errorf("%s has the unit %q", m.Name, m.Unit)
				}
				for _, p := range d.DataPoints {
					if !slices.Equal(p.Bounds, durationBuckets) {
						t.Errorf("%s has the bounds %v", m.Name, p.Bounds)
					}
					add(m.Name+"_count", p.Attributes, p.Count)
				}
			default:
				t.Errorf("%s has data of type %T", m.Name, m.Data)
			}
		}
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n") + "\n"
}

func wantLines(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("the metrics lack %q", w)
		}
	}
	if t.Failed() {
		t.Logf("metrics:\n%s", got)
	}
}

func newAdminCLI(t *testing.T, fsID string) CLI {
	t.Helper()
	s3 := s3test.Start(t)
	cli := CLI{Bucket: s3.Bucket, FSID: fsID, Region: s3.Region, Endpoint: s3.Endpoint, PathStyle: true, Dir: t.TempDir()}
	cli.Init.RootMode = "0755"
	if err := cli.init(t.Context(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	cli.Serve.HealthStall = 30 * time.Second
	cli.Serve.RepackThreshold = 0.5
	return cli
}

// TestAdminProfiles: the profiles are there only when asked for.
func TestAdminProfiles(t *testing.T) {
	for _, profiling := range []bool{false, true} {
		a := &admin{profiling: profiling}
		for _, path := range []string{"/debug/pprof/", "/debug/pprof/heap?debug=1", "/debug/pprof/cmdline"} {
			rec := httptest.NewRecorder()
			a.handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			want := http.StatusNotFound
			if profiling {
				want = http.StatusOK
			}
			if rec.Code != want {
				t.Errorf("profiling %v: GET %s = %d, want %d", profiling, path, rec.Code, want)
			}
		}
	}
}

// TestAdmin checks the HTTP endpoint of a running server, and the metrics
// that are read from its parts.
func TestAdmin(t *testing.T) {
	// Whatever the environment of the test run says, export nothing.
	t.Setenv("OTEL_SDK_DISABLED", "true")
	cli := newAdminCLI(t, "fs-admin")
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	adminAddr := make(chan net.Addr, 1)
	reader := sdkmetric.NewManualReader()
	cli.Serve.AdminListen = "127.0.0.1:0"
	cli.Serve.onAdminListen = func(a net.Addr) { adminAddr <- a }
	cli.Serve.metricReader = reader
	_, wait := startServe(t, ctx, cli)
	base := "http://" + (<-adminAddr).String()

	request := func(method, path string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}
	if code, body := request(http.MethodGet, "/healthz"); code != http.StatusOK || body != "ok\n" {
		t.Errorf("/healthz: %d %q", code, body)
	}
	if code, body := request(http.MethodPost, "/gc"); code != http.StatusOK || !strings.Contains(body, "0 segments") {
		t.Errorf("POST /gc: %d %q", code, body)
	}
	if code, _ := request(http.MethodGet, "/gc"); code != http.StatusMethodNotAllowed {
		t.Errorf("GET /gc: %d, want 405", code)
	}
	if code, _ := request(http.MethodGet, "/metrics"); code != http.StatusNotFound {
		t.Errorf("GET /metrics: %d, want 404", code)
	}
	wantLines(t, collectLines(t, reader),
		"nfs4s3.nfs.clients{} 0\n",
		"nfs4s3.nfs.grace{} 0\n",
		"nfs4s3.write_buffer.size{} 0\n",
		"nfs4s3.write_buffer.limit{} 268435456\n",
		"nfs4s3.write.refused{} 0\n",
		`nfs4s3.cache.blocks{source="s3"} 0`+"\n",
		`nfs4s3.s3.requests{op="put",result="ok"} `,
		`nfs4s3.s3.attempts{operation="PutObject",retry="false",status="200"} `,
		`nfs4s3.s3.request.duration_count{op="put",size="64KiB"} `,
		"nfs4s3.meta.commit.pending{} 0\n",
		"nfs4s3.gc.runs{} 1\n",
		"nfs4s3.gc.deleted.segments{} 0\n",
		"nfs4s3.segments{} 0\n",
		`nfs4s3.segments.by_live_ratio{ratio="1.0"} 0`+"\n",
	)
	stop()
	if err := wait(); err != nil {
		t.Errorf("serve ended with %v", err)
	}
}

// TestHealth checks what the health check says while a commit waits.
func TestHealth(t *testing.T) {
	var pending time.Time
	a := &admin{stall: 30 * time.Second, pending: func() time.Time { return pending }}
	get := func() (int, string) {
		rec := httptest.NewRecorder()
		a.handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		return rec.Code, rec.Body.String()
	}
	if code, _ := get(); code != http.StatusOK {
		t.Errorf("nothing pending: %d", code)
	}
	pending = time.Now().Add(-5 * time.Second)
	if code, _ := get(); code != http.StatusOK {
		t.Errorf("pending for 5s: %d", code)
	}
	pending = time.Now().Add(-2 * time.Minute)
	if code, body := get(); code != http.StatusServiceUnavailable || !strings.Contains(body, "waiting for the object store for 2m0s") {
		t.Errorf("pending for 2m: %d %q", code, body)
	}
}

// TestMetricsOfRequests checks the attributes of the metrics that are
// counted per request.
func TestMetricsOfRequests(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	m, err := newMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	if err != nil {
		t.Fatal(err)
	}
	m.observeNFS("WRITE", "unstable", 0, time.Millisecond)
	m.observeNFS("WRITE", "unstable", 10008, time.Millisecond)
	m.observeLockWait("inode_read", time.Millisecond)
	m.observeS3(objstore.Request{Op: objstore.OpPut, Size: 4096, Duration: time.Millisecond})
	m.observeS3(objstore.Request{Op: objstore.OpPut, Size: 4 << 20, Duration: time.Millisecond})
	m.observeS3(objstore.Request{Op: objstore.OpPut, Size: 64 << 20, Duration: time.Millisecond})
	m.observeS3(objstore.Request{Op: objstore.OpHead, Size: -1, Duration: time.Millisecond, Err: fmt.Errorf("wrapped: %w", objstore.ErrNotFound)})
	m.observeS3(objstore.Request{Op: objstore.OpPut, Size: -1, Duration: time.Millisecond, Err: objstore.ErrPreconditionFailed})
	m.observeS3(objstore.Request{Op: objstore.OpGetRange, Size: 1 << 20, Duration: time.Millisecond, Err: context.Canceled})
	m.observeS3(objstore.Request{Op: objstore.OpDelete, Size: -1, Duration: time.Millisecond, Err: errors.New("boom")})
	m.observeAttempt(objstore.Attempt{Operation: "PutObject", Number: 1, Status: 503, Duration: time.Millisecond})
	m.observeAttempt(objstore.Attempt{Operation: "PutObject", Number: 2, Status: 200, Duration: time.Millisecond})
	m.observeAttempt(objstore.Attempt{Operation: "UploadPart", Number: 1, Err: errors.New("reset"), Duration: time.Millisecond})
	m.observeAttempt(objstore.Attempt{Status: 200, Duration: time.Millisecond})
	m.observeCommit(3, 20*time.Millisecond)
	wantLines(t, collectLines(t, reader),
		`nfs4s3.s3.attempts{operation="PutObject",retry="false",status="503"} 1`+"\n",
		`nfs4s3.s3.attempts{operation="PutObject",retry="true",status="200"} 1`+"\n",
		`nfs4s3.s3.attempts{operation="UploadPart",retry="false",status="error"} 1`+"\n",
		`nfs4s3.s3.attempts{operation="unknown",retry="false",status="200"} 1`+"\n",
		`nfs4s3.s3.attempt.duration_count{operation="PutObject"} 2`+"\n",
		`nfs4s3.nfs.operations{op="WRITE",status="0"} 1`+"\n",
		`nfs4s3.nfs.operations{op="WRITE",status="10008"} 1`+"\n",
		`nfs4s3.nfs.operation.duration_count{op="WRITE",stable="unstable"} 2`+"\n",
		`nfs4s3.lock.wait.duration_count{lock="inode_read"} 1`+"\n",
		`nfs4s3.s3.requests{op="put",result="ok"} 3`+"\n",
		`nfs4s3.s3.requests{op="head",result="not_found"} 1`+"\n",
		`nfs4s3.s3.requests{op="put",result="precondition_failed"} 1`+"\n",
		`nfs4s3.s3.requests{op="get-range",result="canceled"} 1`+"\n",
		`nfs4s3.s3.requests{op="delete",result="error"} 1`+"\n",
		// By size where the request has one; a put whose size is not known has none.
		`nfs4s3.s3.request.duration_count{op="put",size="64KiB"} 1`+"\n",
		`nfs4s3.s3.request.duration_count{op="put",size="16MiB"} 1`+"\n",
		`nfs4s3.s3.request.duration_count{op="put",size="more"} 1`+"\n",
		`nfs4s3.s3.request.duration_count{op="put"} 1`+"\n",
		`nfs4s3.s3.request.duration_count{op="get-range",size="1MiB"} 1`+"\n",
		`nfs4s3.s3.request.duration_count{op="head"} 1`+"\n",
		"nfs4s3.meta.commit.duration_count{} 1\n",
	)
}

func TestOTLPConfigured(t *testing.T) {
	vars := []string{"OTEL_SDK_DISABLED", "OTEL_METRICS_EXPORTER", "OTEL_EXPORTER_OTLP_ENDPOINT",
		"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "OTEL_EXPORTER_OTLP_PROTOCOL", "OTEL_EXPORTER_OTLP_METRICS_PROTOCOL"}
	for _, tc := range []struct {
		env     map[string]string
		want    bool
		wantErr string
	}{
		{env: nil, want: false},
		{env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector:4318"}, want: true},
		{env: map[string]string{"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT": "http://collector:4318/v1/metrics"}, want: true},
		{env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf", "OTEL_METRICS_EXPORTER": "otlp"}, want: true},
		{env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_SDK_DISABLED": "true"}, want: false},
		{env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_METRICS_EXPORTER": "none"}, want: false},
		{env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4317", "OTEL_EXPORTER_OTLP_PROTOCOL": "grpc"}, wantErr: "grpc is not supported"},
		// The protocol for metrics wins over the general one.
		{env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_EXPORTER_OTLP_PROTOCOL": "grpc", "OTEL_EXPORTER_OTLP_METRICS_PROTOCOL": "http/protobuf"}, want: true},
		{env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_METRICS_EXPORTER": "prometheus"}, wantErr: "OTEL_METRICS_EXPORTER=prometheus is not supported"},
	} {
		for _, v := range vars {
			t.Setenv(v, tc.env[v])
		}
		got, err := otlpConfigured()
		if got != tc.want || (err == nil) != (tc.wantErr == "") || err != nil && !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%v: %v, %v; want %v, error %q", tc.env, got, err, tc.want, tc.wantErr)
		}
	}
}

// TestOTLPExport runs a server that is told by the environment where to
// send its metrics, and checks what arrives there.
func TestOTLPExport(t *testing.T) {
	var mu sync.Mutex
	var requests []*colmetricpb.ExportMetricsServiceRequest
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		req := new(colmetricpb.ExportMetricsServiceRequest)
		if err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/metrics" ||
			r.Header.Get("Content-Type") != "application/x-protobuf" || r.Header.Get("X-Token") != "secret" ||
			proto.Unmarshal(body, req) != nil {
			t.Errorf("the collector got %s %s (%s), %d bytes, error %v", r.Method, r.URL.Path, r.Header.Get("Content-Type"), len(body), err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests = append(requests, req)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer collector.Close()
	for _, v := range []string{"OTEL_SDK_DISABLED", "OTEL_METRICS_EXPORTER", "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT",
		"OTEL_EXPORTER_OTLP_PROTOCOL", "OTEL_EXPORTER_OTLP_METRICS_PROTOCOL", "OTEL_SERVICE_NAME"} {
		t.Setenv(v, "")
	}
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", collector.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "X-Token=secret")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "deployment.environment=test")
	// Nothing is sent while the test runs, and everything when the
	// server stops.
	t.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "3600000")

	cli := newAdminCLI(t, "fs-otlp")
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	adminAddr := make(chan net.Addr, 1)
	cli.Serve.AdminListen = "127.0.0.1:0"
	cli.Serve.onAdminListen = func(a net.Addr) { adminAddr <- a }
	_, wait := startServe(t, ctx, cli)
	<-adminAddr
	stop()
	if err := wait(); err != nil {
		t.Errorf("serve ended with %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 1 {
		t.Fatalf("the collector got %d requests, want 1", len(requests))
	}
	names := make(map[string]bool)
	resource := make(map[string]string)
	for _, rm := range requests[0].ResourceMetrics {
		for _, kv := range rm.Resource.Attributes {
			resource[kv.Key] = kv.Value.GetStringValue()
		}
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				names[m.Name] = true
			}
		}
	}
	for _, name := range []string{
		"nfs4s3.s3.requests", "nfs4s3.s3.request.duration", "nfs4s3.meta.commits", "nfs4s3.nfs.clients",
		"nfs4s3.write_buffer.limit", "nfs4s3.gc.runs", "nfs4s3.segments",
		// From the registry of Prometheus: the Go runtime and Litestream.
		"go_goroutines", "litestream_sync_count",
	} {
		if !names[name] {
			t.Errorf("the collector did not get %s", name)
		}
	}
	if t.Failed() {
		t.Logf("it got %v", slices.Sorted(func(yield func(string) bool) {
			for n := range names {
				if !yield(n) {
					return
				}
			}
		}))
	}
	for k, want := range map[string]string{
		"service.name": "nfs4s3", "nfs4s3.bucket": cli.Bucket, "nfs4s3.fs_id": "fs-otlp", "deployment.environment": "test",
	} {
		if resource[k] != want {
			t.Errorf("resource attribute %s = %q, want %q", k, resource[k], want)
		}
	}
	if resource["host.name"] == "" {
		t.Error("no host.name in the resource")
	}
}
