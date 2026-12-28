//go:build linux

// Command mount.nfs4s3 is a helper of mount(8) for a server of nfs4s3
// behind TLS (nfs4s3-tls of this example):
//
//	mount -t nfs4s3 -o uid=1000,gid=1000,async=all server.example.com:/ /mnt
//
// mount(8) runs /sbin/mount.nfs4s3 for the type nfs4s3. The helper starts a
// process that listens on a port of this host and carries what arrives
// there to the server over TLS, after it has told the server what the
// mount asked for. Then it mounts that port with the NFS client of the
// kernel. The process ends when the file system is unmounted, with umount
// as for any other.
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"log/syslog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/fujiwara/nfs4s3/examples/mount-helper/handshake"
	"github.com/fujiwara/nfs4s3/examples/mount-helper/tunnel"
)

// tunnelEnv holds the settings of the process that stays, which is this
// program started again with it.
const tunnelEnv = "NFS4S3_MOUNT_TUNNEL"

// exitFailure is what mount(8) expects of a helper whose mount failed.
const exitFailure = 32

func main() {
	if settings := os.Getenv(tunnelEnv); settings != "" {
		if err := runTunnel(settings); err != nil {
			fmt.Fprintln(os.Stderr, "mount.nfs4s3:", err)
			os.Exit(1)
		}
		return
	}
	if err := mount(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "mount.nfs4s3:", err)
		os.Exit(exitFailure)
	}
}

// settings are what a mount asked for, as the process that stays needs
// them.
type settings struct {
	// Server is the address of the server, host:port.
	Server string `json:"server"`
	// ServerName is the name that the certificate of the server must
	// have. Empty: the host of Server.
	ServerName string `json:"server_name,omitempty"`
	// CAFile holds the authorities that may have signed the certificate
	// of the server, in PEM. Empty: those of the system.
	CAFile string `json:"ca_file,omitempty"`
	// Insecure does not check the certificate of the server.
	Insecure bool `json:"insecure,omitempty"`
	// Hello is what the server is told.
	Hello handshake.Hello `json:"hello"`
	// Dir is where the file system is mounted.
	Dir string `json:"dir"`
}

func (s *settings) tunnel(logger *slog.Logger) (*tunnel.Tunnel, error) {
	cfg := &tls.Config{ServerName: s.ServerName, InsecureSkipVerify: s.Insecure}
	if s.CAFile != "" {
		pem, err := os.ReadFile(s.CAFile)
		if err != nil {
			return nil, err
		}
		cfg.RootCAs = x509.NewCertPool()
		if !cfg.RootCAs.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%s: no certificate in it", s.CAFile)
		}
	}
	return &tunnel.Tunnel{Server: s.Server, TLS: cfg, Hello: s.Hello, Logger: logger}, nil
}

// parse reads the arguments that mount(8) gives a helper: the source, the
// directory, and -o with the options. It returns the settings, the path on
// the server, and the options that are for the NFS client.
func parse(args []string) (s *settings, path string, nfsOpts []string, err error) {
	var spec, opts string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-o":
			if i++; i == len(args) {
				return nil, "", nil, errors.New("-o without options")
			}
			opts = args[i]
		case strings.HasPrefix(a, "-"):
			// -s, -f, -n, -v, -w, -r: nothing of them is for here.
		case spec == "":
			spec = a
		case s == nil:
			s = &settings{Dir: a}
		default:
			return nil, "", nil, fmt.Errorf("unexpected argument %q", a)
		}
	}
	if s == nil {
		return nil, "", nil, errors.New("usage: mount -t nfs4s3 [-o OPTIONS] SERVER:/PATH DIR")
	}
	host, path, ok := strings.Cut(spec, ":/")
	if !ok || host == "" {
		return nil, "", nil, fmt.Errorf("%q: want SERVER:/PATH", spec)
	}
	path = "/" + path
	port := "2049"
	id := func(name, value string) (*uint32, error) {
		n, err := strconv.ParseUint(value, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("%s=%q: not an ID", name, value)
		}
		return new(uint32(n)), nil
	}
	version := false
	for o := range strings.SplitSeq(opts, ",") {
		name, value, _ := strings.Cut(o, "=")
		switch name {
		case "":
		case "uid":
			s.Hello.UID, err = id(name, value)
		case "gid":
			s.Hello.GID, err = id(name, value)
		case "groups":
			// Separated by colons: a comma ends an option.
			for g := range strings.SplitSeq(value, ":") {
				var n *uint32
				if n, err = id(name, g); err != nil {
					break
				}
				s.Hello.Groups = append(s.Hello.Groups, *n)
			}
		case "async":
			// Without a value it is the option of mount(8) that is the
			// opposite of sync, and the default.
			if value != "" {
				s.Hello.Async = value
			} else {
				nfsOpts = append(nfsOpts, o)
			}
		case "tlsport":
			port = value
		case "tlsname":
			s.ServerName = value
		case "cafile":
			s.CAFile = value
		case "tlsinsecure":
			s.Insecure = true
		case "ro":
			// For the server and for the client both.
			s.Hello.ReadOnly = true
			nfsOpts = append(nfsOpts, o)
		case "port", "addr", "clientaddr", "proto", "sec":
			return nil, "", nil, fmt.Errorf("the option %s is set by the helper", name)
		default:
			if name == "vers" || name == "nfsvers" {
				version = true
			}
			nfsOpts = append(nfsOpts, o)
		}
		if err != nil {
			return nil, "", nil, err
		}
	}
	if !version {
		nfsOpts = append(nfsOpts, "vers=4.1")
	}
	// What the server would refuse is refused here, before anything is
	// started.
	s.Hello.Version = handshake.Version
	if _, err := s.Hello.Export(); err != nil {
		return nil, "", nil, err
	}
	s.Server = net.JoinHostPort(host, port)
	return s, path, nfsOpts, nil
}

