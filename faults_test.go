package nfs4s3

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/fujiwara/s3fault"

	"github.com/fujiwara/nfs4s3/internal/segment"
	"github.com/fujiwara/nfs4s3/internal/testutil/s3test"
	"github.com/fujiwara/nfs4s3/internal/vfs"
)

// TestCommandsOnFailingS3 runs the commands as a user does, with nothing
// replaced inside them, against an S3 that fails: their requests go through
// a proxy that injects the failures. It checks what the commands as a whole
// make of them: that they end, that they say so when they could not do
// their work, and that they leave a file system that is whole.
func TestCommandsOnFailingS3(t *testing.T) {
	s3 := s3test.Start(t)
	target, err := url.Parse(s3.Endpoint)
	if err != nil {
		t.Fatal(err)
	}
	faults := s3fault.New(nil)
	proxy := httptest.NewServer(faults.Handler(target))
	defer proxy.Close()
	t.Cleanup(func() {
		if t.Failed() {
			records := faults.Requests()
			for _, r := range records[max(0, len(records)-40):] {
				t.Log(r)
			}
		}
	})
	logger := slog.New(slog.DiscardHandler)
	newCLI := func() CLI {
		cli := CLI{Bucket: s3.Bucket, FSID: "fs-faults", Region: s3.Region, Endpoint: proxy.URL, PathStyle: true, Dir: t.TempDir()}
		cli.Init.RootMode = "0755"
		cli.Serve.HealthStall = 30 * time.Second
		cli.Serve.RepackThreshold = 0.5
		cli.GC.RepackThreshold = 0.5
		return cli
	}
	outage := func(r s3fault.Request) s3fault.Fault { return s3fault.ConnError }
	// within fails the test when a command does not end.
	within := func(what string, d time.Duration, fn func() error) error {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- fn() }()
		select {
		case err := <-done:
			return err
		case <-time.After(d):
			t.Fatalf("%s did not end within %s", what, d)
			return nil
		}
	}
	fsck := func() (string, error) {
		t.Helper()
		cli := newCLI()
		var out strings.Builder
		cli.Fsck.out = &out
		cli.Fsck.VerifyData = true
		err := within("fsck", time.Minute, func() error { return cli.fsck(t.Context(), logger) })
		return out.String(), err
	}

	// Nothing can be created while S3 is away, and nothing is left
	// behind that would be in the way afterwards.
	faults.SetHook(outage)
	if err := within("init", time.Minute, func() error { c := newCLI(); return c.init(t.Context(), logger) }); err == nil {
		t.Fatal("init succeeded without S3")
	}
	if n := len(faults.Requests()); n == 0 {
		t.Fatal("the requests of the command do not pass the proxy")
	}
	faults.SetHook(nil)
	if _, err := fsck(); !errors.Is(err, vfs.ErrNotFormatted) {
		t.Errorf("fsck after a failed init: %v, want ErrNotFormatted", err)
	}

	// The replies to the conditional writes of init are lost, once each
	// time: S3 has what was written, and init does not know. Whatever
	// init says then, doing it again ends with a file system, and with
	// one that is whole.
	lost := make(map[string]bool)
	faults.SetHook(func(r s3fault.Request) s3fault.Fault {
		if r.Op == s3fault.PutObject && r.Conditional && !lost[r.Key] {
			lost[r.Key] = true
			return s3fault.LostReply
		}
		return s3fault.Pass
	})
	created := false
	for try := 1; try <= 5 && !created; try++ {
		err := within("init", time.Minute, func() error { c := newCLI(); return c.init(t.Context(), logger) })
		t.Logf("init with lost replies, try %d: %v", try, err)
		created = err == nil || errors.Is(err, vfs.ErrExist)
	}
	if !created {
		t.Fatal("init did not get through")
	}
	if len(lost) == 0 {
		t.Error("init made no conditional write, so the test tested nothing")
	}
	faults.SetHook(nil)
	if out, err := fsck(); err != nil || !strings.Contains(out, "1 directories") || !strings.Contains(out, "0 problems") {
		t.Errorf("fsck after init: %v\n%s", err, out)
	}

	// A download that breaks off must fail the check. A check that read
	// half the metadata and found nothing wrong with it would be worse
	// than none.
	faults.SetHook(func(r s3fault.Request) s3fault.Fault {
		if r.Op == s3fault.GetObject && strings.Contains(r.Key, "/meta/") && !strings.HasSuffix(r.Key, "/writer") {
			return s3fault.TruncateBody(64)
		}
		return s3fault.Pass
	})
	faults.ResetCounts()
	if out, err := fsck(); err == nil {
		t.Errorf("fsck succeeded on metadata that was cut short:\n%s", out)
	}
	if faults.Count(s3fault.GetObject) == 0 {
		t.Error("fsck downloaded nothing, so the test tested nothing")
	}
	faults.SetHook(nil)

	// A server that loses S3 while it runs keeps running, says that it
	// could not collect garbage, and stops when asked to.
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	cli := newCLI()
	adminAddr := make(chan net.Addr, 1)
	cli.Serve.AdminListen = "127.0.0.1:0"
	cli.Serve.onAdminListen = func(a net.Addr) { adminAddr <- a }
	_, wait := startServe(t, ctx, cli)
	base := "http://" + (<-adminAddr).String()
	request := func(method, path string) (int, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, method, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	if code, body := request(http.MethodPost, "/gc"); code != http.StatusOK {
		t.Errorf("POST /gc: %d %q", code, body)
	}
	faults.SetHook(outage)
	if code, body := request(http.MethodPost, "/gc"); code != http.StatusInternalServerError {
		t.Errorf("POST /gc without S3: %d %q, want 500", code, body)
	}
	// Nothing waits to be persisted, so the server is as healthy as it
	// can be.
	if code, body := request(http.MethodGet, "/healthz"); code != http.StatusOK {
		t.Errorf("/healthz without S3 and with nothing to persist: %d %q", code, body)
	}
	stop()
	if err := within("the server's shutdown without S3", time.Minute, wait); err != nil {
		t.Logf("the server ended with: %v", err)
	}
	faults.SetHook(nil)

	// An object that nothing knows, as a crash leaves it. The garbage
	// collection that cannot delete it says so, and the next one does
	// the work.
	direct := newCLI()
	objs, err := direct.openObjects(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	w, err := segment.NewWriter(direct.FSID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Append(2, 0, []byte("never committed")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Upload(t.Context(), objs); err != nil {
		t.Fatal(err)
	}
	gc := func() (string, error) {
		t.Helper()
		cli := newCLI()
		var out strings.Builder
		cli.GC.out = &out
		err := within("gc", time.Minute, func() error { return cli.gc(t.Context(), logger) })
		return out.String(), err
	}
	faults.SetHook(func(r s3fault.Request) s3fault.Fault {
		if r.Op == s3fault.DeleteObject || r.Op == s3fault.DeleteObjects {
			return s3fault.InternalError
		}
		return s3fault.Pass
	})
	if out, err := gc(); err == nil {
		t.Errorf("gc succeeded though nothing could be deleted:\n%s", out)
	}
	faults.SetHook(nil)
	if out, err := fsck(); err != nil || !strings.Contains(out, "1 objects with") {
		t.Errorf("fsck after the failed gc: %v\n%s", err, out)
	}
	if out, err := gc(); err != nil || !strings.Contains(out, "1 stray objects") {
		t.Errorf("gc: %v\n%s", err, out)
	}
	if out, err := fsck(); err != nil || !strings.Contains(out, "0 objects with") || !strings.Contains(out, "0 problems") {
		t.Errorf("fsck at the end: %v\n%s", err, out)
	}
}
