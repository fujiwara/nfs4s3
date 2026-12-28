package tunnel_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/examples/mount-helper/handshake"
	"github.com/fujiwara/nfs4s3/examples/mount-helper/tunnel"
	"github.com/fujiwara/nfs4s3/nfs4"
	"github.com/fujiwara/nfs4s3/vfs"
)

// testServer is the side of the server: a TLS listener that takes the hello
// of each connection as the NFS server would, and then echoes.
type testServer struct {
	addr    string
	roots   *x509.CertPool
	exports chan *nfs4.Export
}

func startServer(t *testing.T, allow func(handshake.Hello) error) *testServer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "server.test"},
		DNSNames:              []string{"server.test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	s := &testServer{addr: l.Addr().String(), roots: x509.NewCertPool(), exports: make(chan *nfs4.Export, 16)}
	s.roots.AddCert(cert)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, x, err := handshake.Accept(conn, allow)
				if err != nil {
					return
				}
				s.exports <- x
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	return s
}

func (s *testServer) tunnel(h handshake.Hello) *tunnel.Tunnel {
	return &tunnel.Tunnel{
		Server: s.addr,
		TLS:    &tls.Config{RootCAs: s.roots, ServerName: "server.test"},
		Hello:  h,
	}
}

// TestTunnel: what a program sends to the port of the tunnel reaches the
// server after the hello of the mount, on every connection, and what the
// server sends comes back.
func TestTunnel(t *testing.T) {
	s := startServer(t, nil)
	tun := s.tunnel(handshake.Hello{UID: new(uint32(1000)), GID: new(uint32(100)), Groups: []uint32{7}, Async: "all"})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- tun.Serve(ctx, l) }()

	var conns []net.Conn
	for i := range 2 {
		conn, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conns = append(conns, conn)
		// As NFS would be: bytes that are no line and no JSON.
		sent := []byte{0x80, 0, 0, byte(i), '\n', '{'}
		if _, err := conn.Write(sent); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, len(sent))
		if _, err := io.ReadFull(conn, got); err != nil || string(got) != string(sent) {
			t.Fatalf("connection %d: the server echoed %q, %v, want %q", i, got, err, sent)
		}
		x := <-s.exports
		if x.Cred == nil || x.Cred.UID != 1000 || x.Cred.GID != 100 || len(x.Cred.Groups) != 1 || x.Cred.Groups[0] != 7 || x.Async != vfs.AsyncAll || x.ReadOnly {
			t.Errorf("connection %d: the server gives %+v (credentials %+v)", i, x, x.Cred)
		}
	}

	// The end of the tunnel closes its connections.
	cancel()
	if err := <-served; err != nil {
		t.Errorf("Serve: %v", err)
	}
	for i, conn := range conns {
		if _, err := conn.Read(make([]byte, 1)); err == nil {
			t.Errorf("connection %d is open after the tunnel has ended", i)
		}
	}
}

// TestTunnelRefused: what the server says when it refuses a hello is the
// error of the one who connects.
func TestTunnelRefused(t *testing.T) {
	s := startServer(t, func(h handshake.Hello) error {
		if h.ReadOnly {
			return nil
		}
		return errors.New("only read-only mounts here")
	})
	if conn, err := s.tunnel(handshake.Hello{ReadOnly: true}).Dial(t.Context()); err != nil {
		t.Fatalf("a hello that the server takes: %v", err)
	} else {
		conn.Close()
	}
	_, err := s.tunnel(handshake.Hello{}).Dial(t.Context())
	if err == nil || !strings.Contains(err.Error(), "only read-only mounts here") {
		t.Errorf("a hello that the server refuses: %v, want what the server said", err)
	}
	// A hello that is refused before the server is asked what it allows.
	_, err = s.tunnel(handshake.Hello{UID: new(uint32(1))}).Dial(t.Context())
	if err == nil || !strings.Contains(err.Error(), "uid and gid go together") {
		t.Errorf("a hello with a uid alone: %v", err)
	}
}

// TestTunnelChecksTheServer: a server whose certificate is not of the
// authority, or not for the name, gets no hello.
func TestTunnelChecksTheServer(t *testing.T) {
	s := startServer(t, nil)
	tun := s.tunnel(handshake.Hello{})
	tun.TLS = &tls.Config{RootCAs: x509.NewCertPool(), ServerName: "server.test"}
	if _, err := tun.Dial(t.Context()); err == nil {
		t.Error("connected to a server of an unknown authority")
	}
	tun.TLS = &tls.Config{RootCAs: s.roots, ServerName: "other.test"}
	if _, err := tun.Dial(t.Context()); err == nil {
		t.Error("connected to a server whose certificate is for another name")
	}
	select {
	case x := <-s.exports:
		t.Errorf("the server got a hello: %+v", x)
	default:
	}
}
