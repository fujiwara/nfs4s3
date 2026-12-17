# Plan: a benchmark on EC2

Status: planned, not run.

## What it is for

The design asks for baseline numbers of performance and of requests to S3 (milestone M6). So far there are only by-products of the long-running test on a real S3 ([ADR 0015](ADR/0015-real-s3-run.md)): no throughput, no IOPS, and one number that is not understood (a mean of 121 ms for `WRITE`).

The run is to answer:

1. How fast are sequential and random reads and writes through a Linux client, and what bounds them?
2. How many metadata operations per second, and what does one cost in requests to S3?
3. Why does a `WRITE` take 121 ms on average?
4. How long does a start take as the metadata grows?
5. Where does it stand next to what one would use instead: ZeroFS, which also keeps a file system in S3, and Amazon EFS, the managed NFS?

There are no targets to meet. The result is a table of baselines and a list of what to change.

## Environment

| | |
|---|---|
| Region | ap-northeast-1, one availability zone |
| Server | `m7gd.xlarge` (4 vCPU, 16 GiB, local NVMe for `--dir`), Ubuntu 24.04 |
| Client | `c7g.xlarge` (4 vCPU, 8 GiB), Ubuntu 24.04, kernel 6.8 as in the client tests |
| Network | same subnet; a gateway endpoint for S3, so that nothing goes through a NAT gateway |
| Bucket | the test bucket that exists (objects expire after a day), a new `--fs-id` per configuration |
| Access | Systems Manager sessions, no inbound SSH; an instance profile that can reach the one bucket |
| Mount | `vers=4.1,hard,rsize=1048576,wsize=1048576`, and once with `nconnect=4` |

Server and client are two machines because that is how it is used, and so that the client's page cache and CPU do not compete with the server.

An OpenTelemetry collector runs on the server and writes the metrics to a file. That also covers a gap: the metrics have not been sent to a real collector yet.

## Workloads

All with fio 3.36 on the mount, 60 seconds each after 10 seconds of ramp-up, three runs, the median reported. "Cold" means a server that was started with an empty `--dir` and a client whose caches were dropped.

| # | Workload | fio | Varied |
|---|---|---|---|
| 1 | Sequential write | 1 MiB blocks, 8 GiB, `end_fsync=1` | 1 and 4 jobs |
| 2 | Sequential read, cold and warm | 1 MiB blocks, the file of 1 | 1 and 4 jobs; `--read-ahead` 0 and 8 MiB |
| 3 | Random read, cold and warm | 4 KiB and 64 KiB, `direct=1`, `libaio` | queue depth 1 and 16 |
| 4 | Random write, synchronous | 4 KiB, `fsync=1` | 1 and 16 jobs (group commit) |
| 5 | Random write, buffered | 4 KiB, `fsync` at the end | `--flush-interval` 2 s and 10 s |
| 6 | Small files | `filecreate`, `filestat`, `filedelete` engines: 10,000 files of 4 KiB in 10 directories | 1 and 8 jobs |
| 7 | A real tree | unpack a Linux source tarball, `git status`, remove it | once |
| 8 | Start-up | time from start to serving, after 6 and after 7 without removal | once each |

## Compared with

The same client runs the workloads 1 to 7 against three other targets. Each runs alone; the client is restarted between targets.

