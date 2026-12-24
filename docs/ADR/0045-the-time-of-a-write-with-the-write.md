# ADR 0045: The time of a write is committed with the write

Date: 2026-12-24

## Context

On a FUSE mount the kernel gathers writes and keeps the modification time of a file that has such writes itself ([ADR 0043](0043-fuse.md)). It sends that time in a request of its own, a change of attributes with nothing but the modification time: before it asks for a sync of the file, and when it writes gathered data out.

By default a change of attributes waits for its commit in S3. So `write` and `fsync` of a program were three requests (the data, the time, the sync) and two commits, each a round trip to S3, where a client of NFS sends the data and a `COMMIT` and gets one. The benchmark on EC2 of 2026-12-24 showed it: writes of 4 KiB with an `fsync` each were 12 a second from one job and 84 from sixteen through FUSE, 24 and 159 over NFS.

## Decision

A change of the modification time alone, for a file that has buffered writes waiting for their commit, becomes the time of those writes. It is answered at once and goes to S3 in the commit that stores the writes, as the time that the server gave them did before.

- The time is then exactly as safe as the data it belongs to: both are in S3 after `fsync` or `close`, and neither before. After a crash before that, the file has the data and the time of its last commit.
- A file without such writes is not touched by this: the time is set and committed as every attribute is. So is a change that sets anything beside the modification time, such as both times, which is what `touch`, `cp -p` and `tar` send.
- NFS is not changed. Its clients do not send the time of a write.

## Considered

- **Telling the two apart**: the time that the kernel sends for its gathered writes, and one that a program sets with `futimens` and leaves the access time alone. The requests are the same. A program that does this to a file it has written and not synced gets the time with its data, at `fsync` or `close`.
- **Not waiting for any change of times.** That would weaken what the default promises for a file that nobody is writing.

## Not modelled

The order of commits is not changed: the time travels where the time of the server's own clock travelled, in what a flush applies to the inode beside the data.

## Consequences

- A synced write on a FUSE mount is one commit.
- What the kernel writes out by itself, between the writes of a program and its `fsync`, no longer waits for a commit of the time each time.

## Measured

Locally, counted in a test: a write of 4 KiB followed by `fsync` is one commit of metadata, where it was two; the modification time in the object store after it is the one that the mount showed.

On EC2 the same day, the same instances, before and after ([bench-results.md](../bench-results.md#through-fuse)): where every change waits for S3, writes of 4 KiB with `fsync` went from 12 to 25 a second from one job and from 84 to 162 from sixteen, where NFS has 24 and 159; a file of 128 MiB was written at 152 MiB/s where it was 73. With `--async all`, a file of 8 GiB at 277 MiB/s where it was 172, and synced writes of 4 KiB from one job at 13,800 a second where they were 9,600. The second measurement has the change of [ADR 0046](0046-asynchronous-direct-io.md) in it as well, which does not touch these jobs.

xfstests, the group `quick` on a FUSE mount: the same tests fail as before, those that the script expects to.

## Not verified

- Other kernels than Linux 6.8 and 7.0: whether they send the time in the same form.
