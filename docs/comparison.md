# nfs4s3 compared with other ways to get a file system on AWS

For someone who wants to know whether `nfs4s3` fits, and what it costs in speed against what else there is. The measurements behind it, with what went wrong and what is not understood, are in [bench-results.md](bench-results.md).

- **`nfs4s3`**: commit [`7e6d0f4ab70c790ed5f240098049bfeeb66cf678`](https://github.com/fujiwara/nfs4s3/commit/7e6d0f4ab70c790ed5f240098049bfeeb66cf678), measured on 2026-12-20.
- **The others**: measured on 2026-12-18 on the same instances. ZeroFS 2.3.7, Mountpoint for Amazon S3 1.26.0, Amazon EFS (General Purpose, Elastic throughput), an EBS gp3 volume at its baseline (3,000 IOPS, 125 MiB/s).
- **Where**: one availability zone of `ap-northeast-1`. Server `m7gd.xlarge`, client `c7g.xlarge`, Ubuntu 26.04 (kernel 7.0), fio 3.41. A request to S3 takes 20 to 40 ms there.

`nfs4s3` is work in progress, and this is a benchmark of hours on one day: see [what this does not say](#what-this-does-not-say).

## In short

- **If every change must be in durable storage when it is acknowledged**, `nfs4s3` does 25 synced writes a second per writer: each is a request to S3. EFS does 116, a local volume 376. Use `nfs4s3` here for what writes large or seldom, not for a database.
- **With the same promise on S3, `nfs4s3` is 8 to 20 times faster than ZeroFS** with `sync_writes`.
- **If a crash of the server may cost the last seconds** (`--async all`), `nfs4s3` unpacks and commits a source tree three to seven times faster than EFS, and is level with or ahead of ZeroFS.
- **Large files are read at 280 to 550 MiB/s**, about what EFS gives; Mountpoint, which is not a POSIX file system, reads and writes whole files at 1 GiB/s.
- **The server is one process and can be replaced**: a standby takes over in half a second, and a Linux client goes on after 3 s without an error.

## What is compared

| | What it is | Where an acknowledged change is | POSIX |
|---|---|---|---|
| **`nfs4s3`** | An NFSv4.1 and NFSv4.2 server, one process, everything in S3 | in S3 | yes |
| **`nfs4s3 --async all`** | The same, answering before S3 has the change | in the memory and on the disk of the server, in S3 within a second (data: 5 s) | yes |
| **ZeroFS, `sync_writes`** | An NFS and 9P server on a log-structured store in S3 | in S3 | yes |
| **ZeroFS** | The same with its defaults | on the server, in S3 later | yes |
| **Amazon EFS** | The managed NFS service | in EFS, in several zones | yes |
| **Mountpoint for Amazon S3** | A FUSE client that shows a bucket as files | in S3 once the file is closed | no: whole files are created and read; in an ordinary bucket nothing is renamed or changed in place |
| **EBS gp3** | A volume with ext4, on the client itself | on the volume, in one zone | yes, but for one machine |

Only rows with the same answer in the third column can be compared for speed. EBS is there as a yardstick: it is not shared and does not leave its zone.

## Writes that must be safe

A program writes 4 KiB and calls `fsync`, again and again: a database, a log that must not lose a line.

![Writes that are safe when acknowledged](img/durable-writes.svg)

- `nfs4s3` needs one `PUT` to S3 per synced write, 35 to 40 ms. That is the floor of anything that keeps its promise in S3, and why EFS and a volume are 5 to 15 times faster.
- Writers do not wait for each other: 16 of them get 167 a second together, and 267 with `--commit-pipeline 8`.
- ZeroFS with `sync_writes` takes 116 ms and more per write.

The same job when the server may answer first and upload later:

![Writes that are acknowledged before S3 has them](img/early-writes.svg)

What `nfs4s3` acknowledged in the last second, or the last five for file data, is lost when the server crashes, as with the `async` export option of the Linux NFS server. The file system stays consistent: it is as it was at some moment before.

## Large files

![Large files](img/sequential.svg)

- Writing is bounded by the upload: 160 MiB/s, or 270 with `--async all`.
- Reading from S3 with one reader is 280 MiB/s and scales with readers to what the instance carries. Read again, it comes from the cache of the server at 590 MiB/s.
- Mountpoint is the fastest by far, for what it does: whole objects, written once.
- "Read from storage" is the first read after the server started with empty caches. For ZeroFS the two runs of that day differed, so a range is given.

### Random reads

4 KiB at random places of a file of 8 GiB, reads per second:

| | One at a time | 16 at a time |
|---|---:|---:|
| `nfs4s3`, not in the cache of the server | 14 | 6,500 |
| `nfs4s3`, in the cache | 3,000 | 10,100 |
| Amazon EFS | 347 | 7,128 |
| Mountpoint for S3 | 9 | 10 |
| EBS gp3 | 1,766 | 3,000 (its limit) |

A read of data that `nfs4s3` has not cached fetches a block of 1 MiB from S3, 70 ms. After that it is local. The cache was 1 GiB of memory and 10 GiB of disk here; a working set that fits is served like the second row.

## Many small files

Seconds per 1,000 files, one process, a file of 4 KiB each:

| | Created | Removed |
|---|---:|---:|
| `nfs4s3` | 82 | 41 |
| `nfs4s3 --async namespace` | 44 | 0.7 |
| `nfs4s3 --async all` | 1.7 | 0.7 |
| ZeroFS, `sync_writes` | 900 | 570 |
| ZeroFS over NFS | 1.9 | 1.5 |
| ZeroFS over 9P | 9.5 | 0.8 |
| Amazon EFS | 8.0 | 3.4 |
| Mountpoint for S3 | 334 | 77 |
| EBS gp3 | 0.1 | 0.01 |

- By default every create and remove is in S3 before the next begins: two requests per file that is written, one per file that is removed. Eight processes together create 1,000 files in 25 s.
- `--async namespace` keeps `fsync` honest and gives up the wait for creates, removes and renames.

A source tree is the same at scale: Linux 6.8, 85,000 files in 5,000 directories.

![A source tree](img/tree.svg)

`git status` on that tree takes 17 s on `nfs4s3`, 12 s on EFS, 55 s on ZeroFS over NFS. Where every change waits for S3, `nfs4s3` writes about four files a second per process, and the tree was not run.

## Starting and replacing the server

`nfs4s3` keeps its metadata in one database, which a server restores from S3 when it starts. The database is 200 to 300 bytes per file, plus small writes that are stored in it ([sizing.md](sizing.md)).

| Metadata database | A start | A standby takes over |
|---|---:|---:|
| 0.5 MB | 0.6 to 0.8 s | 0.5 s |
| 63 MB | 1.6 s | 0.5 s |
| 1.3 GB | 27 to 38 s | 0.5 s |

ZeroFS started in 1.6 to 3.7 s after the same writes.

![Replacing the server](img/takeover.svg)

- A second server started with `--standby` follows the first and takes over when told to. `nfs4s3` does not decide that by itself, and does not move the address of the service.
- With one Linux client that was idle, reading, or reading and writing, the server was killed and replaced 15 times: the client went on 3.1 to 3.4 s after the kill every time, no operation failed, and what had been synced was there. Those 3 s are the client's own wait before it connects again.
- EFS has no server to replace. Its availability is the service's.

## Choosing

| You want | Consider |
|---|---|
| A shared POSIX file system and no server to run | EFS |
| Many synced small writes that must survive anything | EFS, or a volume; not a file system on S3 |
| To read and write whole objects fast, without POSIX | Mountpoint |
| POSIX on S3 or an S3-compatible store, with every acknowledged change in the store | `nfs4s3` |
| The same for builds, checkouts and scratch data, where a crash may cost a few seconds | `nfs4s3 --async all`, or ZeroFS |
| Data that outlives the machine and the zone, at the price of S3 | `nfs4s3`, ZeroFS, Mountpoint |

What `nfs4s3` is not: it serves from one node, it has no NFSv3 and no Kerberos, and it identifies users by the numbers the client sends. See the [design](design.md#limits) and the [known issues](known-issues.md).

## What this does not say

- **One day, one region, one size of instance.** Most jobs ran three times for 60 s; the spread was 3% in the median. A difference of a tenth is noise.
- **The others were measured two days before `nfs4s3`**, on the same instances. Nothing but `nfs4s3` changed in between.
- **Nobody tuned the others.** ZeroFS and Mountpoint ran with their defaults and the same cache sizes as `nfs4s3`; EFS with Elastic throughput; the volume without provisioned IOPS.
- **No prices.** S3 bills requests: a synced write on `nfs4s3` is a `PUT`. EFS bills what is read and written.
- **No long run.** `nfs4s3` has run for hours on Amazon S3, and its failure tests run against an S3 server in a container.
- **One client.** Nothing here is about many clients at once.
- **Amazon S3 only.** `nfs4s3` is built to run on S3-compatible stores with conditional writes; none was measured.

To run it again: [`bench/`](../bench/README.md). The charts are drawn by `bench/charts.py`.
