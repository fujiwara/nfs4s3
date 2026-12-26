package nfs4s3

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/fujiwara/nfs4s3/segment"
	"github.com/fujiwara/nfs4s3/server"
	"github.com/fujiwara/nfs4s3/vfs"
)

// SnapshotCmd are the commands for snapshots.
//
// A snapshot is made and deleted by the server that serves the file system,
// which the commands ask at its admin endpoint. The others read the bucket,
// and work on a copy of it as well.
type SnapshotCmd struct {
	Create  SnapshotCreateCmd  `cmd:"" help:"Make a snapshot of the file system as it is now. Asks the server that serves it, at its admin endpoint."`
	Delete  SnapshotDeleteCmd  `cmd:"" help:"Delete a snapshot. Asks the server that serves the file system, at its admin endpoint."`
	List    SnapshotListCmd    `cmd:"" help:"List the snapshots in the bucket, and whether all their objects are there. Needs no server, and works on a copy of the bucket."`
	Restore SnapshotRestoreCmd `cmd:"" help:"Make the file system what a snapshot has: in a copy of the bucket, which has no file system yet, or with --replace where it is served, which puts it back. No server may serve it meanwhile. Copies no data."`
	Prune   SnapshotPruneCmd   `cmd:"" help:"In a copy of the bucket, delete the snapshots beyond those to keep, and the segments that no snapshot that is kept needs. Not for the bucket that a server serves: there, delete snapshots."`

	// out receives what the commands print. Default: standard output.
	out io.Writer
}

// AdminFlag is where the server is asked.
type AdminFlag struct {
	Admin string `help:"Address of the admin endpoint of the server: what its --admin-listen is, as host:port or as a URL." required:"" env:"NFS4S3_ADMIN" placeholder:"HOST:PORT"`
}

// SnapshotCreateCmd makes a snapshot.
type SnapshotCreateCmd struct {
	AdminFlag `embed:""`
	Name      string `help:"A name for the snapshot, which the list shows. It need not be unique."`
}

// SnapshotDeleteCmd deletes a snapshot.
type SnapshotDeleteCmd struct {
	AdminFlag `embed:""`
	ID        string `arg:"" help:"ID of the snapshot."`
}

// SnapshotListCmd lists snapshots.
type SnapshotListCmd struct {
	JSON bool `name:"json" help:"Print a JSON object per snapshot."`
}

// SnapshotRestoreCmd restores a snapshot.
type SnapshotRestoreCmd struct {
	ID      string `arg:"" help:"ID of the snapshot."`
	Replace bool   `help:"Replace the file system that is there. What was written since the snapshot is lost, except for what later snapshots have."`
}

// SnapshotPruneCmd prunes a copy of the bucket.
type SnapshotPruneCmd struct {
	Keep   int           `help:"How many of the newest complete snapshots to keep." required:""`
	Margin time.Duration `help:"A segment is deleted only when it is older than the newest complete snapshot by this much: it covers the time from the upload of a segment until a file refers to it, and how late objects arrive in the copy." default:"24h"`
	DryRun bool          `help:"Say what would be deleted, and delete nothing."`
}

func (cli *CLI) snapshotOut() io.Writer {
	if cli.Snapshot.out != nil {
		return cli.Snapshot.out
	}
	return os.Stdout
}

// adminURL returns the URL of a path of the admin endpoint.
func adminURL(admin, path string) (string, error) {
	if !strings.Contains(admin, "://") {
		host, port, err := net.SplitHostPort(admin)
		if err != nil {
			return "", fmt.Errorf("--admin: %w", err)
		}
		// What a server listens on, on this host.
		if host == "" || host == "0.0.0.0" || host == "::" {
			host = "localhost"
		}
		admin = "http://" + net.JoinHostPort(host, port)
	}
	u, err := url.Parse(admin)
	if err != nil {
		return "", fmt.Errorf("--admin: %w", err)
	}
	return u.JoinPath(path).String(), nil
}

// askAdmin sends a request to the admin endpoint and returns the body of
// its answer.
func askAdmin(ctx context.Context, method, admin, path string, query url.Values) ([]byte, error) {
	target, err := adminURL(admin, path)
	if err != nil {
		return nil, err
	}
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ask the server: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("ask the server: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("the server answered %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return body, nil
}

func (cli *CLI) snapshotCreate(ctx context.Context) error {
	cmd := cli.Snapshot.Create
	query := url.Values{}
	if cmd.Name != "" {
		query.Set("name", cmd.Name)
	}
	body, err := askAdmin(ctx, http.MethodPost, cmd.Admin, "/snapshots", query)
	if err != nil {
		return err
	}
	var info server.SnapshotInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return fmt.Errorf("the answer of the server: %w", err)
	}
	fmt.Fprintln(cli.snapshotOut(), info.ID)
	return nil
}

func (cli *CLI) snapshotDelete(ctx context.Context) error {
	cmd := cli.Snapshot.Delete
	if _, err := segment.ParseID(cmd.ID); err != nil {
		return fmt.Errorf("%q is not the ID of a snapshot", cmd.ID)
	}
	_, err := askAdmin(ctx, http.MethodDelete, cmd.Admin, "/snapshots/"+cmd.ID, nil)
	return err
}

