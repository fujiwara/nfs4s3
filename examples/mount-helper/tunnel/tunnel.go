// Package tunnel is the part of the mount helper that stays while the file
// system is mounted: it accepts the connections of the NFS client of the
// kernel on this host and carries each over a TLS connection to the server,
// on which it has said what the mount asked for.
package tunnel

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/fujiwara/nfs4s3/examples/mount-helper/handshake"
)

// Tunnel carries connections to one server, for one mount.
type Tunnel struct {
	// Server is the address of the server, host:port.
	Server string
	// TLS is how the server is checked. Its ServerName, if empty, is the
	// host of Server.
	TLS *tls.Config
	// Hello is what the mount asks of the server, said on every
	// connection: the client of the kernel connects again when it has
	// lost a connection.
	Hello handshake.Hello
	// Timeout is how long connecting and the hello may take together.
	// Default: 30 seconds.
	Timeout time.Duration
	// Logger gets the connections that fail. Default: slog.Default().
	Logger *slog.Logger
}

// Dial connects to the server and says hello. The connection that it
// returns carries NFS.
func (t *Tunnel) Dial(ctx context.Context) (net.Conn, error) {
	timeout := t.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	d := tls.Dialer{Config: t.TLS}
	conn, err := d.DialContext(ctx, "tcp", t.Server)
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	if err := handshake.Send(conn, t.Hello); err != nil {
		conn.Close()
		return nil, err
	}
	// NFS has no deadline.
	if err := conn.SetDeadline(time.Time{}); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// Serve accepts connections until the context ends or the listener fails,
// and closes the listener and every connection then.
func (t *Tunnel) Serve(ctx context.Context, l net.Listener) error {
	logger := t.Logger
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	defer wg.Wait()
	stop := context.AfterFunc(ctx, func() { l.Close() })
	defer stop()
	for {
		local, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		wg.Go(func() {
			defer local.Close()
			remote, err := t.Dial(ctx)
			if err != nil {
				// The client of the kernel finds its connection
				// closed, and tries again.
				logger.Warn("no connection to the server", "server", t.Server, "error", err.Error())
				return
			}
			defer remote.Close()
			// Either end, or the end of the tunnel, ends both.
			unblock := context.AfterFunc(ctx, func() { local.Close(); remote.Close() })
			defer unblock()
			done := make(chan error, 2)
			go func() { _, err := io.Copy(remote, local); done <- err }()
			go func() { _, err := io.Copy(local, remote); done <- err }()
			if err := <-done; err != nil && ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
				logger.Warn("a connection ended", "server", t.Server, "error", err.Error())
			}
			local.Close()
			remote.Close()
			<-done
		})
	}
}
