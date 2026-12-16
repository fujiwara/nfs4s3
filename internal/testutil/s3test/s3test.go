// Package s3test provides an S3 compatible server for integration tests.
package s3test

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// Image is the container image of the server Start launches. versitygw is a
// small S3 gateway that supports the conditional writes nfs4s3 relies on.
const Image = "versity/versitygw:v1.12.0"

const serverPort = "7070"

// Server is the location and credentials of a bucket created for one test.
type Server struct {
	Endpoint  string
	Region    string
	Bucket    string
	AccessKey string
	SecretKey string
}

// Start returns a fresh bucket on an S3 compatible server.
//
// When NFS4S3_TEST_S3_ENDPOINT is set, it uses that server with the
// credentials in AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY. Otherwise it
// runs Image with docker, and skips the test when docker is not installed.
//
// It sets the AWS environment variables for the test, so the test must not
// run in parallel.
func Start(t testing.TB) Server {
	t.Helper()
	srv := Server{Region: "us-east-1"}
	if endpoint := os.Getenv("NFS4S3_TEST_S3_ENDPOINT"); endpoint != "" {
		srv.Endpoint = endpoint
		srv.AccessKey = os.Getenv("AWS_ACCESS_KEY_ID")
		srv.SecretKey = os.Getenv("AWS_SECRET_ACCESS_KEY")
	} else {
		srv.AccessKey, srv.SecretKey = "nfs4s3test", "nfs4s3testsecret"
		srv.Endpoint = startServer(t, srv.AccessKey, srv.SecretKey)
	}
	t.Setenv("AWS_ACCESS_KEY_ID", srv.AccessKey)
	t.Setenv("AWS_SECRET_ACCESS_KEY", srv.SecretKey)
	t.Setenv("AWS_REGION", srv.Region)
	// Keep the SDK away from the developer's own profile and from IMDS.
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatal(err)
	}
	srv.Bucket = "nfs4s3-test-" + hex.EncodeToString(suffix)

	ctx := t.Context()
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		t.Fatalf("load AWS config: %v", err)
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(srv.Endpoint)
		o.UsePathStyle = true
	})
	// The server may still be starting, so keep trying for a while.
	deadline := time.Now().Add(30 * time.Second)
	for {
		_, err := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &srv.Bucket})
		if err == nil {
			return srv
		}
		if time.Now().After(deadline) {
			t.Fatalf("create bucket %s: %v", srv.Bucket, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// startServer runs versitygw in a container that serves a directory inside
// the container, and returns its endpoint. The container is removed when the
// test ends.
func startServer(t testing.TB, accessKey, secretKey string) string {
	t.Helper()
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("no S3 compatible server: set NFS4S3_TEST_S3_ENDPOINT or install docker")
	}
	out, err := exec.Command(docker, "run", "--detach", "--rm",
		"--publish", "127.0.0.1::"+serverPort,
		"--env", "ROOT_ACCESS_KEY="+accessKey,
		"--env", "ROOT_SECRET_KEY="+secretKey,
		Image, "posix", "/tmp",
	).CombinedOutput()
	if err != nil {
		t.Fatalf("start %s: %v: %s", Image, err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	id := lines[len(lines)-1]
	t.Cleanup(func() {
		_ = exec.Command(docker, "rm", "--force", id).Run()
	})

	out, err = exec.Command(docker, "port", id, serverPort+"/tcp").Output()
	if err != nil {
		t.Fatalf("look up the port of container %s: %v", id, err)
	}
	addr, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return "http://" + addr
}
