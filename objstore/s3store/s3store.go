// Package s3store implements objstore.Store on an S3 general purpose bucket.
package s3store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/fujiwara/nfs4s3/objstore"
)

// Config is the location of a bucket.
type Config struct {
	Bucket string
	Region string

	// Endpoint overrides the endpoint URL. Set it for S3 compatible
	// servers.
	Endpoint string

	// UsePathStyle forces path-style addressing, which most S3 compatible
	// servers need.
	UsePathStyle bool

	// ResponseTimeout is how long the server may take to start its
	// response once a request has been sent. Without a limit, a
	// connection that went dead silently would hold a request forever.
	// Default 30 seconds.
	ResponseTimeout time.Duration

	// MaxConnections is how many connections to the server there may be
	// at a time. A request that finds them all in use waits. Zero keeps
	// the default of the SDK, 2048.
	MaxConnections int

	// IdleTimeout is how long a connection that no request uses is kept
	// for the next one. It must be shorter than the time after which
	// the server closes such a connection: a request that is sent as
	// the server closes its connection fails, and a write is not sent
	// again by the HTTP client. Default 5 seconds.
	IdleTimeout time.Duration

	// WrapTransport, if set, is given the HTTP transport of the client
	// and returns the one to use. Tests inject failures with it.
	WrapTransport func(http.RoundTripper) http.RoundTripper

	// OnAttempt, if set, is told about every HTTP request to the server:
	// every attempt of the SDK, where an Observer sees one call however
	// often the SDK had to try.
	OnAttempt func(objstore.Attempt)
}

// DefaultResponseTimeout is the default of Config.ResponseTimeout.
const DefaultResponseTimeout = 30 * time.Second

// DefaultIdleTimeout is the default of Config.IdleTimeout: AWS S3 closes a
// connection that was idle for 6 seconds.
const DefaultIdleTimeout = 5 * time.Second

// Store is an objstore.Store backed by an S3 general purpose bucket. Credentials come
// from the default AWS credential chain.
type Store struct {
	client   *s3.Client
	uploader *transfermanager.Client
	bucket   string
}

var _ objstore.Store = (*Store)(nil)

// New opens the bucket described by cfg.
func New(ctx context.Context, cfg Config) (*Store, error) {
	if cfg.Bucket == "" {
		return nil, errors.New("objstore: bucket is required")
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, func(o *awsconfig.LoadOptions) error {
		if cfg.Region != "" {
			o.Region = cfg.Region
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("objstore: load AWS config: %w", err)
	}
	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		if cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
		}
		o.UsePathStyle = cfg.UsePathStyle
		// Range reads carry no checksum to validate; do not log each one.
		o.DisableLogOutputChecksumValidationSkipped = true
		tr := awshttp.NewBuildableClient().GetTransport()
		tr.ResponseHeaderTimeout = cfg.ResponseTimeout
		if tr.ResponseHeaderTimeout <= 0 {
			tr.ResponseHeaderTimeout = DefaultResponseTimeout
		}
		tr.IdleConnTimeout = cfg.IdleTimeout
		if tr.IdleConnTimeout <= 0 {
			tr.IdleConnTimeout = DefaultIdleTimeout
		}
		if cfg.MaxConnections > 0 {
			tr.MaxConnsPerHost = cfg.MaxConnections
			tr.MaxIdleConnsPerHost = min(tr.MaxIdleConnsPerHost, cfg.MaxConnections)
		}
		var rt http.RoundTripper = tr
		if cfg.WrapTransport != nil {
			rt = cfg.WrapTransport(rt)
		}
		if cfg.OnAttempt != nil {
			rt = attemptTransport{base: rt, report: cfg.OnAttempt}
		}
		o.HTTPClient = &http.Client{Transport: conditionalTransport{rt}}
	})
	return NewFromClient(client, cfg.Bucket), nil
}

// attemptTransport reports the requests it sends.
type attemptTransport struct {
	base   http.RoundTripper
	report func(objstore.Attempt)
}

func (t attemptTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()
	resp, err := t.base.RoundTrip(req)
	a := objstore.Attempt{
		Operation: awsmiddleware.GetOperationName(req.Context()),
		Number:    attemptNumber(req.Header.Get("Amz-Sdk-Request")),
		Err:       err,
		Duration:  time.Since(start),
	}
	if resp != nil {
		a.Status = resp.StatusCode
	}
	t.report(a)
	return resp, err
}

// attemptNumber reads the Amz-Sdk-Request header, "attempt=2; max=3".
func attemptNumber(header string) int {
	for field := range strings.SplitSeq(header, ";") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(field), "attempt="); ok {
			n, _ := strconv.Atoi(v)
			return n
		}
	}
	return 0
}

// conditionalTransport keeps the SDK from sending a conditional write again
// after a failure that leaves open whether the first attempt was carried out.
//
// The SDK retries a request whose connection failed. If the server had
// already carried out a write with If-None-Match or If-Match, the second
// attempt fails its condition, and the caller is told that someone else
// wrote the object when it was its own write. Without the retry the caller
// gets the connection error, and knows that it does not know.
//
// Responses of the server, such as 503, are still retried: they say that
// the write was not carried out.
type conditionalTransport struct {
	base http.RoundTripper
}

func (t conditionalTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil && (req.Header.Get("If-None-Match") != "" || req.Header.Get("If-Match") != "") &&
		req.Method != http.MethodGet && req.Method != http.MethodHead {
		return nil, &ambiguousWriteError{err}
	}
	return resp, err
}

