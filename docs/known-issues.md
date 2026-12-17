# Known issues and open items

Things noticed during implementation that are not fixed yet. Each entry names the milestone of the [design](design.md) that should settle it. Remove an entry when it is resolved.

## VFS

- **Changes to one directory are serialized on a durable commit.** Creating or removing entries in the same directory holds the directory lock until the commit is durable, about 15 ms each in local tests (a group commit does not help, because the next operation cannot start). Not measured on a real S3 yet; the design's fallback is to release the lock early and delay the reply by commit sequence number. See [ADR 0003](ADR/0003-m1-vfs.md).
- **No cache of inodes and directory entries, no `MultiGet`.** Every operation reads with single `Get`s. With the SQLite store these are local reads; it matters for a store that reads from S3.
- **Buffered writes do not spill to the local disk.** The design lets the write buffer overflow to disk; here it is bounded by `--buffer-limit` in memory, and clients are told to wait above it. See [ADR 0007](ADR/0007-m5-data-path.md).
- **No baseline of performance and request counts.** M5 asks for one; it is to be measured on a real S3. The defaults of the segment size, the inline threshold, the group commit window and the cache sizes are guesses until then.
- **A segment being uploaded exists twice in memory**, once in the write buffer and once as the body of the upload; a large flush is cut into segments of the target size, of which four upload at a time.
- **Every run of the garbage collection reads all extents.** It counts the references itself, because the counts in the segment records can be too high after a crash. With the SQLite store these are local reads; their cost on a large file system is not measured, and it would matter for a store that reads from S3. See [ADR 0011](ADR/0011-garbage-collection.md).
- **Repacking fetches every extent with a request of its own**, one after the other, and a run copies at most 1 GiB.
- **The time a segment has been unreferenced is kept in memory.** After a restart the grace time starts again, so a server that restarts more often than `--gc-grace` deletes nothing. The `gc` command does not wait.
- **Fragmented files are not rewritten.** A file of many small extents stays so until its segments become sparse enough to be repacked, and repacking keeps the extents as they are. The GC reports the largest number of extents of a file.
- **The check keeps every inode in memory**; see [ADR 0010](ADR/0010-fsck.md).

## NFS server

- **The client tests are not automated.** `make test-linux-client`, `make test-pjdfstest` (both Ubuntu 24.04, kernel 6.8) and `make test-pynfs` pass when run by hand; they are not in CI, and no other kernel version has been tried.
- **A reclaim is not checked against what the client held.** During the grace period a recorded client may reclaim any open or lock, whether it had it before the restart or not; only the client's name is stored. Of two clients that reclaim conflicting state, the first one gets it. Only well-behaved clients are expected; the design stores no more than the names.
- **A client that connects for the first time during the grace period waits it out**, up to the lease time (twice that while others keep reclaiming).
- **Blocking locks are polled.** `READW_LT` and `WRITEW_LT` are answered like the non-blocking kinds, so a waiting client retries on its own schedule and can be overtaken.
- **A client that misses its lease loses its state at once**, even if nobody else wants what it holds. The server is not "courteous".
- **Removing a file that the same Linux client has open is not tested with a real client**: Linux renames such a file instead (`.nfsXXXX`). The server's own handling is covered by the Go tests only.
- **A request that is repeated after the server was killed can be executed twice.** The replies of a session are kept in memory. A client that did not get the reply to a `RENAME`, `REMOVE`, `LINK` or `CREATE` before the server died sends it again to the next instance, which executes it again. Mostly that fails, with `NFS4ERR_NOENT` or `NFS4ERR_EXIST`, and the application sees an error for something that was done. The Linux client believes the error too: after a rename onto an existing name, it goes on using the file that the rename replaced under that name, for reads and writes, as long as that file has another link and until it looks the name up again. If another client used the name in between, the second execution takes effect: a repeated remove deletes a file that the other client just created. Exclusive creates are exempt (their verifier is stored). The window is the time of a commit, 75 ms on a real S3: a kill hit it in one of three cases under load; see [ADR 0015](ADR/0015-real-s3-run.md). A server that is stopped answers the requests in progress first (`--shutdown-timeout`), so this is left for a kill, a crash, and a stop that takes longer than the timeout. Closing it means storing replies in the commit of their operation (a persistent session); `tla/Replay.tla` is a model of all three cases, and `TestRepeatAfterRestart` states the behavior.
- **The size of a reply is checked after the operations ran.** `NFS4ERR_REP_TOO_BIG` and `NFS4ERR_REP_TOO_BIG_TO_CACHE` can therefore follow an operation that already took effect. Clients size their sessions so that this does not happen.

## Metadata store (SQLite + Litestream)

- **Request volume of background compaction is not measured.** See [ADR 0002](ADR/0002-sqlite-fencing-and-compaction.md).
- **Start-up cost grows with the database**: every start restores the whole database and uploads a new snapshot. Not measured yet.
- **A commit waits for S3 without limit.** While S3 cannot be reached, changes of metadata, and everything that needs the locks they hold, wait. That is intended (see [ADR 0007](ADR/0007-m5-data-path.md)). The metric `nfs4s3.meta.commit.pending` and `/healthz` report it; nothing else is done about it.
- **LTX files are buffered in memory** by the replica client before upload.
- **The SlateDB store is not tested in CI** and may drift from the interface.

## Monitoring

- **The admin endpoint has no authentication and no TLS.** Anyone who reaches it can start a run of the garbage collection. It is off unless `--admin-listen` is given.
- **NFS statuses are numbers in the metrics** (`status="10008"`), not names.
- **Metrics are pushed with OTLP over HTTP only.** There is no gRPC exporter and no endpoint to scrape; a collector can offer both. Histograms that recorded nothing yet are not sent.
- **The metrics of Litestream and the Go runtime keep their Prometheus names**; they are bridged, not instrumented with OpenTelemetry.
- **No traces and no logs are sent**, only metrics.
- **The sizes of READ and WRITE cannot be configured**, though the design lists them; they are 1 MiB.
- **Metrics about segments and extents are as old as the last run of the garbage collection**, and missing until the first one.
- **The object store metrics count what the server asks for**, not HTTP requests: retries inside the SDK and the parts of a multipart upload are not visible in them.

## Object store

- **A large conditional single-part PUT that fails early can break the connection** on some servers; see the comment on `S3.Put`.
- **A start can fail when the reply to the write of the head object is lost.** The head of the metadata store is written with `If-Match`; such a write is not sent again when its outcome is unknown (see [ADR 0009](ADR/0009-s3-transport-faults.md)), and opening the store then fails. Starting again works.
- **Only the start of a response has a timeout** (30 s). A server that stops in the middle of a response body holds a read until its caller gives up; the block cache does after a minute, other readers have no limit of their own.
- **Little has run against a real S3**: the long-running test with the Linux client, for ten minutes (ADR 0015). No benchmark, no other test.
- **Failures below the SDK are tested against versitygw only.** How a real S3 answers a repeated `CompleteMultipartUpload` or a throttled request may differ.

## CI

- The workflows have never run: nothing has been pushed yet.
