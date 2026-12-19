# ADR 0026: Reads fetch more at once, and a flush costs what it writes

Date: 2026-12-19

## Context

The first benchmark on EC2 ([bench-results.md](../bench-results.md)) left a list of what was slow in `nfs4s3`. The metrics of the run and the code gave the reasons for the first three:

- **A sequential read from S3 did 78 MiB/s.** The cache fetched blocks of 1 MiB, each with a request of its own, 8 at a time for the whole server. A request took 50 to 60 ms until its response began.
- **Random reads from the disk cache stopped at 3,500 a second**, whatever their size. A block on disk was read whole, 1 MiB, and taken into memory for every read that needed a part of it.
- **With `--async all`, single writes waited for seconds.** The flush of a file held the lock of its inode while it waited for S3, and writers take that lock. Looking for why the flush took seconds showed the larger problem:
  - A flush read all extents between its first and its last write. With random writes that is the whole file.
  - It then removed all of them from the metadata and put back what was left of them, also those no write had touched.
  - Cutting the extents compared every extent with every write.
  - A scan for extents read a page of 1,024 keys, also for the two or three that a read needs.

  So every flush of random writes to a file of 8 GiB rewrote the extents of the file, under the lock of the inode. That holds for every mode, not only for `--async`.

To work on these without EC2, `scripts/linux-client-fio-large.sh` runs fio from the Linux client of the client tests on a file larger than the memory cache, with the S3 server behind the s3fault proxy. With 40 ms per request it showed what EC2 had shown: 107 to 116 MiB/s read sequentially from S3, 3,900 to 5,100 random reads per second from the disk cache, and single `fsync`s of 10 s.

## Decision

**A prefetch asks for several blocks with one request.** `Prefetch` groups the blocks that are missing into runs of up to 4 and fetches each run with one range request; a block is usable as soon as its part of the response has arrived. 16 such requests run at a time (8 before, of one block each). `Prefetch` says how far it got, and the read-ahead asks for the rest with the next read instead of leaving it to the reads.

**The read-ahead asks for contiguous ranges, more often, and further.** It joins the extents that lie one after the other in a segment into one range, so that the cache sees the runs. It asks again when a quarter of the window has been read (half before), and the window is 32 MiB by default (8 before).

**A read from the disk cache reads what it needs.** A file of the disk tier is checked in chunks of 16 KiB, whose CRC-32C are kept in memory: the disk tier is emptied at every start, so they need not be in the file. A read reads and checks the chunks that hold its range. The block stays on disk; only blocks that come from S3 enter the memory tier.

**A flush looks at the extents under its writes.** It scans for the extents around each group of writes that lie within 4 MiB of each other, and leaves an extent that it does not cut as it is in the metadata. Cutting walks extents and writes together. A scan for extents starts with a page of 16 keys.

**With `--async all`, a flush gives up the lock of the inode before it waits for S3.** It applies its change with a lazy commit, lets go of the lock, and then waits for the sync. A reader sees buffered writes in every mode, so nothing becomes visible earlier than before. The other modes are unchanged: there a commit that a client waits for would take two turns of the commit loop instead of one, and that was not measured.

Nothing changes in how commits reach S3, so the TLA+ models are as they were.

## Measured

On the development machine, the client in a virtual machine with 2 CPUs, S3 with 40 ms per request, `--async all`, a file of 1 GiB, 256 MiB of memory cache. One run each.

| | Before | After |
|---|---:|---:|
| Sequential read from S3, 1 job, MiB/s | 116 | 196 |
| Sequential read from S3, 4 jobs, MiB/s | 183 | 211 |
| Random read 4k from the disk cache, depth 16, IOPS | 5,089 | 12,700 |
| Random read 64k from the disk cache, depth 16, MiB/s | 215 | 348 |
| Random read 4k from the disk cache, depth 1, IOPS | 902 | 1,374 |
| Random write 4k, buffered, IOPS | 5,100 | 10,400 |
| Random write 4k with `fsync`, 1 job, IOPS | 177 | 936 |
| Random write 4k with `fsync`, 16 jobs, IOPS | 356 | 3,428 |
| Longest `fsync`, 1 job / 16 jobs, s | 9.9 / 11.6 | 1.2 / 2.3 |
| Sequential read from S3 after the random writes, MiB/s | 67 | 115 |
| Start after the random writes, s | 25.8 | 24.1 |
| Sequential read from the cache, MiB/s | 287 | 205 |

- The sequential reads are close to what this client can take: the read from the cache is the ceiling, and it varied between 205 and 287 MiB/s from run to run. What a real S3 gives with larger requests is not known from here.
- The last row may be noise or a loss: a sequential read from the disk cache now opens the file of each block it touches and does not take the block into memory. Not looked into.
- `fsync`s of one to two seconds remain. Not looked into.
- In the default mode, the jobs of `scripts/linux-client-fio.sh` are as before, within 5%, but for the sequential read, which goes from 120 to 235 MiB/s: writes with `fsync` 18 and 142 IOPS, 1,000 small files created in 116 s.

## Not solved: the start after many small writes

The start after the writes took 40 s on EC2 and takes 24 s here, and this change does not help. The reason is in the result of the file system check: after the random writes of 4 KiB, 500 MB of the file of 1 GiB are stored inline, in the metadata. A write up to `--inline-threshold` (4 KiB) is stored with its extent, which saves a synchronous writer one of two uploads. A start restores the whole database (13 s here) and uploads it as the snapshot of the new generation (5 s).

Storing a small write inline only in a small file would keep the database small, but a synchronous write of 4 KiB to a large file would then wait for two uploads instead of one, which is the case where `nfs4s3` is fastest today. That is a choice between two costs and is left open. The server now logs the size of the database it restored and the time that took.

## Consequences

- The cache holds up to 16 requests of 4 MiB under way, 64 MiB, beside what `--cache-memory` allows.
- The read-ahead of one stream fills 32 MiB of the memory tier. With the default of 256 MiB, more than 8 sequential readers at a time push each other's blocks out, to the disk tier if there is one.
- A request for 4 blocks that fails, fails 4 blocks; the reads that need them ask again, block by block.
- A damaged file of the disk tier is noticed by a read of the damaged chunk, not by any read of the block.
- Not verified on a real S3: all numbers above are from the proxy, which delays the start of a response and does not limit its speed.
- Not done, from the list of the benchmark: the gain of `--commit-pipeline`, `git add` on a large tree, the order of the read jobs of the benchmark itself.
