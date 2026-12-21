# Known issues and open items

Things that are not fixed yet, and limits of the [design](design.md). Remove an entry when it is resolved.

## VFS

- **Changes to one directory are serialized on a durable commit.** Creating or removing entries in the same directory holds the directory lock until the commit is durable, one upload each (a group commit does not help, because the next operation cannot start): on EC2, 200 files created by one process took 17 s, 85 ms each ([bench-results.md](bench-results.md)). A way out would be to release the lock early and delay the reply until the commit is in S3; `--async namespace` gives up the wait instead. See [ADR 0003](ADR/0003-m1-vfs.md).
- **No cache of inodes and directory entries, no `MultiGet`.** Every operation reads with single `Get`s. With the SQLite store these are local reads; it matters for a store that reads from S3.
- **Buffered writes do not spill to the local disk.** The write buffer is bounded by `--buffer-limit` in memory, and clients are told to wait above it. See [ADR 0007](ADR/0007-m5-data-path.md).
- **The defaults of the segment size, the group commit window and the cache sizes were not chosen by measurement.** The inline threshold and the read-ahead were measured ([sizing.md](sizing.md), [ADR 0026](ADR/0026-read-path-and-flush-cost.md)).
- **A segment being uploaded exists twice in memory**, once in the write buffer and once as the body of the upload; a large flush is cut into segments of the target size, of which four upload at a time.
- **Every run of the garbage collection reads all extents.** It counts the references itself, because the counts in the segment records can be too high after a crash. With the SQLite store these are local reads; their cost on a large file system is not measured, and it would matter for a store that reads from S3. See [ADR 0011](ADR/0011-garbage-collection.md).
- **Repacking fetches every extent with a request of its own**, one after the other, and a run copies at most 1 GiB.
- **The time a segment has been unreferenced is kept in memory.** After a restart the grace time starts again, so a server that restarts more often than `--gc-grace` deletes nothing. The `gc` command does not wait.
- **With `--async all`, an `fsync` can still take a second or two** under random writes to a large file; before [ADR 0026](ADR/0026-read-path-and-flush-cost.md) it was ten. Where the rest comes from is not known.
- **The read-ahead of many sequential readers does not fit the memory cache**: 32 MiB per stream, so more than 8 streams with the default of 256 MiB push each other's blocks out.
- **Fragmented files are not rewritten.** A file of many small extents stays so until its segments become sparse enough to be repacked, and repacking keeps the extents as they are. The GC reports the largest number of extents of a file.
- **The check keeps every inode in memory**; see [ADR 0010](ADR/0010-fsck.md).

## NFS server