| Target | Set up as | Mounted with |
|---|---|---|
| gp3 volume of the client | ext4, 3,000 IOPS and 125 MiB/s as it comes | local; the upper bound of what the client can do |
| [ZeroFS](https://github.com/Barre/ZeroFS) | the newest release, on the server machine in place of `nfs4s3`, the same bucket under its own prefix, its cache on the local NVMe | its NFS server (NFSv3) and its own 9P client (`zerofs mount`), which its documentation recommends |
| Amazon EFS | Regional, General Purpose, Elastic throughput, a mount target in the client's subnet | `vers=4.1,hard,rsize=1048576,wsize=1048576,noresvport`, and once with `nconnect=4` |

So that the numbers can be compared:

- ZeroFS and `nfs4s3` get the same limits for the cache in memory and on disk, and the settings of both are published with the results, with the version of ZeroFS.
- ZeroFS compresses and encrypts what it stores and `nfs4s3` does neither, so fio writes data that does not compress (`refill_buffers`). Encryption stays on in ZeroFS.
- The requests to S3 of both are counted by S3 (request metrics in CloudWatch, one filter per prefix), so that both are counted the same way. That also checks the counter of `nfs4s3`.
- "Cold" for ZeroFS is a server started with an empty cache, as for `nfs4s3`. EFS has no such state: there only the client's caches are dropped.
- EFS is Regional and not One Zone, because the bucket also keeps its data in several availability zones.
- For workload 4, what each target promises when `fsync` returns is written down next to the number: where the data is by then (S3, a local disk, several zones). A fast `fsync` that has not reached S3 is a different thing from a slow one that has.
- Workload 8 (start-up) runs for ZeroFS as well, and not for EFS.

The variations that are settings of `nfs4s3` (`--read-ahead`, `--flush-interval`) are not repeated on the other targets; they run with their defaults, and one further run of ZeroFS may use settings its documentation recommends for throughput, reported separately.

What is said here about ZeroFS (NFSv3, the 9P client, encryption that is always on) is from its README and from memory, and is to be checked against the release that is used.

This is a comparison on one machine size with one client, by the author of one of the targets. The job files, the settings and the raw fio output go into the repository so that the run can be repeated.

## What is recorded

- fio, as JSON: throughput, IOPS, latency (median, p99).
- From the server's metrics, per workload: the duration of each NFS operation; the requests to S3 by operation (`nfs4s3.s3.attempts`) and their duration; commits of the metadata and their duration; the write buffer and refused writes.
- Derived: requests to S3, and their cost, per GiB written, per GiB read cold, and per 1,000 files created; for EFS the cost of the same from its charges for throughput.
- For ZeroFS and `nfs4s3`: the size of what is in the bucket after workloads 1 and 6, against the size of the files.
- CPU and memory of the server (`pidstat`), `/proc/self/mountstats` of the client.

## The 121 ms of `WRITE`

Three explanations, each with the observation that tells it:

| Explanation | Seen as |
|---|---|
| The client writes synchronously (`FILE_SYNC`), so a `WRITE` includes an upload and a commit | `WRITE` and `COMMIT` durations by workload: 4 against 5 |
| The write buffer is full and writes wait or are refused | `write_buffer.size` at the limit, `write.refused`, `NFS4ERR_DELAY` |
| Writes wait for a lock that a flush of the same file holds | `WRITE` slow in 5 while the buffer is far from its limit |

If none of them fits, the server gets a trace of one slow `WRITE` before the benchmark is repeated.

## Procedure

1. Create the instances, the endpoint, the instance profile, the EFS file system with its mount target, and the request metrics of the bucket from one CloudFormation template (to be written with the scripts, under `scripts/bench/`), so that deleting the stack removes everything.
2. Build `nfs4s3` for linux/arm64 locally, copy it and the fio job files over. Install the release of ZeroFS for arm64 on the server and on the client.
3. For each workload: `mkfs` with a new `--fs-id`, start the server, mount, run, collect the fio output and the metrics file, unmount, stop.
4. `fsck --verify-data` after the workloads that write, as in the client tests.
5. The same workloads on the gp3 volume, on ZeroFS (over NFS, then over 9P) and on EFS.
6. Copy the results back, delete the stack and what ZeroFS left in the bucket.

About six hours, most of it unattended: three for `nfs4s3` with its variations, two for ZeroFS, one for EFS and gp3.

## Cost

Prices are from memory and to be checked before the run.

| | |
|---|---|
| Two instances for 8 hours | about $3 |
| Requests to S3 by `nfs4s3`: about 100,000 writes and 300,000 reads | about $0.6 |
| Requests to S3 by ZeroFS | unknown; taken as the same, about $0.6 |
| EFS, Elastic throughput: about 60 GiB written and 110 GiB read | about $8 to $10 |
| Storage in S3 and EFS: up to 40 GiB for a day | about $0.1 |
| Request metrics in CloudWatch | cents |
| Transfer | none: same region, gateway endpoint |
| Total | $12 to $15 |

The requests of `nfs4s3` are an estimate from the long-running test (16,000 writes in ten minutes at its load). EFS is most of the total, because it charges for every GiB read and written; with one run per workload in place of three it comes to about $3.

## Needed before it can run

- The go-ahead to create EC2 instances, a VPC endpoint, an EFS file system, request metrics on the bucket and an IAM role with the profile that was set up for the test on S3, or a profile for it.
- Which VPC and subnet to use, or the default VPC.

## Not in this plan

- Other file systems on S3 (JuiceFS, Mountpoint for Amazon S3, s3fs). ZeroFS is the one with the same shape: one process, S3 as the only store, NFS to the client.
- The NBD server of ZeroFS: a block device is a different thing to compare.
- Several clients on several machines.
- Other regions, or a client outside of AWS.
- The SlateDB metadata store.
- Long runs: nothing here lasts longer than a few minutes per workload.
