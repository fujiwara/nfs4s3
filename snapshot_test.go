package nfs4s3

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fujiwara/nfs4s3/internal/testutil/s3test"
	"github.com/fujiwara/nfs4s3/metastore/sqlitestore"
	"github.com/fujiwara/nfs4s3/objstore"
	"github.com/fujiwara/nfs4s3/segment"
	"github.com/fujiwara/nfs4s3/server"
	"github.com/fujiwara/nfs4s3/vfs"
)

// withFS opens the file system as a command does, without serving it.
func withFS(t *testing.T, cli CLI, fn func(fs *vfs.FS)) {
	t.Helper()
	ctx := t.Context()
	logger := slog.New(slog.DiscardHandler)
	objs, meta, err := cli.openStores(ctx, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer meta.Close(context.WithoutCancel(ctx))
	fs, err := vfs.Open(ctx, meta, objs, vfs.Options{FSID: cli.FSID, FlushInterval: -1, GCInterval: -1, DisableRootSquash: true, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	fn(fs)
	if err := fs.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, fs *vfs.FS, name string, data []byte) {
	t.Helper()
	ctx := t.Context()
	attr, _, _, err := fs.Create(ctx, vfs.Cred{}, vfs.RootIno, name, 0o644, false)
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	if err := fs.Write(ctx, vfs.Cred{}, attr.Ino, 0, data, false); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	if err := fs.Commit(ctx, vfs.Cred{}, attr.Ino); err != nil {
		t.Fatalf("commit %s: %v", name, err)
	}
}

// readFile returns the content of a file, or nil when it is not there.
func readFile(t *testing.T, fs *vfs.FS, name string) []byte {
	t.Helper()
	ctx := t.Context()
	attr, err := fs.Lookup(ctx, vfs.Cred{}, vfs.RootIno, name)
	if errors.Is(err, vfs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("lookup %s: %v", name, err)
	}
	var out []byte
	for {
		data, eof, err := fs.Read(ctx, vfs.Cred{}, attr.Ino, uint64(len(out)), 1<<20)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		out = append(out, data...)
		if eof {
			return out
		}
	}
}

// TestSnapshotCommands makes snapshots through the admin endpoint of a
// server, puts the file system back to one, and restores one in a copy of
// the bucket, which is pruned.
func TestSnapshotCommands(t *testing.T) {
	// Whatever the environment of the test run says, export nothing.
	t.Setenv("OTEL_SDK_DISABLED", "true")
	ctx := t.Context()
	logger := slog.New(slog.DiscardHandler)
	cli := newAdminCLI(t, "fs-snap")
	var out bytes.Buffer
	cli.Snapshot.out = &out
	output := func() string {
		defer out.Reset()
		return out.String()
	}
	first := bytes.Repeat([]byte("first "), 20_000)
	second := bytes.Repeat([]byte("second "), 20_000)
	withFS(t, cli, func(fs *vfs.FS) { writeFile(t, fs, "a", first) })

	serveCtx, stop := context.WithCancel(ctx)
	defer stop()
	adminAddr := make(chan net.Addr, 1)
	serving := cli
	serving.Serve.AdminListen = "127.0.0.1:0"
	serving.Serve.OnAdminListen = func(a net.Addr) { adminAddr <- a }
	_, wait := startServe(t, serveCtx, serving)
	admin := (<-adminAddr).String()

	// Made and deleted by the server.
	cli.Snapshot.Create = SnapshotCreateCmd{Admin: admin, Name: "one"}
	if err := cli.snapshotCreate(ctx); err != nil {
		t.Fatal(err)
	}
	one := strings.TrimSpace(output())
	cli.Snapshot.Create.Name = "to delete"
	if err := cli.snapshotCreate(ctx); err != nil {
		t.Fatal(err)
	}
	gone := strings.TrimSpace(output())
	cli.Snapshot.Delete = SnapshotDeleteCmd{Admin: "http://" + admin, ID: gone}
	if err := cli.snapshotDelete(ctx); err != nil {
		t.Fatal(err)
	}
	if err := cli.snapshotDelete(ctx); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("deleting a snapshot that is gone: %v", err)
	}
	cli.Snapshot.Create.Name = "bad\nname"
	if err := cli.snapshotCreate(ctx); err == nil || !strings.Contains(err.Error(), "400") {
		t.Errorf("a snapshot with a bad name: %v", err)
	}
	body, err := askAdmin(ctx, "GET", admin, "/snapshots", nil)
	if err != nil {
		t.Fatal(err)
	}
	var infos []struct{ ID, Name string }
	if err := json.Unmarshal(body, &infos); err != nil || len(infos) != 1 || infos[0].ID != one || infos[0].Name != "one" {
		t.Errorf("GET /snapshots: %s, %v", body, err)
	}

	// The list reads the bucket.
	list := func(cli CLI) []SnapshotLine {
		t.Helper()
		cli.Snapshot.List.JSON = true
		if err := cli.snapshotList(ctx); err != nil {
			t.Fatal(err)
		}
		var lines []SnapshotLine
		dec := json.NewDecoder(strings.NewReader(output()))
		for {
			var line SnapshotLine
			if err := dec.Decode(&line); errors.Is(err, io.EOF) {
				return lines
			} else if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, line)
		}
	}
	if lines := list(cli); len(lines) != 1 || lines[0].ID != one || !lines[0].Complete || lines[0].Name != "one" || lines[0].Segments != 1 {
		t.Errorf("snapshot list: %+v", lines)
	}
	if err := cli.snapshotList(ctx); err != nil {
		t.Fatal(err)
	}
	if got := output(); !strings.Contains(got, "ID ") || !strings.Contains(got, one) || !strings.Contains(got, "complete") {
		t.Errorf("snapshot list:\n%s", got)
	}
	// Where a server has its file system, nothing is pruned.
	cli.Snapshot.Prune = SnapshotPruneCmd{Keep: 1}
	if err := cli.snapshotPrune(ctx); err == nil || !strings.Contains(err.Error(), "metadata of the file system") {
		t.Errorf("pruning the bucket of the file system: %v", err)
	}

	stop()
	if err := wait(); err != nil {
		t.Fatalf("serve ended with %v", err)
	}

	// The file system goes on, and is put back.
	withFS(t, cli, func(fs *vfs.FS) {
		writeFile(t, fs, "a", second)
		writeFile(t, fs, "b", second)
	})
	cli.Snapshot.Restore = SnapshotRestoreCmd{ID: one}
	if err := cli.snapshotRestore(ctx, logger); !errors.Is(err, vfs.ErrExist) {
		t.Fatalf("a restore without --replace: %v", err)
	}
	cli.Snapshot.Restore.Replace = true
	if err := cli.snapshotRestore(ctx, logger); err != nil {
		t.Fatal(err)
	}
	if got := output(); !strings.Contains(got, "restored snapshot "+one) || !strings.Contains(got, "has 1 snapshots") {
		t.Errorf("snapshot restore: %q", got)
	}
	withFS(t, cli, func(fs *vfs.FS) {
		if got := readFile(t, fs, "a"); !bytes.Equal(got, first) {
			t.Errorf("a after the restore: %d bytes, want the %d of the snapshot", len(got), len(first))
		}
		if got := readFile(t, fs, "b"); got != nil {
			t.Errorf("b, which was made after the snapshot, is there with %d bytes", len(got))
		}
		if snaps, err := fs.Snapshots(ctx); err != nil || len(snaps) != 1 || snaps[0].ID.String() != one {
			t.Errorf("snapshots after the restore: %+v, %v", snaps, err)
		}
		// What was written after the snapshot is garbage now.
		if _, err := fs.GC(ctx, vfs.GCOptions{}); err != nil {
			t.Errorf("GC: %v", err)
		}
	})
	cli.Fsck.out = io.Discard
	if err := cli.fsck(ctx, logger); err != nil {
		t.Errorf("fsck after the restore: %v", err)
	}

	// A copy of the bucket gets the segments and the snapshots.
	src, err := cli.openObjects(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	s3 := s3test.Start(t)
	replica := CLI{Bucket: s3.Bucket, FSID: cli.FSID, Region: s3.Region, Endpoint: s3.Endpoint, PathStyle: true, Dir: t.TempDir()}
	replica.Snapshot.out = &out
	dst, err := replica.openObjects(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A segment of long ago that no snapshot needs.
	stray := segment.Key(cli.FSID, segment.ID{15: 1})
	if _, err := dst.Put(ctx, stray, strings.NewReader("left behind"), objstore.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{cli.FSID + "/seg/", cli.FSID + "/snap/"} {
		for info, err := range src.List(ctx, prefix) {
			if err != nil {
				t.Fatal(err)
			}
			rc, _, err := src.Get(ctx, info.Key)
			if err != nil {
				t.Fatal(err)
			}
			_, err = dst.Put(ctx, info.Key, rc, objstore.PutOptions{})
			rc.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if lines := list(replica); len(lines) != 1 || lines[0].ID != one || !lines[0].Complete {
		t.Errorf("snapshot list in the copy: %+v", lines)
	}
	replica.Snapshot.Prune = SnapshotPruneCmd{Keep: 1, DryRun: true}
	if err := replica.snapshotPrune(ctx); err != nil {
		t.Fatal(err)
	}
	if got := output(); !strings.HasPrefix(got, "dry run: kept 1 snapshots and 1 segments; deleted 0 snapshots and 1 segments") {
		t.Errorf("snapshot prune --dry-run: %q", got)
	}
	if _, err := dst.Head(ctx, stray); err != nil {
		t.Errorf("the dry run deleted: %v", err)
	}
	replica.Snapshot.Prune.DryRun = false
	if err := replica.snapshotPrune(ctx); err != nil {
		t.Fatal(err)
	}
	output()
	if _, err := dst.Head(ctx, stray); !errors.Is(err, objstore.ErrNotFound) {
		t.Errorf("the segment that no snapshot needs after the pruning: %v", err)
	}
	replica.Snapshot.Restore = SnapshotRestoreCmd{ID: one}
	if err := replica.snapshotRestore(ctx, logger); err != nil {
		t.Fatal(err)
	}
	output()
	withFS(t, replica, func(fs *vfs.FS) {
		if got := readFile(t, fs, "a"); !bytes.Equal(got, first) {
			t.Errorf("a in the copy: %d bytes, want the %d of the snapshot", len(got), len(first))
		}
	})
	replica.Fsck.out = io.Discard
	if err := replica.fsck(ctx, logger); err != nil {
		t.Errorf("fsck of the copy: %v", err)
	}
	// It is a file system now.
	if err := replica.snapshotPrune(ctx); err == nil || !strings.Contains(err.Error(), "metadata of the file system") {
		t.Errorf("pruning the copy after the restore: %v", err)
	}
}

func TestAdminURL(t *testing.T) {
	for admin, want := range map[string]string{
		"127.0.0.1:9000":       "http://127.0.0.1:9000/snapshots",
		":9000":                "http://localhost:9000/snapshots",
		"0.0.0.0:9000":         "http://localhost:9000/snapshots",
		"http://example:9000":  "http://example:9000/snapshots",
		"https://example/base": "https://example/base/snapshots",
	} {
		if got, err := adminURL(admin, "/snapshots"); err != nil || got != want {
			t.Errorf("adminURL(%q) = %q, %v, want %q", admin, got, err, want)
		}
	}
	if _, err := adminURL("nowhere", "/snapshots"); err == nil {
		t.Error("an address without a port was accepted")
	}
}

// captureFrontend is a front end that hands the file system to the test.
type captureFrontend struct{ fs chan *vfs.FS }

func (c captureFrontend) Serve(ctx context.Context, fs *vfs.FS, _ *server.Env) error {
	c.fs <- fs
	<-ctx.Done()
	return nil
}

// messages is a log handler that keeps the messages.
type messages struct {
	slog.Handler
	mu   sync.Mutex
	seen []string
}

func (m *messages) Enabled(context.Context, slog.Level) bool { return true }

func (m *messages) Handle(_ context.Context, r slog.Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seen = append(m.seen, r.Message)
	return nil
}

func (m *messages) count(msg string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, s := range m.seen {
		if s == msg {
			n++
		}
	}
	return n
}

// TestServeSnapshot serves a snapshot beside the server of the file system:
// it has the files as they were, refuses changes, and leaves the bucket as
// it is.
func TestServeSnapshot(t *testing.T) {
	t.Setenv("OTEL_SDK_DISABLED", "true")
	ctx := t.Context()
	cli := newAdminCLI(t, "fs-view")
	var out bytes.Buffer
	cli.Snapshot.out = &out
	first := bytes.Repeat([]byte("first "), 20_000)
	second := bytes.Repeat([]byte("second "), 20_000)
	withFS(t, cli, func(fs *vfs.FS) { writeFile(t, fs, "a", first) })

	// The server of the file system, which makes the snapshot and then
	// goes on.
	live := func() (admin string, stop func()) {
		t.Helper()
		serveCtx, cancel := context.WithCancel(ctx)
		adminAddr := make(chan net.Addr, 1)
		serving := cli
		serving.Serve.AdminListen = "127.0.0.1:0"
		serving.Serve.OnAdminListen = func(a net.Addr) { adminAddr <- a }
		_, wait := startServe(t, serveCtx, serving)
		return (<-adminAddr).String(), func() {
			t.Helper()
			cancel()
			if err := wait(); err != nil {
				t.Fatalf("the server of the file system: %v", err)
			}
		}
	}
	admin, stop := live()
	cli.Snapshot.Create = SnapshotCreateCmd{Admin: admin}
	if err := cli.snapshotCreate(ctx); err != nil {
		t.Fatal(err)
	}
	id := strings.TrimSpace(out.String())
	stop()
	withFS(t, cli, func(fs *vfs.FS) {
		writeFile(t, fs, "a", second)
		writeFile(t, fs, "b", second)
	})
	_, stop = live()

	objs, err := cli.openObjects(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The objects of the data and of the snapshots, with their sizes.
	objects := func() []string {
		t.Helper()
		var keys []string
		for _, prefix := range []string{cli.FSID + "/seg/", cli.FSID + "/snap/"} {
			for info, err := range objs.List(ctx, prefix) {
				if err != nil {
					t.Fatal(err)
				}
				keys = append(keys, fmt.Sprintf("%s %d", info.Key, info.Size))
			}
		}
		return keys
	}
	before := objects()

	// view serves the snapshot until its stop is called, which returns
	// what serving returned.
	log := &messages{Handler: slog.DiscardHandler}
	view := func(change func(*CLI)) (*vfs.FS, string, func() error) {
		t.Helper()
		serveCtx, cancel := context.WithCancel(ctx)
		front := captureFrontend{fs: make(chan *vfs.FS, 1)}
		adminAddr := make(chan net.Addr, 1)
		serving := cli
		serving.Serve.Snapshot = id
		serving.Serve.Frontend = front
		serving.Serve.CacheMemory, serving.Serve.CacheDisk = 16<<20, 16<<20
		serving.Serve.AdminListen = "127.0.0.1:0"
		serving.Serve.OnAdminListen = func(a net.Addr) { adminAddr <- a }
		if change != nil {
			change(&serving)
		}
		done := make(chan error, 1)
		go func() { done <- serving.serve(serveCtx, slog.New(log)) }()
		stop := func() error {
			cancel()
			return <-done
		}
		select {
		case fs := <-front.fs:
			return fs, (<-adminAddr).String(), stop
		case err := <-done:
			cancel()
			return nil, "", func() error { return err }
		}
	}
	const loaded = "loaded the metadata of the snapshot"
	fs, viewAdmin, stopView := view(nil)
	if fs == nil {
		t.Fatalf("serving the snapshot: %v", stopView())
	}
	if got, ok := fs.View(); !ok || got.String() != id {
		t.Errorf("View: %s, %t", got, ok)
	}
	if got := readFile(t, fs, "a"); !bytes.Equal(got, first) {
		t.Errorf("a in the snapshot: %d bytes, starting with %q", len(got), got[:min(len(got), 12)])
	}
	if got := readFile(t, fs, "b"); got != nil {
		t.Errorf("b, which was made after the snapshot, is in it: %d bytes", len(got))
	}
	if _, _, _, err := fs.Create(ctx, vfs.Cred{}, vfs.RootIno, "new", 0o644, false); !errors.Is(err, vfs.ErrReadOnly) {
		t.Errorf("Create in the snapshot: %v", err)
	}
	for _, path := range []string{"/gc", "/snapshots"} {
		if _, err := askAdmin(ctx, "POST", viewAdmin, path, nil); err == nil || !strings.Contains(err.Error(), "409") {
			t.Errorf("POST %s to the server of the snapshot: %v", path, err)
		}
	}
	if n := log.count(loaded); n != 1 {
		t.Errorf("the metadata was loaded %d times", n)
	}
	// One server of a snapshot with a local directory.
	if fs, _, stop := view(nil); fs != nil {
		_ = stop()
		t.Error("a second server of the snapshot with the same directory started")
	} else if err := stop(); !errors.Is(err, sqlitestore.ErrInUse) {
		t.Errorf("a second server of the snapshot with the same directory: %v", err)
	}
	if err := stopView(); err != nil {
		t.Fatalf("the server of the snapshot: %v", err)
	}

	// What was loaded is kept, also by the server of the file system,
	// which starts with the same local directory and empties its own.
	stop()
	_, stop = live()
	fs, _, stopView = view(nil)
	if fs == nil {
		t.Fatalf("serving the snapshot again: %v", stopView())
	}
	if got := readFile(t, fs, "a"); !bytes.Equal(got, first) {
		t.Errorf("a in the snapshot, served again: %d bytes", len(got))
	}
	if n := log.count(loaded); n != 1 {
		t.Errorf("the metadata was loaded %d times", n)
	}
	if err := stopView(); err != nil {
		t.Fatalf("the server of the snapshot: %v", err)
	}

	for what, change := range map[string]func(*CLI){
		"--takeover": func(c *CLI) { c.Takeover = true },
		"--standby":  func(c *CLI) { c.Serve.Standby = true },
		"--async":    func(c *CLI) { c.Serve.Async, c.Serve.AsyncInterval = "all", time.Second },
		"a snapshot that is not there": func(c *CLI) {
			c.Serve.Snapshot = segment.NewID().String()
		},
		"not an ID": func(c *CLI) { c.Serve.Snapshot = "yesterday" },
	} {
		if fs, _, stop := view(change); fs != nil {
			_ = stop()
			t.Errorf("a snapshot was served with %s", what)
		} else if err := stop(); err == nil {
			t.Errorf("serving a snapshot with %s: no error", what)
		}
	}

	// The bucket is as it was, and the file system went on.
	if after := objects(); !slices.Equal(before, after) {
		t.Errorf("the objects changed:\nbefore %q\nafter  %q", before, after)
	}
	stop()
	withFS(t, cli, func(fs *vfs.FS) {
		if got := readFile(t, fs, "a"); !bytes.Equal(got, second) {
			t.Errorf("a in the file system: %d bytes", len(got))
		}
	})
}

// TestSnapshotDiffCommand lists what differs between two snapshots, in each
// of the forms.
func TestSnapshotDiffCommand(t *testing.T) {
	t.Setenv("OTEL_SDK_DISABLED", "true")
	ctx := t.Context()
	cli := newAdminCLI(t, "fs-diff")
	var out bytes.Buffer
	cli.Snapshot.out = &out
	snapshot := func(fs *vfs.FS) string {
		t.Helper()
		snap, err := fs.CreateSnapshot(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		return snap.ID.String()
	}
	var from, to string
	withFS(t, cli, func(fs *vfs.FS) {
		writeFile(t, fs, "kept", []byte("kept"))
		writeFile(t, fs, "written", []byte("one"))
		writeFile(t, fs, "gone", []byte("gone"))
		from = snapshot(fs)
		writeFile(t, fs, "written", []byte("two"))
		writeFile(t, fs, "new\nline", []byte("new"))
		if _, err := fs.Remove(ctx, vfs.Cred{}, vfs.RootIno, "gone"); err != nil {
			t.Fatal(err)
		}
		to = snapshot(fs)
	})
	diff := func(cmd SnapshotDiffCmd) string {
		t.Helper()
		cmd.From, cmd.To = from, to
		cli.Snapshot.Diff = cmd
		out.Reset()
		if err := cli.snapshotDiff(ctx); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got, want := diff(SnapshotDiffCmd{}), "M\t.\nD\tgone\nA\tnew\nline\nM\twritten\n"; got != want {
		t.Errorf("snapshot diff:\n%q, want\n%q", got, want)
	}
	if got, want := diff(SnapshotDiffCmd{Present: true, Null: true}), ".\x00new\nline\x00written\x00"; got != want {
		t.Errorf("snapshot diff --present -0: %q, want %q", got, want)
	}
	if got, want := diff(SnapshotDiffCmd{Removed: true}), "gone\n"; got != want {
		t.Errorf("snapshot diff --removed: %q, want %q", got, want)
	}
	var lines []SnapshotDiffLine
	dec := json.NewDecoder(strings.NewReader(diff(SnapshotDiffCmd{JSON: true})))
	for {
		var line SnapshotDiffLine
		if err := dec.Decode(&line); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	if len(lines) != 4 {
		t.Fatalf("snapshot diff --json: %+v", lines)
	}
	root, gone, added, written := lines[0], lines[1], lines[2], lines[3]
	if root.Change != "modified" || root.Path != "." || root.Type != "directory" || root.Ino != vfs.RootIno || root.Data {
		t.Errorf("the root: %+v", root)
	}
	if gone.Change != "removed" || gone.Path != "gone" || gone.Type != "file" || gone.Ino == 0 || gone.OldIno != 0 {
		t.Errorf("the file that was removed: %+v", gone)
	}
	if added.Change != "added" || added.Path != "new\nline" || !added.Data || added.OldIno != 0 {
		t.Errorf("the file that was added: %+v", added)
	}
	if written.Change != "modified" || written.Path != "written" || !written.Data || written.OldIno != written.Ino {
		t.Errorf("the file that was written: %+v", written)
	}

	// An ID is printed as a UUID, and read also as the 32 digits that are in
	// the keys of its objects.
	if len(from) != 36 || strings.Count(from, "-") != 4 {
		t.Errorf("the ID of a snapshot is printed as %q", from)
	}
	if got, want := diff(SnapshotDiffCmd{Removed: true}), "gone\n"; got != want {
		t.Errorf("snapshot diff --removed: %q, want %q", got, want)
	}
	cli.Snapshot.Diff = SnapshotDiffCmd{From: strings.ReplaceAll(from, "-", ""), To: to, Removed: true}
	out.Reset()
	if err := cli.snapshotDiff(ctx); err != nil || out.String() != "gone\n" {
		t.Errorf("snapshot diff with an ID without hyphens: %q, %v", out.String(), err)
	}
	cli.Snapshot.Diff = SnapshotDiffCmd{From: from, To: "nothing"}
	if err := cli.snapshotDiff(ctx); err == nil || !strings.Contains(err.Error(), "not the ID") {
		t.Errorf("a snapshot ID that is none: %v", err)
	}
}
