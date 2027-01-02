package s3store_test

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/objstore/s3store"
)

// TestIdleConnectionIsClosed checks that the client gives up a connection
// that no request has used for the idle timeout, so that it does not send a
// request on one that the server is about to close.
func TestIdleConnectionIsClosed(t *testing.T) {
	opened, closed := make(chan struct{}, 16), make(chan struct{}, 16)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"x"`)
		w.Header().Set("Content-Length", "0")
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			opened <- struct{}{}
		case http.StateClosed:
			closed <- struct{}{}
		}
	}
	server.Start()
	defer server.Close()
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	store, err := s3store.New(t.Context(), s3store.Config{
		Bucket: "bucket", Region: "us-east-1", Endpoint: server.URL, UsePathStyle: true, IdleTimeout: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := store.Head(t.Context(), "key"); err != nil {
			t.Fatal(err)
		}
		select {
		case <-closed:
		case <-time.After(30 * time.Second):
			t.Fatal("the client kept a connection that no request used")
		}
	}
	if got := len(opened); got != 2 {
		t.Errorf("%d connections for two requests with a pause between them, want 2", got)
	}
}

// TestDefaultIdleTimeout checks that a client that is told nothing keeps an
// idle connection for less time than AWS S3 does.
func TestDefaultIdleTimeout(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	var got time.Duration
	_, err := s3store.New(t.Context(), s3store.Config{
		Bucket: "bucket", Region: "us-east-1",
		WrapTransport: func(rt http.RoundTripper) http.RoundTripper {
			got = rt.(*http.Transport).IdleConnTimeout
			return rt
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != s3store.DefaultIdleTimeout || got >= 6*time.Second {
		t.Errorf("an idle connection is kept for %v, want %v, which is less than the 6s of AWS S3", got, s3store.DefaultIdleTimeout)
	}
}
