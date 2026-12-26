// Command exportserver is the server of the test of exports with a client of
// an operating system (scripts/linux-client-export.sh): NFS behind TLS, on a
// file system in memory, where the certificate of a client says what it
// gets. It is what a command of its own does with server.NFS, and nothing
// to run otherwise: the file system is gone when it stops.
//
// It writes a certificate authority, and a certificate with its key for
// each of the clients below, into a directory:
//
//	admin     the whole file system, as whoever the client says it is
//	a         /tenants/a as the root, as the user 2001
//	a-ro      the same root, read-only
//	b         /tenants/b as the root, as the user 2002, who may have 8 MiB
//	stranger  a certificate of the authority that gets nothing
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/alecthomas/kong"

	"github.com/fujiwara/nfs4s3/metastore/memstore"
	"github.com/fujiwara/nfs4s3/nfs4"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/server"
	"github.com/fujiwara/nfs4s3/vfs"
)

type CLI struct {
	server.Options `embed:""`
	CertDir        string `help:"Directory to write the certificates of the clients to." required:""`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var cli CLI
	kong.Parse(&cli, kong.Name("exportserver"))
	if err := cli.run(ctx); err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}
}

// authority signs the certificates of the test.
type authority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	n    int64
}

func newAuthority() (*authority, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "nfs4s3 export test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &authority{cert: cert, key: key, n: 1}, nil
}

// issue returns a certificate for a name, and its key, both as PEM.
func (a *authority) issue(name string, usage x509.ExtKeyUsage, ips ...net.IP) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	a.n++
	template := &x509.Certificate{
		SerialNumber: big.NewInt(a.n),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{usage},
		IPAddresses:  ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, &key.PublicKey, a.key)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), nil
}

func (cli *CLI) run(ctx context.Context) error {
	ca, err := newAuthority()
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(cli.CertDir, "ca.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}), 0o644); err != nil {
		return err
	}
	for _, name := range []string{"admin", "a", "a-ro", "b", "stranger"} {
		cert, key, err := ca.issue(name, x509.ExtKeyUsageClientAuth)
		if err != nil {
			return err
		}
		// One file with both, as stunnel takes it.
		if err := os.WriteFile(filepath.Join(cli.CertDir, name+".pem"), append(cert, key...), 0o644); err != nil {
			return err
		}
	}
	// The address of the host as a guest of QEMU sees it, and this host.
	cert, key, err := ca.issue("server", x509.ExtKeyUsageServerAuth, net.IPv4(10, 0, 2, 2), net.IPv4(127, 0, 0, 1))
	if err != nil {
		return err
	}
	serverCert, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return err
	}
	clients := x509.NewCertPool()
	clients.AddCert(ca.cert)

	// The directories of the tenants, which the function that opens the
	// stores makes.
	var tenantA, tenantB uint64
	opts := cli.Options
	opts.FSID = "export-test"
	// Nothing is kept: no directory for a cache.
	opts.CacheDisk = 0
	// The client admin is root where it is.
	opts.NoRootSquash = true
	opts.Limiter = tenantLimits{}
	opts.Frontend = server.NFS{
		Listen: func() (net.Listener, error) {
			return tls.Listen("tcp", cli.Listen, &tls.Config{
				Certificates: []tls.Certificate{serverCert},
				ClientAuth:   tls.RequireAndVerifyClientCert,
				ClientCAs:    clients,
			})
		},
		Export: func(conn net.Conn) (*nfs4.Export, error) {
			tc, ok := conn.(*tls.Conn)
			if !ok {
				return nil, fmt.Errorf("a connection of type %T", conn)
			}
			handshake, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if err := tc.HandshakeContext(handshake); err != nil {
				return nil, err
			}
			name := tc.ConnectionState().PeerCertificates[0].Subject.CommonName
			slog.Info("connection", "client", name, "remote", conn.RemoteAddr().String())
			switch name {
			case "admin":
				return nil, nil
			case "a":
				return &nfs4.Export{Root: tenantA, Cred: &vfs.Cred{UID: 2001, GID: 2001}}, nil
			case "a-ro":
				return &nfs4.Export{Root: tenantA, ReadOnly: true}, nil
			case "b":
				return &nfs4.Export{Root: tenantB, Cred: &vfs.Cred{UID: 2002, GID: 2002}}, nil
			}
			return nil, fmt.Errorf("no export for the client %q", name)
		},
	}
	return server.Serve(ctx, opts, func(ctx context.Context, env *server.Env) (*server.Stores, error) {
		disk, objects := memstore.NewDisk(), objstore.NewMemory()
		meta := memstore.Open(disk)
		if err := vfs.Mkfs(ctx, meta, vfs.MkfsOptions{Mode: 0o755, Quota: true}); err != nil {
			return nil, err
		}
		fs, err := vfs.Open(ctx, meta, objects, vfs.Options{FSID: opts.FSID, DisableRootSquash: true, FlushInterval: -1, GCInterval: -1})
		if err != nil {
			return nil, err
		}
		root := vfs.Cred{}
		tenants, _, err := fs.Mkdir(ctx, root, vfs.RootIno, "tenants", 0o755)
		for name, ino := range map[string]*uint64{"a": &tenantA, "b": &tenantB} {
			var dir vfs.Attr
			if err == nil {
				dir, _, err = fs.Mkdir(ctx, root, tenants.Ino, name, 0o777)
			}
			*ino = dir.Ino
		}
		if err = errors.Join(err, fs.Close(ctx), meta.Close(ctx)); err != nil {
			return nil, err
		}
		return &server.Stores{Meta: memstore.Open(disk), Objects: objects}, nil
	})
}

// tenantLimits are the quotas of the tenants, which this server has from
// nowhere but here: the user of the tenant b may have 8 MiB.
type tenantLimits struct{}

func (tenantLimits) Limits(_ context.Context, s vfs.Subject) (vfs.Limits, error) {
	if s == (vfs.Subject{Kind: vfs.SubjectUser, ID: 2002}) {
		return vfs.Limits{Bytes: 8 << 20}, nil
	}
	return vfs.Limits{}, nil
}
