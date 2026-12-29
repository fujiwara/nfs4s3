# The benchmark on EC2

What is measured and why is in [docs/bench-plan.md](../docs/bench-plan.md). This is how to run it.

| | |
|---|---|
| `terraform/` | the VPC, the two instances, the bucket and EFS |
| `run.sh` | drives a run from the local machine, through Systems Manager |
| `profiles/` | the sizes and the targets of a run: `smoke.env`, `full.env`, `full-notree.env`, `sync.env`, `variations.env`, `small.env`, `tree.env`, `writes.env`, `v42.env`, `helper.env`, `ab.env`, `treeab.env`, `seq.env` |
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
$ bench/run.sh v42                  # NFSv4.2: a copy and a clone made by the server, a hole, on a file of 4 GiB
$ bench/run.sh helper               # the mount helper of examples/mount-helper beside a plain mount, at the sizes of full
$ terraform -chdir=bench/terraform destroy
```

The instances cost by the hour, so the first run is `smoke`: every target and every step of the full run, with files of 128 MiB, jobs of 5 seconds, 200 small files and one repetition. Its numbers mean little; it shows what fails before hours are paid for. A target that fails is reported at the end and the others still run.

`run.sh` prints at its start how long the jobs with a fixed time take: 38 minutes per target in `full`, 4.5 hours for its seven targets. What is bounded by size comes on top and is not known before the first run; the source tree on `nfs4s3`, where every file is a commit or two, may well be the longest step. `smoke` says how long each target took, which is the base to estimate from.

`TARGETS="nfs4s3 zerofs-nfs" bench/run.sh smoke` runs only those targets, for example the ones that failed. To make a run longer, copy a profile and change it: `RUNTIME`, `SEQ_MB`, `SMALL_FILES` and `REPEAT` are what the time depends on, and `TARGETS` is the list of targets. `DRY_RUN=1 bench/run.sh smoke` prints what would run where, without AWS.

### What a change did

Numbers of two days are not compared: the instances, the bucket and the hour differ. To see what the commits since an earlier measurement did, the earlier commit runs beside the current one, on the same instances. A target of `nfs4s3` with `-old` at the end of its name is that target with the binary of `OLD_COMMIT`:

```console
$ OLD_COMMIT=abc1234 TARGETS="nfs4s3-async-all nfs4s3-async-all-old" bench/run.sh full
```

### Through FUSE

`nfs4s3-fuse`, `nfs4s3-fuse-async-all` and `nfs4s3-fuse-async-all-memlimit` are mounted by the server itself, with `--fuse-mount`, and their workloads run on the instance of the server: there is no network and no NFS between them and the file system, and they share the CPUs and the memory of that instance with the server. Before a read, the workloads drop the page cache of that instance, which for these targets is also the one that holds the files of the server's disk cache. Nothing is taken over on these targets: a standby serves NFS.

Where every change waits for S3, the tree of `full` is not for these targets, nor for `nfs4s3` over NFS: 85,000 files, each created, written and given its times with a round trip to S3, are hours. `full-notree` is `full` without it: `TARGETS=nfs4s3-fuse bench/run.sh full-notree`. `sync` has a small tree.

The instances shut themselves down 12 hours after their first boot (`max_hours`), so that a run that was forgotten stops costing. After that, `terraform destroy` and `apply` again: the local disk of the server does not come back. Or start them and do by hand what the first boot did: format the local disk of the server and mount it at `/data`, mount its gp3 volume at `/export/gp3`, `mkdir /data/metrics` for the collector and restart it, and `shutdown -h +720` on both.

`run.sh` creates nothing in AWS but objects in the bucket of the run, which expire after a day.

### Credentials that end during a run

A run takes hours, and an SSO session may end before it. `run.sh` says at its start when the session of this machine ends. When the credentials stop working it says so and waits; after `aws sso login` in another terminal it goes on. What runs on the instances does not need the credentials of the caller, and uploads its results with the role of the instance. The results of every target are fetched as soon as the target is done, so a run that is stopped has what it did in `results/`; the targets that are left run with `TARGETS="..." bench/run.sh PROFILE`, as a run of their own. `terraform destroy` needs credentials that work.

### Two days

Everything together does not fit into a session of eight hours. `nfs4s3` and what it is compared with first, the other file systems on another day:

```console
$ TARGETS="knfsd-gp3 nfs4s3 nfs4s3-async-all nfs4s3-async-all-memlimit" bench/run.sh smoke
$ TARGETS="nfs4s3 knfsd-gp3 knfsd-gp3-async nfs4s3-flush2 nfs4s3-flush10 nfs4s3-pipeline8 nfs4s3-async-namespace" bench/run.sh sync
$ TARGETS="knfsd-gp3 nfs4s3-async-all nfs4s3-async-all-memlimit" bench/run.sh full
$ bench/run.sh writes
$ bench/run.sh small
$ bench/run.sh v42
$ bench/run.sh helper
```

and then

```console
$ TARGETS="zerofs-nfs zerofs-nfs-sync zerofs-9p efs mountpoint mountpoint-cache" bench/run.sh smoke
$ TARGETS="zerofs-nfs-sync" bench/run.sh sync
$ TARGETS="zerofs-nfs zerofs-9p efs mountpoint mountpoint-cache" bench/run.sh full
$ bench/run.sh variations
```

## A takeover with a client

```console
$ bench/takeover.sh                 # nfs4s3, mounted all the time, killed 15 times
```

The server is killed at a time that both instances are told in advance, and started again (`RESTARTS=2`) or replaced by a standby (`STANDBYS=3`), while the client does nothing, reads, or reads and writes (`MODES`). `remote/takeover_load.py` notes every operation of the client with its begin and end, and reads back what it appended; the summary says how long the port was away and when the client went on.

## What a run does

For each target, one after the other:

1. The server starts the program of the target on a new file system (`nfs4s3`, ZeroFS, the NFS server of the kernel on its emptied volume; nothing for EFS, Mountpoint and the local volume).
2. The client mounts it and runs what writes: sequential writes, random writes with and without `fsync`, small files, a source tree. For a target that is mounted through FUSE, the workloads run on the server instead, here and in step 4.
3. The server is stopped and started with empty local directories, and the time of the start is noted.
   - With `TAKEOVER=N` in the profile, `nfs4s3` is then killed and started again N times, and N times a standby is started, given time to follow, and told to take over from the server, which is killed. The times until the port answers are noted; nothing is mounted meanwhile.
4. The client mounts again and reads what was written, in phases: a sequential read with each number of jobs, random reads of each size and depth, and all random reads once more. Before every phase the server is started again with empty local directories, so that a phase finds nothing of what another read.
   - *Cold* is the first pass of a sequential read, and the one random read job of a phase. A long random read job is cold only at its beginning: what it reads stays with the server.
   - *Warm* is the sequential read again, and the random reads after the whole file was read once.
5. The server is stopped; `nfs4s3 fsck --verify-data` checks what is in the bucket.

A profile with `KEEP_URL` unpacks that tree at the end of the writes, waits `KEEP_SETTLE` seconds for what the server does in the background, and reads all its files in a phase of its own, `read-kept`, after a start with nothing kept.

A profile with `V42` has a phase `v42` for targets that are mounted with NFSv4.2 (`nfs4s3-v42`): the file of the sequential write is copied with `copy_file_range` and cloned with `cp --reflink`, both are compared with it, and a hole is punched and looked for.

The memory of `nfs4s3` (its RSS) is noted every two seconds, and the summary has the most it had during each job. `nfs4s3-async-all-memlimit` runs with `GOMEMLIMIT` at twice `--buffer-limit` plus `--cache-memory` plus 256 MiB, beside `nfs4s3-async-all` without one.

A target with `-helper` in its name is mounted with the mount helper of [`examples/mount-helper`](../examples/mount-helper) (`mount -t nfs4s3`), and its server is the `nfs4s3-tls` of that example, with a certificate that it makes for itself and that the helper does not check. The mount asks for nothing: the server, its flags and the options of the NFS client are those of the target without `-helper`, and what differs is TLS and the process on the client that carries the connections. The CPU time and the memory of that process are noted at the end of every phase (`helper-PHASE.txt`). `helper` runs three such pairs; `smoke` has one target of them.

Mountpoint runs only what creates and reads whole files. On EFS the jobs are bounded by size and run once, because it charges by the byte.

## The dashboard

`terraform output dashboard_url` is a CloudWatch dashboard to watch a run on: the operations, the requests to S3 and the commits of `nfs4s3` and the CPU, network, disk and memory of the server, queried with PromQL from what the collector sends, and the requests that S3 counted per prefix, EFS and both instances from the metrics of AWS. The widgets with PromQL are a preview feature of CloudWatch.

## Which targets to compare

The targets do not promise the same, and the summary starts with a table of what each promises.

| When a change is acknowledged it is | Targets |
|---|---|
| in S3, which keeps it in several zones | `nfs4s3`, `nfs4s3-fuse`, `nfs4s3-helper`, `zerofs-nfs-sync` (ZeroFS with `sync_writes`) |
| in EFS, in several zones | `efs` |
| not yet in S3 | `nfs4s3-async-all`, `nfs4s3-fuse-async-all`, `nfs4s3-helper-async-all`, `zerofs-nfs`, `zerofs-9p` |
| on an EBS volume, in one zone | `knfsd-gp3`: the NFS server of Linux on a gp3 volume, exported `sync`. What the others are compared with |
| not yet on the volume | `knfsd-gp3-async`, the same exported `async` |
| in S3 once the file is closed | `mountpoint`, `mountpoint-cache` |

Where every change waits for S3, the time is the round trips to S3, and a longer run says nothing new: in `smoke`, ZeroFS with `sync_writes` took 0.8 s per small file and wrote 8 MiB/s. So `nfs4s3` and `zerofs-nfs-sync` are not in `full` but in a profile of their own, `sync`, at the sizes of `smoke` with jobs of 30 seconds, and without the source tree. The settings of `nfs4s3` that change how writes wait (`--flush-interval`, `--commit-pipeline`, `--async namespace`) are targets of `sync` too, each with one setting changed from the default. `full` has the targets that do not wait for S3, and its large tree is there to see that they get through it. `variations` has what is worth the sizes of `full`, `nconnect=4` and `--read-ahead 0`, beside `nfs4s3` by default; they wait for S3 too, so they leave out the tree and create 1,000 small files.

## Results

[docs/bench-results.md](../docs/bench-results.md) has the first runs of `sync` and `full`, of 2026-12-18: the numbers, what went wrong, and what to look into next. The summaries of those runs are in `results/`; other results are not kept in the repository unless added with `git add -f`.

`bench/breakdown.py RESULTS TARGET [JOB...]` prints what `nfs4s3` did during a job, from the metrics the collector saved: the NFS operations, the commits and the requests to S3, with their counts, mean durations and share of the time.
