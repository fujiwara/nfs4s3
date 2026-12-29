# nfs4s3 compared with other ways to get a file system on AWS

For someone who wants to know whether `nfs4s3` fits, and what it costs in speed against what else there is. The measurements behind it, with what went wrong and what is not understood, are in [bench-results.md](bench-results.md).

- **`nfs4s3`**: where every change waits for S3, commit [`78fd8c7`](https://github.com/fujiwara/nfs4s3/commit/78fd8c7), measured on 2026-12-22; with `--async all` and through a FUSE mount, commit [`c2c3c42`](https://github.com/fujiwara/nfs4s3/commit/c2c3c42), measured on 2026-12-29. Where every change waits for S3, the commit of 2026-12-29 gave the synced writes and the small files of 2026-12-22 again. The takeover with a client is that of 2026-12-20.
- **The others**: measured on 2026-12-22 and 2026-12-23, on other instances of the same types than `nfs4s3` on 2026-12-29. ZeroFS 2.3.7, Mountpoint for Amazon S3 1.26.0, Amazon EFS (General Purpose, Elastic throughput), and the NFS server of Linux on an EBS gp3 volume at its baseline (ext4, 3,000 IOPS, 125 MiB/s).
- **Where**: one availability zone of `ap-northeast-1`. Server `m7gd.xlarge`, client `c7g.xlarge`, Ubuntu 26.04 (kernel 7.0), fio 3.41. A request to S3 takes 20 to 40 ms there.

`nfs4s3` is work in progress, and this is a benchmark of hours on one day: see [what this does not say](#what-this-does-not-say).

## In short

- **If every change must be in durable storage when it is acknowledged**, `nfs4s3` does 24 synced writes a second per writer: each is a request to S3. EFS does 115, the NFS server of Linux on a volume 351. Use `nfs4s3` here for what writes large or seldom, not for a database.
- **With the same promise on S3, `nfs4s3` is 6 to 22 times faster than ZeroFS** with `sync_writes`.
- **If a crash of the server may cost the last seconds** (`--async all`), `nfs4s3` unpacks and commits a source tree three to nine times faster than EFS, and one and a half to three times faster than ZeroFS. The NFS server of Linux on a volume, which then promises as little, is one and a half to two and a half times faster again.
- **Large files are read at 230 to 540 MiB/s**, about what EFS gives; Mountpoint, which is not a POSIX file system, reads and writes whole files at 1 GiB/s.
- **What the server has in its cache is read in 0.20 ms**, 5,000 reads a second one at a time and 31,000 with 16 under way; EFS does 440 and 33,000, the NFS server of Linux 5,500 and 58,000.
- **A program on the machine of the server can do without NFS**: through a FUSE mount one read takes 0.16 ms, and a synced write costs what it costs over NFS.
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
| **Linux NFS server on gp3** | The NFS server of the kernel on a volume with ext4, exported `sync` | on the volume, in one zone | yes |
| **Linux NFS server on gp3, `async`** | The same, exported `async` | in the memory of the server, on the volume later | yes |

Only rows with the same answer in the third column can be compared for speed. The NFS server of Linux is there as a yardstick for a file system behind a network: its volume does not leave its zone, has a size that is chosen, and goes with its server.

## Writes that must be safe

A program writes 4 KiB and calls `fsync`, again and again: a database, a log that must not lose a line.

![Writes that are safe when acknowledged](img/durable-writes.svg)

- `nfs4s3` needs one `PUT` to S3 per synced write, 35 to 40 ms. That is the floor of anything that keeps its promise in S3, and why EFS and a volume are 5 to 16 times faster.
- Writers do not wait for each other: 16 of them get 166 a second together, and 269 with `--commit-pipeline 8`.
- ZeroFS with `sync_writes` takes 117 ms and more per write.

The same job when the server may answer first and upload later:

![Writes that are acknowledged before S3 has them](img/early-writes.svg)

What `nfs4s3` acknowledged in the last second, or the last five for file data, is lost when the server crashes, as with the `async` export option of the Linux NFS server. The file system stays consistent: it is as it was at some moment before.

## Large files

![Large files](img/sequential.svg)

- Writing is bounded by the upload: 160 MiB/s, or 290 with `--async all`.
- Reading from S3 with one reader is 230 to 270 MiB/s and nearly twice that with four. Read again, it comes from the cache of the server at 590 MiB/s, which is what one connection of the client carries: mounted with `nconnect=4` it is 1,100 to 1,400 MiB/s.
- Mountpoint is the fastest by far, for what it does: whole objects, written once.
- "Read from storage" is the first read after the server started with empty caches. For `nfs4s3` it is the range of three days.
- The volume of the NFS server of Linux gives 125 MiB/s; a faster volume costs more and reads faster.

### Random reads

4 KiB at random places of a file of 8 GiB, reads per second:

| | One at a time | 16 at a time |
|---|---:|---:|
| `nfs4s3`, not in the cache of the server | 14 | 16,768 |
| `nfs4s3`, in the cache | 5,001 | 30,561 |
| ZeroFS over NFS | 295 | 1,954 |
| Amazon EFS, the first run | 336 | 5,398 |
| Amazon EFS, again | 441 | 33,113 |
| Mountpoint for S3 | 12 | 11 |
| Mountpoint for S3 with its cache, again | 209 | 212 |
| Linux NFS server on gp3, from the volume | 1,341 | 3,000 (its limit) |
| Linux NFS server on gp3, from its memory | 5,483 | 58,346 |

A read of data that `nfs4s3` has not cached fetches a block of 1 MiB from S3, 70 to 90 ms. After that it is local. The cache was 1 GiB of memory and 10 GiB of disk here; a working set that fits is served like the second row.

## Many small files

Seconds per 1,000 files, one process, a file of 4 KiB each:

| | Created | Removed |
|---|---:|---:|
| `nfs4s3` | 84 | 42 |
| `nfs4s3 --async namespace` | 42 | 0.8 |
| `nfs4s3 --async all` | 1.1 | 0.5 |
| ZeroFS, `sync_writes` | 950 | 520 |
| ZeroFS over NFS | 2.1 | 1.4 |
| ZeroFS over 9P | 9.8 | 0.9 |
| Amazon EFS | 8.3 | 3.6 |
| Mountpoint for S3 | 321 | 75 |
| Linux NFS server on gp3 | 5.4 | 2.3 |
| Linux NFS server on gp3, `async` | 0.8 | 0.2 |

- By default every create and remove is in S3 before the next begins: two requests per file that is written, one per file that is removed. Eight processes together create 1,000 files in 25 s.
- `--async namespace` keeps `fsync` honest and gives up the wait for creates, removes and renames.

A source tree is the same at scale: Linux 6.8, 85,000 files in 5,000 directories.

![A source tree](img/tree.svg)

`git status` asks about every file, from up to 20 threads. Where every change waits for S3, `nfs4s3` writes about four files a second per process, and the tree was not run.

## Starting and replacing the server

`nfs4s3` keeps its metadata in one database, which a server restores from S3 when it starts. The database is 200 to 300 bytes per file, plus small writes that are stored in it ([sizing.md](sizing.md)).

| Metadata database | A start | A standby takes over |
|---|---:|---:|
| 0.5 MB | 0.6 to 0.8 s | 0.5 s |
| 75 MB | 2.0 to 3.0 s | 0.5 s |
| 425 MB | 9.6 s | |
| 1.4 GB | 29 to 47 s | 0.5 s |

The random writes of the benchmark left 425 MB. They left 1.4 GB until 2026-12-23, when a small write to a large file was still stored in the database ([ADR 0042](ADR/0042-inline-where-it-saves-a-wait.md)); the last row is from then. ZeroFS started in 1.6 to 3.6 s after the same writes.

![Replacing the server](img/takeover.svg)

- A second server started with `--standby` follows the first and takes over when told to. `nfs4s3` does not decide that by itself, and does not move the address of the service.
- With one Linux client that was idle, reading, or reading and writing, the server was killed and replaced 15 times: the client went on 3.1 to 3.4 s after the kill every time, no operation failed, and what had been synced was there. Those 3 s are the client's own wait before it connects again.
- EFS has no server to replace. Its availability is the service's.

## Without NFS, on the machine of the server

`serve --fuse-mount` mounts the file system through FUSE instead of serving NFS: for a program that runs where the server runs, such as an S3 gateway or an SFTP server. The workloads ran on the instance of the server, which they shared with it; the NFS numbers are from the client instance.

| `--async all` | NFS | FUSE |
|---|---:|---:|
| Read 4 KiB at random from the cache, 1 / 16 at a time, per second | 5,001 / 30,561 | 6,054 / 29,655 |
| the same, not in the cache | 14 / 16,768 | 13 / 15,992 |
| Write 4 KiB at random with `fsync`, 1 / 16 jobs, per second | 5,514 / 16,269 | 14,174 / 14,776 |
| Write 4 KiB at random, not synced, per second | 60,894 | 29,467 |
| Write 8 GiB in sequence, MiB/s | 293 | 278 |
| Read 8 GiB from S3 / from the cache, MiB/s | 268 / 592 | 286 / 359 |
| 1,000 small files: created / removed, s | 1.1 / 0.5 | 0.7 / 0.4 |
| Linux 6.8: unpack / `git add` / `git status` / remove, s | 185 / 467 / 6.9 / 125 | 164 / 181 / 6.7 / 88 |

- One read at a time is a fifth faster and one synced write two and a half times: there is no RPC and no network on its way.
- Where every change waits for S3 the two are the same: 25 synced writes a second from one job with either, 162 and 166 from sixteen.
- Slower through FUSE: writes that are not synced, and reading again a file that is larger than the memory cache. Not looked into.
- The removal of the tree through FUSE is of the evening of the same day, at commit [`ef970dc`](https://github.com/fujiwara/nfs4s3/commit/ef970dc): before it, a removal waited for the uploads of files that were removed, and took 213 to 248 s ([ADR 0066](ADR/0066-flush-of-a-removed-file.md)).

## Choosing

| You want | Consider |
|---|---|
| A shared POSIX file system and no server to run | EFS |
| Many synced small writes that must survive anything | EFS, or a volume; not a file system on S3 |
| To read and write whole objects fast, without POSIX | Mountpoint |
| POSIX on S3 or an S3-compatible store, with every acknowledged change in the store | `nfs4s3` |
| The same for builds, checkouts and scratch data, where a crash may cost a few seconds | `nfs4s3 --async all`, or ZeroFS |
| The same for one program on the machine of the server, without an NFS client | `nfs4s3 --fuse-mount` |
| Data that outlives the machine and the zone, at the price of S3 | `nfs4s3`, ZeroFS, Mountpoint |

What `nfs4s3` is not: it serves from one node, it has no NFSv3 and no Kerberos, and it identifies users by the numbers the client sends. See the [design](design.md#limits) and the [known issues](known-issues.md).

## What this does not say

- **One day, one region, one size of instance.** Most jobs ran three times for 60 s; the spread was 3% in the median. A difference of a tenth is noise.
- **Not everything ran in the same hours.** `nfs4s3` where it waits for S3 and the NFS server of Linux ran on 2026-12-22, the others the night after, on the same instances. `nfs4s3 --async all` and the FUSE mount ran on 2026-12-29 on new instances of the same types. The same server measured on two days differs by a tenth to a fifth.
- **Listing a large directory is slow from this client on every server**: the `ls` of Ubuntu 26.04 asks about each file ([known issues](known-issues.md)). It is left out here.
- **Nobody tuned the others.** ZeroFS and Mountpoint ran with their defaults and the same cache sizes as `nfs4s3`; EFS with Elastic throughput; the NFS server of Linux with 16 threads on a volume without provisioned IOPS.
- **No prices.** S3 bills requests: a synced write on `nfs4s3` is a `PUT`. EFS bills what is read and written.
- **No long run.** `nfs4s3` has run for hours on Amazon S3, and its failure tests run against an S3 server in a container.
- **One client.** Nothing here is about many clients at once.
- **Amazon S3 only.** `nfs4s3` is built to run on S3-compatible stores with conditional writes; none was measured.

To run it again: [`bench/`](../bench/README.md). The charts are drawn by `bench/charts.py`.
