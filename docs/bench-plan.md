# Plan: a benchmark on EC2

Status: run on 2026-12-18 and after; the results are in [bench-results.md](bench-results.md), and how to run it in [bench/README.md](../bench/README.md). This is the plan as it was written before the first run.

## What it is for

The design asks for baseline numbers of performance and of requests to S3 (milestone M6). So far there are only by-products of the long-running test on a real S3 ([ADR 0015](ADR/0015-real-s3-run.md)): no throughput, no IOPS, and a mean of 121 ms for `WRITE` from a client outside of AWS.

The run is to answer:

1. How fast are sequential and random reads and writes through a Linux client, and what bounds them?
2. How many metadata operations per second, and what does one cost in requests to S3?
3. What does a synchronous write cost inside a region? (Why it took 121 ms from outside is known, see below.)
4. How long does a start take as the metadata grows?
5. Where does it stand next to what one would use instead: ZeroFS, which also keeps a file system in S3, Amazon EFS, the managed NFS, and Mountpoint for Amazon S3, which shows a bucket as files?

There are no targets to meet. The result is a table of baselines and a list of what to change.

## Environment

| | |
|---|---|
| Region | ap-northeast-1, one availability zone |
| Server | `m7gd.xlarge` (4 vCPU, 16 GiB, local NVMe for `--dir`), Ubuntu 26.04 |
| Client | `c7g.xlarge` (4 vCPU, 8 GiB), Ubuntu 26.04 with the kernel it comes with, which is newer than the 6.8 of the client tests; the release is recorded with the results |
| Network | a VPC of its own with one public subnet; a gateway endpoint for S3; no NAT gateway, no inbound rule from outside |
| Bucket | a bucket of its own (objects expire after a day), a new `--fs-id` per configuration |
| Access | Systems Manager sessions, no inbound SSH; an instance profile that can reach the one bucket |
| Mount | `vers=4.1,hard,rsize=1048576,wsize=1048576`, and once with `nconnect=4` |

Server and client are two machines because that is how it is used, and so that the client's page cache and CPU do not compete with the server.

All of it, the VPC included, is defined with Terraform in [`bench/terraform`](../bench/terraform), so that the run can be repeated in any account and nothing is left after `terraform destroy`:

```console
$ cd bench/terraform
$ terraform init
$ terraform apply     # outputs the bucket, the instance ids, the addresses to mount
$ terraform destroy   # the bucket is emptied and removed with the rest
```

The state stays local and is not committed. The AMI is the current Ubuntu 26.04 unless `ami_id` is set; the one that was used is an output and is recorded with the results. `enable_efs=false` leaves EFS out. The instances shut themselves down after `max_hours` (12), so that a run that was forgotten stops costing.

### Metrics

An OpenTelemetry Collector (contrib, a pinned release) runs on the server as the relay. Its configuration is [`bench/terraform/otelcol.yaml`](../bench/terraform/otelcol.yaml):

