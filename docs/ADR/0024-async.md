# ADR 0024: Acknowledging changes before S3 has them, as an option

Date: 2026-12-18

## Context

A change of the namespace is in S3 when it is answered, and so is a synchronous write. A client that works through files one after the other therefore gets one change per upload. Against ZeroFS 2.3.7 on the same S3 (versitygw with 50 ms added to every reply, the client of `scripts/linux-client-fio.sh`), creating 1,000 files of 4 KiB took 139 s and removing them 67 s, where ZeroFS over NFS took 3.7 s and 0.8 s. ZeroFS answers before S3 has anything, an `fsync` over NFS included.

The server did, during those 1,000 files, 1,000 `OPEN`s that create, 1,000 `WRITE`s with `FILE_SYNC` and 1,000 `REMOVE`s, each of about 66 ms, and 3,003 commits of metadata of one upload each. Nothing else waited. So there is nothing left to save while every one of them waits for S3: a serial client is bound by one over the time of an upload, and S3 does not answer an upload within a few milliseconds from anywhere.

The `WRITE` is the Linux client's doing: it sends the data of a small file synchronously when the file is closed, and the server cannot tell that from an `fsync`.

Storage that answers faster (S3 Express One Zone) is not considered: the server is to run on S3-compatible stores.

## Decision

**`--async namespace|all` acknowledges changes before they are in S3. The default, `none`, is as before.**

- `namespace`: create, remove, rename, link and set attributes are answered when they are committed locally. They are uploaded within `--async-interval` (default 1 s), or with the next change that waits for S3, whichever comes first. A synchronous write, and a `COMMIT`, still return when S3 has the data, and then it has every change made before, too: also when there was nothing to flush.
- `all`: synchronous writes are buffered like unstable ones and answered as `FILE_SYNC`, and `COMMIT` does nothing. The background flush uploads the data within `--flush-interval`. This is what the `async` export option of the Linux NFS server does, and it breaks `fsync` in the same way.

**The metadata store gets lazy commits.** `CommitLazy` is answered when the batch is in SQLite; `Sync` returns when everything committed before is in S3. Batches are applied and uploaded in one order, so the upload of any later commit carries the lazy ones before it, and what a crash loses is always a tail. A group of only lazy batches is not synced; a timer syncs what has gathered. Closing the store uploads what is left.

**The garbage collection waits for the lazy commits before it deletes a segment.** What makes a segment garbage may be a removal that S3 does not have yet. Without the wait, a crash after the deletion brings the file back with its data gone; a test does exactly that.

What stays as it was, and why it is enough:

- Inode numbers are reserved with a commit that waits, so a number that a lost file had is not given out again, and a file handle that a client kept cannot come to mean another file.
- A flush uploads the data before the commit that points at it, and that commit waits.
- The records of clients and sessions are committed as before.
- The takeover ([ADR 0022](0022-seal.md), [0023](0023-commit-pipeline.md)) is about commits that were acknowledged as persisted. A lazy commit is not one until a sync has carried it, so the model needs no change.

## Measured

Same set-up as above, one run each, the two async modes side by side on one machine.

| | `none` | `namespace` | `all` | ZeroFS, NFS |
| --- | --- | --- | --- | --- |
| Create 1,000 files of 4 KiB, then sync | 139 s | 74 s | 8.1 s | 3.7 s |
| Remove them, then sync | 67 s | 3.2 s | 3.6 s | 0.8 s |
| Random 4 KiB with `fsync` each, 1 job | 15 IOPS, 65 ms | 15 IOPS, 64 ms | 1,039 IOPS, 0.9 ms | 755 IOPS, 1.3 ms |
| The same, 16 jobs | 116 IOPS | 115 IOPS | 2,295 IOPS | 1,763 IOPS |
| Requests to S3 in the whole run | 10,040 | 5,904 | 1,165 | 1,367 |

- `namespace` halves the creation, as expected: the `WRITE` of each file still waits. Removing no longer waits at all.
- `all` is within about twice of ZeroFS over NFS, which makes the same promise.
- With `all`, listing the 1,000 files right after creating them took 2.8 s instead of 0.1 s, and one `fsync` in the 16 job run took 12.7 s. Both are probably the background flush holding what readers and writers need; not looked into.
- The file system check found no problems after either run.

## Consequences

- With `--async`, a crash loses changes that clients were told had happened: with `namespace` up to the interval of creations, removals and renames; with `all` also data that was `fsync`ed. The file system is as it was at some earlier moment.
- A client that holds a file across a crash that took its creation back gets `ESTALE`, and its reclaim of the open fails.
- The comment on `vfs.FS` said that readers never see a state that could be lost. With `--async` they do.
- Lazy commits are applied by the loop that also syncs, so with `--commit-pipeline 1` one that arrives during an upload waits for it: about one upload per interval. Changed in [ADR 0030](0030-apply-during-uploads.md): the loop applies them while an upload is under way.
- Not done: a write delegation would let the Linux client close a file without waiting, which would give `namespace` most of the speed of `all` for creations without breaking `fsync`. It needs callbacks and recalls.
- Not verified: neither mode has run on a real S3.

## Soak

Ten minutes each, with the faults of `make test-soak`:

| Run | Result |
| --- | --- |
| `TestAsyncCrashes`: random changes and a crash after every 60, more than 300 crashes with `namespace` and 600 with `all` | consistent after every crash; with `namespace`, every file held what was committed |
| Linux client, `all`, the server stopped with `SIGTERM` three times | all that the client wrote was there; no problems in the check |
| Linux client, `namespace`, the server killed three times | passed, which says little: the test expects every acknowledged change to survive, and three kills did not happen to hit one that was waiting. No problems in the check |
| Linux client, `none`, the server killed three times | passed, as before the change of the commit loop |
