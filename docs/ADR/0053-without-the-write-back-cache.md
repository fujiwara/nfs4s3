# ADR 0053: An option to mount without the write-back cache

Date: 2026-12-25

## Context

A FUSE mount asks for the write-back cache of the kernel ([ADR 0043](0043-fuse.md)): `write` returns when the data is in the page cache, and the server is sent it later, when the file is synced or closed, or when the kernel writes it out by itself. A rename is sent at once.

So when a file is renamed while it is open and has such data, the rename reaches the server, and S3, before the data ([#76](https://github.com/fujiwara/nfs4s3/issues/76)). The server cannot put them in order as it does for data that it has buffered itself ([ADR 0051](0051-flush-before-a-rename-that-replaces.md)): it does not know that there is data. POSIX promises nothing for a file that was not synced, so this is no error; but a client of SMB renames through an open handle, and Samba can so rename a file that it has not closed.

## Decision

**`--fuse-no-writeback-cache` mounts without the write-back cache.** It is off by default. Every `write` of a program is then a request, which is answered before the `write` returns: the server knows of all that was written when a later request arrives, and the rule of ADR 0051 covers a file that is renamed while it is open.

What a mount promises does not depend on the option:

- The times of a file are those of the server's clock; the kernel keeps none of its own and asks ([ADR 0045](0045-the-time-of-a-write-with-the-write.md) and [ADR 0052](0052-times-of-the-kernel.md) are about what it keeps with the cache).
- The set-ID bits are cleared as before: the kernel says so with each write.
- Requests past the page cache are not touched ([ADR 0046](0046-asynchronous-direct-io.md)).
- Writes through a shared mapping are still gathered by the kernel: it has no other way.

`nfs4s3.fuse.requests` counts the requests of the kernel, with or without the option.

## Measured

Locally, the write workloads of the benchmark (`bench/remote/workloads.sh write`) at a small size, on a FUSE mount with S3 behind a proxy that answers after 50 ms, one run each:

| | waits for S3 | the same, no cache | `--async all` | the same, no cache |
|---|---:|---:|---:|---:|
| Writes of 4 KiB at random places, not synced, a second | 48,800 | 5,600 | 58,900 | 7,200 |
| The same with `fsync` after each, one job | 16 | 17 | 4,200 | 4,600 |
| The same, 16 jobs | 120 | 120 | 24,000 | 27,300 |
| A file of 256 MiB written in order, MiB/s | 173 | 176 | 362 | 333 |
| The same in four files at once | 237 | 208 | 395 | 575 |
| 200 files of 4 KiB created, one job, s | 34.9 | 23.7 | 0.60 | 0.55 |
| The same, 8 jobs | 9.6 | 6.3 | 0.44 | 0.42 |
| Removing them, one job, s | 12.8 | 12.8 | 0.16 | 0.14 |

- **Small writes that are not synced are an eighth**: each is a request where 256 of them were one.
- Synced writes and large writes are what they were: there a request was a write already.
- **Small files are created in two thirds of the time where every change waits for S3**: 118 ms a file against 175 ms, with a round trip of 50 ms. With the cache, the kernel sends the times of a file in a request of their own, and when that arrives before the data it is a commit of its own. This was not looked into further here; it is what [#63](https://github.com/fujiwara/nfs4s3/issues/63) asks.
- The four files at once with `--async all` are one run each, and differ more than the option explains.

Counted in tests: 64 writes are at least 64 requests without the cache, and the server has their data before anything is synced; 8,192 writes of 4 KiB are fewer than 1,024 requests with it.

The tests of the front end pass in both ways but the one that counts gathered writes; `make test` runs them a second time without the cache. pjdfstest on a FUSE mount without the cache: all 8,798 tests pass. The test of Samba on a mount without it passes.

xfstests, the group `quick` (656 tests), without the cache: the tests that fail are those that fail with it, and generic/490. That test looks for the smallest hole that the file system keeps. Holes are kept to the byte, and without the cache the kernel sends a write of one byte as it is, so the test finds two bytes, where with the cache it finds a page; from two bytes it computes offsets past the end of its file, and a seek there fails as it must. The script of the test expects that failure when the option is given.

## Not verified

- A measurement on real machines.
- How often the clients of Samba rename a file that has unwritten data. `make test-fuse-samba` passes on a mount without the cache.