- It receives the metrics of `nfs4s3` over OTLP on `127.0.0.1:4318` (`OTEL_EXPORTER_OTLP_ENDPOINT`, with `OTEL_METRIC_EXPORT_INTERVAL=10000`, since a workload lasts a minute), and reads those of the machine itself (CPU, memory, disk, network), so that ZeroFS, which sends nothing, is at least seen from outside.
- It sends them to the OTLP endpoint of CloudWatch (`https://monitoring.<region>.amazonaws.com/v1/metrics`, signed with SigV4 by the instance's role, which may `cloudwatch:PutMetricData`), where they are queried with PromQL while the run goes on, on a dashboard that Terraform creates (`dashboard.tf`).
- It also writes them to a file, which goes into the results: what is in CloudWatch is not something a reader of the repository can look at.

That also covers a gap: the metrics have not been sent to a real collector yet.

To be found out in the run, because the documentation does not say: whether the endpoint exists in ap-northeast-1, and whether it takes the histograms and cumulative sums as the SDK sends them. If it does not, the file is the record, and the collector converts what it can.

## Workloads

All with the fio of the release (3.41 in Ubuntu 26.04) on the mount, 60 seconds each after 10 seconds of ramp-up, three runs, the median reported. "Cold" means a server that was started with an empty `--dir` and a client whose caches were dropped.

| # | Workload | fio | Varied |
|---|---|---|---|
| 1 | Sequential write | 1 MiB blocks, 8 GiB, `end_fsync=1` | 1 and 4 jobs |
| 2 | Sequential read, cold and warm | 1 MiB blocks, the file of 1 | 1 and 4 jobs; `--read-ahead` 0 and 8 MiB |
| 3 | Random read, cold and warm | 4 KiB and 64 KiB, `direct=1`, `libaio` | queue depth 1 and 16 |
| 4 | Random write, synchronous | 4 KiB, `fsync=1` | 1 and 16 jobs (group commit) |
| 5 | Random write, buffered | 4 KiB, `fsync` at the end | `--flush-interval` 2 s and 10 s |
| 6 | Small files | 10,000 files of 4 KiB, each written whole and synced at the end, one directory per job; then listed with their attributes, then removed. Each step is timed | 1 and 8 jobs |
| 7 | A real tree | unpack a Linux source tarball, `git add` all of it, `git status`, remove it; each step is timed | once |
| 8 | Start-up | time from start to serving with empty local directories, after the workloads that write | once per target |

## Compared with

The same client runs the workloads 1 to 7 against four other targets (Mountpoint only those it can do, see below). Each runs alone; between targets the client unmounts and drops its caches.

| Target | Set up as | Mounted with |
|---|---|---|
| NFS server of Linux on a gp3 volume | a volume of the server machine, ext4, 3,000 IOPS and 125 MiB/s as it comes, exported by the NFS server of the kernel with `sync` (and once with `async`); what one would run without `nfs4s3` | as `nfs4s3`: `vers=4.1,hard,rsize=1048576,wsize=1048576` |
| [ZeroFS](https://github.com/Barre/ZeroFS) | the newest release, on the server machine in place of `nfs4s3`, the same bucket under its own prefix, its cache on the local NVMe | its NFS server (NFSv3) and its own 9P client (`zerofs mount`), which its documentation recommends |
| Amazon EFS | Regional, General Purpose, Elastic throughput, a mount target in the client's subnet | `vers=4.1,hard,rsize=1048576,wsize=1048576,noresvport` |
| [Mountpoint for Amazon S3](https://github.com/awslabs/mountpoint-s3) | the newest release, on the client itself (it is a FUSE file system, there is no server), the same bucket under its own prefix | `mount-s3 --prefix mountpoint/ --allow-delete`, once without a cache and once with `--cache` on the gp3 volume |

So that the numbers can be compared:

- The first runs had a gp3 volume on the client itself in this place. A local disk against file systems behind a network says little about either, so it is the same volume behind an NFS server now; the target `gp3` is still there.
- ZeroFS and `nfs4s3` get the same limits for the cache in memory and on disk, and the settings of both are published with the results, with the version of ZeroFS.
- ZeroFS compresses and encrypts what it stores and `nfs4s3` does neither, so fio writes data that does not compress (`refill_buffers`). Encryption stays on in ZeroFS.
- The requests to S3 of both are counted by S3 (request metrics in CloudWatch, one filter per prefix), so that both are counted the same way. That also checks the counter of `nfs4s3`.
- "Cold" for ZeroFS is a server started with an empty cache, as for `nfs4s3`. EFS has no such state: there only the client's caches are dropped.
- EFS is Regional and not One Zone, because the bucket also keeps its data in several availability zones.
- For workload 4, what each target promises when `fsync` returns is written down next to the number: where the data is by then (S3, a local disk, several zones). A fast `fsync` that has not reached S3 is a different thing from a slow one that has.
- Workload 8 (start-up) runs for ZeroFS as well, and not for EFS.

### Mountpoint

Mountpoint is not a POSIX file system: a file is written once, from its start to its end, and becomes an object when it is closed. There is no write into the middle of a file, no append to an existing one, no rename, no symbolic link, and `fsync` does not make a file that is still open durable. So it runs what creates and reads, and nothing else:

| Workload | On Mountpoint |
|---|---|
| 1 Sequential write | yes: new files, 1 MiB blocks, closed at the end. A new file name for every run, since an existing file is not written again |
| 2 Sequential read | yes, cold and warm (warm only with `--cache`) |
| 3 Random read | yes; it turns into ranged `GET` requests |
| 4, 5 Random write | no |
| 6 Small files | create, stat and delete, with `--allow-delete`; the files are written whole |
| 7 A real tree | no: unpacking a source tree needs symbolic links and sets times and modes, and `git` renames |
| 8 Start-up | no: there is nothing to restore |

fio does this without tricks: the Mountpoint project measures itself with fio jobs for sequential writes, sequential reads and random reads. The jobs here must not lay a file out before they write it and must not open it for reading and writing at once; both are settings of fio (`create_on_open`, `rw=write` with one pass over a new file).

What the comparison says is limited by this. Mountpoint has no metadata of its own to keep, no cache to keep consistent between writers, and promises nothing until a file is closed; where it is faster, that is part of why. It is the number for "the bucket, read and written as files", next to which the cost of a file system on top shows.

The requests to S3 are counted the same way as for the others, by prefix.

What is said here about Mountpoint is from memory of its documentation, and is to be checked against the release that is used, the flags above included.

### EFS

EFS with Elastic throughput charges for every GiB that is read or written, and counts a read or write of less than 32 KiB as 32 KiB, so 4 KiB blocks cost eight times their size. To keep that small, the jobs on EFS are bounded by size and not by time, and run once:

| Workload on EFS | Bound |
|---|---|
| 1, 2 Sequential | one file of 2 GiB, written once and read once, with 1 job and with 4 |
| 3 Random read | 20,000 reads per variation |
| 4, 5 Random write | 20,000 writes per variation |
| 6 Small files | as elsewhere: 10,000 files |
| 7 A real tree | as elsewhere |

No `nconnect` variation and no warm reads (EFS has no cache of ours to warm). That is about 12 GiB written and 9 GiB read as EFS counts them. One run in place of the median of three is weaker; the spread of the runs on the other targets says how much weaker. Bursting throughput would cost nothing per GiB, but it is not what a new file system gets and it caps a small one at its burst rate, so it would not be the EFS that one would use.

The variations that are settings of `nfs4s3` (`--read-ahead`, `--flush-interval`) are not repeated on the other targets; they run with their defaults, and one further run of ZeroFS may use settings its documentation recommends for throughput, reported separately.

What is said here about ZeroFS (NFSv3, the 9P client, encryption that is always on) is from its README and from memory, and is to be checked against the release that is used.

This is a comparison on one machine size with one client, by the author of one of the targets. The job files, the settings and the raw fio output go into the repository so that the run can be repeated.

## What is recorded

- fio, as JSON: throughput, IOPS, latency (median, p99).
- From the server's metrics, per workload: the duration of each NFS operation; the requests to S3 by operation (`nfs4s3.s3.attempts`) and their duration; commits of the metadata and their duration; the write buffer and refused writes.
- Derived: requests to S3, and their cost, per GiB written, per GiB read cold, and per 1,000 files created; for EFS the cost of the same from its charges for throughput.
- For ZeroFS and `nfs4s3`: the size of what is in the bucket after workloads 1 and 6, against the size of the files.
- CPU, memory, disk and network of the server, from the collector, for every target; `/proc/self/mountstats` of the client.

## The 121 ms of `WRITE`

Answered without EC2, see [ADR 0021](ADR/0021-write-latency.md): they were synchronous writes, and each is an upload of the metadata and a look at the head, one after the other, plus the upload of a segment for data that is not stored inline. What is left for this run is the size of those numbers inside a region, from workloads 4 and 5 and the `stable` attribute of the `WRITE` durations.

## Procedure

[`bench/run.sh`](../bench/run.sh) does it, see [`bench/README.md`](../bench/README.md):

1. `terraform apply` in `bench/terraform`.
2. `bench/run.sh smoke`: every target and every step at a small size, about half an hour, to find what fails before the hours of the full run are paid for.
3. `bench/run.sh full`. It builds `nfs4s3` for linux/arm64 and copies it and the job files to the instances by way of the bucket, installs ZeroFS on the server and Mountpoint on the client, and then for each target: a new file system, the workloads that write, a start of the server with nothing kept locally (workload 8), the workloads that read, cold and then warm, and `fsck --verify-data` as in the client tests. The results come back by way of the bucket.
4. `terraform destroy`.

The variations that are settings of the server or of the mount (`--read-ahead`, `--flush-interval`, `--commit-pipeline`, `--async`, `nconnect`) are targets of their own, each with one setting changed from the default, and each runs all workloads. Those that change how writes wait for S3 (`--flush-interval`, `--commit-pipeline`, `--async namespace`) are in the profile `sync`, at a small size; `nconnect` and `--read-ahead` are in `variations`, at the sizes of `full`.

The mount helper of [`examples/mount-helper`](../examples/mount-helper) is a way to the server of its own: TLS, made by a process on the client that every request of the mount passes through, to the server of that example. Its targets have `-helper` in their names, and the profile `helper` runs each beside the same target without it, at the sizes of `full` and without the tree: with `--async all`, with `--async all` and `nconnect=4`, and by default. The mount asks the server for nothing, so that only the way differs. What the process cost the client, its CPU time and its memory, is noted after every phase. What to look for, from a run in one virtual machine with a delay of 50 ms in front of S3 (one repetition, client and server on the same four CPUs, so only a hint):

- Random reads of 4 KiB at a depth of 16 were 30 % fewer through the helper, by default and with `--async all`, and `nconnect=4` did not change that. Whether that is the process, which is one for all connections of a mount, or the CPUs that both ends shared, is what two machines show.
- Writes with `fsync` were 5 to 20 % fewer with `--async all`, and the same by default, where they wait for S3.
- The process used 40 % of the CPU time that the server used.

The six and a half hours that this plan first named were too few. The jobs that run for a fixed time alone are 38 minutes per target: 33 jobs of 70 seconds, most of them the random reads, cold and warm, in four variations and three repetitions. That is four and a half hours for the seven targets of `full`, and two for `variations`. `full` has `nfs4s3` with `--async all`, which promises what ZeroFS promises. `nfs4s3` as it is by default, and ZeroFS with `sync_writes` beside it, wait for S3 on every change; they run in a profile of their own (`sync`) at the sizes of `smoke`, since there a longer run says the same (`bench/README.md`). What is bounded by size comes on top and is not known before a run: the sequential jobs, the small files, and the source tree, which on `nfs4s3` without `--async` is tens of thousands of commits. The `smoke` run gives the first numbers to estimate it from, and the cost below, which assumes 8 hours of instances, is to be read with that in mind: an hour of both instances is $0.46.

## Cost

On-demand prices for ap-northeast-1 from the AWS price lists (`pricing.us-east-1.amazonaws.com/offers/v1.0/aws/<service>/current/ap-northeast-1/index.json` and the tables behind the EC2 pricing page), read on 2026-12-18, without tax.

| | Price | Amount | Cost |
|---|---|---|---|
| Server `m7gd.xlarge` | $0.2759 per hour | 8 hours | $2.21 |
| Client `c7g.xlarge` | $0.1819 per hour | 8 hours | $1.46 |
| gp3 volumes | $0.096 per GB-month | 140 GB for 8 hours | $0.15 |
| Public IPv4 addresses | $0.005 per hour each | 2 for 8 hours | $0.08 |
| S3, PUT and LIST requests by `nfs4s3` | $0.0047 per 1,000 | about 100,000 | $0.47 |
| S3, GET and other requests by `nfs4s3` | $0.00037 per 1,000 | about 300,000 | $0.11 |
| S3 requests by ZeroFS | as above | unknown; taken as the same | $0.58 |
| S3 requests by Mountpoint | as above | fewer workloads; taken as a third | $0.19 |
| S3 storage | $0.025 per GB-month | up to 20 GiB for a day | $0.02 |
| EFS, Elastic throughput, writes | $0.07 per GB | about 12 GiB | $0.84 |
| EFS, Elastic throughput, reads | $0.04 per GB | about 9 GiB | $0.36 |
| EFS storage | $0.36 per GB-month | up to 5 GiB for a day | $0.06 |
| Request metrics of S3 in CloudWatch | $0.30 per metric-month | about 48 metrics for 8 hours | $0.16 |
| Metrics sent to CloudWatch over OTLP | $0.50 per GB (the price for US East; that for Tokyo was not found) | about 0.1 GB | $0.05 |
| Transfer | | none: same region, gateway endpoint | |
| Total | | | about $6.8 |

The VPC, the internet gateway, the gateway endpoint, the IAM role and Systems Manager sessions are not charged.

The amounts are the estimates, not the prices: the requests of `nfs4s3` come from the long-running test (16,000 writes in ten minutes at its load), those of ZeroFS are a guess, and the hours include a margin of two. The instances are 60 % of the total, so a run that takes twice as long costs about $10. EFS with the same jobs as the other targets would have been about $8 on its own.

## Needed before it can run

- The go-ahead to run `terraform apply` with the profile that was set up for the test on S3, or a profile for it. It creates a VPC, two EC2 instances, a bucket, an EFS file system and an IAM role, and the server sends metrics to CloudWatch.
- A `smoke` run that gets through: the scripts were tried locally only as far as that goes without the instances.

## Not in this plan

- Other file systems on S3 (JuiceFS, s3fs). ZeroFS is the one with the same shape: one process, S3 as the only store, NFS to the client.
- The NBD server of ZeroFS: a block device is a different thing to compare.
- Several clients on several machines.
- Other regions, or a client outside of AWS.
- The SlateDB metadata store.
- Long runs: nothing here lasts longer than a few minutes per workload.
