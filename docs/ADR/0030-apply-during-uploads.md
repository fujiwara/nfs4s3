# ADR 0030: The commit loop applies changes while an upload is under way

Date: 2026-12-20

## Context

With `--async`, a change is applied to the local database and acknowledged, and uploaded later ([ADR 0024](0024-async.md)). On EC2 such a change took 5 ms instead of 0.7 while the garbage collection brought 20 commits a second ([bench-results.md](../bench-results.md#nfs4s3-again-2026-12-19)).

One loop applied the batches and ran the sync of Litestream. With `--commit-pipeline 1`, the default, the sync returns when the upload has arrived, and the loop took no request until then: a change that waits for nothing waited for the upload of somebody else. With a pipeline the sync returns earlier, but its local part (reading the write-ahead log, writing the LTX file) still ran in the loop.

Measured in the store alone, with 25 ms per upload, a lazy commit every millisecond beside writers that wait for S3:

| Writers that wait | `--commit-pipeline 1` | `8` |
|---|---:|---:|
| none | 2.0 ms | 1.9 ms |
| 1 | 33 ms | 2.4 ms |
| 64 | 34 ms | 5.3 ms |

The 2 ms without any upload were the `fsync` of SQLite at every commit (0.11 ms on a file system in memory). The local files are thrown away at every start, so nothing ever reads what that `fsync` protects.

## Decision

**One sync runs at a time, on a goroutine of its own, and the loop goes on applying.** The lazy requests are answered when they are applied, as before. The requests that wait for S3 form the next group; its sync begins when the one under way has returned, and takes what was applied until then.

**A request is answered with a sync that began after it was applied**, never with the one that was under way: that one may have read the database before. `tla/Lazy.tla` now has the upload as a step of its own with requests taken during it, and `Lazy.joins.fails.cfg` is the loop that answers such a request with the upload under way. `TestCommitDuringAnUpload` is that sequence.

After an upload was given up, the requests that were applied behind it are refused with the others, as the model asked before.

**SQLite does not `fsync`** (`synchronous = off`). Litestream reads the files through the page cache; after a crash the next start restores from S3.

`PendingSince` of a group now counts from its first request that waits, not from the first request of its transaction.

## Measured

The store alone, as above, after the change:

| Writers that wait | `--commit-pipeline 1` | `8` |
|---|---:|---:|
| none | 0.15 ms | 0.15 ms |
| 1 | 0.17 ms | 0.17 ms |
| 64 | 0.19 ms | 0.27 ms |

The commits of the 64 writers: 917 to 1,237 a second before, 768 to 810 after with one upload at a time; 1,636 to 1,705 before and 1,682 after with a pipeline of 8. One run each of 3 s; not told apart from noise.

A Linux client in a virtual machine, 40 ms per request to S3, one run each. 1,000 files of 2 KB are copied and then `chmod` is called on each, alone and beside a `fio` that writes 4 KiB with `fsync`:

| `--async namespace` | Before | Before, without `fsync` in SQLite | After |
|---|---:|---:|---:|
| `chmod` of 1,000 files, alone, s | 4.9 | 2.9 | 2.8 |
| The same beside the writer, s | 58.8 | 56.2 | 3.4 |
| Copying 1,000 files, alone, s | 59.1 | 57.2 | 55.7 |
| The same beside the writer, s | 171.9 | 120.0 | 109.9 |

| `--async all` | Before | After |
|---|---:|---:|
| Copying 1,000 files, alone, s | 6.9 | 3.0 |
| `chmod` of them, alone, s | 6.4 | 2.4 |
| Copying beside the writer, s | 8.5 | 2.8 |
| `chmod` beside the writer, s | 6.0 | 2.7 |

With `all` the writer does not wait for S3 either, so there are few uploads, and the gain is the `fsync` of SQLite. With `namespace` every `fsync` of the writer is an upload, and a `chmod` waited for it: 59 ms each before, 3 ms after.

- `TestLazyCommitDuringAnUpload` fails with the loop as it was; `TestCommitDuringAnUpload` fails when a request joins the sync under way.
- The model: `Lazy.cfg` 1,103 states.

## Consequences

- With `--async`, a change that does not wait takes the time of a local commit whatever is being uploaded.
- More transactions in SQLite: requests are applied as they arrive, not once per upload. Without the `fsync` one costs about 0.1 ms.
- Readers see a commit that waits for S3 earlier than before: when it is applied, not when the upload before it has arrived. They saw it before its own upload already.
- The window of `--group-commit-window` still holds the loop, and with it the lazy requests that arrive in it.
- The `fio` beside the copies wrote 9 times a second after and 12 to 13 before. The runs are not comparable in this: it shares the uploads with the copies, which took 110 s instead of 172. Not looked into further.
- Not verified: on EC2; a checkpoint of Litestream while the loop writes (it takes the write lock of SQLite; the loop waits up to 5 s for it); the local part of a sync with a database of gigabytes.
