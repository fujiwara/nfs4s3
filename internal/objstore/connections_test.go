package objstore_test

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/objstore"
)

// TestMaxConnections checks that no more requests are with the server at a
// time than the limit, and that the others wait and get through.
func TestMaxConnections(t *testing.T) {
	var now, most atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := now.Add(1)
		defer now.Add(-1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		w.Header().Set("ETag", `"x"`)
		w.Header().Set("Content-Length", "0")
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
	}))
	defer server.Close()
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	for _, limit := range []int{3, 0} {
		most.Store(0)
		store, err := objstore.NewS3(t.Context(), objstore.S3Config{
			Bucket: "bucket", Region: "us-east-1", Endpoint: server.URL, UsePathStyle: true, MaxConnections: limit,
		})
		if err != nil {
			t.Fatal(err)
		}
		const requests = 24
		var wg sync.WaitGroup
		for range requests {
			wg.Go(func() {
				if _, err := store.Head(t.Context(), "key"); err != nil {
					t.Errorf("Head: %v", err)
				}
			})
		}
		wg.Wait()
		switch got := most.Load(); {
		case limit > 0 && got > int64(limit):
			t.Errorf("with a limit of %d connections, %d requests were with the server at a time", limit, got)
		case limit == 0 && got <= 3:
			t.Errorf("without a limit, only %d of %d requests were with the server at a time", got, requests)
		}
	}
}
