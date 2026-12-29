# Benchmark on EC2, 2026-12-18 to 2026-12-24

For what the numbers mean to someone who chooses a file system, see [comparison.md](comparison.md). This is the record of the runs.

The first run of the plan in [bench-plan.md](bench-plan.md), with the scripts in [`bench/`](../bench/README.md). What was run, what came out, what went wrong, and what to look into next. `nfs4s3` was measured again a day later, after the changes that the first run led to: [`nfs4s3` again](#nfs4s3-again-2026-12-19), and once more after the next ones, with a standby that takes over: [2026-12-20](#nfs4s3-again-2026-12-20). On 2026-12-22 it ran beside the NFS server of Linux, with NFSv4.2 and with its memory recorded: [2026-12-22](#nfs4s3-again-2026-12-22-beside-the-nfs-server-of-linux). The other file systems ran on the same instances the night after: [2026-12-23](#the-other-file-systems-2026-12-23-on-the-same-instances). On 2026-12-24 `nfs4s3` alone ran beside its own server of the day before, and through FUSE: [2026-12-24](#nfs4s3-again-2026-12-24-beside-the-server-of-the-day-before-and-through-fuse).

## Setup

- Server `m7gd.xlarge`, client `c7g.xlarge`, one availability zone of `ap-northeast-1`, Ubuntu 26.04.1 (kernel 7.0.0-1021-aws), fio 3.41.
- `nfs4s3` built from the branch of the scripts (`3193fd3` for `full`), with the size label of [ADR 0014](ADR/0014-opentelemetry-metrics.md) §8, 1 GiB of memory cache and 10 GiB of disk cache; ZeroFS 2.3.7 with the same cache sizes; mount-s3 1.26.0.
- Two runs: `full` (the targets that do not wait for S3, EFS and the local volume; jobs of 60 s, three repetitions, files of 8 GiB, 10,000 small files, the tree of Linux 6.8) and `sync` (the targets that wait for S3 on every change; jobs of 30 s, one repetition, files of 128 MiB, 200 small files, no tree).
- Not run: `variations` (`nconnect=4`, `--read-ahead 0`).

The summaries of the runs are in `bench/results/20261218-163058-full/` and `bench/results/20261218-153311-sync/`. The raw output of fio and the metrics (230 MB) are not in the repository.

## What an acknowledged change means

The targets are comparable only where this is the same.

| When a change is acknowledged it is | Targets |
|---|---|
| in S3, in several zones | `nfs4s3`, `zerofs-nfs-sync` (ZeroFS with `sync_writes`) |
| in EFS, in several zones | `efs` |
| not yet in S3 | `nfs4s3-async-all`, `zerofs-nfs`, `zerofs-9p` |
| in S3 once the file is closed | `mountpoint`, `mountpoint-cache` |
| on an EBS volume, in one zone | `gp3`, capped at its baseline of 125 MiB/s and 3,000 IOPS |

## Results

### Where every change waits for S3 (`sync`)

| | `nfs4s3` | `zerofs-nfs-sync` |
|---|---:|---:|
| Random write with fsync, 1 job, IOPS (p50) | 24 (40 ms) | 3 (116 ms) |
| Random write with fsync, 16 jobs, IOPS | 162 | 12 |
| Random write without fsync, IOPS | 10,951 | 518 |
| Sequential write, 1 job, MiB/s | 158 | 8 |
| 200 small files created, 1 job, s | 16.7 | 180 |
| 200 small files removed, 1 job, s | 8.5 | 114 |
| Start after the writes, s | 2.4 | 3.7 |

With the same promise `nfs4s3` is 8 to 20 times faster than ZeroFS. `efs`, which also answers when the data is in several zones, does 116 IOPS (8.6 ms) with one job and 1,865 with 16: an S3 `PUT` takes 35 ms, and that is the floor of `nfs4s3` here.

The settings of `nfs4s3`, each changed alone:

| Setting | Effect |
|---|---|
| `--commit-pipeline 8` | fsync with 16 jobs: 162 → 243 IOPS. Nothing else changes |
| `--async namespace` | 200 small files created in 8.7 s (16.7), removed in 0.2 s (8.5). fsync is as before |
| `--flush-interval 2s`, `10s` | no difference seen; the buffered job writes a file of 16 MiB, which may not be a case where the interval matters |

### Where nothing waits for S3 (`full`)

Medians of three repetitions.

| | `nfs4s3-async-all` | `zerofs-nfs` | `zerofs-9p` | `efs` |
|---|---:|---:|---:|---:|
| Random write with fsync, 1 job, IOPS | 245 | 489 | 4 | 116 |
| Random write with fsync, 16 jobs, IOPS | 1,689 | 1,768 | 19 | 1,865 |
| Random write without fsync, IOPS | 58,758 | 36,438 | 2,279 | 2,202 |
| Sequential write, 1 job, MiB/s | 246 | 203 | 24 | 462 |
| Sequential write, 4 jobs, MiB/s | 261 | 228 | 29 | 569 |
| Random read 4k, depth 16, IOPS | 3,562 | 2,045 | 15 | 7,128 |
| Random read 64k, depth 16, MiB/s | 211 | 116 | 1 | 357 |
| Sequential read from S3, 1 job, MiB/s | 78 | 106–150 | 134–148 | 169 |
| Sequential read from S3, 4 jobs, MiB/s | 194–200 | 125–138 | 92–95 | 542 |
| 10,000 small files created, 1 job, s | 37.6 | 19.2 | 95.4 | 80.1 |
| 10,000 small files listed, s | 6.8 | 12.4 | 20.6 | 6.5 |
| 10,000 small files removed, s | 11.3 | 15.0 | 8.3 | 33.9 |
| Linux tree unpacked, s | 464 | 497 | 299 | 1,569 |
| Linux tree, `git add`, s | 1,120 | 875 | 1,332 | 1,486 |
| Linux tree, `git status`, s | 17 | 55 | 37 | 12 |
| Linux tree removed, s | 204 | 174 | 181 | 623 |
| Start after the writes, s | 40.5 | 1.6 | 1.6 | |

Mountpoint, which only creates and reads whole files: 977 MiB/s written and 1,114 MiB/s read sequentially with one job, 10 random reads per second without its cache, 0.33 s per small file created.

- The tree of Linux 6.8, some 85,000 files, went through on `nfs4s3` with `--async all` and on ZeroFS in about half an hour each, and `fsck --verify-data` found nothing afterwards. That is what the large tree was run for.
- Writing, `nfs4s3` with `--async all` and ZeroFS over NFS are level. ZeroFS over 9P is far behind in everything but the tree.
- Reading from S3 is where `nfs4s3` is weakest: see below.

### The sequential reads of `nfs4s3` are labelled wrongly

The table above says "from S3" and not "cold" or "warm", because for `nfs4s3` the labels of the jobs are not what happened:

- The random reads run before the sequential ones on the file of the one-job read, and in their first repetition they fetched all of it (13,716 ranges of 1 MiB for a file of 8 GiB). So `seq-read-j1-cold`, 589 MiB/s, read from the cache.
- The files of the one-job and of the four-job read are 16 GiB together and the cache is 11. Each "warm" read found its file evicted by the other. So `seq-read-j1-warm`, 78 MiB/s, and both four-job reads, about 200 MiB/s, read from S3.

This is changed since: every read phase starts on a server that has kept nothing, the cold random read is one job, and the warm ones follow a read of the whole file (`bench/README.md`). The numbers of this run are from before that.

### The requests to S3, as `nfs4s3` saw them

| Request | Size | Median |
|---|---|---:|
| `PUT` | up to 64 KiB | 36 ms |
| `PUT` | up to 1 MiB | 38–42 ms |
| `PUT` | up to 16 MiB | 100–115 ms |
| `PUT` | more | 290–550 ms |
| `GET` of a range of 1 MiB, until the response began | | 35–63 ms |
| `GET`, `HEAD`, `LIST`, `DELETE` of small things | | 19–25 ms |

A `PUT` takes the same time up to 1 MiB and grows with the size beyond. These are what a local test with `S3FAULT_ARGS` should imitate: one delay for all requests is not it.

## `nfs4s3` again, 2026-12-19

After the changes of [ADR 0026](ADR/0026-read-path-and-flush-cost.md) to [ADR 0029](ADR/0029-merge-small-segments.md). Only the `nfs4s3` targets ran; the numbers of the other targets are those of the day before, on the same instances, which were stopped in between. A difference of a tenth between the days may be the day.

| Run | What | Time |
|---|---|---:|
| `small` | six settings: with and without the merging of small segments, `--inline-threshold 900`, each with and without `--async all`; a tree of 4,463 files (git 2.45.0) that is kept and read after a restart | 135 min |
| `sync` | the five settings of `nfs4s3` that wait for S3 | 49 min |
| `full` | `nfs4s3-async-all` | 76 min |
| `writes` | the random writes of `full` and the start after them, with the default threshold and with 900 bytes, `--async all` | 39 min |

No job failed, and `fsck --verify-data` found no problem on any target. The summaries are in `bench/results/20261219-*`.

### Where every change waits for S3

Nothing changed, as it should not: the time is the round trips to S3.

| | 2026-12-18 | 2026-12-19 |
|---|---:|---:|
| Random write with fsync, 1 job, IOPS | 24 | 24 |
| Random write with fsync, 16 jobs, IOPS | 162 | 162 |
| The same with `--commit-pipeline 8` | 243 | 259 |
| Random write without fsync, IOPS | 10,951 | 10,223 |
| Sequential write, 1 / 4 jobs, MiB/s | 158 / 177 | 155 / 181 |
| 200 small files created, 1 job, s | 16.7 | 17.2 |
| Start after the writes, s | 2.4 | 2.3 |

The sequential read of a file of 128 MiB right after a start is 152 MiB/s with one job and 271 with four. The run of the day before has no number for that.

### Where nothing waits for S3 (`--async all`)

Medians of three repetitions.

| | 2026-12-18 | 2026-12-19 |
|---|---:|---:|
| Random write with fsync, 1 job, IOPS | 245 | 2,300 |
| Random write with fsync, 16 jobs, IOPS | 1,689 | 4,165 |
| Random write without fsync, IOPS | 58,758 | 58,589 |
| Sequential write, 1 / 4 jobs, MiB/s | 246 / 261 | 278 / 263 |
| Sequential read from S3, 1 job, MiB/s | 78 | 270 |
| Sequential read from S3, 4 jobs, MiB/s | 194–200 | 450 |
| Sequential read again, 1 / 4 jobs, MiB/s | | 592 / 592 |
| Random read 4k, depth 1, right after a start, IOPS | | 11 |
| Random read 64k, depth 1, right after a start, IOPS | | 14 |
| Random read 4k, depth 1 / 16, the file read before, IOPS | | 2,967 / 9,422 |
| Random read 64k, depth 16, the file read before, MiB/s | | 518 |
| 10,000 small files created, 1 job, s | 37.6 | 36.3 |
| 10,000 small files listed, s | 6.8 | 10.9 |
| 10,000 small files removed, s | 11.3 | 11.3 |
| Linux tree unpacked, s | 464 | 506 |
| Linux tree, `git add`, s | 1,120 | 714 |
| Linux tree, `git status`, s | 17 | 18 |
| Linux tree removed, s | 204 | 190 |
| Start after the writes, s | 40.5 | 62.4 |

- Items 1 to 3 of the list below are done: reading from S3 is 2.3 to 3.5 times as fast, a write with `fsync` 2.5 to 9 times.
- The random reads of the day before were 3,562 IOPS (4k, depth 16) and 211 MiB/s (64k), on caches that were filled in part: they compare with neither row.
- **A random read right after a start takes 90 ms**: one `GET` of a block of 1 MiB, 89 ms on average, for 4 KiB. Mountpoint does 10 a second without its cache. Not looked into.
- **The start after the writes got longer**, item 4 below: the database was 1.70 GB, its restore took 44 s, and the snapshot that a start uploads for its new generation the rest. More writes with `fsync` in the same time leave more inline data. See the next table.
- Listing 10,000 files took 4 s longer. Not looked into; the day before said it is likely the client.

### The inline threshold, where nothing waits for S3

The random writes of `full` (a file of 256 MiB, three repetitions of 60 s with `fsync` and one and 16 jobs, and without), `--async all`:

| | `--inline-threshold` 4 KiB | 900 bytes |
|---|---:|---:|
| Metadata database after the writes | 1.33 GB | 64 MB |
| Start after the writes, s | 51.4 | 3.3 |
| Random write with fsync, 1 job, IOPS | 2,250 | 2,852 |
| Random write with fsync, 16 jobs, IOPS | 4,371 | 10,361 |
| Random write without fsync, IOPS | 63,417 | 54,911 |
| Sequential write, 1 job, MiB/s | 252 | 283 |

With the default, every write of 4 KiB goes into the database, and the file of the database keeps the size it once had. Where every change waits for S3 the lower threshold costs a writer that syncs alone half its rate (next table); here it costs a tenth of the writes without `fsync`, and gives a start of 3 s for one of 51.

### Small files that are read after a restart

A tree of 4,463 files, 16 at a time, one run each. *Merge* is the merging of small segments by the garbage collection, here every 30 s so that it has run before the files are read.

| | no merge | merge | merge, 900 bytes | `--async all`, no merge | merge | merge, 900 bytes |
|---|---:|---:|---:|---:|---:|---:|
| Unpacking the tree, s | 1,037 | 1,106 | 1,177 | 24.5 | 22.3 | 21.5 |
| Reading it after a restart, s | 4.7 | 1.8 | 1.7 | 2.4 | 1.8 | 1.6 |
| Reading it again, s | 1.6 | 1.7 | 1.5 | 1.8 | 1.7 | 1.5 |
| Segments in use at the end | 1,426 | 45 | 29 | 631 | 37 | 36 |
| Random write with fsync, 1 job, IOPS | 24 | 23 | 13 | 3,740 | 3,750 | 3,747 |
| Random write with fsync, 16 jobs, IOPS | 165 | 162 | 160 | 8,333 | 8,399 | 12,553 |
| Start after the writes, s | 1.5 | 1.5 | 1.0 | 4.6 | 4.3 | 1.2 |

- With the merge, reading the files from S3 takes what reading them from the cache takes. The gain is smaller than in the local runs (33 to 8 s), where a request took 40 ms: here a `GET` of a small range takes 25 to 30.
- Where every file waits for S3, a file takes 0.23 to 0.26 s to write whatever the setting.

### What went wrong this time

| What | Effect | State |
|---|---|---|
| **The merge committed each file by itself**, one after the other, each commit waiting for S3 | in the first `full`, a run of the garbage collection took 12 minutes for 5,351 files; the commit loop was busy all the time, and the client, whose changes do not wait for S3, waited for it: `SETATTR` took 5.0 ms (0.7 the day before), unpacking the Linux tree 1,964 s (464) | the commits of a merge run 64 at a time and share uploads: the same run takes 58 s, the tree 506 s. `full` was run again, and the numbers above are from that run. The local runs had too few files to show it |
| A start with a database of 1.8 GB takes 66 s, and `server.sh` waited 60 | in the first `full` the sequential read with one job was skipped | it waits 300 s |
| The instances were started again and not made again | `/data`, the directory of the metrics and the timer that stops the instances had to be set up by hand | no difference seen in the numbers of `sync` |
| The estimate was 5 hours | it took 6.5 with the run that was made twice; unpacking 4,463 files where each waits for S3 takes 17 minutes | |

### What to look into next, after this run

- **The start with a large database.** 62 s with 1.7 GB: the restore, and then a snapshot of all of it for the new generation. A lower `--inline-threshold` keeps the database small (3.3 s); whether that becomes the default is not decided.
- **The commit loop holds up changes that do not wait for it.** With 20 commits a second instead of 8, a `SETATTR` with `--async all` took 5 ms instead of 0.7. The merge no longer causes that many, but any writer that syncs does. Since changed, and measured locally only: [ADR 0030](ADR/0030-apply-during-uploads.md).
- **A random read from S3 fetches 1 MiB for 4 KiB**, 90 ms.
- `--commit-pipeline 8` still gives 259 IOPS where the ceiling is far higher (item 5 below).
- `variations` has still not run.

## `nfs4s3` again, 2026-12-20

After [ADR 0030](ADR/0030-apply-during-uploads.md) (changes that do not wait for S3 are no longer held up by an upload), [ADR 0031](ADR/0031-standby.md) (a standby) and [ADR 0032](ADR/0032-chain-of-generations.md) (a start no longer uploads the database before it serves). Only `nfs4s3` ran, on the same instances, started again. A difference of a tenth between the days may be the day.

| Run | What | Time |
|---|---|---:|
| `full` | `nfs4s3-async-all` | 62 min |
| `writes` | the random writes of `full` with the default threshold and with 900 bytes, `--async all`; then the server is killed and started three times, and three times a standby takes over | 44 min, and 25 min for the first setting again |
| `sync` | the five settings of `nfs4s3` that wait for S3 | 47 min |
| `takeover.sh` | the server is replaced 15 times while a client has it mounted | 15 min |

No job failed, and `fsck --verify-data` found no problem on any target. The summaries are in `bench/results/20261220-*`.

### A standby that takes over

After the random writes of `writes`, with nothing mounted. The server is killed (`SIGKILL`) and started on an empty local directory; then a standby is started, given 12 s after it has its copy, the server is killed, and the standby is told to take over (`SIGUSR1`). The time is until the NFS port answers, looked at every 0.1 s.

| | `--inline-threshold` 4 KiB | 900 bytes |
|---|---:|---:|
| Metadata database | 1.31 GB | 63 MB |
| Start after a kill, s | 37.5, 28.3, 28.0, 34.1, 27.2, 27.3 | 2.6, 1.6, 1.6 |
| of that, the restore, s | 26.5 to 37.3 | 1.1 to 2.1 |
| A standby until it has its copy, s | 26.4, 25.8, 28.5, 26.8 | 1.7, 1.5, 1.5 |
| **A standby takes over, s** | **0.55, 0.55, 0.55, 0.44** | **0.44, 0.54, 0.44** |
| The snapshot of the new generation, in the background, s | 8.1 to 8.2 (1.18 GB) | |

- **The takeover does not grow with the database**: half a second with 63 MB and with 1.31 GB, of which 0.40 to 0.46 s are in the server. A start without a standby takes 27 to 38 s with 1.31 GB, nearly all of it the restore.
- A standby that is started needs the time of a restore before it is of use.
- **No client was mounted** here, and the standby had nothing left to apply (`caught up` in 0.2 ms). With a client: [the next section](#a-takeover-with-a-client).
- The first setting ran twice, because the takeovers of its first run stopped after one: see below.

### A takeover with a client

`bench/takeover.sh`: `nfs4s3` with its defaults, a small file system (a database of 0.5 MB), mounted by the client all the time. The server is killed at a time both instances know, and started again or replaced by a standby that was started 40 s before. Meanwhile the client

- does nothing, and creates a file 0.3 s after the kill (*idle*);
- reads 4 KiB at random places of four open files of 16 MiB without its page cache, and opens and closes small files, 1,100 operations a second (*read*);
- does the same, and two threads append 4 KiB with `fsync` to open files, and one creates, renames and removes files, 30 changes a second (*read and write*).

Seconds from the kill; two rounds of a start, three of a standby.

| Client | Server | The port answers after | The client goes on after |
|---|---|---|---|
| idle | started again | 0.79, 0.67 | 3.41, 3.41 |
| idle | a standby | 0.45, 0.45, 0.45 | 3.42, 3.42, 3.42 |
| read | started again | 0.59, 0.59 | 3.14, 3.15 |
| read | a standby | 0.48, 0.48, 0.48 | 3.15, 3.15, 3.18 |
| read and write | started again | 1.90, 1.80 | 3.10, 3.15 |
| read and write | a standby | 1.45, 1.55, 1.45 | 3.28, 3.29, 3.22 |

- **The client goes on 3.1 to 3.4 s after the kill, whatever it does and however the server came back.** The server answers after 0.5 to 1.9 s; the rest is the client. It is most likely the 3 s that the Linux client waits before it connects again after a connection was refused: the idle client, whose first request came 0.3 s after the kill, waited 3.1 s from there. Not verified in the client. A server that is back within 3 s is as good as one that is back at once.
- **No operation failed** in 15 rounds, 550,000 operations: the applications saw a wait. The ten files that were appended to hold exactly the blocks whose `fsync` returned. `fsck --verify-data`: 0 problems.
- **Opens and locks are not what takes the time**: the readers held four files open, the writers two more, and the grace period (90 s at most) ended as soon as the one client had reclaimed.
- **With a client that writes, the takeover itself takes a second longer**: 1.4 to 1.5 s in the standby against 0.4. Applying what it was behind takes 0.12 to 0.14 s of that (60 transactions of the last interval); 0.9 s lie between the start of the replication and the end of the takeover, against 0.1 s with an idle client. Not looked into; it is inside the 3 s of the client.
- With this small database a start is as fast as a standby. What a standby saves is the restore, [above](#a-standby-that-takes-over): 27 to 38 s for 1.3 GB, which a client would wait in full.
- One client, one mount. Not measured: several clients, locks that are held, a client that writes without `fsync` and has data to send again.

### Where nothing waits for S3 (`--async all`)

Medians of three repetitions.

| | 2026-12-18 | 2026-12-19 | 2026-12-20 |
|---|---:|---:|---:|
| Random write with fsync, 1 job, IOPS | 245 | 2,300 | 2,372 |
| Random write with fsync, 16 jobs, IOPS | 1,689 | 4,165 | 4,432 |
| Random write without fsync, IOPS | 58,758 | 58,589 | 68,252 |
| Sequential write, 1 / 4 jobs, MiB/s | 246 / 261 | 278 / 263 | 269 / 272 |
| Sequential read from S3, 1 / 4 jobs, MiB/s | 78 / 194–200 | 270 / 450 | 283 / 545 |
| Sequential read again, 1 / 4 jobs, MiB/s | | 592 / 592 | 584 / 592 |
| Random read 4k, depth 1, right after a start, IOPS | | 11 | 14 |
| Random read 64k, depth 1, right after a start, IOPS | | 14 | 24 |
| Random read 4k, depth 1 / 16, the file read before, IOPS | | 2,967 / 9,422 | 2,999 / 10,103 |
| Random read 64k, depth 16, the file read before, MiB/s | | 518 | 551 |
| 10,000 small files created, 1 job, s | 37.6 | 36.3 | 16.8 |
| 10,000 small files created, 8 jobs, s | | | 9.1 |
| 10,000 small files listed, s | 6.8 | 10.9 | 4.0 |
| 10,000 small files removed, s | 11.3 | 11.3 | 7.3 |
| Linux tree unpacked, s | 464 | 506 | 224 |
| Linux tree, `git add`, s | 1,120 | 714 | 515 |
| Linux tree, `git status`, s | 17 | 18 | 17 |
| Linux tree removed, s | 204 | 190 | 148 |
| Start after the writes, s | 40.5 | 62.4 | 37.2 |

- **What changes the namespace is 1.3 to 2.3 times as fast**: creating, removing, unpacking a tree. That is what ADR 0030 was for; which operations gained was not broken down.
- Writes with `fsync` did not change: they were not waiting for the commit loop.
- **The start after the writes is the restore**: 36.4 s of 37.2, for a database of 1.36 GB. The snapshot of the new generation, 1.07 GB, was written in 8.3 s after the server had begun to serve; the day before it was part of the 62 s.
- The sequential read from S3 with four jobs is a fifth faster, and listing 10,000 files takes 4 s where it took 7 and 11. Nothing was changed for either; the day, or the client.

### Where every change waits for S3

| | 2026-12-18 | 2026-12-19 | 2026-12-20 |
|---|---:|---:|---:|
| Random write with fsync, 1 job, IOPS | 24 | 24 | 25 |
| Random write with fsync, 16 jobs, IOPS | 162 | 162 | 167 |
| The same with `--commit-pipeline 8` | 243 | 259 | 267 |
| Random write without fsync, IOPS | 10,951 | 10,223 | 11,126 |
| Sequential write, 1 / 4 jobs, MiB/s | 158 / 177 | 155 / 181 | 162 / 192 |
| 200 small files created, 1 job, s | 16.7 | 17.2 | 16.5 |
| Start after the writes, s | 2.4 | 2.3 | 1.7 |

Nothing changed, as it should not. The start is shorter by the snapshot that it no longer waits for.

### The inline threshold, where nothing waits for S3

| | `--inline-threshold` 4 KiB | 900 bytes |
|---|---:|---:|
| Metadata database after the writes | 1.31 GB | 63 MB |
| Start after the writes, s | 29.7, 28.3 | 1.6 |
| Random write with fsync, 1 job, IOPS | 2,303 | 2,872 |
| Random write with fsync, 16 jobs, IOPS | 4,467 | 10,709 |
| Random write without fsync, IOPS | 62,734 | 58,362 |
| Sequential write, 1 job, MiB/s | 280 | 318 |

As the day before, but for the start: 51.4 and 3.3 s then.

### What went wrong on 2026-12-20

| What | Effect | State |
|---|---|---|
| **The script gave the second standby the admin address of the first**, which had taken over and still held it | the takeovers of the first setting of `writes` stopped after one, and the run reports that target as failed | an address per unit; the setting was run again |
| `run.sh` was changed while it ran: bash reads a script as it goes | `full` ended with a syntax error after its last target; its results were fetched and summarized by hand. Nothing measured was affected | |
| The instances were started again and not made again | `/data`, the directory of the metrics and the timer that stops the instances were set up by hand, as the day before | |

### What to look into next, after this run

- **A start without a standby is the restore**: 27 to 38 s for 1.3 GB, 20 to 28 ms per MB. A standby saves it; a lower `--inline-threshold` keeps the database small. Whether 900 bytes becomes the default is not decided.
- **The second that a takeover takes longer when the client writes.**
- A takeover with a large database and a client, and with several clients.
- **A random read from S3 fetches 1 MiB for 4 KiB**, 70 ms.
- `--commit-pipeline 8` gives 267 IOPS where the ceiling is far higher (item 5 below).
- `variations` has still not run.

## `nfs4s3` again, 2026-12-22, beside the NFS server of Linux

After NFSv4.2 ([ADR 0035](ADR/0035-nfs42-sparse-files.md) to [0039](ADR/0039-named-attributes.md)) and [ADR 0040](ADR/0040-restore-lists-again.md), at `78fd8c7` with the scripts of `da48d1d`. New this time:

- **The baseline is the NFS server of Linux** on a gp3 volume of the server (ext4, 3,000 IOPS and 125 MiB/s, 16 threads), mounted like `nfs4s3`: `knfsd-gp3` with the export `sync`, `knfsd-gp3-async` with `async`. It replaces the local volume `gp3`, which no client reached over a network.
- **The memory of the server** is recorded every 2 s, and one target runs with `GOMEMLIMIT`.
- **`v42`**: a copy, a clone and a hole through an NFSv4.2 mount.

The instances were made again for this run. ZeroFS, EFS and Mountpoint did not run.

| Run | What | Time |
|---|---|---:|
| `sync` | `knfsd-gp3`, `knfsd-gp3-async` and the five settings of `nfs4s3` that wait for S3 | 69 min |
| `full` | `knfsd-gp3`, `nfs4s3-async-all`, and the same with `GOMEMLIMIT=1792MiB` | 220 min |
| `writes` | the random writes of `full` with the default threshold and with 900 bytes, `--async all`; kills and takeovers as on 2026-12-20 | 47 min |
| `small` | 200 small files and a tree that is read after a restart, six settings | 134 min |
| `v42` | `nfs4s3` and `nfs4s3 --async all`, mounted with `vers=4.2`, a file of 4 GiB | 11 min |
| `ab` | the jobs of `full` at a smaller size, with the server of 2026-12-20 (`7e6d0f4`) and with this one, in turns, twice each | 4 × 24 min |

No job failed, and `fsck --verify-data` found no problem on any target. The summaries are in `bench/results/20261222-*`.

### The numbers of 2026-12-20 are not reached, and it is not the server

`nfs4s3-async-all` in `full` was 3 to 22 % below 2026-12-20 in nearly every job, most where one request waits for the one before: 2,352 random reads of 4 KiB a second where there were 2,999, 0.42 ms each where it was 0.33.

So the server of that day was built and run on these instances, in turns with the one of today (`ab`: files of 2 GiB and 256 MiB, jobs of 30 s, three repetitions, a small tree):

| | `7e6d0f4` | `78fd8c7` |
|---|---:|---:|
| Random read 4k, depth 1, the file read before, IOPS | 2,541, 2,519 | 2,513, 2,485 |
| Random read 4k, depth 16, IOPS | 10,352, 10,032 | 10,407, 9,805 |
| Random read 64k, depth 1, IOPS | 1,974, 1,961 | 1,954, 1,921 |
| Sequential read from S3, 1 / 4 jobs, MiB/s | 248, 223 / 464, 441 | 244, 234 / 485, 483 |
| Random write with fsync, 1 job, IOPS | 2,039, 2,065 | 2,099, 2,035 |
| **Random write with fsync, 16 jobs, IOPS** | **5,622, 5,391** | **5,045, 4,895** |
| Random write without fsync, IOPS | 57,955, 67,621 | 70,375, 58,671 |
| Sequential write, 1 job, MiB/s | 289, 283 | 293, 246 |
| 2,000 small files created, 1 job, s | 3.91, 4.00 | 4.04, 4.32 |
| 2,000 small files removed, 1 job, s | 1.58, 1.67 | 1.69, 1.73 |
| Start after the writes, s | 23.4, 24.8 | 24.6, 24.2 |

- **The old server is as slow here as the new one**: 2,541 reads a second, not 2,999. The difference between the days is the instances, which were made again, or the day. What it is in them was not looked into.
- **Reads did not change** with NFSv4.2: within 1.5 % where the file was read before.
- **Writes with `fsync` from 16 jobs are a tenth lower**, in both turns. Not looked into.
- Creating and removing small files is about 5 % slower, which two turns do not tell from the spread.
- A comparison across days of a run is good to a fifth, not to a tenth as assumed on 2026-12-20.

### Beside the NFS server of Linux

Where every change waits (`sync`: files of 128 MiB, jobs of 30 s, one repetition). `knfsd-gp3` has a change on its volume, in one zone, when it answers; `nfs4s3` has it in S3.

| | `knfsd-gp3` | `nfs4s3` |
|---|---:|---:|
| Random write with fsync, 1 / 16 jobs, IOPS | 349 / 2,569 | 24 / 166 |
| Random write without fsync, IOPS | 31,991 | 10,643 |
| Sequential write, 1 / 4 jobs, MiB/s | 323 / 338 | 162 / 205 |
| Random read 4k, depth 1 / 16, the file read before, IOPS | 5,847 / 60,674 | 2,840 / 10,413 |
| Random read 64k, depth 16, the file read before, MiB/s | 590 | 562 |
| Sequential read after a restart, 1 / 4 jobs, MiB/s | 282 / 571 | 160 / 259 |
| 200 small files created, 1 / 8 jobs, s | 0.80 / 0.92 | 16.7 / 4.9 |
| 200 small files removed, s | 0.19 | 8.3 |
| Start after the writes, s | 0.27 | 1.5 |

The writes are the price of S3, as known: a write with `fsync` takes 41 ms there and 2.9 ms on the volume. With the export `async`, the NFS server of Linux did 5,301 and 48,742 writes with `fsync` a second, and 107,035 without.

`full` (files of 8 GiB, three repetitions, medians). **The two do not promise the same here**: `knfsd-gp3` still waits for its volume on every change, `nfs4s3 --async all` waits for nothing. `knfsd-gp3-async` was not in `full`.

| | `knfsd-gp3` | `nfs4s3-async-all` | with `GOMEMLIMIT` | 2026-12-20 |
|---|---:|---:|---:|---:|
| Random write with fsync, 1 job, IOPS | 351 | 2,060 | 2,013 | 2,372 |
| Random write with fsync, 16 jobs, IOPS | 2,630 | 4,126 | 4,374 | 4,432 |
| Random write without fsync, IOPS | 31,594 | 58,763 | 59,294 | 68,252 |
| Sequential write, 1 / 4 jobs, MiB/s | 126 / 126 | 246 / 257 | 285 / 264 | 269 / 272 |
| Sequential read after a restart, 1 / 4 jobs, MiB/s | 127 / 127 | 255 / 464 | 253 / 518 | 283 / 545 |
| Sequential read again, 1 / 4 jobs, MiB/s | 592 / 592 | 592 / 592 | 591 / 592 | 584 / 592 |
| Random read 4k, depth 1, right after a start, IOPS | 1,340 | 12 | 13 | 14 |
| Random read 64k, depth 1, right after a start, IOPS | 1,000 | 15 | 16 | 24 |
| Random read 4k, depth 1 / 16, the file read before, IOPS | 5,688 / 59,074 | 2,352 / 9,836 | 2,409 / 9,848 | 2,999 / 10,103 |
| Random read 64k, depth 1, the file read before, IOPS | 4,342 | 1,863 | 1,846 | 2,200 |
| Random read 64k, depth 16, the file read before, MiB/s | 590 | 532 | 520 | 551 |
| 10,000 small files created, 1 / 8 jobs, s | 54.3 / 13.5 | 20.6 / 10.5 | 21.2 / 10.7 | 16.8 / 9.1 |
| 10,000 small files listed, s | 1.7 | 4.9 | 5.1 | 4.0 |
| 10,000 small files removed, s | 22.6 | 9.1 | 9.5 | 7.3 |
| Linux tree unpacked, s | 1,153 | 262 | 270 | 224 |
| Linux tree, `git add`, s | 1,044 | 551 | 552 | 515 |
| Linux tree, `git status`, s | 3.6 | 18.9 | 19.2 | 17 |
| Linux tree removed, s | 432 | 178 | 178 | 148 |
| Start after the writes, s | 0.27 | 39.3 | 42.5 | 37.2 |

- **Reading a file that the server has is where `nfs4s3` is behind**, and that does not depend on what is promised: 0.42 ms a request where the NFS server of Linux takes 0.18, and a sixth of its throughput with 16 requests under way (9,836 against 59,074). With 64 KiB and 16 requests it is within a tenth.
- **Listing and `git status` take three to five times as long.**
- Reading from S3 is twice to four times as fast as reading from the volume, which is capped at 125 MiB/s; a single random read from S3 right after a start takes 68 to 82 ms, as before.
- The start after the writes is the restore of a database of 1.43 GB: 33 to 38 s of the 39.

### The memory of the server, and `GOMEMLIMIT`

Resident memory, the most during a job, in MiB. 1 GiB of memory cache, `--buffer-limit 256MiB`; the limit is twice the write buffer, the cache and 256 MiB more: 1,792 MiB.

| | no limit | `GOMEMLIMIT=1792MiB` |
|---|---:|---:|
| Sequential writes, 1 / 4 jobs | 1,453 / 1,542 | 1,407 / 1,433 |
| Random writes with fsync, 16 jobs | 5,169 | 1,946 |
| Random writes without fsync | 4,976 | 1,856 |
| Reads from S3, sequential and random | 2,730 to 3,257 | 1,814 to 2,084 |
| Reads of a file read before | 2,308 to 2,381 | 1,772 to 1,804 |
| The whole run, by the high-water mark of the kernel | 5,272 | 3,731 |

- **Without a limit the server takes five times the cache under random writes.** In `writes` it was 5,809 MiB with the default threshold and 2,137 with 900 bytes; in `sync`, where every change waits for S3 and the files have 128 MiB, it stayed below 1 GB.
- **The limit costs nothing that shows**: the jobs differ by −2 to +16 %, the small files and the tree by 0 to 8 %.
- **The limit does not hold for a few seconds after a start.** At every start for the reads, within six seconds of the first request, the high-water mark went to 2.8 GB, once to 3.7, between two samples that were below 2.5; and once to 3.1 GB during the random writes. What allocates then was not looked into. A limit of the machine or of a container set at `GOMEMLIMIT` would kill the server there.

### The inline threshold, where nothing waits for S3

`writes`, as on 2026-12-20:

| | `--inline-threshold` 4 KiB | 900 bytes |
|---|---:|---:|
| Metadata database after the writes | 1.37 GB | 60 MB |
| Start after the writes, s | 33.2 | 1.6 |
| Start after a kill, s | 40.1, 29.9, 29.0 | 2.1, 1.6, 1.6 |
| A standby until it has its copy, s | 28.1, 28.3, 28.5 | 1.5, 1.3, 1.5 |
| A standby takes over, s | 0.44, 0.44, 0.55 | 0.44, 0.55, 0.55 |
| Random write with fsync, 1 job, IOPS | 1,924 | 2,447 |
| Random write with fsync, 16 jobs, IOPS | 4,265 | 10,146 |
| Random write without fsync, IOPS | 62,073 | 55,000 |
| Random read 4k, depth 1, after a restart / again, IOPS | 2,127 / 2,596 | 2,631 / 2,841 |
| Sequential read after a restart, MiB/s | 228 | 270 |
| 1,000 small files removed, s | 0.82 | 2.22 |
| Most memory of the server, MiB | 5,809 | 2,137 |

`small` (200 small files; a tree of 4,463 files that is read after a restart), with the default / with 900 bytes:

| | every change waits for S3 | `--async all` |
|---|---:|---:|
| 200 small files created, 1 job, s | 16.5 / 23.7 | 0.72 / 0.72 |
| 200 small files created, 8 jobs, s | 5.0 / 5.2 | 0.72 / 0.72 |
| The tree unpacked, s | 1,012 / 1,082 | 13.8 / 13.6 |
| The tree read after a restart, s | 2.19 / 1.77 | 2.00 / 1.84 |
| Start after the writes, s | 1.26 / 0.83 | 3.61 / 0.77 |

- As on the days before, and now with the memory: **with 900 bytes the server takes a third of the memory** under small writes that are synced, starts in 2 s instead of 30 to 40, and does 2.4 times as many of them from 16 jobs.
- **What 900 bytes costs**: a writer that creates small files alone and waits for S3 takes 119 ms a file instead of 82, because the data is one more upload (with 8 writers 5 %, a tree 7 %); a tenth of the buffered random writes; and removing files after the random writes took 2.2 s instead of 0.8, which was not looked into.
- The small files of `small` took what they took on 2026-12-19 (17.5 and 23.7 s then); the tree is unpacked faster than then, in 13.6 s against 21.5 with `--async all`.

### What NFSv4.2 adds, on S3

`v42`: a file of 4 GiB, written and committed, then through `vers=4.2`:

| | every change waits for S3 | `--async all` |
|---|---:|---:|
| `copy_file_range` of the file, s | 9.0 | 9.6 |
| `cp --reflink=always` of the file, s | 0.55 | 0.34 |
| A hole punched into the second quarter of the copy (1 GiB), and `SEEK_HOLE` and `SEEK_DATA` around it, s | 0.35 | 0.09 |

- **The copy is made in S3**: four `COPY` of 2.2 to 2.4 s each and no `WRITE` from the client, 430 to 450 MiB/s where the client writes 170 and 290.
- The clone is one `CLONE` of 0.26 to 0.33 s.
- The copy and the clone were compared with the file, and the clone again after the hole was punched into the copy: equal.

### What went wrong on 2026-12-22

| What | Effect | State |
|---|---|---|
| **`knfsd-gp3-async` was not in `full`** | the only run with large files compares `nfs4s3 --async all` with a server that waits for its volume | for the next run |
| The session of the account ended 40 minutes after the first run began | none: a new login before it ended, and `run.sh` waits for credentials since this run | |
| The memory table has empty cells | a job shorter than the 2 s between two samples has none | |

### What to look into next, after this run

- **A read of what the server has takes 0.42 ms, a `READ` of the NFS server of Linux 0.18**; with 16 requests under way it does a sixth.
- **Listing a directory and `git status`**, three to five times the NFS server of Linux.
  - Looked into on 2026-12-23, in a virtual machine: the `ls` of Ubuntu 26.04 (uutils) reads the whole directory before it looks at a file, and the NFS client then sends one `LOOKUP` for each file, to any server (see the known issues). The listing is therefore the time of one request, 10,000 times; with GNU `ls` on the same client it is 12 requests. `git status` sends one `LOOKUP` a file to both servers, from up to 20 threads.
- **The memory above `GOMEMLIMIT` in the seconds after a start.**
- Writes with `fsync` from 16 jobs, a tenth lower than with the server of 2026-12-20.
- Whether 900 bytes becomes the default of `--inline-threshold` is still not decided. For it: the start, the memory, the synced writes. Against it: the lone writer of small files that waits for S3.
- ZeroFS, EFS and Mountpoint on these instances, and `knfsd-gp3-async` in `full`; `variations` has still not run.

## The other file systems, 2026-12-23, on the same instances

ZeroFS, EFS and Mountpoint, and the NFS server of Linux with the export `async`, on the instances of 2026-12-22 and with its scripts, from 01:08 to 10:06 (the directories of the results are named in UTC, `20261222-16*` and `20261222-22*`). The client is Ubuntu 26.04 with the kernel 7.0, as the day before.

| Run | What | Time |
|---|---|---:|
| `sync` | `zerofs-nfs-sync` | 19 min |
| `full` | `knfsd-gp3-async`, `zerofs-nfs`, `zerofs-9p`, `efs`, `mountpoint`, `mountpoint-cache` | 369 min |
| `variations` | `nfs4s3`, with `nconnect=4`, and without the read-ahead of the client | 149 min |

No job failed. The columns of `nfs4s3` below are those of 2026-12-22, half a day earlier on the same instances.

### What each promises

`nfs4s3 --async all`, ZeroFS and the export `async` answer before the change is in S3 or on the volume. EFS answers when it is in several zones. Mountpoint has a file in S3 when it is closed, and cannot change one.

### Large files, 8 GiB

| | `nfs4s3 --async all` | ZeroFS, NFS | ZeroFS, 9p | EFS | Mountpoint | with its cache | NFS of Linux, `async` |
|---|---:|---:|---:|---:|---:|---:|---:|
| Random read, 4 KiB, one at a time, IOPS | 2,352 | 295 | 738 | 441 | 12 | 209 | 5,483 |
| the same, 16 under way | 9,836 | 1,954 | 799 | 33,113 | 11 | 212 | 58,346 |
| Random read, 64 KiB, 16 under way, MiB/s | 532 | 115 | 46 | 357 | 0.7 | 14 | 590 |
| Random read right after a start, 4 KiB, one at a time, IOPS | 12 | 10 | 12 | 336 | 10 | 9 | 1,341 |
| Sequential read after a start, one job, MiB/s | 255 | 132 | 150 | 153 | 1,171 | 147 | 127 |
| the same, four jobs | 464 | 129 | 94 | 550 | 1,085 | 144 | 127 |
| Sequential read again, four jobs, MiB/s | 592 | 312 | 160 | 561 | 1,276 | 127 | 592 |
| Sequential write, one job, MiB/s | 246 | 193 | 27 | 557 | 1,045 | 1,038 | 124 |
| the same, four jobs | 257 | 248 | 29 | 568 | 999 | 984 | 125 |
| Random write with `fsync`, one job, IOPS | 2,060 | 431 | 4 | 115 | | | 5,457 |
| the same, 16 jobs | 4,126 | 1,880 | 17 | 1,839 | | | 48,122 |
| Random write, buffered, IOPS | 58,763 | 34,771 | 2,371 | 2,059 | | | 104,983 |

- **Among those on S3, `nfs4s3` reads what it has three to twelve times as fast as ZeroFS** and writes with `fsync` twice to five times as fast. A single read from S3 right after a start costs all of them the same, 80 to 100 ms.
- **Mountpoint is for another use**: whole files, read or written in order, at 1 GiB/s. A random read goes to S3 every time, with the cache from the second time on not; it does not write into a file.
- **EFS reads with 16 requests under way three times as fast as `nfs4s3`** (33,113 against 9,836), and writes large files twice as fast. One request at a time it is five times slower, 2.3 ms.
- The export `async` of the NFS server of Linux reads like the export `sync` of the day before, and writes with `fsync` 15 to 18 times as fast as it: with 16 jobs that is twelve times `nfs4s3 --async all`.

### Small files and a tree

10,000 files of 4 KiB (1,000 on Mountpoint), and the source tree of Linux. Seconds.

| | `nfs4s3 --async all` | ZeroFS, NFS | ZeroFS, 9p | EFS | Mountpoint | with its cache | NFS of Linux, `async` |
|---|---:|---:|---:|---:|---:|---:|---:|
| Create, one job | 20.6 | 21.4 | 98.0 | 83.3 | 321 | 245 | 8.0 |
| List | 4.9 | 12.3 | 20.9 | 7.7 | 0.2 | 0.2 | 1.75 |
| Remove | 9.1 | 13.8 | 9.1 | 35.5 | 74.6 | 34.9 | 1.8 |
| Create, eight jobs | 10.5 | 17.9 | 58.4 | 15.8 | 89.1 | 45.9 | 3.6 |
| Unpack the tree | 262 | 462 | 306 | 1,622 | | | 115 |
| `git add` | 551 | 798 | 1,348 | 1,548 | | | 183 |
| `git status` | 18.9 | 53.5 | 38.7 | 12.5 | | | 3.7 |
| Remove the tree | 178 | 170 | 185 | 649 | | | 35.9 |

- **With small files and a tree `nfs4s3 --async all` is as fast as ZeroFS or faster, and three to six times as fast as EFS**, which waits for every change.
- **`git status` is the exception**: EFS 12.5 s, `nfs4s3` 18.9 s. It is one `LOOKUP` a file from up to 20 threads, and so the reads that do not scale (see below).
- **The time of the listing is the client's.** The `ls` of Ubuntu 26.04 asks about every file, one after the other (see the known issues), so the row is 10,000 times one request of each target: 0.18 ms for the NFS server of Linux, 0.49 ms for `nfs4s3`, 0.77 ms for EFS. With 200 files, which one answer holds, it was 0.04 s on all.

### ZeroFS when it waits for S3

`zerofs-nfs-sync`, with the sizes of `sync` (128 MiB, 200 files), beside `nfs4s3` as it is by default, from the day before.

| | `nfs4s3` | ZeroFS, synchronous |
|---|---:|---:|
| Random write with `fsync`, one job, IOPS | 24 | 4 |
| the same, 16 jobs | 166 | 14 |
| Random write, buffered, IOPS | 10,643 | 721 |
| Sequential write, one job, MiB/s | 162 | 7.3 |
| Sequential read after a start, one job, MiB/s | 160 | 22 |
| Random read, 4 KiB, one at a time, IOPS | 2,840 | 1,797 |
| 200 small files created, one job, s | 16.7 | 190.7 |
| 200 small files removed, s | 8.3 | 103.3 |

Where both wait for S3, `nfs4s3` writes 6 to 22 times as fast.

### The mount options of the client

`nfs4s3` by default (it waits for S3), 8 GiB.

| | default | `nconnect=4` | read-ahead of the client off |
|---|---:|---:|---:|
| Random read, 4 KiB, one at a time, IOPS | 2,271 | 2,562 | 2,593 |
| the same, 16 under way | 10,273 | 11,384 | 11,595 |
| Sequential read after a start, one job, MiB/s | 245 | 241 | 34 |
| the same, four jobs | 438 | 348 | 134 |
| Random write, buffered, IOPS | 48,418 | 52,623 | 48,058 |
| Random write with `fsync`, 16 jobs, IOPS | 164 | 159 | 161 |

- **`nconnect=4` changes a tenth, up or down.** More connections do not make the reads of what the server has scale: what holds them is in the server.
- Without the read-ahead of the client the sequential read is a seventh, and nothing gains.

### What holds the reads, found in between

Looked into on the machine of the developer while these runs went on, and then measured on the instances.

- **A read of the metadata opened a connection to the database each time, once more than two were under way.** The pool of the readers kept two connections and closed every other after its read. A `READ`, a `LOOKUP` and a `GETATTR` each read the metadata, so 16 at a time did four times one, where the NFS server of Linux does ten times.
- The statements were parsed for every read, and every read started a goroutine that watched for its cancellation.
- With the three changed, in one process with a client: 16 reads of 4 KiB at a time 100,000 a second where they were 16,000, one at a time 4,850 where it was 3,470; a `LOOKUP` with `GETATTR` 86,000 and 5,700 where they were 14,000 and 3,400. Through a client in a virtual machine, where the network of the machine holds most: reads 15 to 38 % more, writes with `fsync` 11 to 20 % more.
- The writes with `fsync` from 16 jobs, a tenth lower since 2026-12-20, did not show in the virtual machine: 8,449 and 8,537 with the server of that day, 8,328 and 8,373 with this one.

After the runs above, on the same instances: the server as it was (`c52d173`) and with the three changes ([ADR 0041](ADR/0041-reads-of-the-metadata.md)), in turns, twice each, with the profile `ab` of the day before (`bench/results/20261223-*-ab`: `010709` and `015745` without, `013233` and `022309` with).

| | without | with | |
|---|---:|---:|---:|
| Random read, 4 KiB, 16 under way, IOPS | 10,191 and 9,946 | 26,564 and 26,977 | 2.7 times |
| the same, right after a start | 10,502 and 9,959 | 26,332 and 27,024 | 2.6 times |
| Random read, 4 KiB, one at a time, IOPS | 2,554 and 2,518 | 3,056 and 3,066 | +21 % |
| Random read, 64 KiB, one at a time, IOPS | 1,991 and 1,953 | 2,248 and 2,263 | +14 % |
| the same, 16 under way | 8,897 and 8,577 | 9,445 and 9,445 | +8 %, the network |
| Random write, buffered, IOPS | 58,826 and 58,312 | 68,892 and 67,384 | +16 % |
| Random write with `fsync`, one job, IOPS | 2,116 and 2,068 | 2,262 and 2,343 | +10 % |
| the same, 16 jobs | 5,000 and 5,260 | 5,011 and 4,868 | within the spread |
| 2,000 small files created, one job, s | 3.95 and 4.38 | 3.77 and 3.73 | −10 % |
| the same, eight jobs | 2.52 and 2.55 | 1.96 and 1.97 | −22 % |
| 2,000 small files listed, s | 0.74 and 0.79 | 0.68 and 0.70 | −10 % |
| A tree unpacked, s | 2.28 and 2.27 | 1.94 and 1.95 | −15 % |
| `git status`, s | 0.43 and 0.42 | 0.35 and 0.35 | −18 % |
| Start after the writes, s | 23.8 and 24.8 | 26.8 and 24.9 | |
| Most memory of the server while reading, MiB | 2,189 | 2,197 | |

- **Reads with 16 under way are 2.7 times as fast**, and one request takes 0.33 ms where it took 0.39. The NFS server of Linux still does twice as many with 16, and takes 0.18 ms; what holds the reads now is not looked into.
- Sequential reads and writes and `git add` did not change. Nothing got slower.
- The writes with `fsync` from 16 jobs are where they were: the tenth since 2026-12-20 is something else.

Then `full` with the changes, `nfs4s3 --async all` alone, 65 minutes (`bench/results/20261223-025405-full`), beside the same target of the day before:

| | 2026-12-22 | with the changes | |
|---|---:|---:|---:|
| Random read, 4 KiB, 16 under way, IOPS | 9,836 | 25,283 | 2.6 times |
| the same, right after a start | 6,191 | 13,417 | 2.2 times |
| Random read, 4 KiB, one at a time, IOPS | 2,352 | 3,018 | +28 % |
| Random read, 64 KiB, one at a time, IOPS | 1,863 | 2,237 | +20 % |
| Random write, buffered, IOPS | 58,763 | 68,536 | +17 % |
| Random write with `fsync`, one job and 16, IOPS | 2,060 and 4,126 | 2,302 and 4,289 | +12 % and +4 % |
| Sequential read after a start, one job and four, MiB/s | 255 and 464 | 226 and 443 | |
| Sequential write, one job and four, MiB/s | 246 and 257 | 240 and 266 | |
| 10,000 small files created, one job and eight, s | 20.6 and 10.5 | 17.3 and 8.1 | −16 % and −23 % |
| listed, s | 4.9 | 3.6 | −26 % |
| removed, s | 9.1 | 7.1 | −23 % |
| The tree unpacked, s | 262 | 228 | −13 % |
| `git add`, s | 551 | 526 | |
| `git status`, s | 18.9 | 8.3 | −56 % |
| The tree removed, s | 178 | 147 | −18 % |
| Start after the writes, s | 39.3 | 46.8 | |
| Most memory of the server, MiB | 5,272 | 4,854 | |

- **`git status` takes less than half**, and less than on EFS (12.5 s): it is the `LOOKUP` from many threads.
- One request takes 0.33 ms where it took 0.42, and the listing, which is one request a file from this client, a quarter less.
- **The start after the writes took 7 s longer.** The change does not touch the restore, and starts of this database took 29 to 43 s before; not looked into.
- Right after a start, while it reads from S3, the server had more memory than the day before in some jobs (4.7 GB against 3.3 GB with four sequential readers). That it has more than it should right after a start was seen the day before and is not explained.

## `nfs4s3` again, 2026-12-24, beside the server of the day before, and through FUSE

After [ADR 0042](ADR/0042-inline-where-it-saves-a-wait.md) (what is stored inline), [ADR 0043](ADR/0043-fuse.md) with the changes of the write buffer and of the renewal of leases that came with it, and [ADR 0044](ADR/0044-leave-a-live-server-alone.md). Only `nfs4s3` ran; for the other file systems see the days before. New this time:

- **The server of 2026-12-23 ran beside the new one**, on the same instances in the same hours: `60e9c76`, the commit of the `--async all` numbers of that day, as the targets with `-old` at the end of their names. The instances were made again for this run, and numbers of two days are not compared.
- **The FUSE mount** ([ADR 0043](ADR/0043-fuse.md)): the server mounts the file system itself and the workloads run on its instance, with no network and no NFS in between, sharing its 4 CPUs and 16 GiB.

| Run | What | Commit | Time |
|---|---|---|---:|
| `full` | `nfs4s3-async-all`, the same of 2026-12-23, the same with `GOMEMLIMIT=1792MiB` | `12fefe7` | 186 min |
| `full` | the three targets through FUSE: `--async all`, the same with `GOMEMLIMIT`, the default | `3eb0b9e` | 210 min |
| `sync` | `nfs4s3`, the same of 2026-12-23, `nfs4s3` through FUSE | `3eb0b9e` | 30 min |
| `writes` | as on 2026-12-22 | `3eb0b9e` | 42 min |
| `small` | as on 2026-12-22 | `3eb0b9e` | 132 min |
| `tree` | the tree of Linux 6.8 unpacked and read after a restart, with and without the merging of small segments | `3eb0b9e` | 30 min |
| `sync`, `full` | the FUSE targets again after two changes that the runs above led to; the default mode without the tree | `556b231` | 10 + 58 + 58 + 48 min |

Between `12fefe7` and `556b231` only the FUSE front end changed. `fsck --verify-data` found no problem on any target. One step failed, stopped by hand: see [the tree where every change waits](#the-tree-where-every-change-waits-for-s3-was-stopped). The summaries are in `bench/results/20261224-*`.

### What the changes since 2026-12-23 did

`full`, `--async all`, the server of 2026-12-23 and the new one on the same instances. Median of three repetitions; reads that are not in the cache once.

| | 2026-12-23 (`60e9c76`) | new (`12fefe7`) | new, `GOMEMLIMIT` |
|---|---:|---:|---:|
| Write 4 KiB at random with `fsync`, 1 job, per second | 2,126 | 3,556 | 3,514 |
| the same, 16 jobs | 4,176 | 14,851 | 15,280 |
| Write 4 KiB at random, not synced | 64,588 | 57,688 | 57,324 |
| Read 4 KiB at random from the cache, 1 at a time | 3,165 | 3,446 | 3,423 |
| the same, 16 at a time | 26,503 | 31,008 | 30,653 |
| the same, not in the cache, 16 at a time | 14,176 | 16,488 | 16,777 |
| Read 64 KiB at random from the cache, 1 / 16 at a time | 2,284 / 9,444 | 2,409 / 9,445 | 2,345 / 9,443 |
| Write 8 GiB in sequence, 1 / 4 jobs, MiB/s | 285 / 264 | 238 / 262 | 239 / 263 |
| Read 8 GiB from S3, 1 / 4 jobs, MiB/s | 242 / 479 | 226 / 414 | 253 / 490 |
| the same from the cache | 592 / 592 | 592 / 592 | 592 / 592 |
| 10,000 small files, one job: create / list / remove, s | 18.0 / 3.6 / 8.0 | 15.1 / 3.1 / 6.6 | 15.5 / 3.2 / 6.4 |
| the same, eight jobs | 8.0 / 3.1 / 7.5 | 7.2 / 2.5 / 6.1 | 6.7 / 2.5 / 5.9 |
| Linux 6.8: unpack / `git add` / `git status` / remove, s | 241 / 500 / 8.6 / 159 | 230 / 528 / 7.7 / 141 | 221 / 514 / 7.8 / 140 |
| A start after the writes, s | 42.4 | 9.6 | 9.4 |
| The metadata database after the writes | 1.4 GB | 425 MB | 425 MB |
| Memory of the server, most of the run, MiB | 4,515 | 2,595 | 1,860 |

- **Synced writes are 1.7 times as many from one job and 3.6 times from sixteen.** With [ADR 0042](ADR/0042-inline-where-it-saves-a-wait.md) such a write to a large file is no longer stored in the metadata database: the database after the writes is a third, a start after them takes 9.6 s where it took 42, and the server needs 2.6 GiB where it needed 4.5. How much of the gain is that, and how much the write buffer that is no longer walked for every write, was not measured.
- **Reads of 4 KiB from the cache are a tenth to a sixth faster.**
- **The rest is the same.** The three repetitions of the sequential write with one job were 287, 238 and 225 MiB/s with the new server and 285, 230 and 285 with the old one: the medians differ, the runs do not. Writes that are not synced were 55,000 to 67,000 a second with the new server and 62,000 to 68,000 with the old.
- **`GOMEMLIMIT`** again costs nothing that can be seen, and the server then stays below 1.9 GiB.

The server of 2026-12-23 was within a tenth of its numbers of that day in all but the sequential write with one job (285 MiB/s where it had 240).

`sync`, where every change waits for S3, `nfs4s3` and `nfs4s3-old`: no difference. 24 and 25 synced writes a second from one job, 159 and 164 from sixteen, 162 and 161 MiB/s written in sequence, 200 small files created in 17.2 and 16.7 s.

### `writes`, `small` and `tree`

`writes` (`--async all`, the default threshold and `--inline-threshold 900`): 3,400 to 3,500 synced writes a second from one job and 15,000 to 15,400 from sixteen, as in `full`; the database after them is 75 to 77 MB with either setting, and a start after a kill takes 2.0 to 3.0 s. A standby had its copy 1.7 s after its start and took over in 0.55 s, three times of three.

`small`: where every change waits, the tree of git 2.45 (4,464 files) is unpacked in 1,017 to 1,070 s, and 200 small files are created in 16.5 to 23.0 s by one job and 4.7 to 5.2 s by eight; with `--async all` in 10.4 to 11.6 s and 0.7 s. The tree read after a restart with empty caches, 16 files at a time: 4.5 s without the merging of small segments and 1.0 s with it where every change waits, 1.8 s and 0.9 s with `--async all`.

`tree` (`--async all`, Linux 6.8): unpacked in 215 s without the merging and 273 s with it; read after a restart with empty caches in 33.2 s and 15.5 s, and again from the cache in 13.9 s and 12.4 s.

### Through FUSE

The first run of the FUSE targets found three things in the front end, which were changed, and the targets ran again:

- **A sync of the file system after files were removed failed** with `Stale file handle` (found by `smoke`): the kernel wrote the times it keeps for an inode after the inode was removed. Fixed before `full`.
- **A synced write was two commits**: the kernel sends the time of a write in a request of its own, before it asks for the sync, and that waited for S3 as the sync does. [ADR 0045](ADR/0045-the-time-of-a-write-with-the-write.md).
- **Asynchronous direct I/O was done one request at a time**, so the random reads of the profiles, which queue 16, ran as if they queued one. [ADR 0046](ADR/0046-asynchronous-direct-io.md).

`--async all`, `full`, on the same instances: the FUSE mount before the two changes (`3eb0b9e`) and after them (`556b231`), beside the NFS mount of the same day.

| | FUSE before | FUSE after | NFS |
|---|---:|---:|---:|
| Read 4 KiB at random from the cache, 1 at a time, per second | 6,537 | 6,135 | 3,446 |
| the same, 16 at a time | 6,522 | 28,708 | 31,008 |
| the same, not in the cache, 16 at a time | 12 | 15,843 | 16,488 |
| Read 64 KiB at random from the cache, 1 / 16 at a time | 6,013 / 5,982 | 5,703 / 18,017 | 2,409 / 9,445 |
| the same, not in the cache, 16 at a time | 12 | 11,876 | 5,951 |
| Write 4 KiB at random with `fsync`, 1 job | 9,590 | 13,810 | 3,556 |
| the same, 16 jobs | 8,532 | 14,327 | 14,851 |
| Write 4 KiB at random, not synced | 17,853 | 25,652 | 57,688 |
| Write 8 GiB in sequence, 1 / 4 jobs, MiB/s | 172 / 190 | 277 / 275 | 238 / 262 |
| Read 8 GiB from S3, 1 / 4 jobs, MiB/s | 247 / 423 | 269 / 449 | 226 / 414 |
| the same from the cache | 360 / 361 | 358 / 367 | 592 / 592 |
| 10,000 small files, one job: create / list / remove, s | 10.7 / 0.9 / 14.8 | 8.5 / 0.9 / 13.6 | 15.1 / 3.1 / 6.6 |
| the same, eight jobs | 6.7 / 1.0 / 14.3 | 6.0 / 1.0 / 12.6 | 7.2 / 2.5 / 6.1 |
| Linux 6.8: unpack / `git add` / `git status` / remove, s | 184 / 277 / 18.6 / 167 | 173 / 191 / 8.7 / 234 | 230 / 528 / 7.7 / 141 |
| Memory of the server, most of the run, MiB | 2,369 | 2,360 | 2,595 |

With `GOMEMLIMIT` the numbers after the changes are the same within a tenth, and the server stays below 1.9 GiB.

- **One request at a time costs half of what it costs over NFS**: 0.16 ms for a read of 4 KiB from the cache where NFS takes 0.29.
- **Many at a time are level with NFS** for 4 KiB and twice NFS for 64 KiB, now that they are sent together. Before, 16 at a time were what one is.
- **Writes are faster by 40 to 60 %** with the time of a write no longer a change of its own; the `git add` of the tree by a third.
- **Lower than NFS**: writes at random places that are not synced (44 %), reads of a large file from the cache (360 MiB/s against 592), removing files (twice the time). Not looked into.
- **Asynchronous direct I/O costs one request at a time a little**: reads from the cache, one at a time, were 6 to 10 % fewer after the change in all four runs that have both.
- **Removing the tree took 234 s after the changes and 167 s before** (230 s and 145 s with `GOMEMLIMIT`). Not explained; removing 10,000 small files took the same time before and after.

Where every change waits for S3 (`nfs4s3-fuse`), `sync` and `full` without the tree:

| | FUSE before | FUSE after | NFS |
|---|---:|---:|---:|
| `sync`: write 4 KiB at random with `fsync`, 1 job, per second | 12 | 25 | 24 |
| the same, 16 jobs | 84 | 162 | 159 |
| `sync`: write 128 MiB in sequence, 1 / 4 jobs, MiB/s | 73 / 144 | 152 / 203 | 162 / 200 |
| `sync`: 200 small files created, one / eight jobs, s | 24.7 / 6.9 | 16.4 / 5.1 | 17.2 / 4.9 |
| `sync`: read 4 KiB at random from the cache, 1 / 16 at a time | 11,182 / 10,928 | 9,958 / 30,301 | 3,561 / 31,327 |
| `full`: write 8 GiB in sequence, 1 / 4 jobs, MiB/s | 138 / 114 | 270 / 264 | |
| `full`: 1,000 small files created, one / eight jobs, s | 126 / 33.9 | 80.4 / 22.4 | |

A synced write through FUSE is now what it is over NFS: one request to S3.

#### The tree where every change waits for S3 was stopped

`full` unpacks Linux 6.8 on every target. On `nfs4s3-fuse`, before the changes, `tar` had written 4,700 of the 85,000 files after 15 minutes: every file is created, written and given its times, one after the other, and each of those waits for S3. That is five hours, and `tar` was stopped by hand; `git add` of what was there took 993 s. After the changes the target ran without the tree (`TREE_URL=` in a copy of the profile). `comparison.md` says of NFS that such a tree was not run, for the same reason.

### What is not explained, as of 2026-12-24

- Removing the tree of Linux through FUSE is slower after the two changes.
- Through FUSE: writes that are not synced at 44 % of NFS, reads of a large file from the cache at 61 %, removing small files at twice the time.
- Locally, behind 50 ms of latency, 300 small files were created through FUSE in 104 s and over NFS in 67 s where every change waits; on EC2 the two are level (16.4 s and 17.2 s for 200).
- From the days before: what holds one read at a time over NFS at 0.29 ms; the memory right after a start.

## `nfs4s3` again, 2026-12-29: what changed since 2026-12-24, and the mount helper

At `c2c3c42`, forty pull requests after the last run: snapshots, quotas, rates, exports with their own settings, and for speed [ADR 0055](ADR/0055-what-the-kernel-asks-for-a-small-file.md) (small files through FUSE), [ADR 0056](ADR/0056-a-write-does-not-wait-for-the-inode.md) (a write does not wait for the flush of its file) and [ADR 0057](ADR/0057-a-call-that-arrives-alone.md) (a call that arrives alone). Only `nfs4s3` ran, on instances made for the day. New this time:

- **The server of 2026-12-24 (`556b231`) ran beside the new one once, at a small size**, to tell what changed without measuring everything twice: the profile `ab`, with files of 1 GiB, two repetitions of 30 s, 2,000 small files (200 where every change waits) and no tree. It tells a job that got much faster or slower, not a tenth. The rest ran with the new server alone, at the sizes of `full`.
- **The mount helper** of [`examples/mount-helper`](../examples/mount-helper/README.md): the client mounts through a process of its own, which carries NFS over TLS to a server that has no NFS port of its own.

| Run | What | Time |
|---|---|---:|
| `smoke` | the two targets of the helper, the first run of their scripts | 9 min |
| `ab` | `nfs4s3`, `nfs4s3-async-all`, `nfs4s3-fuse`, `nfs4s3-fuse-async-all`, and each with the server of 2026-12-24 | 120 min |
| `sync` | `nfs4s3`, `nfs4s3-fuse`, `nfs4s3-helper` | 30 min |
| `full` | `nfs4s3-async-all`, `nfs4s3-fuse-async-all` | 115 min |
| `helper` | `nfs4s3-helper-async-all`, and with `nconnect=4` with and without the helper | 131 min |

`fsck --verify-data` found no problem on any target, and no step failed. The summaries are in `bench/results/20261229-*`.

### What the changes since 2026-12-24 did

`ab`, both servers on the same instances. Two repetitions, of which the lower is given, and both where they differ by more than a tenth; one where a read is not in the cache.

| `--async all` | NFS, 2026-12-24 | NFS, new | FUSE, 2026-12-24 | FUSE, new |
|---|---:|---:|---:|---:|
| Read 4 KiB at random from the cache, 1 at a time, per second | 4,915 | 5,892 | 13,941 | 13,726 |
| the same, 16 at a time | 37,428 | 36,292 | 41,751 | 41,698 |
| Read 64 KiB at random from the cache, 1 / 16 at a time | 3,094 / 9,446 | 3,351 / 9,447 | 9,910 / 29,575 | 9,999 / 29,608 |
| Write 4 KiB at random with `fsync`, 1 job | 4,995 | 6,012 | 18,118 | 19,169 |
| the same, 16 jobs | 22,060 | 24,595 | 23,095 | 23,556 |
| Write 4 KiB at random, not synced | 103,913 | 104,580 | 68,617 | 76,091 |
| Write 1 GiB in sequence, 1 job, MiB/s | 300, 265 | 289, 99 | 324, 332 | 339, 320 |
| Read 1 GiB from S3, 1 / 4 jobs, MiB/s | 255 / 478 | 256 / 420 | 254 / 409 | 272 / 425 |
| the same from the cache, 1 job | 591 | 588 | 1,646, 2,000 | 2,462, 3,220 |
| the same, 4 jobs | 591 | 592 | 2,498, 3,230 | 3,030, 3,879 |
| 2,000 small files, one job: create / remove, s | 2.5 / 1.0 | 2.2 / 0.9 | 2.0 / 3.7 | 1.5 / 0.9 |
| the same, eight jobs | 1.5 / 1.1 | 1.4 / 1.0 | 1.4 / 1.0 | 1.2 / 0.9 |

| Every change waits for S3 | NFS, 2026-12-24 | NFS, new | FUSE, 2026-12-24 | FUSE, new |
|---|---:|---:|---:|---:|
| Read 4 KiB at random from the cache, 1 at a time, per second | 4,420 | 5,189 | 11,583 | 12,225 |
| the same, 16 at a time | 33,514 | 32,471 | 34,399 | 34,740 |
| Read 64 KiB at random, not in the cache, 1 at a time | 1,558 | 2,171 | 5,804 | 6,505 |
| Write 4 KiB at random with `fsync`, 1 / 16 jobs | 25 / 164 | 24 / 169 | 25 / 167 | 25 / 163 |
| Write 4 KiB at random, not synced | 29,408 | 29,742 | 60,975 | 68,205 |
| Read 1 GiB from the cache, 1 job, MiB/s | 591 | 588 | 1,578, 1,893 | 2,579, 3,057 |
| 200 small files, one job: create / remove, s | 15.9 / 8.1 | 15.9 / 7.9 | 16.2 / 8.3 | 15.8 / 8.0 |

- **Nothing got slower by more than the two repetitions differ.**
- **Over NFS, one request at a time is a tenth to four tenths faster**: reads from the cache, reads of a file of 1 GiB that are not in the memory cache, and synced writes with `--async all`. [ADR 0057](ADR/0057-a-call-that-arrives-alone.md) is for that.
- **Through FUSE, a file that is read again in sequence comes a fifth to six tenths faster**, with the read-ahead of the mount at a megabyte, when it is in the memory cache: a file of 1 GiB is, one of 8 GiB is not (see below). Writes that are not synced are a tenth more, and small files are created in three quarters of the time.
- **What waits for S3 is what it was**: synced writes, small files.
- **The sequential write with one job had one slow repetition with either server** (99 MiB/s new with `--async all`, 165 old where every change waits; the others 250 to 340). At 8 GiB the three repetitions were 285 to 293.
- The 3.7 s to remove 2,000 files through FUSE with the old server is one run; with eight jobs it took 1.0 s.

### `full` and `sync`, the new server

`full`, `--async all`. Median of three repetitions; reads that are not in the cache once. The columns of 2026-12-24 are from other instances of the same types: a tenth to a fifth is the day.

| | NFS, 2026-12-24 | NFS | FUSE, 2026-12-24 | FUSE |
|---|---:|---:|---:|---:|
| Read 4 KiB at random from the cache, 1 at a time, per second | 3,446 | 5,001 | 6,135 | 6,054 |
| the same, 16 at a time | 31,008 | 30,561 | 28,708 | 29,655 |
| the same, not in the cache, 1 / 16 at a time | 10 / 16,488 | 14 / 16,768 | 13 / 15,843 | 13 / 15,992 |
| Read 64 KiB at random from the cache, 1 / 16 at a time | 2,409 / 9,445 | 2,990 / 9,447 | 5,703 / 18,017 | 5,665 / 17,560 |
| Write 4 KiB at random with `fsync`, 1 job | 3,556 | 5,514 | 13,810 | 14,174 |
| the same, 16 jobs | 14,851 | 16,269 | 14,327 | 14,776 |
| Write 4 KiB at random, not synced | 57,688 | 60,894 | 25,652 | 29,467 |
| Write 8 GiB in sequence, 1 / 4 jobs, MiB/s | 238 / 262 | 293 / 271 | 277 / 275 | 278 / 282 |
| Read 8 GiB from S3, 1 / 4 jobs, MiB/s | 226 / 414 | 268 / 536 | 269 / 449 | 286 / 464 |
| the same from the cache | 592 / 592 | 592 / 592 | 358 / 367 | 359 / 363 |
| 10,000 small files, one job: create / list / remove, s | 15.1 / 3.1 / 6.6 | 11.2 / 2.0 / 5.0 | 8.5 / 0.9 / 13.6 | 6.6 / 1.1 / 4.5 |
| the same, eight jobs | 7.2 / 2.5 / 6.1 | 5.9 / 1.6 / 4.6 | 6.0 / 1.0 / 12.6 | 4.4 / 0.9 / 4.0 |
| Linux 6.8: unpack / `git add` / `git status` / remove, s | 230 / 528 / 7.7 / 141 | 185 / 467 / 6.9 / 125 | 173 / 191 / 8.7 / 234 | 164 / 181 / 6.7 / 248 |
| A start after the writes, s | 9.6 | 9.6 | | 8.7 |
| Memory of the server, most of the run, MiB | 2,595 | 2,509 | 2,360 | 2,420 |

- **A read from the cache over NFS, one at a time, takes 0.20 ms where it took 0.29**, and a synced write 0.18 ms where it took 0.28. Both servers of `ab` say the same of the change.
- **Removing small files through FUSE takes a third of the time**, and is level with NFS now ([ADR 0055](ADR/0055-what-the-kernel-asks-for-a-small-file.md)).
- **A file of 8 GiB read again through FUSE is at 360 MiB/s as before.** The cache in memory is 1 GiB; the rest comes from the cache on the disk, and the read-ahead of the mount does not help there.
- **Removing the tree through FUSE still takes twice the time of NFS** (248 s and 125 s). Looked into after this run, see below.

`sync`, where every change waits for S3: 25 synced writes a second from one job and 166 from sixteen over NFS, 25 and 162 through FUSE; 200 small files created in 16.4 s and 16.2 s by one job, 4.9 s and 5.1 s by eight.

### The mount helper

The helper is a process on the client between the NFS client of the kernel and the server: it speaks NFS to the one on a local port and TLS to the other. The server is `nfs4s3-tls` of the example, with the flags of `serve`.

`--async all`, the sizes of `full` without the tree. The mount without the helper and with one connection is `nfs4s3-async-all` of `full` above, the same day on the same instances.

| | NFS | Helper | NFS, `nconnect=4` | Helper, `nconnect=4` |
|---|---:|---:|---:|---:|
| Read 4 KiB at random from the cache, 1 at a time, per second | 5,001 | 4,130 | 4,927 | 4,010 |
| the same, 16 at a time | 30,561 | 11,765 | 34,937 | 30,193 |
| the same, not in the cache, 16 at a time | 16,768 | 6,319 | 19,145 | 16,882 |
| Read 64 KiB at random from the cache, 1 / 16 at a time | 2,990 / 9,447 | 2,375 / 5,683 | 2,980 / 19,743 | 2,344 / 14,950 |
| Write 4 KiB at random with `fsync`, 1 job | 5,514 | 4,332 | 5,444 | 4,219 |
| the same, 16 jobs | 16,269 | 15,448 | 16,164 | 15,901 |
| Write 4 KiB at random, not synced | 60,894 | 59,830 | 66,696 | 57,875 |
| Write 8 GiB in sequence, 1 / 4 jobs, MiB/s | 293 / 271 | 284 / 262 | 287 / 263 | 281 / 258 |
| Read 8 GiB from S3, 1 / 4 jobs, MiB/s | 268 / 536 | 286 / 556 | 276 / 361 | 282 / 374 |
| the same from the cache | 592 / 592 | 590 / 591 | 1,136 / 1,393 | 708 / 1,370 |
| 10,000 small files, one job: create / list / remove, s | 11.2 / 2.0 / 5.0 | 12.4 / 2.4 / 5.4 | 11.0 / 2.0 / 4.9 | 12.8 / 2.5 / 5.4 |
| the same, eight jobs | 5.9 / 1.6 / 4.6 | 8.5 / 1.9 / 5.2 | 5.8 / 1.8 / 4.8 | 5.9 / 1.8 / 5.0 |

- **One request at a time costs a fifth more through the helper**: 0.24 ms for a read of 4 KiB from the cache where the mount without it takes 0.20, 0.22 ms for a synced write where that takes 0.18. That is the second process and TLS.
- **With one connection, many at a time are a third to a half of the mount without it.** The helper carries a connection as one stream in each direction. With `nconnect=4` it is level for 4 KiB and three quarters for 64 KiB.
- **Where every change waits for S3 the helper costs nothing that can be seen** (`sync`): 24 synced writes a second from one job and 159 from sixteen, 200 small files in 16.4 s.
- **Large files and writes that are not synced are the same.**
- **The process of the helper stays at 7 to 9 MiB.** In the fifteen minutes of random reads from the cache it took 6 minutes of CPU with one connection and 12.5 with four.

What `nconnect=4` does without the helper:

- **592 MiB/s was the one connection**, for a large file from the cache and for 64 KiB at random with 16 at a time (9,447 a second is 590 MiB/s). With four connections both are twice that: 1,136 and 1,393 MiB/s, 19,743 a second.
- **4 KiB at random, 16 at a time, gain a seventh**: the connection is not what holds them.
- **Four jobs read from S3 at 361 MiB/s where one connection gives 536**, and at 374 against 556 with the helper. One job is the same. Not explained.

### What the run led to

**Removing a tree that was just written stood still for uploads** ([ADR 0066](ADR/0066-flush-of-a-removed-file.md)). Reproduced locally behind 50 ms of latency with a part of the tree: of 19 s to remove it, 8 s were requests that waited 20 to 300 ms for the lock of an inode, held by the flush of a file that had been removed, which waited for S3 under it. Changed after this run and measured locally only: 10.7 s. Over NFS `git add` takes longer, so more of the tree is stored when the removal begins; that is why NFS was the faster one here.

The slower read from S3 with `nconnect=4` was not reproduced locally: the network of a virtual machine carries less than what is to be measured.

### The removal of the tree after the change

The evening of the same day, on new instances of the same types: the server before [ADR 0066](ADR/0066-flush-of-a-removed-file.md) (`c2c3c42`) and the one after it (`ef970dc`), with the profile `treeab`, which is the tree of `full` with little else. One run each, `--async all`.

| Linux 6.8, s | FUSE, before | FUSE, after | NFS, before | NFS, after |
|---|---:|---:|---:|---:|
| Unpack | 174 | 171 | 196 | 197 |
| `git add` | 186 | 198 | 557 | 560 |
| `git status` | 6.9 | 6.8 | 7.3 | 7.1 |
| Remove | 213 | 88 | 129 | 130 |
| 10,000 small files: create / remove | 6.2 / 4.3 | 7.0 / 4.6 | 11.1 / 5.2 | 10.9 / 5.0 |

- **Through FUSE the tree is removed in 88 s where it took 213**, and faster than over NFS now.
- **Over NFS nothing changed.** `git add` takes 560 s there, so the files are stored long before they are removed, and no flush of a removed file is under way.
- `fsck --verify-data` found no problem on the four targets.

### Four readers of files that were written over four connections

The same evening and instances as the removal of the tree. The slower read from S3 with `nconnect=4` is not the reading: it is how the files are stored when they were written with four connections ([ADR 0067](ADR/0067-read-ahead-by-segment.md)). Four readers of four files of 2 GiB, the server started with nothing in its cache, MiB/s:

| Written with | Read with | Before | After |
|---|---|---:|---:|
| one connection | one connection | 514 | |
| one connection | four connections | 585 | |
| four connections, read right away | four connections | 327, 360 | 511 |
| four connections, read right away | one connection | 368 | |

The writes of a client with several connections do not arrive in order, and the file is then in extents of a megabyte that go back and forth between two segments. The read-ahead asked for an extent at a time, so its 16 requests brought one block each where they bring four. It now asks for what a segment has of the window together.

With the benchmark, the profile `seq` (the large files of `full` and little else), before and after the change:

| MiB/s | `nconnect=4`, before | `nconnect=4`, after | One connection, before | One connection, after |
|---|---:|---:|---:|---:|
| Read 8 GiB from S3, 1 job | 267 | 253 | 275 | 237 |
| Read 4 files of 2 GiB from S3, 4 jobs | 362 | 534 | 518 | 539 |
| the same from the cache, 4 jobs | 1,390 | 1,429 | 592 | 592 |

- **Four readers get 534 MiB/s with four connections where they got 362**, what they get with one.
- **One reader is the same**: a file of 8 GiB written with one connection, read with the two servers in turn, came at 259, 287 and 296 MiB/s before and 263, 285 and 289 after.
- In the run after the change the target with four connections wrote at 126 to 188 MiB/s where it writes at 260 to 280. A program of an earlier test that could not be stopped was still on the client when the run began.
- Not explained: the same files, read some minutes after they were written, came at 483 to 561 MiB/s from the server without the change, and at 930 with it and four connections.

### What went wrong on 2026-12-29

| What | Consequence | Since |
|---|---|---|
| `run.sh` stopped when the instances were made without EFS (`enable_efs=false`): the output it asked for is not there | the first start of `smoke` did nothing | fixed |
| A run of the benchmark was started while a test by hand still ran on the same instances, and a reader of that test hung on a mount whose server was gone | the run was stopped and started again; the writes of its first target were slow | |

### What is not explained, as of 2026-12-29

- Four jobs that read from S3 are a third slower with `nconnect=4`, with and without the helper.
- Through FUSE: writes that are not synced at half of NFS, a file larger than the memory cache read again at 61 %. As on 2026-12-24.
- Through the helper with one connection, 16 requests at a time are a third to a half of what they are without it. That a connection is one stream in the helper is the reason given above, and was not measured.
- From the days before: what holds one read at a time over NFS, now at 0.20 ms.

## What went wrong on 2026-12-18

| What | Effect | State |
|---|---|---|
| The tree of `gp3` in `full` was the small one of the smoke run: the client kept the downloaded file under one name | the four tree rows of `gp3` are void | the file is named after its URL now; `gp3` not run again |
| The SSO session ended 8.5 hours into the day, in the middle of `full` | the run waited 3 hours for a login and then went on by itself; nothing was run twice | a run of this length needs credentials that last, or instructions to log in again |
| The estimate of `run.sh` leaves out the sequential jobs and the tree | `full` took 7.4 hours of work (10.3 with the wait), not the 4.5 the script printed | not fixed |
| The instances stop themselves 12 hours after their boot | the stop was moved twice by hand | the limit should count from the start of a run |
| Mountpoint: removing a directory failed; a second run wrote to the prefix of the first; the latencies over FUSE and 9P came out as zero | found in the smoke runs | fixed before `sync` and `full` |
| ZeroFS with `sync_writes` takes 0.9 s per small file | the smoke run had to be stopped at the tree | the targets that wait for S3 run small and without the tree |

No job failed in `sync` or `full`, and `fsck --verify-data` found no problem on any `nfs4s3` target.

## What to look into next, as of 2026-12-18

Items 1 to 4 were taken up in [ADR 0026](ADR/0026-read-path-and-flush-cost.md). What that gave on EC2 is [above](#nfs4s3-again-2026-12-19): 1 to 3 are done, 4 is not.

In the order of what they would give. `bench/breakdown.py` prints where the server's time went during a job; the numbers below are from it.

### 1. Reading from S3 fetches too little at a time

`seq-read` from S3 is 78 MiB/s with one job and 200 with four, where Mountpoint does 1,114 and EFS 169 to 542.

- The cache fetches blocks of 1 MiB, each with its own `GET`. A `GET` took 52 to 63 ms until its response began, so one stream of them is under 20 MiB/s.
- Only 8 fetches run ahead at a time for the whole server (`defaultPrefetchers`), not per file. The metrics show 6 `GET`s in flight with one reader and 10.7 with four.

To try: larger ranges per `GET` for sequential reads, and more of them at once. Mountpoint shows what S3 gives to one client.

### 2. A read from the disk cache reads a whole block

Random reads of 4 KiB and of 64 KiB both stop at about 3,500 a second with depth 16, with no request to S3 at all in the second and third repetition, and a `READ` takes 2.3 ms in the server. `readDisk` reads the whole file of a block, 1 MiB, for every read that is not in the 1 GiB of memory. With the file of 128 MiB of the smoke run, all in memory, the same job did 10,986.

To try: read only the range that was asked for from the file of the block.

### 3. With `--async all`, writers wait for the flush

The fsync job with one job has a median of 0.37 ms and a 99th percentile of 0.45 ms, but a mean of 4.1 ms: a few writes wait very long. During it the writers waited 1.2 s per second for the lock `inode_read`, and 10.4 s per second with 16 jobs, where a `WRITE` took 2.3 ms of which 2.2 were that wait. The commits took 1.6 to 3.5 s each, with segments above 16 MiB taking half a second to upload.

This is the 12.7 s `fsync` that [ADR 0024](ADR/0024-async.md) saw once locally. The flush holds the lock of the inode while it waits for S3; with `--async all` nothing should wait for S3.

### 4. The start after many writes takes 40 s

`nfs4s3-async-all` started in 40.5 s after the writes of `full`, and in 2.2 to 4.0 s after those of `sync`; ZeroFS took 1.6 s. The restore of the database is the suspect ([ADR 0025](ADR/0025-restore-requests.md) left its time with a large database unmeasured). `server/server.log` of the run has the start.

### 5. `--commit-pipeline 8` gives less than it should

With 16 jobs and fsync, commits go from 24 to 68 a second, but writes only from 162 to 243. A `WRITE` takes 61 ms, a commit 47 ms: 14 ms are spent waiting for something else. A commit also takes 10 ms more than its `PUT` (47 against 37), against 4 ms with one job.

With one job there is little to gain: a commit takes 39 ms, of which 35 are the `PUT`.

### 6. Smaller things

- `git add` of the Linux tree takes 1,120 s on `nfs4s3` and 875 s on ZeroFS over NFS, both more than unpacking it. Which operations it waits for was not looked at.
- Listing 10,000 files takes 3 to 7 s on `nfs4s3`, and as long on ZeroFS and EFS, so it is likely the client; with 200 files it was 0.04 s.
- `--flush-interval` showed no effect; a job that writes more than the buffer holds is needed to say whether it has one.
- The spread of the three repetitions is 4% in the median and 91% at most; the jobs with the largest spread were not looked at.

### For the next run

- Run `variations`, and `gp3` again for its tree.
- Credentials that outlast the run; the limit of the instances counted from the start of the run; an estimate that includes what is bounded by size.
- A collector on the client: what the NFS client waited for is only in the `mountstats` saved at the end of a phase.
