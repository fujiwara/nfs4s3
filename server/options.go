package server

import (
	"log/slog"
	"net"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/fujiwara/nfs4s3/vfs"
)

// Options are the settings of a server that do not depend on what holds
// the file system. The tags are those of the command line of nfs4s3, so a
// command of its own that embeds the struct in what kong parses has the same
// flags with the same defaults. One that fills the fields itself gets no
// defaults: a zero is a zero, which turns off what the help says it turns
// off, and is no grace of the garbage collection and no time for a commit
// before the server calls itself unhealthy.
type Options struct {
	// FSID is the ID of the file system.
	FSID string `kong:"-"`
	// Bucket names what holds the file system, in the logs and as an
	// attribute of the metrics. It may be empty.
	Bucket string `kong:"-"`
	// Dir is a local directory for the cache of data, and for the
	// metadata of a snapshot while it is made. It is needed with
	// CacheDisk only; without it snapshots use the directory for
	// temporary files of the system.
	Dir string `kong:"-"`
	// Limiter says what the subjects of the quotas may use, in a file
	// system that counts. Default: the limits that were set at the
	// admin endpoint, which are kept with the metadata.
	Limiter vfs.Limiter `kong:"-"`
	// Logger gets the log. Default: slog.Default().
	Logger *slog.Logger `kong:"-"`

	FuseMount            string        `name:"fuse-mount" help:"Mount the file system at this directory through FUSE, on this host, instead of serving NFS. Needs fusermount3." placeholder:"DIR" env:"NFS4S3_FUSE_MOUNT"`
	FuseNoWritebackCache bool          `name:"fuse-no-writeback-cache" help:"With --fuse-mount: the kernel does not gather the writes of programs before it sends them. Every write is then a request, and the server knows of all that was written when a rename arrives." env:"NFS4S3_FUSE_NO_WRITEBACK_CACHE"`
	Listen               string        `help:"Address to listen on." default:"0.0.0.0:2049" env:"NFS4S3_LISTEN"`
	NoRootSquash         bool          `help:"Do not map UID 0 and GID 0 to 65534." env:"NFS4S3_NO_ROOT_SQUASH"`
	FlushInterval        time.Duration `help:"How long written data may stay in memory before it is uploaded." default:"5s" env:"NFS4S3_FLUSH_INTERVAL"`
	LeaseTime            time.Duration `help:"How long a client keeps its state without contact, and how long clients may reclaim state after a restart." default:"90s" env:"NFS4S3_LEASE_TIME"`

	ExportRoot string  `name:"export-root" help:"Serve this directory of the file system as the root: clients reach nothing above it. It must exist. NFS only." placeholder:"PATH" env:"NFS4S3_EXPORT_ROOT"`
	ExportUID  *uint32 `name:"export-uid" help:"Act as this UID for every request, whatever the client sends. Needs --export-gid. NFS only." placeholder:"UID" env:"NFS4S3_EXPORT_UID"`
	ExportGID  *uint32 `name:"export-gid" help:"Act as this GID for every request, whatever the client sends. Needs --export-uid. NFS only." placeholder:"GID" env:"NFS4S3_EXPORT_GID"`
	ReadOnly   bool    `name:"read-only" help:"Refuse every change by clients. NFS only." env:"NFS4S3_READ_ONLY"`

	Snapshot string `help:"Serve the file system as this snapshot has it, read-only, instead of the file system. The server of the file system goes on, and nothing in the bucket is changed. The metadata of the snapshot is loaded once, into a store that the command keeps on this host." placeholder:"ID" env:"NFS4S3_SNAPSHOT"`

	Async         string        `help:"Which changes are acknowledged before they are in S3, where a crash loses the latest of them. namespace: creating, removing, renaming and changing attributes, which reach S3 within --async-interval; fsync still waits for S3. all: also writes and fsync, which reach S3 within --flush-interval." enum:"none,namespace,all" default:"none" env:"NFS4S3_ASYNC"`
	AsyncInterval time.Duration `help:"With --async, how long a change of the namespace may wait for its upload." default:"1s" env:"NFS4S3_ASYNC_INTERVAL"`

	BufferLimit       Size          `help:"Memory for written data that is not uploaded yet. Above half of it uploads start early; above all of it clients are told to wait." default:"256MiB" env:"NFS4S3_BUFFER_LIMIT"`
	GroupCommitWindow time.Duration `help:"How long to wait for more changes before uploading, so that they share requests to S3. Adds that much latency to every change." default:"0s" env:"NFS4S3_GROUP_COMMIT_WINDOW"`
	CacheMemory       Size          `help:"Memory for the cache of data read from S3. 0 disables the cache." default:"256MiB" env:"NFS4S3_CACHE_MEMORY"`
	CacheDisk         Size          `help:"Disk space, below --dir, for the cache of data read from S3. 0 keeps the cache in memory only." default:"1GiB" env:"NFS4S3_CACHE_DISK"`
	ReadAhead         Size          `help:"How far ahead of a sequential read data is fetched from S3. 0 disables it." default:"32MiB" env:"NFS4S3_READ_AHEAD"`

	GCInterval      time.Duration `name:"gc-interval" help:"How often the garbage collection runs. 0 disables it." default:"10m" env:"NFS4S3_GC_INTERVAL"`
	GCGrace         time.Duration `name:"gc-grace" help:"How long a segment that nothing refers to is kept before it is deleted." default:"1h" env:"NFS4S3_GC_GRACE"`
	GCStrayAge      time.Duration `name:"gc-stray-age" help:"How old an object that the metadata does not know must be before it is deleted." default:"24h" env:"NFS4S3_GC_STRAY_AGE"`
	RepackThreshold float64       `help:"Segments of which less than this share is still in use are rewritten. 0 disables rewriting." default:"0.5" env:"NFS4S3_REPACK_THRESHOLD"`
	GCMergeBelow    Size          `name:"gc-merge-below" help:"Segments with less data in use than this are copied together into larger ones, so that files written one by one do not take a request to S3 each to read. 0 disables it." default:"1MiB" env:"NFS4S3_GC_MERGE_BELOW"`

	AdminListen     string        `help:"Address for the HTTP endpoint with /healthz, POST /gc, POST /promote and the snapshots (/snapshots). Not served when empty. It has no authentication: keep it off public networks." env:"NFS4S3_ADMIN_LISTEN"`
	AdminPprof      bool          `name:"admin-pprof" help:"Serve the profiles of the Go runtime on the admin endpoint, below /debug/pprof/: where the memory and the CPU time go." env:"NFS4S3_ADMIN_PPROF"`
	ShutdownTimeout time.Duration `help:"How long requests in progress get to finish and to be answered when the server is stopped. Their clients would send them again to the next server, which fails for a rename, a remove or a link that was done. 0 closes the connections at once." default:"10s" env:"NFS4S3_SHUTDOWN_TIMEOUT"`
	HealthStall     time.Duration `help:"How long a change may wait for S3 before /healthz reports the server as unhealthy." default:"30s" env:"NFS4S3_HEALTH_STALL"`
	SegmentSize     Size          `help:"Size at which a segment, the unit of upload of file data, is closed." default:"32MiB" env:"NFS4S3_SEGMENT_SIZE"`
	Capacity        Size          `help:"The size the file system reports to clients (df). It limits nothing: S3 has no limit to report, and a store with one fails writes on its own. Set it to what the store behind an S3 compatible server holds. A quota of the file system limits, and is reported instead." default:"1PiB" env:"NFS4S3_CAPACITY"`
	InlineThreshold Size          `help:"Data up to this size is stored with the metadata instead of in a segment: at the head of a file, and anywhere when the writer waits for S3 (not with --async all)." default:"4KiB" env:"NFS4S3_INLINE_THRESHOLD"`
	InlineLimit     Size          `help:"How much data of one file may gather with the metadata before it is moved to a segment. 0 never moves it." default:"1MiB" env:"NFS4S3_INLINE_LIMIT"`

	// Frontend, if set, serves the file system instead of NFS and the
	// FUSE mount; the flags of those then say nothing.
	Frontend Frontend `kong:"-"`

	// OnListen, if set, is called with the address the server listens on.
	// OnAdminListen is the same for the admin endpoint.
	OnListen      func(net.Addr) `kong:"-"`
	OnAdminListen func(net.Addr) `kong:"-"`
	// OnMount, if set, is called with the directory once it is mounted.
	OnMount func(string) `kong:"-"`
	// MetricReader, if set, reads the metrics, whether or not they are
	// exported.
	MetricReader sdkmetric.Reader `kong:"-"`
}