// ambiguousWriteError is the failure of a conditional write that may have
// been carried out.
type ambiguousWriteError struct {
	err error
}

func (e *ambiguousWriteError) Error() string {
	return "conditional write may or may not have been applied: " + e.err.Error()
}

func (e *ambiguousWriteError) Unwrap() error { return e.err }

// RetryableError tells the retryer of the SDK not to try again.
func (e *ambiguousWriteError) RetryableError() bool { return false }

// NewFromClient wraps an existing client. The client keeps its own HTTP
// transport, without the timeout and the handling of conditional writes
// that New sets up.
func NewFromClient(client *s3.Client, bucket string) *Store {
	return &Store{client: client, uploader: transfermanager.New(client), bucket: bucket}
}

// Put uploads the body. Bodies above the uploader's multipart threshold
// (16 MiB) are sent as a multipart upload, and the condition then applies
// when the upload is completed.
//
// A server may reject a conditional single-request upload before it has read
// the whole body and close the connection. For a body of several megabytes
// the client can then see a connection error instead of the 412, so callers
// that depend on objstore.ErrPreconditionFailed should keep such bodies small.
func (s *Store) Put(ctx context.Context, key string, body io.Reader, opts objstore.PutOptions) (string, error) {
	if err := opts.Validate(); err != nil {
		return "", err
	}
	in := &transfermanager.UploadObjectInput{Bucket: &s.bucket, Key: &key, Body: body}
	if opts.IfNoneMatch {
		in.IfNoneMatch = aws.String("*")
	}
	if opts.IfMatch != "" {
		in.IfMatch = aws.String(opts.IfMatch)
	}
	out, err := s.uploader.UploadObject(ctx, in)
	if err != nil {
		return "", fmt.Errorf("put %s: %w", key, s3Error(err))
	}
	return aws.ToString(out.ETag), nil
}

func (s *Store) Get(ctx context.Context, key string) (io.ReadCloser, objstore.ObjectInfo, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		return nil, objstore.ObjectInfo{}, fmt.Errorf("get %s: %w", key, s3Error(err))
	}
	info := objstore.ObjectInfo{
		Key:          key,
		Size:         aws.ToInt64(out.ContentLength),
		ETag:         aws.ToString(out.ETag),
		LastModified: aws.ToTime(out.LastModified),
	}
	return out.Body, info, nil
}

func (s *Store) GetRange(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	if offset < 0 || length <= 0 {
		return nil, fmt.Errorf("objstore: invalid range offset=%d length=%d", offset, length)
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: &s.bucket,
		Key:    &key,
		Range:  aws.String(fmt.Sprintf("bytes=%d-%d", offset, offset+length-1)),
	})
	if err != nil {
		return nil, fmt.Errorf("get %s [%d,+%d): %w", key, offset, length, s3Error(err))
	}
	return out.Body, nil
}

func (s *Store) Head(ctx context.Context, key string) (objstore.ObjectInfo, error) {
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		return objstore.ObjectInfo{}, fmt.Errorf("head %s: %w", key, s3Error(err))
	}
	return objstore.ObjectInfo{
		Key:          key,
		Size:         aws.ToInt64(out.ContentLength),
		ETag:         aws.ToString(out.ETag),
		LastModified: aws.ToTime(out.LastModified),
	}, nil
}

// Copy is one CopyObject: for objects up to 5 GB, which is far above what
// a segment is.
func (s *Store) Copy(ctx context.Context, src, dst string) error {
	// The source is a path in a header, and must be escaped as one.
	source := url.PathEscape(s.bucket) + "/" + strings.ReplaceAll(url.PathEscape(src), "%2F", "/")
	if _, err := s.client.CopyObject(ctx, &s3.CopyObjectInput{Bucket: &s.bucket, Key: &dst, CopySource: &source}); err != nil {
		return fmt.Errorf("copy %s to %s: %w", src, dst, s3Error(err))
	}
	return nil
}

func (s *Store) Delete(ctx context.Context, key string) error {
	if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.bucket, Key: &key}); err != nil {
		return fmt.Errorf("delete %s: %w", key, s3Error(err))
	}
	return nil
}

func (s *Store) List(ctx context.Context, prefix string) iter.Seq2[objstore.ObjectInfo, error] {
	return func(yield func(objstore.ObjectInfo, error) bool) {
		p := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: &s.bucket, Prefix: &prefix})
		for p.HasMorePages() {
			page, err := p.NextPage(ctx)
			if err != nil {
				yield(objstore.ObjectInfo{}, fmt.Errorf("list %s: %w", prefix, s3Error(err)))
				return
			}
			for _, obj := range page.Contents {
				info := objstore.ObjectInfo{
					Key:          aws.ToString(obj.Key),
					Size:         aws.ToInt64(obj.Size),
					ETag:         aws.ToString(obj.ETag),
					LastModified: aws.ToTime(obj.LastModified),
				}
				if !yield(info, nil) {
					return
				}
			}
		}
	}
}

// s3Error maps the HTTP status of an S3 error to the errors of this package.
func s3Error(err error) error {
	var re *smithyhttp.ResponseError
	if !errors.As(err, &re) {
		return err
	}
	switch re.HTTPStatusCode() {
	case http.StatusNotFound:
		return fmt.Errorf("%w: %w", objstore.ErrNotFound, err)
	case http.StatusPreconditionFailed:
		return fmt.Errorf("%w: %w", objstore.ErrPreconditionFailed, err)
	}
	return err
}
