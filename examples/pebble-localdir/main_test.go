package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/examples/pebble-localdir/pebblestore"
	"github.com/fujiwara/nfs4s3/metastore"
	"github.com/fujiwara/nfs4s3/nfs4"
	"github.com/fujiwara/nfs4s3/rpc"
	"github.com/fujiwara/nfs4s3/vfs"
)

var discard = slog.New(slog.DiscardHandler)

func newCLI(dir string) *CLI {
	cli := &CLI{Dir: dir, FSID: "fs", out: io.Discard}
	cli.Init.RootMode = "1777"
	return cli
}

// startServe runs the serve command and returns its address and what waits
// for it to end.
func startServe(t *testing.T, ctx context.Context, cli *CLI) (string, func() error) {
	t.Helper()
	addr := make(chan net.Addr, 1)
	done := make(chan error, 1)
	cli.Serve.Listen = "127.0.0.1:0"
	cli.Serve.FlushInterval = time.Second
	cli.Serve.GCGrace = time.Hour
	cli.Serve.RepackThreshold = 0.5
	cli.Serve.OnListen = func(a net.Addr) { addr <- a }
	go func() { done <- cli.serve(ctx, discard) }()
	wait := func() error {
		select {
		case err := <-done:
			return err
		case <-time.After(time.Minute):
			t.Fatal("serve did not return")
			return nil
		}
	}
	select {
	case a := <-addr:
		return a.String(), wait
	case err := <-done:
		t.Fatalf("serve: %v", err)
	case <-time.After(time.Minute):
		t.Fatal("serve did not start")
	}
	return "", nil
}

func null(t *testing.T, addr string) {
	t.Helper()
	c, err := rpc.Dial(addr, nfs4.Program, nfs4.Version)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Call(0, nil); err != nil {
		t.Fatalf("NULL: %v", err)
	}
}

// TestCommands: a file system is created once, served, and left alone by a
// command that was not told to take it over; one that was told ends the
// server.
func TestCommands(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	if err := newCLI(dir).serve(ctx, discard); !errors.Is(err, vfs.ErrNotFormatted) {
		t.Fatalf("serve before init: %v", err)
	}
	if err := newCLI(dir).init(ctx, discard); err != nil {
		t.Fatalf("init: %v", err)
	}
	if err := newCLI(dir).init(ctx, discard); !errors.Is(err, vfs.ErrExist) {
		t.Fatalf("second init: %v", err)
	}

	addr, wait := startServe(t, ctx, newCLI(dir))
	null(t, addr)
	for name, run := range map[string]func(context.Context, *slog.Logger) error{
		"serve": newCLI(dir).serve, "gc": newCLI(dir).gc, "fsck": newCLI(dir).fsck, "init": newCLI(dir).init,
	} {
		if err := run(ctx, discard); !errors.Is(err, pebblestore.ErrInUse) {
			t.Errorf("%s while the file system is served: %v, want ErrInUse", name, err)
		}
	}
	null(t, addr)

	var report bytes.Buffer
	taking := newCLI(dir)
	taking.Takeover, taking.out = true, &report
	if err := taking.fsck(ctx, discard); err != nil {
		t.Fatalf("fsck with --takeover: %v", err)
	}
	if !strings.Contains(report.String(), "0 problems") {
		t.Errorf("fsck reported %q", report.String())
	}
	if err := wait(); !errors.Is(err, metastore.ErrFenced) {
		t.Errorf("the server that lost the file system ended with %v, want ErrFenced", err)
	}

	// A server that is stopped leaves the file system free.
	ctx2, stop := context.WithCancel(ctx)
	addr, wait = startServe(t, ctx2, newCLI(dir))
	null(t, addr)
	stop()
	if err := wait(); err != nil {
		t.Errorf("the server that was stopped ended with %v", err)
	}
	report.Reset()
	collecting := newCLI(dir)
	collecting.out = &report
	if err := collecting.gc(ctx, discard); err != nil {
		t.Fatalf("gc: %v", err)
	}
	if !strings.Contains(report.String(), "0 segments") {
		t.Errorf("gc reported %q", report.String())
	}
}

// TestFiles writes files through the file system layer onto the two stores,
// and reads them after the stores were opened again: a small one, which is
// kept with the metadata, and a large one, which is a segment in the
// directory.
func TestFiles(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	cli := newCLI(dir)
	if err := cli.init(ctx, discard); err != nil {
		t.Fatal(err)
	}
	openFS := func() (*vfs.FS, func()) {
		t.Helper()
		meta, err := pebblestore.Open(ctx, pebblestore.Options{Dir: filepath.Join(dir, "meta")})
		if err != nil {
			t.Fatal(err)
		}
		objs, err := cli.openObjects()
		if err != nil {
			t.Fatal(err)
		}
		fs, err := vfs.Open(ctx, meta, objs, vfs.Options{FSID: "fs", FlushInterval: -1, GCInterval: -1})
		if err != nil {
			t.Fatal(err)
		}
		return fs, func() {
			t.Helper()
			if err := fs.Close(ctx); err != nil {
				t.Fatal(err)
			}
			if err := meta.Close(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	cred := vfs.Cred{UID: 1000, GID: 1000}
	files := map[string][]byte{"small": []byte("hello"), "large": make([]byte, 3<<20)}
	rand.Read(files["large"])

	fs, closeFS := openFS()
	for name, data := range files {
		attr, _, _, err := fs.Create(ctx, cred, vfs.RootIno, name, 0o644, false)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		for off := 0; off < len(data); off += 1 << 20 {
			if err := fs.Write(ctx, cred, attr.Ino, uint64(off), data[off:min(off+1<<20, len(data))], false); err != nil {
				t.Fatalf("write %s: %v", name, err)
			}
		}
		if err := fs.Commit(ctx, cred, attr.Ino); err != nil {
			t.Fatalf("commit %s: %v", name, err)
		}
	}
	closeFS()

	fs, closeFS = openFS()
	for name, want := range files {
		attr, err := fs.Lookup(ctx, cred, vfs.RootIno, name)
		if err != nil {
			t.Fatalf("lookup %s: %v", name, err)
		}
		var got []byte
		for len(got) < len(want) {
			part, _, err := fs.Read(ctx, cred, attr.Ino, uint64(len(got)), 1<<20)
			if err != nil || len(part) == 0 {
				t.Fatalf("read %s at %d: %d bytes, %v", name, len(got), len(part), err)
			}
			got = append(got, part...)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: read %d bytes that differ from the %d written", name, len(got), len(want))
		}
	}
	closeFS()

	// The large file is in the directory, the small one is not.
	objs, err := cli.openObjects()
	if err != nil {
		t.Fatal(err)
	}
	var stored int64
	for o, err := range objs.List(ctx, "fs/seg/") {
		if err != nil {
			t.Fatal(err)
		}
		stored += o.Size
	}
	if stored < 3<<20 || stored > 3<<20+1<<16 {
		t.Errorf("the segments hold %d bytes, want the 3 MiB of the large file and little more", stored)
	}
	var report bytes.Buffer
	cli.out = &report
	cli.Fsck.VerifyData = true
	if err := cli.fsck(ctx, discard); err != nil {
		t.Errorf("fsck: %v\n%s", err, report.String())
	}
}
