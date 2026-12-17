# Plan: a benchmark on EC2

Status: planned, not run.

## What it is for

The design asks for baseline numbers of performance and of requests to S3 (milestone M6). So far there are only by-products of the long-running test on a real S3 ([ADR 0015](ADR/0015-real-s3-run.md)): no throughput, no IOPS, and one number that is not understood (a mean of 121 ms for `WRITE`).

The run is to answer:

1. How fast are sequential and random reads and writes through a Linux client, and what bounds them?
2. How many metadata operations per second, and what does one cost in requests to S3?
3. Why does a `WRITE` take 121 ms on average?
4. How long does a start take as the metadata grows?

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

The same fio jobs run once on a gp3 volume of the client (ext4), as the number to compare with. Amazon EFS on the same client is an option for a second comparison; it adds a few cents.

## What is recorded

- fio, as JSON: throughput, IOPS, latency (median, p99).
- From the server's metrics, per workload: the duration of each NFS operation; the requests to S3 by operation (`nfs4s3.s3.attempts`) and their duration; commits of the metadata and their duration; the write buffer and refused writes.
- Derived: requests to S3, and their cost, per GiB written, per GiB read cold, and per 1,000 files created.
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

1. Create the instances, the endpoint and the instance profile from one CloudFormation template (to be written with the scripts, under `scripts/bench/`), so that deleting the stack removes everything.
2. Build `nfs4s3` for linux/arm64 locally, copy it and the fio job files over.
3. For each workload: `mkfs` with a new `--fs-id`, start the server, mount, run, collect the fio output and the metrics file, unmount, stop.
4. `fsck --verify-data` after the workloads that write, as in the client tests.
5. Copy the results back, delete the stack.

About three hours, most of it unattended.

## Cost

Prices are from memory and to be checked before the run.

| | |
|---|---|
| Two instances for 4 hours | about $1.5 |
| Requests to S3: about 100,000 writes and 300,000 reads | about $0.6 |
| Storage: up to 20 GiB for a day | about $0.02 |
| Transfer | none: same region, gateway endpoint |
| Total | $2 to $3 |

The requests are an estimate from the long-running test (16,000 writes in ten minutes at its load).

## Needed before it can run

- The go-ahead to create EC2 instances, a VPC endpoint and an IAM role with the profile that was set up for the test on S3, or a profile for it.
- Which VPC and subnet to use, or the default VPC.

## Not in this plan

- Several clients on several machines.
- Other regions, or a client outside of AWS.
- The SlateDB metadata store.
- Long runs: nothing here lasts longer than a few minutes per workload.
