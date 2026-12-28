// Package handshake is what the mount helper and the server of this example
// say to each other on a TLS connection before NFS: the helper says what
// the mount asked for, and the server says whether it takes that.
//
// The helper sends one line of JSON, a Hello. The server answers with one
// line: "ok", or "error: " and why not, after which it closes the
// connection. Then the connection carries NFS.
//
// What the helper says is not checked: the server believes it, as an NFS
// server believes the user IDs of AUTH_SYS. See the README.
package handshake

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/fujiwara/nfs4s3/nfs4"
	"github.com/fujiwara/nfs4s3/vfs"
)

// Version is the version of the Hello that this package speaks.
const Version = 1

// MaxLength is the longest line that either side reads.
const MaxLength = 4096

// Hello is what a mount asks of the server.
type Hello struct {
	Version int `json:"version"`
	// UID and GID, if set, are who every request of the mount acts as,
	// whatever the users of the client are. Without them a request acts
	// as the user that the client says it is from.
	UID *uint32 `json:"uid,omitempty"`
	GID *uint32 `json:"gid,omitempty"`
	// Groups are the other groups of that user.
	Groups []uint32 `json:"groups,omitempty"`
	// ReadOnly asks the server to refuse every change.
	ReadOnly bool `json:"read_only,omitempty"`
	// Async says which changes are answered before they are in S3:
	// "none", "namespace" or "all". Empty is what the server was
	// started with.
	Async string `json:"async,omitempty"`
}

// Export returns what a connection with this hello gets, or why the hello
// is not one to take.
func (h Hello) Export() (*nfs4.Export, error) {
	if h.Version != Version {
		return nil, fmt.Errorf("version %d of the hello, want %d", h.Version, Version)
	}
	x := &nfs4.Export{ReadOnly: h.ReadOnly}
	switch {
	case h.UID != nil && h.GID != nil:
		x.Cred = &vfs.Cred{UID: *h.UID, GID: *h.GID, Groups: h.Groups}
	case h.UID != nil || h.GID != nil:
		return nil, errors.New("uid and gid go together")
	case len(h.Groups) > 0:
		return nil, errors.New("groups without uid and gid")
	}
	switch h.Async {
	case "":
	case "none":
		x.Async = vfs.AsyncNone
	case "namespace":
		x.Async = vfs.AsyncNamespace
	case "all":
		x.Async = vfs.AsyncAll
	default:
		return nil, fmt.Errorf("async=%q: want none, namespace or all", h.Async)
	}
	return x, nil
}

// Send says hello on a connection to the server and waits for its answer.
// It returns an error with what the server said when the server refused.
func Send(conn net.Conn, h Hello) error {
	h.Version = Version
	line, err := json.Marshal(h)
	if err != nil {
		return err
	}
	if len(line) >= MaxLength {
		return fmt.Errorf("the hello is %d bytes, more than %d", len(line), MaxLength-1)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return err
	}
	answer, err := readLine(conn)
	if err != nil {
		return fmt.Errorf("no answer of the server to the hello: %w", err)
	}
	if answer == "ok" {
		return nil
	}
	if why, ok := strings.CutPrefix(answer, "error: "); ok {
		return fmt.Errorf("the server refused the mount: %s", why)
	}
	return fmt.Errorf("the server answered the hello with %q", answer)
}

// Accept is the side of the server: it reads the hello of a connection,
// asks allow, if given, whether to take it, answers, and returns what the
// connection gets. After an error the connection is of no use.
//
// It reads no byte beyond the hello, so the connection can be handed to
// the NFS server afterwards.
func Accept(conn net.Conn, allow func(Hello) error) (Hello, *nfs4.Export, error) {
	var h Hello
	line, err := readLine(conn)
	if err != nil {
		return h, nil, fmt.Errorf("read the hello: %w", err)
	}
	x, err := decode(line, &h)
	if err == nil && allow != nil {
		err = allow(h)
	}
	if err != nil {
		// Told as far as it can be: the connection is closed anyway.
		_, _ = fmt.Fprintf(conn, "error: %s\n", strings.ReplaceAll(err.Error(), "\n", " "))
		return h, nil, err
	}
	if _, err := io.WriteString(conn, "ok\n"); err != nil {
		return h, nil, err
	}
	return h, x, nil
}

func decode(line string, h *Hello) (*nfs4.Export, error) {
	dec := json.NewDecoder(strings.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(h); err != nil {
		return nil, fmt.Errorf("the hello is not understood: %w", err)
	}
	return h.Export()
}

// readLine reads up to a newline, one byte at a time: what follows the line
// is not for this package to read.
func readLine(conn net.Conn) (string, error) {
	var (
		line []byte
		b    [1]byte
	)
	for len(line) < MaxLength {
		if _, err := io.ReadFull(conn, b[:]); err != nil {
			return "", err
		}
		if b[0] == '\n' {
			return string(line), nil
		}
		line = append(line, b[0])
	}
	return "", fmt.Errorf("a line of more than %d bytes", MaxLength)
}
