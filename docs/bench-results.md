# Benchmark on EC2, 2026-12-18

The first run of the plan in [bench-plan.md](bench-plan.md), with the scripts in [`bench/`](../bench/README.md). What was run, what came out, what went wrong, and what to look into next.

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

The order of the jobs and the size of the cache have to change before cold and warm mean the same on every target.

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

## What went wrong

| What | Effect | State |
|---|---|---|
| The tree of `gp3` in `full` was the small one of the smoke run: the client kept the downloaded file under one name | the four tree rows of `gp3` are void | the file is named after its URL now; `gp3` not run again |
| The SSO session ended 8.5 hours into the day, in the middle of `full` | the run waited 3 hours for a login and then went on by itself; nothing was run twice | a run of this length needs credentials that last, or instructions to log in again |
| The estimate of `run.sh` leaves out the sequential jobs and the tree | `full` took 7.4 hours of work (10.3 with the wait), not the 4.5 the script printed | not fixed |
| The instances stop themselves 12 hours after their boot | the stop was moved twice by hand | the limit should count from the start of a run |
| Mountpoint: removing a directory failed; a second run wrote to the prefix of the first; the latencies over FUSE and 9P came out as zero | found in the smoke runs | fixed before `sync` and `full` |
| ZeroFS with `sync_writes` takes 0.9 s per small file | the smoke run had to be stopped at the tree | the targets that wait for S3 run small and without the tree |

No job failed in `sync` or `full`, and `fsck --verify-data` found no problem on any `nfs4s3` target.

## What to look into next

Items 1 to 3 were taken up in [ADR 0026](ADR/0026-read-path-and-flush-cost.md), which also has the reason for item 4. Nothing of it has run on EC2 yet.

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

- Fix the order of the read jobs and the cache size, so that cold and warm are what they say.
- Run `variations`, and `gp3` again for its tree.
- Credentials that outlast the run; the limit of the instances counted from the start of the run; an estimate that includes what is bounded by size.
- A collector on the client: what the NFS client waited for is only in the `mountstats` saved at the end of a phase.
