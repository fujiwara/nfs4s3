# ADR 0029: The garbage collection merges small segments

Date: 2026-12-19

## Context

A benchmark of small files (2,000 files with the sizes counted in `/usr`, 81 MB, written by 16 processes, 40 ms per request to S3) showed that reading them after a restart took a request to S3 for each file that was not inline: 33 s with the default `--inline-threshold` of 4 KiB, 90 s with nearly nothing inline.

The file system check at the end of the runs counted the segments: 2,463 for 2,002 files. Records share a segment only when they queue up while all uploaders are busy ([ADR 0007](0007-m5-data-path.md)), and files that are written one after the other, each with its own create and commit, seldom do. With one writer they never do. Nothing put them together later: the garbage collection rewrote only sparse segments.

`--group-commit-window 20ms` brought it to 964 segments and 31 s, for 20 ms on every change (`fsync` of 4 KiB: 10 to 7 a second) and nothing for one writer.

The question came up with the size of the metadata database: values between 1 and 4 KiB take a page of 4 KiB each in the table (`WITHOUT ROWID`), so the database of that tree was 3.5 MB with the default threshold and 1.0 MB with 900 bytes. A lower threshold puts more small files into segments. A table with rowids was measured instead: it keeps values of 1 KiB in the tree (1.5 KB a file against 4.9), but not those of 2 KiB and more (4.2 KB), it is a third larger for metadata alone, and a scan of it takes four times as long.

## Decision

**A run of the garbage collection copies the small segments together.** A segment with less than `--gc-merge-below` (default 1 MiB, the size of a block of the cache) of data in use is small. When there are several and together they hold at least that much, their extents are read, in the order of the files, packed into segments of the usual size, and the files are pointed there, by the code that repacks. A small segment that is also sparse is rewritten in any case, to free its space, and with the others when there are any: alone it would make a small segment again.

The result is not small, except for what is left over at the end of a run, which waits for more.

**The moves are in the model.** `tla/Gc.tla` has flushes that move what a file holds (`Moves`): repacking, merging, and the move of inline data of [ADR 0026](0026-read-path-and-flush-cost.md), which was written without. The property is `Current`: a file holds what was written to it last. A move that commits without checking that the file still holds what it read breaks it (`Gc.move.fails.cfg`).

**The default of `--inline-threshold` stays** at 4 KiB. See below.

## Measured

Locally, a Linux client in a virtual machine, 40 ms per request to S3, one run each, default mode. The merge had 45 s after the files were written, with `--gc-interval 5s`.

| | 4 KiB | 4 KiB, merge | 900 B | 900 B, merge |
|---|---:|---:|---:|---:|
| Reading the 2,000 files after a restart, s | 32.7 | 8.1 | 59.6 | 9.5 |
| Writing them, s | 63.0 | 65.7 | 63.0 | 65.2 |
| Segments at the end, in use | 740 | 37 | 1,623 | 79 |
| Database after the files, MB | 3.5 | 3.5 | 1.0 | 1.0 |
| Random writes of 4 KiB with `fsync`, 1 / 16 jobs, per second | 18 / 75 | 18 / 74 | 9 / 58 | 9 / 59 |
| Sequential read after those writes, MiB/s | 174 | 151 | 101 | 148 |

The first column is from a run without the pause and with the default interval of the garbage collection, which did not run in it.

- `TestGCMergesSmallSegments`: 30 files written one by one are 30 segments, one after two runs, and a server that starts then reads them all with at most 2 requests.
- The model: `Gc.move.cfg` 59,164 states; with two writes and a move 9.4 million, once.

## On EC2

Measured on 2026-12-19, see [bench-results.md](../bench-results.md#nfs4s3-again-2026-12-19).

- A tree of 4,463 files is read after a restart in 1.8 s with the merge and 4.7 s without, 1.7 s when read again. A `GET` of a small range takes 25 to 30 ms there, not the 40 ms of the local runs.
- **The first version was wrong in a way the local runs did not show.** It pointed each file to its copy with a commit of its own, one after the other, each waiting for S3: 139 ms a file. While a client unpacked the Linux tree with `--async all`, a run merged 5,351 files in 12 minutes, the commit loop was busy all that time, and the client's changes, which do not wait for S3, waited for the loop: the tree took 1,964 s instead of 464. The commits of a merge now run 64 at a time and share uploads (`TestGCMergeSharesUploads`): the same run takes 58 s and the tree 506 s. The order of the steps for one file is as before, and so is the model.

## Consequences

- Data of small files is written twice, and read once more, in the background: one `GET` per small segment, 16 at a time, and one `PUT` per segment that results. `RepackLimit` (1 GiB a run) bounds it.
- Until the run after they were written, small files are a segment each. A read in that time, without the cache, takes a request each as before.
- A file that is rewritten all the time is copied for nothing now and then.
- The number of objects in S3 goes down to about one per 32 MiB of small files.
- Not verified: with millions of small segments in one run (the extents of the chosen segments are held in memory, about 100 bytes each); how reads fare while a merge runs.
- The measurements of the database, of the thresholds and of the table with rowids are in [sizing.md](../sizing.md).
- Not decided: lowering `--inline-threshold`. With the merge, what it still costs in default mode is the `fsync` of small writes, which then takes an upload of a segment besides the commit.