// snapshotState says what a bucket has of a snapshot.
func snapshotState(s *vfs.BucketSnapshot) string {
	switch {
	case s.Complete():
		return "complete"
	case s.Manifest == nil:
		return "waiting for the manifest"
	case !s.MetaArrived && s.MissingSegments > 0:
		return fmt.Sprintf("waiting for the metadata and %d segments", s.MissingSegments)
	case !s.MetaArrived:
		return "waiting for the metadata"
	}
	return fmt.Sprintf("waiting for %d segments", s.MissingSegments)
}

// SnapshotLine is a line of the list of snapshots, as JSON.
type SnapshotLine struct {
	ID           string    `json:"id"`
	Name         string    `json:"name,omitempty"`
	Time         time.Time `json:"time"`
	Complete     bool      `json:"complete"`
	State        string    `json:"state"`
	Segments     int       `json:"segments"`
	SegmentBytes uint64    `json:"segment_bytes"`
	MetaBytes    int64     `json:"meta_bytes"`
}

// snapshotList lists the snapshots that the bucket has objects of. It reads
// the bucket alone, so it shows a copy of the bucket what has arrived.
func (cli *CLI) snapshotList(ctx context.Context) error {
	objs, err := cli.openObjects(ctx, nil)
	if err != nil {
		return err
	}
	snaps, err := vfs.BucketSnapshots(ctx, objs, cli.FSID)
	if err != nil {
		return err
	}
	out := cli.snapshotOut()
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if !cli.Snapshot.List.JSON {
		fmt.Fprintln(tw, "ID\tTIME\tSTATE\tSEGMENTS\tBYTES\tNAME")
	}
	enc := json.NewEncoder(out)
	for _, s := range snaps {
		line := SnapshotLine{ID: s.ID.String(), Time: s.Time().UTC(), Complete: s.Complete(), State: snapshotState(s)}
		if m := s.Manifest; m != nil {
			line.Name, line.Segments, line.MetaBytes = m.Name, len(m.Segments), m.Meta.Bytes
			for _, seg := range m.Segments {
				line.SegmentBytes += seg.Bytes
			}
		}
		if cli.Snapshot.List.JSON {
			if err := enc.Encode(line); err != nil {
				return err
			}
			continue
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%s\n", line.ID, line.Time.Format(time.RFC3339), line.State, line.Segments, line.SegmentBytes, line.Name)
	}
	return tw.Flush()
}

// snapshotRestore makes the metadata of the file system that of a snapshot.
// It opens the file system as a server does, so no server can serve it
// meanwhile.
func (cli *CLI) snapshotRestore(ctx context.Context, logger *slog.Logger) (err error) {
	cmd := cli.Snapshot.Restore
	id, err := segment.ParseID(cmd.ID)
	if err != nil {
		return fmt.Errorf("%q is not the ID of a snapshot", cmd.ID)
	}
	dir, err := cli.localDir()
	if err != nil {
		return err
	}
	objs, meta, err := cli.openStores(ctx, logger)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, meta.Close(context.WithoutCancel(ctx)))
	}()
	stats, err := vfs.RestoreSnapshot(ctx, meta, objs, id, vfs.RestoreOptions{FSID: cli.FSID, Replace: cmd.Replace, TempDir: dir})
	if errors.Is(err, vfs.ErrExist) {
		return fmt.Errorf("%w; --replace puts it back to the snapshot", err)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(cli.snapshotOut(), "restored snapshot %s: %d keys of metadata, %d segments; the file system has %d snapshots\n",
		id, stats.Keys, stats.Segments, stats.Snapshots)
	return nil
}

// snapshotPrune deletes, in a copy of the bucket, what the snapshots to
// keep do not need.
func (cli *CLI) snapshotPrune(ctx context.Context) error {
	cmd := cli.Snapshot.Prune
	if cmd.Keep < 1 || cmd.Margin < 0 {
		return errors.New("--keep must be at least 1, and --margin must not be negative")
	}
	objs, err := cli.openObjects(ctx, nil)
	if err != nil {
		return err
	}
	// Where the metadata of a file system is, the files need segments
	// that no snapshot names.
	for _, err := range objs.List(ctx, cli.FSID+"/meta/") {
		if err != nil {
			return err
		}
		return errors.New("the bucket has the metadata of the file system, so its segments are not for pruning: delete snapshots with \"snapshot delete\", and the garbage collection of the server deletes what they needed")
	}
	stats, err := vfs.PruneBucket(ctx, objs, cli.FSID, vfs.PruneOptions{Keep: cmd.Keep, Margin: cmd.Margin, DryRun: cmd.DryRun})
	if err != nil {
		return err
	}
	out := cli.snapshotOut()
	if cmd.DryRun {
		fmt.Fprint(out, "dry run: ")
	}
	fmt.Fprintln(out, stats)
	return nil
}
