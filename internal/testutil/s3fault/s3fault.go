// Package s3fault injects failures into the HTTP requests of an S3 client.
//
// It sits below the AWS SDK, as the transport of its HTTP client, so the
// SDK's own retries, its multipart uploads and its error handling run as
// they do against a failing S3. The requests that are let through go to a
// real server.
package s3fault

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

// Kind is what happens to a request.
type Kind int

const (
	// Pass sends the request.
	Pass Kind = iota
	// ConnError fails the request before it is sent, as a connection
	// that cannot be made does.
	ConnError
	// LostReply sends the request, lets the server act on it, and fails
	// it then, as a connection that breaks before the response arrives
	// does.
	LostReply
	// SlowDown answers 503 SlowDown without sending the request, as S3
	// does when it throttles.
	SlowDown
)

// The operations a request can be, named as in the S3 API.
const (
	PutObject               = "PutObject"
	GetObject               = "GetObject"
	HeadObject              = "HeadObject"
	DeleteObject            = "DeleteObject"
	ListObjects             = "ListObjects"
	CreateMultipartUpload   = "CreateMultipartUpload"
	UploadPart              = "UploadPart"
	CompleteMultipartUpload = "CompleteMultipartUpload"
	AbortMultipartUpload    = "AbortMultipartUpload"
)

// Request describes a request to S3.
type Request struct {
	// Op is the operation, or the HTTP method when it is none of those
	// this package knows.
	Op string
	// Key is the object key, empty for requests on the bucket.
	Key string
	// Conditional says whether the request carries If-None-Match or
	// If-Match.
	Conditional bool
}

// ErrInjected is the error of the requests that ConnError and LostReply
// fail.
var ErrInjected = errors.New("s3fault: injected connection failure")

// Transport is an http.RoundTripper that fails requests as its hook says.
// It expects path-style requests: /bucket/key.
type Transport struct {
	base http.RoundTripper

	mu     sync.Mutex
	hook   func(Request) Kind
	counts map[string]int
}

// New wraps a transport.
func New(base http.RoundTripper) *Transport {
	return &Transport{base: base, counts: make(map[string]int)}
}

// SetHook installs the function that decides what happens to each request.
// It is called once per HTTP request, so once per attempt of the SDK. Nil
// lets every request pass.
func (t *Transport) SetHook(hook func(Request) Kind) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.hook = hook
}

// FailNext makes the next n requests of an operation meet a fault, and lets
// all others pass.
func (t *Transport) FailNext(op string, n int, kind Kind) {
	t.SetHook(func(r Request) Kind {
		// The hook runs under the lock of the transport.
		if r.Op != op || n == 0 {
			return Pass
		}
		n--
		return kind
	})
}

// Count returns how many HTTP requests of an operation were seen, whether
// they were sent or not.
func (t *Transport) Count(op string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.counts[op]
}

// ResetCounts sets all counts to zero.
func (t *Transport) ResetCounts() {
	t.mu.Lock()
	defer t.mu.Unlock()
	clear(t.counts)
}

func classify(req *http.Request) Request {
	q := req.URL.Query()
	r := Request{
		Op:          req.Method,
		Conditional: req.Header.Get("If-None-Match") != "" || req.Header.Get("If-Match") != "",
	}
	if _, key, ok := strings.Cut(strings.TrimPrefix(req.URL.Path, "/"), "/"); ok {
		r.Key = key
	}
	switch {
	case req.Method == http.MethodPut && q.Has("partNumber"):
		r.Op = UploadPart
	case req.Method == http.MethodPut && r.Key != "":
		r.Op = PutObject
	case req.Method == http.MethodPost && q.Has("uploads"):
		r.Op = CreateMultipartUpload
	case req.Method == http.MethodPost && q.Has("uploadId"):
		r.Op = CompleteMultipartUpload
	case req.Method == http.MethodDelete && q.Has("uploadId"):
		r.Op = AbortMultipartUpload
	case req.Method == http.MethodDelete && r.Key != "":
		r.Op = DeleteObject
	case req.Method == http.MethodHead && r.Key != "":
		r.Op = HeadObject
	case req.Method == http.MethodGet && r.Key != "":
		r.Op = GetObject
	case req.Method == http.MethodGet:
		r.Op = ListObjects
	}
	return r
}

const slowDownBody = `<?xml version="1.0" encoding="UTF-8"?>
<Error><Code>SlowDown</Code><Message>Please reduce your request rate.</Message><RequestId>s3fault</RequestId></Error>`

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := classify(req)
	t.mu.Lock()
	t.counts[r.Op]++
	kind := Pass
	if t.hook != nil {
		kind = t.hook(r)
	}
	t.mu.Unlock()

	switch kind {
	case ConnError:
		closeBody(req)
		return nil, fmt.Errorf("%w: %s %s was not sent", ErrInjected, r.Op, r.Key)
	case SlowDown:
		closeBody(req)
		return &http.Response{
			Status:        "503 Service Unavailable",
			StatusCode:    http.StatusServiceUnavailable,
			Proto:         req.Proto,
			ProtoMajor:    req.ProtoMajor,
			ProtoMinor:    req.ProtoMinor,
			Header:        http.Header{"Content-Type": {"application/xml"}},
			Body:          io.NopCloser(strings.NewReader(slowDownBody)),
			ContentLength: int64(len(slowDownBody)),
			Request:       req,
		}, nil
	case LostReply:
		resp, err := t.base.RoundTrip(req)
		if err != nil {
			return nil, err
		}
		// The server has answered, so it has done what was asked.
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return nil, fmt.Errorf("%w: the reply to %s %s was lost", ErrInjected, r.Op, r.Key)
	}
	return t.base.RoundTrip(req)
}

func closeBody(req *http.Request) {
	if req.Body != nil {
		req.Body.Close()
	}
}
