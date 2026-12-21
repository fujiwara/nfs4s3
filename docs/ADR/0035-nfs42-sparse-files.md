# ADR 0035: NFSv4.2 for sparse files: SEEK, DEALLOCATE, ALLOCATE, READ_PLUS, and the space a file uses

Date: 2026-12-21

## Context

The server spoke NFSv4.1 only. A file already had holes: a range without an extent reads as zeros, and a file that is made longer gets one. A client could neither make a hole in the middle of a file nor ask where the holes are, because 4.1 has no operations for that. `fallocate` failed, `lseek` with `SEEK_HOLE` treated every file as data, and a copy of a sparse file read all its zeros. NFSv4.2 (RFC 7862) adds the operations, and is what a Linux client mounts with when no version is named.

NFSv4.2 has more: copies on the server (`COPY`, `CLONE`) and, with RFC 8276, extended attributes. Those need a design of their own (#28) and are not part of this.

## Decision

- **Minor version 2 is accepted** next to 1. A client, a session and every operation of 4.1 are the same in both; the minor version only decides which operations exist. An operation of 4.2 in a request of 4.1 is `NFS4ERR_OP_ILLEGAL`, as before. An operation of 4.2 that is not implemented is `NFS4ERR_NOTSUPP`, which is what the client expects in order to fall back: for `COPY` it copies by reading and writing.
- **`DEALLOCATE`** cuts the extents of the range, as a truncation does from an offset on, and drops the buffered writes in it. The size stays. It is one commit, and it waits for S3 unless `--async all` is set. The bytes it frees in segments are recorded as for an overwrite.
- **`SEEK`** answers from the extents and the buffered writes. What was written is data, also when it is zeros; the server does not look into the data.
- **`ALLOCATE`** makes the file reach the end of the range and does nothing else. There is nothing to reserve: S3 has no limit, and an extent of zeros would cost an upload for no guarantee. A range that would make the file grow by more than the space the server reports as free fails with `NFS4ERR_NOSPC`.
- **The space the file system reports is an option**, `--capacity`, 1 PiB as before by default. A store behind an S3 compatible server is often smaller than that, and the server cannot ask it. What is used of it is the data in the segments as the last run of the garbage collection counted it, so `df` shows a use, some minutes old; before, the free space was always all of it. The option limits nothing: writes are not refused by it, only `ALLOCATE`.
- **`READ_PLUS`** names a hole of 4 KiB or more instead of sending it; a shorter one goes as zeros with the data around it. It reads no more than a `READ` does.
- **The space a file uses is what its extents hold.** Until now it was reported as the size. The inode keeps the number of bytes, changed in the same commit as the extents; `fsck` compares it with the extents. Buffered writes are added to what is reported.
- A read that runs while a hole is made starts over, as during a truncation, so that it does not lay buffered writes from before over the extents from after.

## Why the space had to change

With the size reported as the space, a client sees no file as sparse. `cp` and `tar` decide by that whether to look for holes at all, so `SEEK` would have gone unused by them, `du` showed a file of one hole as full, and xfstests skipped its tests of sparse files ("Sparse files are not supported"). Counting the extents of a file for every `GETATTR` is a scan; the number in the inode is one field.

## A defect of the block cache found on the way

The tests ran the server out of memory: 9.3 GB on the first run, where `--cache-memory` is 256 MiB. The cache read every block into a buffer of 1 MiB and kept the buffer, also for a block of a few kilobytes, and counted only the length of the block against its limit. Many small segments, as `fsx` with direct I/O makes them (xfstests generic/091), held up to 256 times what they were counted as. The heap profile had 99.8% of the memory in that buffer.

- A block shorter than a whole one is now copied into memory of its length, and the buffer goes back into a pool for the next fetch.
- Fetching a 4 KiB object (`BenchmarkFetchShort`, memory store): 200 to 295 µs and 1.06 MB allocated before the pool, 10.7 µs and 14 KB with it.
- With the fix the same run stayed below 2.0 GB; see below.
- This is not from this change: every server that read many small segments was affected. Earlier measurements of memory (`docs/sizing.md`) were made with workloads of larger segments and are not repeated here.

The profiles came from an endpoint added for the purpose, which stays: `--admin-pprof` puts the profiles of the Go runtime on the admin endpoint.

## Measured

Linux 6.8 client (Ubuntu 24.04) in a virtual machine, `vers=4.2`, versitygw as S3.

- `make test-linux-client` with `NFS_VERS=4.2`: `fallocate --punch-hole`, `fallocate --length`, `lseek` with `SEEK_HOLE` and `SEEK_DATA`, `du` of a file with holes (2 MiB used of 8 MiB, 0 of 1 GiB), `cp --sparse=always`, and the rest of the test, including the reclaim of an open file and a lock after a restart. The client sent `SEEK`, `ALLOCATE` and `DEALLOCATE` (`/proc/self/mountstats`).
- xfstests: see the table below.
- Random writes, holes, allocations, truncations and commits against a model of the file, with and without `--async all`: content, size, `SEEK` of both kinds, the ranges of data, the space used, and `fsck` after a restart.
- Each of these makes a test fail when it is taken out: the cut of the extents, the drop of buffered writes, the restart of a concurrent read, the refusal of the 4.2 operations in 4.1, the check of the stateid for writing, the count of the space used, the memory of a short block.

xfstests, 22 tests chosen for holes, `SEEK` and preallocation, with `vers=4.2`:

| | Tests |
| --- | --- |
| Pass | generic/001, 013, 014, 129, 130, 213, 214, 228, 263, 285, 286, 436, 445, 448, 490, 539 |
| Not run: needs `fiemap` | generic/009, 255, 316 |
| Not run: needs zero-range, or allocation that keeps the size | generic/469, 092 |
| Not run: swap on a preallocated file | generic/496 |

- Before the space of a file was reported, generic/130 was not run ("Sparse files are not supported"), and generic/213 failed: an allocation of twice the free space succeeded.
- `fsck` after the run, with the data read: 0 problems.
- The group `quick` as a whole was run with 4.1 only ([ADR 0034](0034-permissions-found-by-xfstests.md)); with 4.2 it is a job of the `long test` workflow from now on.
- A run of the groups `punch`, `seek`, `prealloc` and `rw` without the restriction to `quick` did not finish in 150 minutes (generic/127 alone took 31), and is where the memory was seen.

## Not verified

- Whether the Linux client used `READ_PLUS`. It depends on how the kernel was built (`CONFIG_NFS_V4_2_READ_PLUS`); the operation is covered by the Go tests only.
- Clients other than Linux 6.8 with 4.2. The `long test` workflow runs the Linux clients and xfstests with both versions from now on. FreeBSD and macOS mount with 4.1 as before.
- The memory of the server under xfstests generic/133 (concurrent reads and writes of one file) reached 2.0 GB, with 256 MiB each for the cache and the write buffer. What holds the rest was not looked at.
- Performance. No benchmark was run; the benchmarks of `docs/bench-results.md` are from before the change of the block cache.
