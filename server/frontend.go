package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/fujiwara/nfs4s3/fusefs"
	"github.com/fujiwara/nfs4s3/nfs4"
	"github.com/fujiwara/nfs4s3/vfs"
)

// Frontend gives a file system to its users: over NFS, as a FUSE mount, or
// by another protocol. A server has one.
//
// The file system keeps its locks in the memory of the process, so a front
// end calls it from the process of the server. What a protocol has beyond
// the calls of the file system is the front end's to keep: which files are
// open, locks, and what a path names.
type Frontend interface {
	// Serve serves the file system until the context ends, and returns
	// when the requests in progress have been answered or given up. It
	// may return earlier, without an error, when there is nobody left
	// to serve, as when a mount was unmounted: the server then stops.
	// With an error the server stops and reports it.
	//
	// Serve does not close the file system. When a call of the file
	// system fails with metastore.ErrFenced, another server has taken
	// the file system over: the front end calls env.Fenced, which ends
	// the context.
	//
	// The file system maps the user 0 to 65534 unless the options of the
	// server say otherwise (NoRootSquash). The front end names who calls
	// in the credentials it passes, and says there if it has checked
	// already what they may do.
	Serve(ctx context.Context, fs *vfs.FS, env *Env) error
}

// NFS is the NFS front end for a command that brings the listener, or what
// each connection gets of the file system, itself: a listener that
// terminates TLS, and limits that follow from who the peer is. The options
// of the server that are about NFS, the lease time among them, hold as for
// the front end that the server has by default.
type NFS struct {
	// Listen, if set, returns what the server accepts connections on,
	// instead of a TCP listener on the address of the options.
	Listen func() (net.Listener, error)
	// Export is nfs4.Config.Export: what the clients of a connection
	// get, or an error that refuses the connection.
	Export func(conn net.Conn) (*nfs4.Export, error)

	opts  Options
	where []any // where the file system is, for the log
}

func (f NFS) Serve(ctx context.Context, fs *vfs.FS, env *Env) error {
	cfg := nfs4.Config{
		LeaseTime:    f.opts.LeaseTime,
		DrainTimeout: f.opts.ShutdownTimeout,
		Logger:       env.Logger,
		OnFenced:     func(error) { env.Fenced() },
		Export:       f.Export,
	}
	where := f.where
	if f.opts.exports() {
		x, err := f.opts.export(ctx, fs)
		if err != nil {
			return err
		}
		cfg.Export = func(net.Conn) (*nfs4.Export, error) { return x, nil }
		if f.opts.ExportRoot != "" {
			where = append(slices.Clone(where), "export_root", f.opts.ExportRoot)
		}
		if x.Cred != nil {
			where = append(slices.Clone(where), "export_uid", x.Cred.UID, "export_gid", x.Cred.GID)
		}
		if x.ReadOnly {
			where = append(slices.Clone(where), "read_only", true)
		}
	}
	if env.metrics != nil {
		cfg.Observe = env.metrics.observeNFS
	}
	srv := nfs4.NewServer(fs, cfg)
	if env.metrics != nil {
		if err := env.metrics.watchNFS(srv); err != nil {
			return err
		}
	}
	listen := f.Listen
	if listen == nil {
		listen = func() (net.Listener, error) { return net.Listen("tcp", f.opts.Listen) }
	}
	l, err := listen()
	if err != nil {
		return err
	}
	env.Logger.Info("serving", append([]any{"listen", l.Addr().String()}, where...)...)
	if f.opts.OnListen != nil {
		f.opts.OnListen(l.Addr())
	}
	return srv.Serve(ctx, l)
}

// exports reports whether the options limit what the clients get.
func (o *Options) exports() bool {
	return o.ExportRoot != "" || o.ExportUID != nil || o.ExportGID != nil || o.ReadOnly
}

// check reports what is wrong with the options of the front end, as far as
// that shows without the file system.
func (o *Options) check() error {
	if o.FuseNoWritebackCache && o.FuseMount == "" {
		return errors.New("--fuse-no-writeback-cache is for a FUSE mount: it needs --fuse-mount")
	}
	if !o.exports() {
		return nil
	}
	const flags = "--export-root, --export-uid, --export-gid and --read-only"
	switch f := o.Frontend.(type) {
	case nil:
		if o.FuseMount != "" {
			return errors.New(flags + " are for NFS, not for a FUSE mount")
		}
	case NFS:
		if f.Export != nil {
			return errors.New(flags + " give every connection the same: this server decides for each connection")
		}
	default:
		return errors.New(flags + " are for NFS, not for another front end")
	}
	if (o.ExportUID == nil) != (o.ExportGID == nil) {
		return errors.New("--export-uid and --export-gid are given together")
	}
	if o.ExportRoot != "" && !strings.HasPrefix(o.ExportRoot, "/") {
		return fmt.Errorf("--export-root %q: not a path from the root of the file system", o.ExportRoot)
	}
	return nil
}

// export returns what the options give to every connection. The root is
// looked up once: the directory that has the path now is the root from then
// on, wherever it is moved, and when it is removed the clients have a root
// that is gone.
func (o *Options) export(ctx context.Context, fs *vfs.FS) (*nfs4.Export, error) {
	x := &nfs4.Export{ReadOnly: o.ReadOnly}
	if o.ExportUID != nil && o.ExportGID != nil {
		x.Cred = &vfs.Cred{UID: *o.ExportUID, GID: *o.ExportGID}
	}
	if o.ExportRoot == "" {
		return x, nil
	}
	attr, err := fs.GetAttr(ctx, vfs.RootIno)
	if err != nil {
		return nil, err
	}
	// Symbolic links are not followed, and the path has no "." or "..".
	for name := range strings.SplitSeq(o.ExportRoot, "/") {
		if name == "" {
			continue
		}
		if attr, err = fs.Lookup(ctx, vfs.Cred{Checked: true}, attr.Ino, name); err != nil {
			return nil, fmt.Errorf("--export-root %q: %q: %w", o.ExportRoot, name, err)
		}
	}
	if attr.Type != vfs.TypeDirectory {
		return nil, fmt.Errorf("--export-root %q: %w", o.ExportRoot, vfs.ErrNotDir)
	}
	x.Root = attr.Ino
	return x, nil
}

// fuseFrontend mounts the file system at a directory of this host.
type fuseFrontend struct {
	opts  Options
	where []any
}

func (f fuseFrontend) Serve(ctx context.Context, fs *vfs.FS, env *Env) error {
	mounted, err := fusefs.New(fs, f.opts.FuseMount, fusefs.Options{
		Timeout:          time.Second,
		Source:           f.opts.FSID,
		Logger:           env.Logger,
		OnFenced:         env.Fenced,
		NoWritebackCache: f.opts.FuseNoWritebackCache,
	})
	if err != nil {
		return fmt.Errorf("fuse: %w", err)
	}
	if env.metrics != nil {
		if err := env.metrics.watchFUSE(mounted); err != nil {
			_ = mounted.Close(0)
			return err
		}
	}
	env.Logger.Info("mounted", append([]any{"dir", f.opts.FuseMount, "writeback_cache", !f.opts.FuseNoWritebackCache}, f.where...)...)
	if f.opts.OnMount != nil {
		f.opts.OnMount(f.opts.FuseMount)
	}
	select {
	case <-ctx.Done():
	case <-mounted.Done():
		env.Logger.Info("unmounted", "dir", f.opts.FuseMount)
	}
	if err := mounted.Close(f.opts.ShutdownTimeout); err != nil {
		env.Logger.Warn("unmounting failed", "error", err)
	}
	return nil
}
