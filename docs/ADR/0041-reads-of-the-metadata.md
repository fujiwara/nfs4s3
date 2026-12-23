# ADR 0041: Reads of the metadata keep their connections and their statements

Date: 2026-12-23

## Context

On EC2 a read of 4 KiB that the server has in memory took 0.42 ms where the NFS server of Linux takes 0.18, and 16 of them at a time did four times one (9,836 a second against 2,352), where the NFS server of Linux does ten times one ([the run of 2026-12-22](../bench-results.md#nfs4s3-again-2026-12-22-beside-the-nfs-server-of-linux)). Nothing of that is S3: the data was in the cache. `nconnect=4` changed a tenth, so it was not the connection of the client either.

Every `READ`, `LOOKUP` and `GETATTR` reads the metadata: the inode, and for a read the extents. These reads go to the local SQLite database through a pool of connections. A profile of the server with 16 readers showed where the time went:

- **The pool kept two idle connections**, which is the default of `database/sql`, and closed every other one when its read was done. With more than two reads under way, most reads opened a connection, set it up and closed it again. A third of the CPU time was that, and the readers waited for each other at the lock of the pool.
- **Every read parsed its statement.** There are two, and they never change.
- **Every read started a goroutine** that watched whether its request was cancelled, which is what the SQLite driver does for a context that can be cancelled.

## Decision

- **The connections for reading stay open**, up to 64 idle ones: as many as one connection of a client has requests under way.
- **The statements of a read are prepared once** for each connection and used again.
- **A read of the metadata that has begun is not cancelled** with its request. It is the lookup of one key or of a bounded range in a local database, and ends in microseconds; what a request waits for, S3 and locks, is cancelled as before.

## Consequences

- Reads of what the server has scale with the requests under way, and one request takes less. Whatever reads the metadata gains: small files, `git status`, the listing of a directory by a client that asks about every file.
- Up to 64 connections stay open, each with the page cache of SQLite, up to 2 MiB. On EC2 the most memory of the server while it read was the same with and without the change (2,197 and 2,189 MiB).
- Writes go through one connection as before, and nothing of the order of commits changes.

## Measured

In one process with a client, 4 KiB at random from a file of 64 MiB in the cache, and a `LOOKUP` with `GETATTR` of one of 5,000 files; a second each:

| | before | after |
|---|---:|---:|
| Reads, one at a time | 3,466 | 4,850 |
| Reads, 16 at a time | 16,193 | 100,000 |
| `LOOKUP` with `GETATTR`, one at a time | 3,399 | 5,721 |
| the same, 16 at a time | 14,383 | 85,768 |

Of the three changes the connections give the most with 16 at a time (to 73,000 reads), the statements the rest; no watching goroutine gives a fifth with one at a time.

On EC2, the instances of 2026-12-22, `--async all`, a file of 256 MiB, the server without and with the change in turns, twice each:

| | before | after | |
|---|---:|---:|---:|
| Random read, 4 KiB, 16 under way, IOPS | 10,191 and 9,946 | 26,564 and 26,977 | 2.7 times |
| the same, one at a time | 2,554 and 2,518 | 3,056 and 3,066 | +21 % |
| Random read, 64 KiB, one at a time, IOPS | 1,991 and 1,953 | 2,248 and 2,263 | +14 % |
| Random write, buffered, IOPS | 58,826 and 58,312 | 68,892 and 67,384 | +16 % |
| Random write with `fsync`, one job, IOPS | 2,116 and 2,068 | 2,262 and 2,343 | +10 % |
| the same, 16 jobs | 5,000 and 5,260 | 5,011 and 4,868 | within the spread |
| 2,000 small files created, eight jobs, s | 2.52 and 2.55 | 1.96 and 1.97 | −22 % |
| `git status` of a small tree, s | 0.43 and 0.42 | 0.35 and 0.35 | −18 % |
| A tree unpacked, s | 2.28 and 2.27 | 1.94 and 1.95 | −15 % |

Sequential reads and writes and the start of the server did not change. No job failed, and the check of the bucket found no problem in any of the four runs.

- A test opens 16 connections for reading at a time and closes them; without the change 14 of them are closed for being idle, with it none.

## Not verified

- What holds the reads now. With 16 under way the NFS server of Linux still does twice as many (58,346), and one request takes 0.33 ms where its takes 0.18.
- More than 64 reads under way at a time, as with several clients or `nconnect`: the connections beyond 64 are opened and closed as before.
- The writes with `fsync` from 16 jobs, a tenth lower than on 2026-12-20, are not changed by this.
