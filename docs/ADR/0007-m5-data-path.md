# ADR 0007: Durability under failures, group commit, cache and backpressure (M5)

Date: 2026-12-17

## Context

Milestone M5 of the [design](../design.md) is "the real S3": the durability policy, group commit, the cache with read-ahead, and backpressure. It is done when the tests of crash durability and of S3 failures pass, and baselines of performance and request counts are taken.

The baselines are postponed: they are to be measured on a real S3 bucket, and all work here ran against versitygw and the in-memory object store. Everything else is in this ADR. It records the decisions made in `internal/objstore`, `internal/metastore/sqlitestore`, `internal/blockcache`, `internal/vfs`, `internal/nfs4` and the command line.

## Decisions

### 1. A commit of metadata waits for S3 instead of failing

`Commit` of the SQLite store first commits to the local database, where readers see the change at once, and then uploads. Until now a failed upload made `Commit` return an error. The caller then released its inode locks and reported the failure, although the change was visible locally and would be uploaded by the next successful sync. A crash in between took it back after others had seen it, which is what holding the locks until the commit is durable is meant to rule out.

Now the store keeps trying to upload, with a wait that doubles from 100 ms to 5 s, and `Commit` returns when the upload has succeeded. Only three things end the wait: the store finds itself fenced, the store is closed, or the context of the caller ends (which is the shutdown of the server). After the last two the process is on its way out and the local database is thrown away at the next start.

- The consequence is that changes of metadata, and everything that waits for the locks they hold, hang while S3 cannot be reached. That is how an NFS client treats a server that does not answer, and it is the only behaviour that never shows a client a state that can be lost.
- A retried upload of a file that did arrive the first time is recognized by comparing the content (already the case since ADR 0002), so a lost reply is not taken for another writer. The failure tests inject such lost replies.

### 2. Failures of the object store on the data path become `NFS4ERR_DELAY`

An upload of a segment, or a read of one, that fails for another reason than "not found" or a checksum mismatch is wrapped in `vfs.ErrUnavailable`, and the NFS server answers `NFS4ERR_DELAY` (and logs a warning). The client waits and sends the request again. Written data stays in the buffer after a failed flush, so the retry of a COMMIT or of a synchronous WRITE finds it there.

The alternative, `NFS4ERR_IO`, hands an I/O error to the application for what is usually a passing condition; the AWS SDK has already retried a few times by then. A missing segment or a bad checksum is still `NFS4ERR_IO`: waiting does not repair it.

### 3. Flushes share segments

The data of a flush used to go into segments of its own, one upload per flush at least. Now a flush hands its records to a packer and waits. The packer has a fixed number of uploaders (four); each takes records off the queue, of whatever files, until the segment reaches the target size, and uploads it. Then every flush commits its own extents.

- With no window, records share a segment when they queue up while all uploaders are busy, so batching grows with load and costs no latency otherwise. `--group-commit-window` makes an uploader wait that long for more records first; the same value makes the metadata store wait before it uploads a group of commits. It is zero by default, to be set after measuring: it adds its length to every COMMIT and every change of metadata.
- A flush larger than the target size is spread over several segments, which upload in parallel.
- The background flush and the flush at shutdown now flush many files at once (up to 64), so that their data and their commits are grouped.
- Every flush writes the record of the whole segment (`S <segment>`, with the total of all records in it); they all write the same value. A flush that finds its file removed records its bytes as freed. When the server stops between the upload and the commit of one of the flushes, that flush's bytes are neither referenced nor freed. The GC of M6 therefore cannot rely on "total minus freed" alone; this is in the known issues.

### 4. A block cache in memory and on disk, emptied at every start

`internal/blockcache` caches objects in blocks of 1 MiB, keyed by object key and block number, as the design says. Segments never change, so nothing is invalidated.

