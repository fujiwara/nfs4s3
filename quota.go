package nfs4s3

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"text/tabwriter"

	"github.com/fujiwara/nfs4s3/server"
	"github.com/fujiwara/nfs4s3/vfs"
)

// QuotaCmd are the commands for quotas.
//
// A file system counts what is used once it was told to, with init --quota
// or quota init. The limits are kept with its metadata, and the server that
// serves it sets and lists them, which the commands ask at its admin
// endpoint.
type QuotaCmd struct {
	Init   QuotaInitCmd   `cmd:"" help:"Count what the file system, the users and the groups use now, and go on counting from then on. On a file system that counts already it counts again. No server may serve the file system meanwhile."`
	List   QuotaListCmd   `cmd:"" help:"List what is used and the limits. Asks the server that serves the file system, at its admin endpoint."`
	Set    QuotaSetCmd    `cmd:"" help:"Set limits of the file system, a user or a group: what they may hold, and how fast they may go. A limit that is not named stays. Asks the server that serves the file system, at its admin endpoint."`
	Delete QuotaDeleteCmd `cmd:"" help:"Take the limits of the file system, a user or a group away. Asks the server that serves the file system, at its admin endpoint."`

	// out receives what the commands print. Default: standard output.
	out io.Writer
}

// QuotaInitCmd makes a file system count.
type QuotaInitCmd struct{}

// QuotaListCmd lists the quotas.
type QuotaListCmd struct {
	AdminFlag `embed:""`
	JSON      bool `name:"json" help:"Print a JSON object per subject."`
}

// QuotaSetCmd sets limits.
type QuotaSetCmd struct {
	AdminFlag `embed:""`
	Subject   string       `arg:"" help:"Whose limits: fs for the file system, user:UID for what a user owns, group:GID for what a group owns."`
	Bytes     *server.Size `help:"How many bytes the files may hold: their sizes less their holes. 0 takes the limit away." placeholder:"SIZE"`
	Inodes    *uint64      `help:"How many files, directories and other inodes there may be. 0 takes the limit away." placeholder:"N"`
	Snapshots *uint32      `help:"How many snapshots the file system may have. For fs only. 0 takes the limit away." placeholder:"N"`
	ReadRate  *server.Size `help:"How many bytes whoever asks may read in a second: everyone for fs, the user, or the members of the group. More waits. 0 takes the limit away." placeholder:"SIZE"`
	WriteRate *server.Size `help:"How many bytes whoever asks may write in a second. More waits. 0 takes the limit away." placeholder:"SIZE"`
	OpsRate   *uint64      `help:"How many operations whoever asks may do in a second. More wait. 0 takes the limit away." placeholder:"N"`
}

// QuotaDeleteCmd takes limits away.
type QuotaDeleteCmd struct {
	AdminFlag `embed:""`
	Subject   string `arg:"" help:"Whose limits: fs, user:UID or group:GID."`
}

func (cli *CLI) quotaOut() io.Writer {
	if cli.Quota.out != nil {
		return cli.Quota.out
	}
	return os.Stdout
}

// quotaInit counts what is used. It opens the file system as a server
// does, so no server can serve it meanwhile.
func (cli *CLI) quotaInit(ctx context.Context, logger *slog.Logger) (err error) {
	_, meta, err := cli.openStores(ctx, logger)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, meta.Close(context.WithoutCancel(ctx)))
	}()
	stats, err := vfs.InitQuota(ctx, meta)
	if err != nil {
		return err
	}
	fmt.Fprintf(cli.quotaOut(), "counted %d inodes with %d bytes; the file system counts what is used from now on\n", stats.Inodes, stats.Bytes)
	return nil
}

func (cli *CLI) quotaList(ctx context.Context) error {
	cmd := cli.Quota.List
	body, err := askAdmin(ctx, http.MethodGet, cmd.Admin, "/quotas", nil)
	if err != nil {
		return err
	}
	var infos []server.QuotaInfo
	if err := json.Unmarshal(body, &infos); err != nil {
		return fmt.Errorf("the answer of the server: %w", err)
	}
	out := cli.quotaOut()
	if cmd.JSON {
		enc := json.NewEncoder(out)
		for _, info := range infos {
			if err := enc.Encode(info); err != nil {
				return err
			}
		}
		return nil
	}
	limit := func(n uint64) string {
		if n == 0 {
			return "-"
		}
		return strconv.FormatUint(n, 10)
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SUBJECT\tBYTES\tLIMIT\tINODES\tLIMIT\tSNAPSHOTS LIMIT\tREAD/S\tWRITE/S\tOPS/S")
	for _, info := range infos {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%d\t%s\t%s\t%s\t%s\t%s\n", info.Subject, info.Bytes, limit(info.LimitBytes), info.Inodes, limit(info.LimitInodes), limit(uint64(info.LimitSnapshots)),
			limit(info.ReadRate), limit(info.WriteRate), limit(info.OpsRate))
	}
	return tw.Flush()
}

func (cli *CLI) quotaSet(ctx context.Context) error {
	cmd := cli.Quota.Set
	subject, err := vfs.ParseSubject(cmd.Subject)
	if err != nil {
		return err
	}
	query := url.Values{}
	if cmd.Bytes != nil {
		query.Set("bytes", strconv.FormatUint(uint64(*cmd.Bytes), 10))
	}
	if cmd.Inodes != nil {
		query.Set("inodes", strconv.FormatUint(*cmd.Inodes, 10))
	}
	if cmd.Snapshots != nil {
		query.Set("snapshots", strconv.FormatUint(uint64(*cmd.Snapshots), 10))
	}
	if cmd.ReadRate != nil {
		query.Set("read-rate", strconv.FormatUint(uint64(*cmd.ReadRate), 10))
	}
	if cmd.WriteRate != nil {
		query.Set("write-rate", strconv.FormatUint(uint64(*cmd.WriteRate), 10))
	}
	if cmd.OpsRate != nil {
		query.Set("ops-rate", strconv.FormatUint(*cmd.OpsRate, 10))
	}
	if len(query) == 0 {
		return errors.New("no limit to set: --bytes, --inodes, --snapshots, --read-rate, --write-rate or --ops-rate")
	}
	_, err = askAdmin(ctx, http.MethodPut, cmd.Admin, "/quotas/"+subject.Name(), query)
	return err
}

func (cli *CLI) quotaDelete(ctx context.Context) error {
	cmd := cli.Quota.Delete
	subject, err := vfs.ParseSubject(cmd.Subject)
	if err != nil {
		return err
	}
	_, err = askAdmin(ctx, http.MethodDelete, cmd.Admin, "/quotas/"+subject.Name(), nil)
	return err
}
