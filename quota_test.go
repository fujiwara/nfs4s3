package nfs4s3

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"strings"
	"testing"

	"github.com/fujiwara/nfs4s3/server"
	"github.com/fujiwara/nfs4s3/vfs"
)

// TestQuotaCommands makes a file system count, and sets, lists and takes
// away limits at the server that serves it.
func TestQuotaCommands(t *testing.T) {
	// Whatever the environment of the test run says, export nothing.
	t.Setenv("OTEL_SDK_DISABLED", "true")
	ctx := t.Context()
	logger := slog.New(slog.DiscardHandler)
	cli := newAdminCLI(t, "fs-quota")
	var out bytes.Buffer
	cli.Quota.out = &out
	cli.Snapshot.out = &out
	output := func() string {
		defer out.Reset()
		return out.String()
	}
	withFS(t, cli, func(fs *vfs.FS) { writeFile(t, fs, "a", bytes.Repeat([]byte("a"), 120_000)) })

	serve := func() (admin string, stop func()) {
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
				t.Fatalf("serve: %v", err)
			}
		}
	}

	// A file system that does not count has no quotas.
	admin, stop := serve()
	cli.Quota.List = QuotaListCmd{AdminFlag: AdminFlag{Admin: admin}}
	if err := cli.quotaList(ctx); err == nil || !strings.Contains(err.Error(), "409") || !strings.Contains(err.Error(), "does not count") {
		t.Errorf("quota list of a file system that does not count: %v", err)
	}
	stop()

	if err := cli.quotaInit(ctx, logger); err != nil {
		t.Fatal(err)
	}
	if got := output(); !strings.HasPrefix(got, "counted 2 inodes with 120000 bytes") {
		t.Errorf("quota init printed %q", got)
	}

	admin, stop = serve()
	defer stop()
	flag := AdminFlag{Admin: admin}
	cli.Quota.List = QuotaListCmd{AdminFlag: flag}
	set := func(subject string, cmd QuotaSetCmd) error {
		cmd.AdminFlag, cmd.Subject = flag, subject
		cli.Quota.Set = cmd
		return cli.quotaSet(ctx)
	}
	size, inodes, snapshots, zero := server.Size(1<<20), uint64(5), uint32(1), uint64(0)
	rate, ops := server.Size(512<<10), uint64(100_000)
	for _, err := range []error{
		set("fs", QuotaSetCmd{Inodes: &inodes, Snapshots: &snapshots}),
		set("user:1000", QuotaSetCmd{Bytes: &size, Inodes: &inodes}),
		// A limit that is not named stays, and zero takes one away.
		set("user:1000", QuotaSetCmd{Inodes: &zero}),
		set("group:50", QuotaSetCmd{Inodes: &inodes}),
		// How fast they may go.
		set("fs", QuotaSetCmd{OpsRate: &ops}),
		set("user:1000", QuotaSetCmd{ReadRate: &size, WriteRate: &rate, OpsRate: &ops}),
		set("user:1000", QuotaSetCmd{OpsRate: &zero}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := cli.quotaList(ctx); err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"SUBJECT    BYTES   LIMIT    INODES  LIMIT  SNAPSHOTS LIMIT  READ/S   WRITE/S  OPS/S",
		"fs         120000  -        2       5      1                -        -        100000",
		"group:0    120000  -        2       -      -                -        -        -",
		"group:50   0       -        0       5      -                -        -        -",
		"user:0     120000  -        2       -      -                -        -        -",
		"user:1000  0       1048576  0       -      -                1048576  524288   -",
		"",
	}, "\n")
	if got := output(); got != want {
		t.Errorf("quota list printed\n%s\nwant\n%s", got, want)
	}

	cli.Quota.Delete = QuotaDeleteCmd{AdminFlag: flag, Subject: "group:50"}
	if err := cli.quotaDelete(ctx); err != nil {
		t.Fatal(err)
	}
	cli.Quota.List.JSON = true
	if err := cli.quotaList(ctx); err != nil {
		t.Fatal(err)
	}
	got := output()
	if strings.Contains(got, "group:50") || !strings.Contains(got, `{"subject":"user:1000","bytes":0,"inodes":0,"limit_bytes":1048576,"limit_inodes":0,"read_rate":1048576,"write_rate":524288}`) {
		t.Errorf("quota list --json printed\n%s", got)
	}

	// What the commands and the server refuse.
	if err := set("user:1000", QuotaSetCmd{}); err == nil {
		t.Error("quota set without a limit did not fail")
	}
	if err := set("alice", QuotaSetCmd{Inodes: &inodes}); err == nil {
		t.Error("quota set of a name did not fail")
	}
	if err := set("user:1000", QuotaSetCmd{Snapshots: &snapshots}); err == nil || !strings.Contains(err.Error(), "400") {
		t.Errorf("quota set of snapshots of a user: %v", err)
	}

	// The limits hold in the server: one snapshot, and no more.
	cli.Snapshot.Create = SnapshotCreateCmd{AdminFlag: flag}
	if err := cli.snapshotCreate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := cli.snapshotCreate(ctx); err == nil || !strings.Contains(err.Error(), "409") {
		t.Errorf("a second snapshot with a limit of one: %v", err)
	}
}

// TestInitQuota: a file system that is made with --quota counts.
func TestInitQuota(t *testing.T) {
	cli := newAdminCLI(t, "fs-quota-init")
	cli.FSID = "fs-quota-init-2"
	cli.Init.Quota = true
	if err := cli.init(t.Context(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	withFS(t, cli, func(fs *vfs.FS) {
		q, err := fs.QuotaOf(t.Context(), vfs.Subject{Kind: vfs.SubjectFS})
		if err != nil || q.Usage != (vfs.Usage{Inodes: 1}) {
			t.Errorf("the quota of a new file system: %+v, %v", q, err)
		}
	})
}
