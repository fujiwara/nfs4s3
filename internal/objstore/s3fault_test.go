package objstore_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/objstore"
	"github.com/fujiwara/nfs4s3/internal/testutil/s3fault"
	"github.com/fujiwara/nfs4s3/internal/testutil/s3test"
)

// newFaultyS3 returns a store on a real S3 compatible server whose HTTP
// requests go through a transport that can fail them.
func newFaultyS3(t *testing.T) (*objstore.S3, *s3fault.Transport) {
	t.Helper()
	srv := s3test.Start(t)
	var faults *s3fault.Transport
	store, err := objstore.NewS3(t.Context(), objstore.S3Config{
		Bucket:       srv.Bucket,
		Region:       srv.Region,
		Endpoint:     srv.Endpoint,
		UsePathStyle: true,
		WrapTransport: func(base http.RoundTripper) http.RoundTripper {
			faults = s3fault.New(base)
			return faults
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, faults
}

// TestS3Faults checks how the store behaves when requests fail below the
// AWS SDK: what the SDK's own retries absorb, and what callers get to see.
func TestS3Faults(t *testing.T) {
	store, faults := newFaultyS3(t)
	ctx := t.Context()
	put := func(key string, data []byte, opts objstore.PutOptions) error {
		_, err := store.Put(ctx, key, bytes.NewReader(data), opts)
		return err
	}
	stored := func(key string) bool {
		t.Helper()
		_, err := store.Head(ctx, key)
		if err != nil && !errors.Is(err, objstore.ErrNotFound) {
			t.Fatal(err)
		}
		return err == nil
	}
	arm := func(op string, n int, kind s3fault.Fault) {
		faults.ResetCounts()
		faults.FailNext(op, n, kind)
	}
	small := []byte("small object")
	conditional := objstore.PutOptions{IfNoneMatch: true}

	t.Run("a plain write is retried", func(t *testing.T) {
		for name, kind := range map[string]s3fault.Fault{"conn": s3fault.ConnError, "lost": s3fault.LostReply} {
			arm(s3fault.PutObject, 1, kind)
			if err := put("plain/"+name, small, objstore.PutOptions{}); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if n := faults.Count(s3fault.PutObject); n != 2 {
				t.Errorf("%s: %d attempts, want 2", name, n)
			}
		}
	})

	// The case the handling of conditional writes exists for: the write
	// arrives, its reply does not. Sending it again would fail the
	// condition against the writer's own object.
	t.Run("a conditional write with a lost reply is not retried", func(t *testing.T) {
		arm(s3fault.PutObject, 1, s3fault.LostReply)
		err := put("cond/lost", small, conditional)
		if err == nil || errors.Is(err, objstore.ErrPreconditionFailed) || !errors.Is(err, s3fault.ErrInjected) {
			t.Errorf("Put = %v, want the connection error", err)
		}
		if n := faults.Count(s3fault.PutObject); n != 1 {
			t.Errorf("%d attempts, want 1", n)
		}
		if !stored("cond/lost") {
			t.Error("the object is not there")
		}
		// The caller, who knows what it wrote, tries again and is then
		// told that the object exists.
		if err := put("cond/lost", small, conditional); !errors.Is(err, objstore.ErrPreconditionFailed) {
			t.Errorf("second Put = %v, want ErrPreconditionFailed", err)
		}

		arm(s3fault.PutObject, 1, s3fault.ConnError)
		if err := put("cond/conn", small, conditional); !errors.Is(err, s3fault.ErrInjected) {
			t.Errorf("Put = %v, want the connection error", err)
		}
		if stored("cond/conn") {
			t.Error("a request that was not sent stored an object")
		}
	})

	t.Run("throttling is retried up to three attempts", func(t *testing.T) {
		arm(s3fault.PutObject, 2, s3fault.SlowDown)
		if err := put("slow/2", small, conditional); err != nil {
			t.Errorf("two 503s: %v", err)
		}
		if n := faults.Count(s3fault.PutObject); n != 3 {
			t.Errorf("%d attempts, want 3", n)
		}
		arm(s3fault.PutObject, 3, s3fault.SlowDown)
		if err := put("slow/3", small, conditional); err == nil || errors.Is(err, objstore.ErrPreconditionFailed) {
			t.Errorf("three 503s: %v, want an error", err)
		}
		if stored("slow/3") {
			t.Error("a request that was never sent stored an object")
		}
		arm(s3fault.GetObject, 2, s3fault.SlowDown)
		if err := put("slow/get", small, objstore.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		rc, err := store.GetRange(ctx, "slow/get", 0, 5)
		if err != nil {
			t.Fatalf("GetRange after two 503s: %v", err)
		}
		rc.Close()
	})

	// A download that breaks off must be an error for the reader, never
	// a short object.
	t.Run("a download that breaks off is an error", func(t *testing.T) {
		data := bytes.Repeat([]byte("0123456789abcdef"), 4096)
		if err := put("cut", data, objstore.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		faults.SetHook(func(r s3fault.Request) s3fault.Fault {
			if r.Op == s3fault.GetObject {
				return s3fault.TruncateBody(1000)
			}
			return s3fault.Pass
		})
		defer faults.SetHook(nil)
		rc, _, err := store.Get(ctx, "cut")
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(rc)
		rc.Close()
		if err == nil {
			t.Errorf("Get: read %d of %d bytes without an error", len(got), len(data))
		}
		rc, err = store.GetRange(ctx, "cut", 16, 5000)
		if err != nil {
			t.Fatal(err)
		}
		got, err = io.ReadAll(rc)
		rc.Close()
		if err == nil {
			t.Errorf("GetRange: read %d of 5000 bytes without an error", len(got))
		}
	})

	t.Run("multipart", func(t *testing.T) {
		// Above the uploader's multipart threshold of 16 MiB.
		big := make([]byte, 20<<20)
		_, _ = rand.Read(big)
		// A part that fails is sent again; the parts carry no
		// condition.
		arm(s3fault.UploadPart, 2, s3fault.ConnError)
		if err := put("big/part", big, conditional); err != nil {
			t.Fatalf("Put with a failing part: %v", err)
		}
		if got := mustGet(t, store, "big/part"); !bytes.Equal(got, big) {
			t.Error("content mismatch")
		}
		// A part that keeps failing fails the upload, which is then
		// aborted, so that its parts do not stay behind.
		arm(s3fault.UploadPart, 1000, s3fault.ConnError)
		if err := put("big/fail", big, conditional); !errors.Is(err, s3fault.ErrInjected) {
			t.Errorf("Put = %v, want the connection error", err)
		}
		if stored("big/fail") {
			t.Error("the failed upload stored an object")
		}
		if n := faults.Count(s3fault.AbortMultipartUpload); n != 1 {
			t.Errorf("%d aborts of the upload, want 1", n)
		}
		// The condition of a multipart upload is on its completion,
		// which is not sent again either.
		arm(s3fault.CompleteMultipartUpload, 1, s3fault.LostReply)
		err := put("big/lost", big, conditional)
		if err == nil || errors.Is(err, objstore.ErrPreconditionFailed) {
			t.Errorf("Put = %v, want the connection error", err)
		}
		if n := faults.Count(s3fault.CompleteMultipartUpload); n != 1 {
			t.Errorf("%d completions, want 1", n)
		}
		faults.SetHook(nil)
	})
}

// TestS3ResponseTimeout checks that a server that accepts a request and
// never answers does not hold the caller forever.
func TestS3ResponseTimeout(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	release := make(chan struct{})
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	store, err := objstore.NewS3(t.Context(), objstore.S3Config{
		Bucket: "b", Region: "us-east-1", Endpoint: srv.URL, UsePathStyle: true,
		ResponseTimeout: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := store.Head(context.Background(), "k")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("Head succeeded on a server that never answers")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Head did not return")
	}
	// The SDK tries again after a timeout, as after other failures.
	if n := requests.Load(); n != 3 {
		t.Errorf("%d requests, want 3", n)
	}
}