- The memory tier is an LRU (`--cache-memory`, 256 MiB). Blocks that fall out of it are written to the disk tier (`--cache-disk`, 1 GiB, under `--dir`) by one background goroutine; when that cannot keep up, blocks are dropped instead of making reads wait. The disk tier is an LRU of files, each with a checksum, so a damaged file is fetched again.
- The disk tier is emptied at every start. Keeping it would need an index that survives a crash; the design only asks that losing the cache costs speed.
- Concurrent reads of a block share one request. The request does not belong to the reader that started it, so a reader that gives up does not fail the others. A failed request is not cached.
- A read of a whole record still verifies the record's checksum, now on the bytes that came out of the cache.
- The VFS works without a cache (`--cache-memory 0`, and in most tests), with a range request per read as before.

### 5. Read-ahead follows the furthest read of a file

The VFS remembers, per file, the end of the furthest read. A read that starts within one window (`--read-ahead`, 8 MiB) of it counts as part of a sequential stream; this tolerance is needed because a Linux client sends the reads of one stream in parallel, and they arrive out of order. For such a read the VFS looks up the extents of the next window in the background and asks the cache to load their blocks. It asks again when half of the window has been read.

Read-ahead is a hint throughout: at most eight blocks load at a time, further requests are dropped, and errors are left for the read that needs the data.

### 6. Backpressure is `NFS4ERR_DELAY`; nothing spills to disk

The write buffer is bounded by `--buffer-limit` (256 MiB). Above half of it, the background flush starts without waiting for the flush interval. Above all of it, an UNSTABLE write is refused with `vfs.ErrBusy`, which becomes `NFS4ERR_DELAY`. Before, such a write flushed its own file and made its client wait for the upload, which bounded nothing when many clients wrote. Synchronous writes are always taken: they leave the buffer before they return.

The design also spills the buffer to the local disk. That is left out. A spill only helps while S3 is slower than the clients for a short time; if it stays slower, the disk fills as well and the same refusal follows. Refusing costs the clients nothing, since they keep UNSTABLE data until it is committed. Spilling would add a second representation of buffered data to every path that reads, truncates or flushes it. It can be added if measurements show bursts that 256 MiB does not absorb.

### 7. Tests

- `objstore.Inject` wraps a store, counts its requests and runs a hook before each one. The hook can fail the request, delay it, or let it take effect and fail it all the same (a lost reply). It replaces the ad hoc wrappers of the VFS tests and will serve the request counts of the baselines.
- `TestObjectStoreFailures` (VFS) runs writes, commits, truncations and reads on several files while a fifth of all requests fail, for data and metadata alike, and checks that reads never return anything else than what was written, that the metadata invariants hold, and that the committed content is there after the buffers are dropped.
- `TestCrashDurability` (NFS) runs the server as a separate process on versitygw, has three clients create files and append to them with a mix of UNSTABLE and FILE_SYNC writes and COMMITs, and kills the process with SIGKILL at a random moment, four times. After each restart it checks that every file whose creation was acknowledged exists, and that every range acknowledged as stable or covered by a COMMIT has its content. The test detects a server that acknowledges FILE_SYNC without persisting (checked by breaking it on purpose).
- The process is the test binary itself, started again with an environment variable, so the test needs nothing but the S3 server the other tests use.

## Consequences

- A server that is killed loses nothing it acknowledged as durable, and a failing S3 shows to applications as a slow file system. Both are tested.
- Reads of data that was read before, or that follows a sequential read, do not go to S3.
- An S3 outage blocks changes of metadata instead of failing them, and with them whatever needs the same inode locks. Only the log says so for now.
- The server uses up to `--buffer-limit` plus `--cache-memory` of memory for data, plus the segments being uploaded (up to four of the target size), and `--cache-disk` of disk.
- Not done, and listed in the [known issues](../known-issues.md): the baselines, spilling to disk, the cache of inodes and directory entries, and the serialization of changes to one directory, which was to be judged by measurement.
