package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/fujiwara/nfs4s3/objstore"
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
		if sm.Scope.Name != MeterName {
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

func TestSize(t *testing.T) {
	for text, want := range map[string]int64{
		"0": 0, "123": 123, "10b": 10, "4KiB": 4 << 10, "256MiB": 256 << 20, "1GiB": 1 << 30,
		"2g": 2 << 30, "64 M": 64 << 20, "3TB": 3 << 40, "1PiB": 1 << 50, "2p": 2 << 50,
	} {
		var s Size
		if err := s.UnmarshalText([]byte(text)); err != nil || int64(s) != want {
			t.Errorf("%q = %d, %v, want %d", text, s, err, want)
		}
	}
	for _, text := range []string{"", "MiB", "-1", "1.5G", "1XB", "9999999999999GiB"} {
		var s Size
		if err := s.UnmarshalText([]byte(text)); err == nil {
			t.Errorf("%q was accepted as %d", text, s)
		}
	}
}

func TestNewLogger(t *testing.T) {
	var buf bytes.Buffer
	// JSON is the default.
	for _, format := range []string{"", "json"} {
		buf.Reset()
		logger, err := NewLogger(&buf, "info", format)
		if err != nil {
			t.Fatal(err)
		}
		logger.Debug("hidden")
		logger.Info("hello", "bucket", "b", "n", 3)
		var rec map[string]any
		if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
			t.Fatalf("format %q: %v in %q", format, err, buf.String())
		}
		if rec["msg"] != "hello" || rec["level"] != "INFO" || rec["bucket"] != "b" || rec["n"] != float64(3) || rec["time"] == nil {
			t.Errorf("format %q: %v", format, rec)
		}
	}
	buf.Reset()
	logger, err := NewLogger(&buf, "debug", "text")
	if err != nil {
		t.Fatal(err)
	}
	logger.Debug("shown", "k", "v")
	if out := buf.String(); !strings.Contains(out, "level=DEBUG msg=shown k=v") {
		t.Errorf("text: %q", out)
	}
	buf.Reset()
	if logger, err = NewLogger(&buf, "", ""); err != nil {
		t.Fatal(err)
	}
	logger.Debug("hidden")
	logger.Warn("shown")
	if out := buf.String(); strings.Contains(out, "hidden") || !strings.Contains(out, `"level":"WARN"`) {
		t.Errorf("default level: %q", out)
	}
	if _, err := NewLogger(&buf, "loud", "json"); err == nil {
		t.Error("level loud: expected an error")
	}
	if _, err := NewLogger(&buf, "info", "xml"); err == nil {
		t.Error("format xml: expected an error")
	}
}