- **The client tests run once a week, not on every push.** `make test-linux-client`, `make test-freebsd-client`, `make test-macos-client`, `make test-pjdfstest`, `make test-cthon`, `make test-nfstest`, `make test-xfstests`, `make test-pynfs` and `make test-soak` are in the `long test` workflow. The clients are the kernels of Ubuntu 24.04 (6.8) and 26.04 (7.0), AlmaLinux 9 (5.14) and 10 (6.12) and Amazon Linux 2023 (6.1), FreeBSD 15.2, and the macOS of the runner of GitHub Actions (26.7 when it was added); the suites and the soak test run on Ubuntu 24.04 only. Windows and VMware ESXi have not been tried.
- **The client of macOS does not get its opens and locks back after a restart of the server.** It sends `RECLAIM_COMPLETE` before it reclaims, so the server ends the grace period and refuses the reclaims with `NFS4ERR_NO_GRACE`, as RFC 5661 says. The process that held a file open then hung: the client sent `RECLAIM_COMPLETE` and a `READ` with the old state once a second, without end. The clients of Linux and FreeBSD reclaim first. Seen by hand on Darwin 27.3; the test of macOS therefore restarts nothing (`RESTART=1` does). Whether a Mac with no file open gets through a restart was not tried.
- **The client of macOS writes a file `._name` next to nearly every file it creates.** macOS sets extended attributes on new files, the server has none, and the client keeps them in such files; the mount option `nouserxattr` did not change it. Seen on a Mac in use (Darwin 27.3); on the runner of GitHub Actions new files get no such attributes, so the test does not meet it. git takes those in `.git` for broken objects and references, so `git fsck` fails and `git status` lists them, though the repository is whole; `rm -r` asks about them, and each costs a lock and more round trips. Named attributes would be the remedy ([#32](https://github.com/fujiwara/nfs4s3/issues/32)).
- **A reclaim is not checked against what the client held.** During the grace period a recorded client may reclaim any open or lock, whether it had it before the restart or not; only the client's name is stored. Of two clients that reclaim conflicting state, the first one gets it. Only well-behaved clients are expected; no more than the names is stored. What the records guarantee for such clients is in [ADR 0028](ADR/0028-client-records.md).
- **A request waits while the record of a client that is gone is deleted.** After a lease has run out, and at the end of a grace period for each client that did not come back, the requests that touch opens and locks wait for one commit of the metadata per client. If that commit fails for another reason than S3 being slow or away (those are retried inside), the request is answered all the same and the deletion is tried again with the next one.
- **A client that connects for the first time during the grace period waits it out**, up to the lease time (twice that while others keep reclaiming).
- **Blocking locks are polled.** `READW_LT` and `WRITEW_LT` are answered like the non-blocking kinds, so a waiting client retries on its own schedule and can be overtaken.
- **A client that misses its lease loses its state at once**, even if nobody else wants what it holds. The server is not "courteous".
- **Removing a file that the same Linux client has open is not tested with a real client**: Linux renames such a file instead (`.nfsXXXX`). The server's own handling is covered by the Go tests only.
- **A request that is sent again after the server was killed is carried out once only for `REMOVE`, `RENAME`, `LINK` and `CREATE`**, whose results are stored with their change and answered again by the next instance for two lease times ([ADR 0018](ADR/0018-repeated-requests.md)). An `OPEN` that creates a file with `GUARDED4` is carried out again and fails with `NFS4ERR_EXIST`; the Linux client does not create files that way. The session itself does not survive a restart: clients make a new one and reclaim their state.
- **The size of a reply is checked after the operations ran.** `NFS4ERR_REP_TOO_BIG` and `NFS4ERR_REP_TOO_BIG_TO_CACHE` can therefore follow an operation that already took effect. Clients size their sessions so that this does not happen.

## Metadata store (SQLite + Litestream)

- **Request volume of background compaction is not measured.** See [ADR 0002](ADR/0002-sqlite-fencing-and-compaction.md).
- **A client waits 3 s for any takeover.** On EC2 the Linux client went on 3.1 to 3.4 s after the server was killed, whether it was idle, reading or writing, and whether the server was back after 0.5 or 1.9 s ([bench-results.md](bench-results.md#a-takeover-with-a-client)). Most likely the client's wait before it connects again; nothing in the server shortens it.
- **A takeover by a standby takes a second longer when the client writes** (1.4 to 1.5 s against 0.4). Not looked into.
- **A standby has not taken over with a large database and a client together**, nor with several clients. With 1.3 GB and nothing mounted it took half a second, where a start takes 27 to 38 s.
- **A standby decides nothing.** It takes over when told to (`SIGUSR1`, `POST /promote`), does not watch the serving server, and does not move the address of the service.
- **Start-up cost grows with the database**: every start without a standby restores the whole database. On EC2 a start with 1.3 GB in the database took 27 to 38 s, 20 to 28 ms per MB, nearly all of it the restore. A standby (ADR 0031) saves it: half a second.
- **Until a new writer has put a snapshot into its directory, the replica is spread over the directories before it** (ADR 0032). A server restarted again and again before that adds one each time; nothing bounds it. The snapshot is read into memory as a whole, see below.
- **With `--async all`, small writes that are synced fill the metadata database.** Each write up to `--inline-threshold` is stored there, thousands a second; the data moves to segments later, the file of the database does not shrink. On EC2 it was 1.3 to 1.8 GB after the random writes of the benchmark, and its restore at a start took 27 to 44 s. `--inline-threshold 900` avoids it (63 MB, 1.6 s). See [sizing.md](sizing.md).
- **A random read of data that is not cached fetches a block of 1 MiB**, 70 to 90 ms on EC2 for a read of 4 KiB.
- **Values between 1 and 4 KiB take a page of 4 KiB each in the metadata database.** The table is `WITHOUT ROWID`, where SQLite keeps at most about 1,000 bytes of a row in the tree. A file system of many files of that size has a database of several times their size: measured, 1.8 KB per file for the sizes of `/usr`, against 0.5 KB with `--inline-threshold 900`. The threshold can be changed at any start and holds for what is written from then on; nothing moves what is inline already, and the file of the database does not shrink. A table with rowids was measured and is no better overall. See [sizing.md](sizing.md).
- **Inline data that a file holds when the server stops stays in the database.** Small writes are moved to a segment once a file has gathered `--inline-limit` of them, but the count is kept in memory, so what was there before a restart is moved only when it is written again. And the database file does not shrink: SQLite keeps the pages. See [ADR 0026](ADR/0026-read-path-and-flush-cost.md).
- **A commit waits for S3 without limit.** While S3 cannot be reached, changes of metadata, and everything that needs the locks they hold, wait. That is intended (see [ADR 0007](ADR/0007-m5-data-path.md)). The metric `nfs4s3.meta.commit.pending` and `/healthz` report it; nothing else is done about it.
- **`--group-commit-window` holds up the changes that do not wait.** With `--async`, a change that arrives within the window is applied when it ends. An upload no longer holds them up ([ADR 0030](ADR/0030-apply-during-uploads.md)): on EC2, unpacking a tree and creating files with `--async all` took half the time after it.
- **`--async` has not been killed on a real S3 or with a client.** It ran on EC2 in the benchmarks, where the server was stopped and not killed. The soak test with a real client has no check that fits it when the server is killed: it expects every acknowledged change to be there afterwards. `TestAsyncCrashes` checks what `--async` does promise, without a client.
- **LTX files are buffered in memory** by the replica client before upload, and when they are read: up to 1 MiB each in memory, larger ones in a file below `--dir`. A restore opens every file of its plan at once, so it needs room for all of them: a few times the size of the database on the disk at worst. See [ADR 0025](ADR/0025-restore-requests.md).

## Monitoring

- **The admin endpoint has no authentication and no TLS.** Anyone who reaches it can start a run of the garbage collection, and tell a standby to take over. It is off unless `--admin-listen` is given.
- **NFS statuses are numbers in the metrics** (`status="10008"`), not names.
- **Metrics are pushed with OTLP over HTTP only.** There is no gRPC exporter and no endpoint to scrape; a collector can offer both. Histograms that recorded nothing yet are not sent.
- **The metrics of Litestream and the Go runtime keep their Prometheus names**; they are bridged, not instrumented with OpenTelemetry.
- **No traces and no logs are sent**, only metrics.
- **The sizes of READ and WRITE cannot be configured**; they are 1 MiB.
- **Metrics about segments and extents are as old as the last run of the garbage collection**, and missing until the first one.
- **The object store metrics count what the server asks for**, not HTTP requests: retries inside the SDK and the parts of a multipart upload are not visible in them.

## Object store

- **A large conditional single-part PUT that fails early can break the connection** on some servers; see the comment on `S3.Put`.
- **Only the start of a response has a timeout** (30 s). A server that stops in the middle of a response body holds a read until its caller gives up; the block cache does after a minute, other readers have no limit of their own.
- **A start leaves an empty object behind** in the directory of the generation it restored: the seal that stops the writer it replaced (ADR 0022). Nothing removes them.
- **A server older than ADR 0022 must not take over from a newer one** while that one may still run: it does not seal, and the newer one no longer looks at the head when it commits. **Nor one older than ADR 0032 while the head names a chain**: it would restore from the last directory alone.
- **A takeover from a server that still runs has not happened on a real S3**, only on versitygw. The starts of the benchmarks sealed directories whose writers had stopped.
- **Little has run against a real S3**: the long-running test with the Linux client, for ten minutes (ADR 0015), and the benchmarks of [bench-results.md](bench-results.md). No test with failures.
- **Failures below the SDK are tested against versitygw only.** How a real S3 answers a repeated `CompleteMultipartUpload` or a throttled request may differ.