func mount(args []string) error {
	s, path, nfsOpts, err := parse(args)
	if err != nil {
		return err
	}
	// Ask the server once before anything is mounted: what it refuses
	// is said here, and not found in a log after a mount that hangs.
	t, err := s.tunnel(nil)
	if err != nil {
		return err
	}
	conn, err := t.Dial(context.Background())
	if err != nil {
		return err
	}
	conn.Close()

	encoded, err := json.Marshal(s)
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	// The process that stays: in a session of its own, so that it
	// outlives mount(8) and the terminal. It writes the port that it
	// listens on and closes its output.
	child := exec.Command(self)
	child.Env = append(os.Environ(), tunnelEnv+"="+string(encoded))
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, err := child.StdoutPipe()
	if err != nil {
		return err
	}
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		return err
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		_ = child.Process.Kill()
		_ = child.Wait()
		return errors.New("the tunnel did not start")
	}
	port := strings.TrimSpace(line)
	nfsOpts = append(nfsOpts, "port="+port)
	cmd := exec.Command(mountCommand(), "-t", "nfs4", "-o", strings.Join(nfsOpts, ","), "127.0.0.1:"+path, s.Dir)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		_ = child.Process.Kill()
		_ = child.Wait()
		return fmt.Errorf("mount -t nfs4: %w", err)
	}
	// The tunnel goes on by itself.
	return child.Process.Release()
}

// mountCommand returns mount(8). It runs its helpers without a PATH.
func mountCommand() string {
	for _, path := range []string{"/usr/bin/mount", "/bin/mount", "/usr/sbin/mount", "/sbin/mount"} {
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return "mount"
}

// runTunnel is the process that stays: it listens, says where, and carries
// connections until the file system is unmounted.
func runTunnel(encoded string) error {
	var s settings
	if err := json.Unmarshal([]byte(encoded), &s); err != nil {
		return err
	}
	logger := slog.New(slog.DiscardHandler)
	if w, err := syslog.New(syslog.LOG_DAEMON|syslog.LOG_INFO, "mount.nfs4s3"); err == nil {
		logger = slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{
			// The log of the system has the time.
			ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
				if a.Key == slog.TimeKey {
					return slog.Attr{}
				}
				return a
			},
		}))
	}
	t, err := s.tunnel(logger)
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	port := l.Addr().(*net.TCPAddr).Port
	if _, err := fmt.Println(port); err != nil {
		return err
	}
	// Whoever started this reads the port and goes on; nothing more is
	// written there, or to a terminal that may be gone.
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	for _, fd := range []int{0, 1, 2} {
		if err := syscall.Dup3(int(null.Fd()), fd, 0); err != nil {
			return err
		}
	}
	null.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		defer cancel()
		watch(ctx, port, 5*time.Second, time.Minute)
	}()
	logger.Info("tunnel", "dir", s.Dir, "port", port, "server", s.Server)
	err = t.Serve(ctx, l)
	logger.Info("tunnel ended", "dir", s.Dir, "port", port)
	return err
}

// watch returns when no mount goes through the port any more: when one was
// seen and none is there now, or when none was ever seen within the time
// that a mount may take.
//
// It is not the mount of this helper alone. The client of the kernel uses
// one connection for two mounts when the server tells it that it is the
// same client to both, which it is when both asked for the same: the second
// of them then goes through the port of the first, and its own tunnel is
// never used.
func watch(ctx context.Context, port int, every, grace time.Duration) {
	seen := false
	start := time.Now()
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		f, err := os.Open("/proc/self/mountinfo")
		if err == nil {
			here := mounted(f, port)
			f.Close()
			switch {
			case here:
				seen = true
			case seen || time.Since(start) > grace:
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// mounted reports whether the table of mounts has an NFS mount of this
// host through the port.
func mounted(mountinfo io.Reader, port int) bool {
	want := "port=" + strconv.Itoa(port)
	sc := bufio.NewScanner(mountinfo)
	for sc.Scan() {
		// Before the dash: ID, parent, device, root, mount point,
		// options, optional fields. After it: type, source, options of
		// the file system.
		_, after, ok := strings.Cut(sc.Text(), " - ")
		rest := strings.Fields(after)
		if !ok || len(rest) < 3 || !strings.HasPrefix(rest[0], "nfs") || !strings.HasPrefix(rest[1], "127.0.0.1:") {
			continue
		}
		for o := range strings.SplitSeq(rest[2], ",") {
			if o == want {
				return true
			}
		}
	}
	return false
}
