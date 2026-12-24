# The metadata database: its size, and what is stored in it

The metadata is one SQLite database. The server restores all of it from S3 when it starts, so its size is what a start costs: 1.3 GB took 27 to 38 s on EC2. (A [standby](../README.md#a-standby) has restored it in advance.) This says how large it gets and what `--inline-threshold` has to do with it.

Everything but the section [On EC2](#on-ec2) was measured on one machine, with the S3 server of the tests and, where a client is involved, 40 ms added to every request to S3. The benchmarks ran once each: differences of a tenth are noise.

## Per file

Files in directories of 1,000, with names of 26 characters, written once.

| A file of | Database per file | A million files |
|---|---:|---:|
| nothing | 180 B | 180 MB |
| 64 KiB, in a segment | 260 B | 260 MB |
| 512 B, inline | 870 B | 870 MB |
| 1 KiB to 4 KiB, inline | 4.9 KB | 4.9 GB |

- The size grows with the number of files: 10 times the files were 10 times the size.
- A file in segments has one row per 4 MiB and per flush, of about 80 bytes. That part is an estimate, not a measurement.
- Longer names cost their length.
- The file of the database does not shrink when files are removed; the space is used again.

### Why 1 KiB to 4 KiB costs a page

Data up to `--inline-threshold` (4 KiB) is stored in the database with its extent, at the head of a file and, unless `--async all` is set, wherever a small write lands ([where that is](#where-data-is-stored-inline)). The table has no rowids (`WITHOUT ROWID`), and SQLite keeps at most about 1,000 bytes of such a row in the tree: a longer value goes to a page of its own, of 4 KiB, whatever its length.

| Value | Database per file | Times the keys and values |
|---|---:|---:|
| 512 B | 873 B | 1.29 |
| 1 KiB | 4,870 B | 4.10 |
| 2 KiB | 4,870 B | 2.20 |
| 3 KiB | 4,870 B | 1.51 |
| 4 KiB | 4,870 B | 1.14 |

## How many files are that small

Counted on the machine of the measurements, by number of files:

| Tree | Files | under 1 kB | 1 to 4 KiB | 4 to 64 KiB | 64 KiB to 4 MiB | over 4 MiB | 1 to 4 KiB, of the bytes |
|---|---:|---:|---:|---:|---:|---:|---:|
| `/usr` | 303,443 | 40% | 28% | 27% | 5% | 0.1% | 1.4% |
| a source tree with its `.git` | 6,584 | 46% | 14% | 29% | 10% | 0.8% | 0.1% |
| `/var/log` | 513 | 35% | 9% | 18% | 18% | 20% | 0.0% |

Files of 1 to 4 KiB are a tenth to a third of the files and next to nothing of the data. For a million files with the sizes of `/usr`:

| `--inline-threshold` | Database per file | A million files |
|---|---:|---:|
| 4 KiB, the default | 1.8 KB | 1.8 GB |
| 900 B | 0.5 KB | 0.5 GB |

Both were measured with 2,000 files (3.5 MB and 1.0 MB). Three quarters of the first are the pages of the files of 1 to 4 KiB.

## What a lower threshold costs

A Linux client in a virtual machine wrote 2,000 files with the sizes of `/usr` (81 MB) with 16 processes, read them after a restart of the server, and wrote 4 KiB at random places of a file of 256 MB.

Without `--async`, where every change waits for S3:

| | 4 KiB | 900 B | 512 B | 64 B |
|---|---:|---:|---:|---:|
| Database after the files, MB | 3.54 | 0.97 | 0.68 | 0.61 |
| Database after the random writes, MB | 14.8 | 2.25 | 2.04 | 1.79 |
| Writing the files, s | 63.0 | 64.2 | 62.6 | 63.0 |
| Reading them after a restart, s | 32.7 | 59.8 | 75.2 | 90.5 |
| Reading them again, s | 0.8 | 0.8 | 0.7 | 0.8 |
| Writes of 4 KiB, buffered, per second | 14,200 | 15,200 | 15,500 | 15,200 |
| Writes of 4 KiB with `fsync`, 1 job, per second | 18 | 10 | 10 | 10 |
| The same, 16 jobs | 75 | 57 | 58 | 58 |
| Sequential read after the random writes, MiB/s | 174 | 99 | 104 | 90 |
| Start after the random writes, s | 2.8 | 1.7 | 1.7 | 1.9 |

With `--async all`, as it was before [ADR 0042](ADR/0042-inline-where-it-saves-a-wait.md), when it stored every small write inline:

| | 4 KiB | 900 B |
|---|---:|---:|
| Database after the files, MB | 3.65 | 0.99 |
| Database after the random writes, MB | 67.7 | 5.18 |
| Writing the files, s | 4.6 | 4.8 |
| Reading them after a restart, s | 18.5 | 21.1 |
| Writes of 4 KiB with `fsync`, 1 / 16 jobs, per second | 1,174 / 4,307 | 1,299 / 5,413 |
| Start after the random writes, s | 5.3 | 2.4 |

These runs were made before the garbage collection merged small segments ([ADR 0029](ADR/0029-merge-small-segments.md)), and it did not run in them.

- **Reading after a restart** took a request to S3 for every file that was not inline, because each was a segment of its own. With the merge that is gone: 8.1 s with 4 KiB and 9.5 s with 900 B, once the garbage collection has run.
- **An `fsync` of a small write** is a commit of the metadata when the data is inline, and an upload of a segment besides when it is not. That is what remains: 18 against 10 a second for one writer, where every change waits for S3. With `--async all` it does not show.
- Below 900 B the database gets little smaller.

## On EC2

On 2026-12-19, 2026-12-20 and 2026-12-22, in one zone of a region, where a request to S3 takes 25 to 40 ms ([bench-results.md](bench-results.md#nfs4s3-again-2026-12-22-beside-the-nfs-server-of-linux)).

With `--async all`, after random writes of 4 KiB to a file of 256 MiB for nine minutes, before [ADR 0042](ADR/0042-inline-where-it-saves-a-wait.md):

| | 4 KiB | 900 B |
|---|---:|---:|
| Database | 1.33 GB | 64 MB |
| Start of the server after that, s | 51.4 | 3.3 |
| The same on 2026-12-20, s | 28 to 38 | 1.6 |
| The same on 2026-12-22, s | 29 to 40 | 1.6 to 2.1 |
| A standby takes over, s | 0.5 | 0.5 |
| Writes of 4 KiB with `fsync`, 1 / 16 jobs, per second | 2,250 / 4,371 | 2,852 / 10,361 |
| Writes of 4 KiB, buffered, per second | 63,417 | 54,911 |
| Most memory of the server, 2026-12-22, GB | 5.8 | 2.1 |

The same writes on 2026-12-24, after ADR 0042 ([bench-results.md](bench-results.md#writes-small-and-tree)): the database is 77 MB with the default and 75 MB with 900 B, a start after a kill takes 2.0 to 3.0 s, the writes with `fsync` are 3,422 / 15,016 and 3,511 / 15,373 a second, buffered 56,834 and 56,858, and the server has 2.1 GB at most with either.

Every such write was inline with the default then, thousands a second. The data is moved to segments once a file has gathered 1 MiB of it (`--inline-limit`), but the file of the database keeps the size it reached, and a start restores all of it. On the first day a start also uploaded all of it again before it served; since [ADR 0032](ADR/0032-chain-of-generations.md) it does that in the background, which is the difference between the days, and a [standby](../README.md#a-standby) saves the restore.

Without `--async`, a tree of 4,463 files: writes of 4 KiB with `fsync` and one job are 24 a second with the default and 13 with 900 B, 162 and 160 with 16 jobs; reading the tree after a restart takes 1.8 and 1.7 s; the start after the writes 1.5 and 1.0 s. Creating 200 small files one after the other takes 16.5 s with the default and 23.7 s with 900 B (82 and 119 ms a file), 5.0 and 5.2 s with 8 writers; unpacking the tree 1,012 and 1,082 s.

## Where data is stored inline

The measurements above led to [ADR 0042](ADR/0042-inline-where-it-saves-a-wait.md). Up to the threshold, data is stored inline:

- **in the first 4 KiB of a file**, always: a small file is one upload instead of two, and is read without a segment;
- **anywhere in a file, when the writer waits for S3**: without `--async`, and with `--async namespace`. Its sync is then one upload instead of two.

With `--async all` nobody waits, and a small write beyond the head of a file goes to a segment. A file then holds at most 4 KiB inline, whatever is written to it.

A Linux client in a virtual machine, every answer of S3 delayed by 35 ms: 4 KiB at random places of a file of 256 MiB for 30 s each with one job and `fsync`, 16 jobs and `fsync`, and buffered; 200 bytes appended with `fsync` for 20 s; 300 files of 3 KiB. "Head only" is the rule of `--async all`, "every small write" that of the other modes; each was tried in both.

| | every small write | head only |
|---|---:|---:|
| **`--async all`** | *before* | *now* |
| Database after the run, MB | 70.8 | 4.1 |
| Writes of 4 KiB with `fsync`, 1 / 16 jobs, per second | 1,374 / 4,670 | 1,483 / 5,545 |
| Writes of 4 KiB, buffered, per second | 18,100 | 22,100 |
| Appends of 200 bytes with `fsync`, per second | 1,222 | 1,087 |
| 300 small files created / read / removed, s | 1.16 / 0.35 / 0.23 | 1.14 / 0.37 / 0.23 |
| **Every change waits for S3** | *now, as before* | *not chosen* |
| Database after the run, MB | 14.7 | 1.5 |
| Writes of 4 KiB with `fsync`, 1 / 16 jobs, per second | 21 / 85 | 11 / 66 |
| Appends of 200 bytes with `fsync`, per second | 19 | 11 |
| 300 small files created / read / removed, s | 15.7 / 0.37 / 14.8 | 15.4 / 0.36 / 14.6 |

Where a writer waits, the head alone would halve what it syncs; where none waits, it costs a tenth of the appends and nothing else, and the database stays a seventeenth. Not measured on EC2.

### The segments of small writes

With `--async all` those writes are segments, which the garbage collection merges and, once overwritten, deletes. A Linux client in a virtual machine, S3 delayed by 35 ms, `--async all`, the garbage collection every 10 minutes (the default) with a grace time of 10 minutes instead of an hour. A file of 64 MiB got 20 writes of 4 KiB a second with `fsync` for 12 minutes; then a file of 256 MiB got such writes from 16 jobs as fast as they went for 8 minutes (5,430 a second, 21 MB/s, the file 34 times over); then nothing for 22 minutes.

| | 20 writes a second | 16 jobs, as fast as they go | afterwards |
|---|---:|---:|---:|
| New segments | 12 a minute, of 0.4 MB | 36 a minute, of 30 MB | |
| Segments when a run began | 121 | 415 | 468, 488 |
| What that run did | merged 110 small ones (30 MB) into one | merged 80, rewrote 22 (53 MB) | deleted 306 (5.8 GB), then the other 149 |
| Bucket, for 320 MB of files | 0.32 to 0.41 GB | up to 9.1 GB | 0.40 GB, 33 segments |
| Database, MB | 8 | 44 | 15 |
| Memory of the server, MB | 49 | 251 | 60 |

- A flush is one segment for all files that wait, every five seconds: a writer that syncs each write makes 12 segments a minute, not one per write. One run merged the 110 of ten minutes.
- What is overwritten stays in the bucket until a run has seen it dead and the grace time has passed after that: with the defaults between one hour and 80 minutes. A file system holds what its files take plus what was overwritten in that time, here 28 times the file; that is so for writes of any size, and is now so for small ones with `--async all` as well.
- At the end the bucket was 1.2 times the files, and the check found nothing wrong.
- With a run every minute and a grace time of one minute, the same writes kept the bucket at 3 to 4 GB and the segments at 150 to 210.

## Choosing

- Few, large files (logs, media, backups, images of disks and databases): leave it. The database is a few hundred bytes per file.
- Many small files (source trees, packages, mail in directories): `--inline-threshold 900` makes the database about a quarter. Without `--async`, a writer that syncs small writes alone does about half as many a second; 16 of them do as many as before.
- Many small writes that are synced, with `--async all` (a database, a log that is flushed often): nothing to set. They go to segments since [ADR 0042](ADR/0042-inline-where-it-saves-a-wait.md); before it they filled the database, to gigabytes.

It can be changed at any start. It decides where a write goes when it is flushed, and a read finds data wherever it is, so a file system can hold both. What is inline already stays there until the file is written again, and the file of the database keeps its size: the gain is for what is written from then on.

## A table with rowids

Measured instead of the table as it is, and with pages of 16 KiB, with the rows of 20,000 real files of each size. Database per file:

| A file of | As it is | With rowids | Pages of 16 KiB |
|---|---:|---:|---:|
| nothing | 177 B | 241 B | 176 B |
| 64 KiB, in a segment | 270 B | 373 B | 267 B |
| 512 B | 873 B | 852 B | 788 B |
| 1 KiB | 4,870 B | 1,496 B | 1,439 B |
| 2 KiB | 4,870 B | 4,211 B | 2,967 B |
| 3 KiB | 4,870 B | 4,211 B | 4,072 B |
| 4 KiB | 4,870 B | 4,901 B | 18,927 B |

- With rowids a value of 1 KiB stays in the tree, one of 2 KiB fills a page alone, the metadata of every file is a third larger because the key is in the index too, and a scan in the order of the keys, which listing a directory and the garbage collection do, takes 4 to 5 times as long (69 to 139 ms against 17 to 25 for 40,000 to 69,000 rows).
- With pages of 16 KiB a value of 4 KiB, the most common size of a write, is just over what stays in the tree and takes a page of 16 KiB.

Neither is better than a lower threshold on the table as it is, which stays within 1.3 times the keys and values at every size.
