package handshake_test

import (
	"io"
	"net"
	"strings"
	"testing"

	"github.com/fujiwara/nfs4s3/examples/mount-helper/handshake"
	"github.com/fujiwara/nfs4s3/vfs"
)

func TestExport(t *testing.T) {
	id := func(n uint32) *uint32 { return &n }
	for _, tc := range []struct {
		name  string
		hello handshake.Hello
		want  string // of the error; empty: taken
	}{
		{"nothing asked", handshake.Hello{Version: 1}, ""},
		{"a user", handshake.Hello{Version: 1, UID: id(1), GID: id(2), Groups: []uint32{3}}, ""},
		{"a uid alone", handshake.Hello{Version: 1, UID: id(1)}, "go together"},
		{"a gid alone", handshake.Hello{Version: 1, GID: id(1)}, "go together"},
		{"groups alone", handshake.Hello{Version: 1, Groups: []uint32{3}}, "groups without"},
		{"async", handshake.Hello{Version: 1, Async: "namespace"}, ""},
		{"an unknown async", handshake.Hello{Version: 1, Async: "some"}, "async="},
		{"another version", handshake.Hello{Version: 2}, "version 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.hello.Export()
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Export: %v, want an error with %q", err, tc.want)
			}
		})
	}
	x, err := handshake.Hello{Version: 1, UID: id(0), GID: id(0), ReadOnly: true, Async: "none"}.Export()
	if err != nil {
		t.Fatal(err)
	}
	// The user 0 is one that was asked for, and waiting is not the
	// same as not saying.
	if x.Cred == nil || x.Cred.UID != 0 || !x.ReadOnly || x.Async != vfs.AsyncNone {
		t.Errorf("Export = %+v (credentials %+v)", x, x.Cred)
	}
}

// TestAcceptReadsNoFurther: the server reads the hello and not a byte of
// what follows it, which is for the NFS server.
func TestAcceptReadsNoFurther(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	go func() {
		// Without waiting for the answer, as no helper does.
		_, _ = io.WriteString(client, `{"version":1,"read_only":true}`+"\nNFS")
	}()
	answered := make(chan string, 1)
	go func() {
		b := make([]byte, 3)
		_, _ = io.ReadFull(client, b)
		answered <- string(b)
	}()
	h, x, err := handshake.Accept(server, nil)
	if err != nil || !h.ReadOnly || !x.ReadOnly {
		t.Fatalf("Accept = %+v, %+v, %v", h, x, err)
	}
	if got := <-answered; got != "ok\n" {
		t.Errorf("the answer is %q", got)
	}
	rest := make([]byte, 3)
	if _, err := io.ReadFull(server, rest); err != nil || string(rest) != "NFS" {
		t.Errorf("after the hello the connection has %q, %v, want what was sent after it", rest, err)
	}
}

// TestAcceptRefuses: a hello that is not understood, or too long, is
// answered with why and an error.
func TestAcceptRefuses(t *testing.T) {
	for name, sent := range map[string]string{
		"not JSON":         "GET / HTTP/1.1\n",
		"an unknown field": `{"version":1,"root":"/etc"}` + "\n",
		"too long":         strings.Repeat("x", handshake.MaxLength+1),
	} {
		t.Run(name, func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			go func() { _, _ = io.WriteString(client, sent) }()
			answered := make(chan string, 1)
			go func() {
				b := make([]byte, len("error: "))
				_, _ = io.ReadFull(client, b)
				answered <- string(b)
				_, _ = io.Copy(io.Discard, client)
			}()
			if _, x, err := handshake.Accept(server, nil); err == nil {
				t.Fatalf("Accept took it: %+v", x)
			}
			server.Close()
			if name != "too long" {
				if got := <-answered; got != "error: " {
					t.Errorf("the answer begins with %q", got)
				}
			}
		})
	}
}
