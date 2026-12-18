# ADR 0021: Where the time of a write goes

Date: 2026-12-18

## Context

The run on a real S3 ([ADR 0015](0015-real-s3-run.md)) showed a mean of 121 ms for `WRITE`, an operation that was thought to only fill a buffer. Three explanations were open: the client asks for synchronous writes; the write buffer is full; writes wait for a lock that a flush holds while it waits for S3.

The metrics could not tell them apart: `nfs.operation.duration` did not say how stable a write was asked to be, and nothing measured the wait for locks.

## Decision

Two additions to the metrics:

- `nfs.operation.duration` of `WRITE` carries `stable` (`unstable`, `data_sync`, `file_sync`).
- `lock.wait.duration{lock}` is the time operations wait for the locks inside the server: `inode_read`, `inode_write`, `file_flush`.

And a script, `scripts/linux-client-fio.sh`, that runs fio jobs on a Linux client in the virtual machine of the client tests. It is not part of `make test`.

Nothing else changes: what was measured is what the design says a synchronous write costs.

## Measurement

fio on the Linux client, versitygw behind s3fault with `-delay-reply 50ms`, 30 seconds per job, 4 KiB blocks unless said otherwise.

| Job | Client sees | `WRITE` on the server | Metadata commit | Longest wait for `inode_read` (p99) |
|---|---|---|---|---|
| Sequential, 1 MiB, buffered | 58 MiB/s | unstable: 7.9 ms mean, 1 ms median | 114 ms | 128 ms |
| Random, buffered | 50 MiB/s | unstable: 2.2 ms mean, 1 ms median | 116 ms | 1 ms |
| Random, `fsync` after every write | 8 IOPS, 119 ms per `fsync` | file_sync: 118 ms | 117 ms | 1 ms |
| The same with 16 jobs | 65 IOPS, 244 ms per `fsync` | file_sync: 240 ms | 122 ms, 7.5 writes each | 1 ms |
| Random, `O_SYNC` | 8 IOPS, 118 ms per write | file_sync: 118 ms | 116 ms | 1 ms |
| One file buffered, one with `fsync` | 49 MiB/s; 145 ms per `fsync` | unstable: 2.8 ms; file_sync: 133 ms | | 1 ms |

No write was refused for a full buffer.

What it says:

- **A synchronous write is a commit of the metadata, and that is two requests to S3 one after the other**: the upload of the changes (`PUT`, 53 ms here) and the look at the head that tells whether another process has taken over (`HEAD`, 52 ms). Data of more than the inline threshold adds the upload of a segment before them. With the numbers of the real run (`PUT` 49 ms, `HEAD` 20 ms, commit 75 ms) a write with a segment comes to about 124 ms: the 121 ms that were seen. The workload of that run writes and calls `fsync`, and the Linux client sends a write that is followed by `fsync` as one `WRITE` with `FILE_SYNC`, without a `COMMIT`.
- **A write that only fills the buffer takes a millisecond**, as intended.
- **The wait for a lock exists and is small.** A flush holds the write lock of the inode while it commits, and writes to the same file wait for it in `checkFile`: up to 128 ms for a few of the writes of the sequential job, 3 ms on average.
- **Writers share commits.** 16 jobs get 8 times the writes of one through the same number of commits. Each waits for the commit in progress and then for its own, hence twice the latency.

## Not done

- **Looking at the head while the changes upload, or less often.** It would halve the time of a commit. But the order is what makes an acknowledged change safe: the model of the takeover ([ADR 0020](0020-more-models.md)) loses a change when the head is looked at before the upload is complete. A variant would need its own model first. (Done since, in another way: [ADR 0022](0022-seal.md).)
- **Not holding the lock of the inode while a flush commits.** The gain is a few milliseconds on a few writes.
- **Acknowledging a synchronous write before S3 has it.** That is what a local disk of the server would allow, and what the design rules out: S3 is the only durable store.

## Consequences

- An `fsync` costs two requests to S3 in sequence, three with data beyond the inline threshold. Inside a region that is tens of milliseconds; it bounds one writer that syncs every write to some tens of operations per second, whatever the machine.
- The benchmark on EC2 no longer has this question to answer; it gives the numbers for S3 at its real distance.
- A `COMMIT` of buffered data took about 500 ms here, with uploads of segments of 170 ms on average: several requests per segment. That has not been looked into.
