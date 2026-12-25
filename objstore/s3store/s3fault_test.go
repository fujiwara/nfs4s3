package s3store_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/testutil/s3test"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/objstore/s3store"
	"github.com/fujiwara/s3fault"
)

// newFaultyS3 returns a store on a real S3 compatible server whose HTTP
// requests go through a transport that can fail them.
func newFaultyS3(t *testing.T) (*s3store.Store, *s3fault.Transport) {
	t.Helper()
	srv := s3test.Start(t)
	var faults *s3fault.Transport
	store, err := s3store.New(t.Context(), s3store.Config{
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
	// What the transport saw explains most failures.
	t.Cleanup(func() {
		if t.Failed() {
			for _, r := range faults.Requests() {
				t.Log(r)
			}
		}
	})
	return store, faults
}

// attempts returns the attempt numbers of the requests of an operation,
// and whether they all belong to one call of the SDK.
func attempts(faults *s3fault.Transport, op string) (numbers []int, oneCall bool) {
	oneCall = true
	var id string
	for _, r := range faults.Requests() {
		if r.Request.Op != op {
			continue
		}
		numbers = append(numbers, r.Request.Attempt)
		if id != "" && r.Request.InvocationID != id {
			oneCall = false
		}
		id = r.Request.InvocationID
	}
	return numbers, oneCall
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
		// The three requests are the attempts of one call, not three
		// calls.
		if got, oneCall := attempts(faults, s3fault.PutObject); !slices.Equal(got, []int{1, 2, 3}) || !oneCall {
			t.Errorf("attempts %v (of one call: %v), want 1 2 3 of one call", got, oneCall)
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

	// A caller that gives up must get its call back, whatever S3 does.
	t.Run("a call ends when its caller gives up", func(t *testing.T) {
		if err := put("hang/get", small, objstore.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		for name, call := range map[string]func(ctx context.Context) error{
			s3fault.HeadObject: func(ctx context.Context) error { _, err := store.Head(ctx, "hang/get"); return err },
			s3fault.GetObject: func(ctx context.Context) error {
				rc, _, err := store.Get(ctx, "hang/get")
				if err == nil {
					rc.Close()
				}
				return err
			},
			s3fault.PutObject: func(ctx context.Context) error {
				_, err := store.Put(ctx, "hang/put", bytes.NewReader(small), objstore.PutOptions{})
				return err
			},
			s3fault.DeleteObject: func(ctx context.Context) error { return store.Delete(ctx, "hang/none") },
			s3fault.ListObjectsV2: func(ctx context.Context) error {
				for _, err := range store.List(ctx, "hang/") {
					if err != nil {
						return err
					}
				}
				return nil
			},
		} {
			arm(name, 1000, s3fault.Hang)
			ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
			start := time.Now()
			err := call(ctx)
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s: %v, want the deadline", name, err)
			}
			if d := time.Since(start); d > time.Minute {
				t.Errorf("%s: returned after %s", name, d)
			}
			// The SDK does not try again for a caller that left.
			if n := faults.Count(name); n != 1 {
				t.Errorf("%s: %d attempts, want 1", name, n)
			}
		}
		faults.SetHook(nil)
		if stored("hang/put") {
			t.Error("a request that was not sent stored an object")
		}
	})

	// The timeout of a call that succeeded: S3 did what was asked, and
	// the caller gave up waiting for the answer. For a conditional
	// write that is the same uncertainty as a lost reply.
	t.Run("a conditional write that times out may have happened", func(t *testing.T) {
		for name, kind := range map[string]s3fault.Fault{"hang": s3fault.HangReply, "delay": s3fault.DelayReply(4 * time.Second)} {
			key := "cond/timeout-" + name
			arm(s3fault.PutObject, 1, kind)
			// Long enough for S3 to store the object on a slow machine.
			ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			_, err := store.Put(ctx, key, bytes.NewReader(small), conditional)
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, objstore.ErrPreconditionFailed) {
				t.Errorf("%s: Put = %v, want the deadline", name, err)
			}
			if n := faults.Count(s3fault.PutObject); n != 1 {
				t.Errorf("%s: %d attempts, want 1", name, n)
			}
			if !stored(key) {
				t.Errorf("%s: the object is not there", name)
			}
			if err := put(key, small, conditional); !errors.Is(err, objstore.ErrPreconditionFailed) {
				t.Errorf("%s: second Put = %v, want ErrPreconditionFailed", name, err)
			}
		}
	})

	// An upload that breaks off in the middle must not leave a short
	// object, and is sent again where that is safe.
	t.Run("an upload that breaks off", func(t *testing.T) {
		data := bytes.Repeat([]byte("0123456789abcdef"), 4096)
		arm(s3fault.PutObject, 1, s3fault.TruncateRequestBody(1000))
		if err := put("upload/plain", data, objstore.PutOptions{}); err != nil {
			t.Fatalf("plain Put: %v", err)
		}
		if n := faults.Count(s3fault.PutObject); n != 2 {
			t.Errorf("plain: %d attempts, want 2", n)
		}
		if got := mustGet(t, store, "upload/plain"); !bytes.Equal(got, data) {
			t.Errorf("plain: %d bytes stored, want %d", len(got), len(data))
		}

		arm(s3fault.PutObject, 1, s3fault.TruncateRequestBody(1000))
		err := put("upload/cond", data, conditional)
		if !errors.Is(err, s3fault.ErrInjected) || errors.Is(err, objstore.ErrPreconditionFailed) {
			t.Errorf("conditional Put = %v, want the connection error", err)
		}
		if n := faults.Count(s3fault.PutObject); n != 1 {
			t.Errorf("conditional: %d attempts, want 1", n)
		}
		if stored("upload/cond") {
			t.Error("half an upload stored an object")
		}
		// The caller tries again and gets through.
		if err := put("upload/cond", data, conditional); err != nil {
			t.Errorf("second conditional Put: %v", err)
		}
		if got := mustGet(t, store, "upload/cond"); !bytes.Equal(got, data) {
			t.Errorf("conditional: %d bytes stored, want %d", len(got), len(data))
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

		// A part whose upload breaks off in the middle is sent again
		// whole.
		arm(s3fault.UploadPart, 1, s3fault.TruncateRequestBody(1<<20))
		if err := put("big/cut", big, conditional); err != nil {
			t.Fatalf("Put with a part that breaks off: %v", err)
		}
		if got := mustGet(t, store, "big/cut"); !bytes.Equal(got, big) {
			t.Error("content mismatch after a part broke off")
		}

		// S3 can answer a completion with 200 OK and an error in the
		// body. Taking the status for success would lose the object.
		arm(s3fault.CompleteMultipartUpload, 1000, s3fault.Status(http.StatusOK, "InternalError", "We encountered an internal error. Please try again."))
		err = put("big/200", big, conditional)
		if err == nil {
			t.Error("Put succeeded though every completion answered with an error in a 200")
		}
		if errors.Is(err, objstore.ErrPreconditionFailed) || errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("Put = %v", err)
		}
		// The SDK reads it as the error it is and tries again: unlike a
		// lost reply, it says that the completion did not happen.
		if n := faults.Count(s3fault.CompleteMultipartUpload); n != 3 {
			t.Errorf("%d completions, want 3", n)
		}
		faults.SetHook(nil)
		if stored("big/200") {
			t.Error("a completion that was never sent stored an object")
		}
		// Once is absorbed by the second attempt.
		arm(s3fault.CompleteMultipartUpload, 1, s3fault.Status(http.StatusOK, "InternalError", "We encountered an internal error. Please try again."))
		err = put("big/200-once", big, conditional)
		if err != nil || faults.Count(s3fault.CompleteMultipartUpload) != 2 {
			t.Errorf("Put = %v after %d completions, want success after 2", err, faults.Count(s3fault.CompleteMultipartUpload))
		}
		if got := mustGet(t, store, "big/200-once"); !bytes.Equal(got, big) {
			t.Error("content mismatch after an error in a 200")
		}
		faults.SetHook(nil)
	})
}

// TestS3ResponseTimeout checks that a server that accepts a request and
// never answers does not hold the caller forever.
// TestS3Attempts checks that every HTTP request is reported: the attempts of
// the SDK that a caller of the store does not see.
func TestS3Attempts(t *testing.T) {
	srv := s3test.Start(t)
	var faults *s3fault.Transport
	var mu sync.Mutex
	var got []objstore.Attempt
	store, err := s3store.New(t.Context(), s3store.Config{
		Bucket:       srv.Bucket,
		Region:       srv.Region,
		Endpoint:     srv.Endpoint,
		UsePathStyle: true,
		WrapTransport: func(base http.RoundTripper) http.RoundTripper {
			faults = s3fault.New(base)
			return faults
		},
		OnAttempt: func(a objstore.Attempt) {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, a)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	type attempt struct {
		op     string
		number int
		status int
		failed bool
	}
	check := func(name string, want ...attempt) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		var have []attempt
		for _, a := range got {
			if a.Duration <= 0 {
				t.Errorf("%s: an attempt took %s", name, a.Duration)
			}
			have = append(have, attempt{a.Operation, a.Number, a.Status, a.Err != nil})
		}
		if !slices.Equal(have, want) {
			t.Errorf("%s: attempts %+v, want %+v", name, have, want)
		}
		got = nil
	}

	// Throttled twice: the caller sees one put that worked.
	faults.FailNext(s3fault.PutObject, 2, s3fault.SlowDown)
	if _, err := store.Put(ctx, "key", bytes.NewReader([]byte("data")), objstore.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	check("throttled", attempt{"PutObject", 1, 503, false}, attempt{"PutObject", 2, 503, false}, attempt{"PutObject", 3, 200, false})

	// A connection that fails has no status.
	faults.FailNext(s3fault.GetObject, 1, s3fault.ConnError)
	rc, _, err := store.Get(ctx, "key")
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	check("connection error", attempt{"GetObject", 1, 0, true}, attempt{"GetObject", 2, 200, false})

	// An answer that is no failure of S3 is one attempt.
	faults.SetHook(nil)
	if _, err := store.Head(ctx, "missing"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("head of a missing key: %v", err)
	}
	check("not found", attempt{"HeadObject", 1, 404, false})
}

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
	store, err := s3store.New(t.Context(), s3store.Config{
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
