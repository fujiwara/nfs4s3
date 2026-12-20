# The benchmark on EC2

What is measured and why is in [docs/bench-plan.md](../docs/bench-plan.md). This is how to run it.

| | |
|---|---|
| `terraform/` | the VPC, the two instances, the bucket and EFS |
| `run.sh` | drives a run from the local machine, through Systems Manager |
| `profiles/` | the sizes and the targets of a run: `smoke.env`, `full.env`, `sync.env`, `variations.env`, `small.env`, `tree.env`, `writes.env` |
| `fio/` | the fio job files; the sizes come from the profile |
| `remote/` | what runs on the instances: `targets.sh` says what each target is |
| `summarize.py` | turns the results into tables |
| `results/` | one directory per run |

## A run

```console
$ export AWS_PROFILE=...
$ terraform -chdir=bench/terraform apply
$ bench/run.sh smoke                # about half an hour: does every step work?
$ bench/run.sh full                 # the run of the plan
$ bench/run.sh sync                 # what waits for S3: nfs4s3 by default, its write settings, ZeroFS with sync_writes
$ bench/run.sh variations           # nconnect and --read-ahead, at the sizes of full
$ bench/run.sh small                # small files read after a restart: the merging of small segments, --inline-threshold
$ bench/run.sh writes               # the random writes of full and the start after them, with two inline thresholds;
                                    # then the server is killed and started, and a standby takes over (TAKEOVER=3)
$ bench/run.sh tree                 # the Linux tree unpacked and read, with little else
$ terraform -chdir=bench/terraform destroy
```

The instances cost by the hour, so the first run is `smoke`: every target and every step of the full run, with files of 128 MiB, jobs of 5 seconds, 200 small files and one repetition. Its numbers mean little; it shows what fails before hours are paid for. A target that fails is reported at the end and the others still run.

`run.sh` prints at its start how long the jobs with a fixed time take: 38 minutes per target in `full`, 4.5 hours for its seven targets. What is bounded by size comes on top and is not known before the first run; the source tree on `nfs4s3`, where every file is a commit or two, may well be the longest step. `smoke` says how long each target took, which is the base to estimate from.

`TARGETS="nfs4s3 zerofs-nfs" bench/run.sh smoke` runs only those targets, for example the ones that failed. To make a run longer, copy a profile and change it: `RUNTIME`, `SEQ_MB`, `SMALL_FILES` and `REPEAT` are what the time depends on, and `TARGETS` is the list of targets. `DRY_RUN=1 bench/run.sh smoke` prints what would run where, without AWS.

The instances shut themselves down 12 hours after their first boot (`max_hours`), so that a run that was forgotten stops costing. After that, `terraform destroy` and `apply` again: the local disk of the server does not come back. Or start them and do by hand what the first boot did: format the local disk of the server and mount it at `/data`, `mkdir /data/metrics` for the collector and restart it, and `shutdown -h +720` on both.

`run.sh` creates nothing in AWS but objects in the bucket of the run, which expire after a day.

## A takeover with a client

```console
$ bench/takeover.sh                 # nfs4s3, mounted all the time, killed 15 times
```

The server is killed at a time that both instances are told in advance, and started again (`RESTARTS=2`) or replaced by a standby (`STANDBYS=3`), while the client does nothing, reads, or reads and writes (`MODES`). `remote/takeover_load.py` notes every operation of the client with its begin and end, and reads back what it appended; the summary says how long the port was away and when the client went on.

## What a run does

For each target, one after the other:

1. The server starts the program of the target on a new file system (`nfs4s3`, ZeroFS; nothing for EFS, Mountpoint and the local volume).
2. The client mounts it and runs what writes: sequential writes, random writes with and without `fsync`, small files, a source tree.
3. The server is stopped and started with empty local directories, and the time of the start is noted.
   - With `TAKEOVER=N` in the profile, `nfs4s3` is then killed and started again N times, and N times a standby is started, given time to follow, and told to take over from the server, which is killed. The times until the port answers are noted; nothing is mounted meanwhile.
4. The client mounts again and reads what was written, in phases: a sequential read with each number of jobs, random reads of each size and depth, and all random reads once more. Before every phase the server is started again with empty local directories, so that a phase finds nothing of what another read.
   - *Cold* is the first pass of a sequential read, and the one random read job of a phase. A long random read job is cold only at its beginning: what it reads stays with the server.
   - *Warm* is the sequential read again, and the random reads after the whole file was read once.
5. The server is stopped; `nfs4s3 fsck --verify-data` checks what is in the bucket.

A profile with `KEEP_URL` unpacks that tree at the end of the writes, waits `KEEP_SETTLE` seconds for what the server does in the background, and reads all its files in a phase of its own, `read-kept`, after a start with nothing kept.

Mountpoint runs only what creates and reads whole files. On EFS the jobs are bounded by size and run once, because it charges by the byte.

## The dashboard

`terraform output dashboard_url` is a CloudWatch dashboard to watch a run on: the operations, the requests to S3 and the commits of `nfs4s3` and the CPU, network, disk and memory of the server, queried with PromQL from what the collector sends, and the requests that S3 counted per prefix, EFS and both instances from the metrics of AWS. The widgets with PromQL are a preview feature of CloudWatch.

## Which targets to compare

The targets do not promise the same, and the summary starts with a table of what each promises.

| When a change is acknowledged it is | Targets |
|---|---|
| in S3, which keeps it in several zones | `nfs4s3`, `zerofs-nfs-sync` (ZeroFS with `sync_writes`) |
| in EFS, in several zones | `efs` |
| not yet in S3 | `nfs4s3-async-all`, `zerofs-nfs`, `zerofs-9p` |
| on an EBS volume, in one zone | `gp3`, which is there as the upper bound |
| in S3 once the file is closed | `mountpoint`, `mountpoint-cache` |

Where every change waits for S3, the time is the round trips to S3, and a longer run says nothing new: in `smoke`, ZeroFS with `sync_writes` took 0.8 s per small file and wrote 8 MiB/s. So `nfs4s3` and `zerofs-nfs-sync` are not in `full` but in a profile of their own, `sync`, at the sizes of `smoke` with jobs of 30 seconds, and without the source tree. The settings of `nfs4s3` that change how writes wait (`--flush-interval`, `--commit-pipeline`, `--async namespace`) are targets of `sync` too, each with one setting changed from the default. `full` has the targets that do not wait for S3, and its large tree is there to see that they get through it. `variations` has what is worth the sizes of `full`, `nconnect=4` and `--read-ahead 0`, beside `nfs4s3` by default; they wait for S3 too, so they leave out the tree and create 1,000 small files.

## Results

[docs/bench-results.md](../docs/bench-results.md) has the first runs of `sync` and `full`, of 2026-12-18: the numbers, what went wrong, and what to look into next. The summaries of those runs are in `results/`; other results are not kept in the repository unless added with `git add -f`.

`bench/breakdown.py RESULTS TARGET [JOB...]` prints what `nfs4s3` did during a job, from the metrics the collector saved: the NFS operations, the commits and the requests to S3, with their counts, mean durations and share of the time.
