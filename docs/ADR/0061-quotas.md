# ADR 0061: Quotas

Date: 2026-12-26

## Context

Nothing limited what a file system holds. `--capacity` is what `df` shows and refuses nothing; S3 has no limit, and a compatible store that is full fails uploads, which a client sees as an I/O error. A file system that several users or tenants share had no way to keep one of them from taking it all, and one that is paid for by its size had none to keep it below a size ([#93](https://github.com/fujiwara/nfs4s3/issues/93)).

A limit needs a count, and the file system had none that is right at every moment: what is used was known from the last run of the garbage collection.

## Decision

**What is limited is what the files hold, by owner.** The subjects are the file system as a whole, each user and each group, by the owner and the group of the inodes. Counted are the bytes that the extents of regular files hold (their sizes less their holes, what `du` shows) and the number of inodes. Not counted is what the bucket holds beyond that: data that waits for the garbage collection, and data that only a snapshot needs. Those are not a user's to answer for, and are not known at the moment of a write.

**The counts are in the metadata, and change in the commit of the change.** The metadata store got one more kind of change in a batch: add a number to a counter. The file system adds, to the batch of every change that stores or deletes an inode, the difference between what the inode counted for before and what it counts for now, for the three subjects it belongs to. A count is right whenever the metadata is: across a crash, a takeover, with `--async`, and in a snapshot, which has the counts of its moment. There is no second commit, and no round trip to S3 that was not there.

An add is used, and not a value that the file system reads and writes back, because changes of different files of one owner are committed at the same time and none holds a lock that the others respect.

**A file system counts once it is told to.** At its creation, or later by a command that counts what the inodes hold and may not run beside a server. One that does not count has no counters and pays nothing. The same command, on a file system that counts, counts again, which is the repair for counts that are wrong.

**The limits come from a limiter.** The file system asks, for the subjects of a change that makes something larger, what they may have: bytes, inodes, and for the file system a number of snapshots. Zero is no limit. A command of one's own passes its limiter, and has the limits from wherever it likes. Without one the limits are those that were set through the admin endpoint, which are kept with the metadata, and in the memory of the server that has the file system.

**A change that would take a subject above a limit is refused**, with the error of a quota for a user or a group (`EDQUOT`, `NFS4ERR_DQUOT`) and with that of a file system that is full for the file system (`ENOSPC`, `NFS4ERR_NOSPC`). Nobody is exempt, root neither: a limit of the file system that root could pass would not be one.

- An inode is refused when it is made.
- A write is refused when the server takes it, where the client can be told, and not when it is stored. It is charged to the owners of the file, whoever writes.
- A copy and a clone are refused for what they add to the file, a change of owner for what the file holds, to the new owner.
- A snapshot is refused when the file system has as many as it may.

**What is checked is what is counted, and what is about to be.** Changes of one owner run together, so a check against the counts alone would let several of them have the same last bytes. A change reserves, in the memory of the server, what it is about to add, under one lock, and gives it back when its commit is done or given up. Buffered writes reserve until their flush has stored them. A check sees the counts and what is reserved.

**The bytes that a buffered write will add are not known when it is taken**, without reading the extents below it. They are bounded instead: no more than the write newly buffers, and no more than the file can still take below its end, which the inode says. For a file without holes that is exact. For a file with holes it would charge a write over stored data as if it filled a hole, so there the extents of the range are read, when the owners have a limit of bytes at all.

**A file that is written reserves ahead.** A check reads the counts of each subject that has a limit, which cost several times what a small write costs. A file therefore reserves more than its write needs, up to a megabyte and never more than a 64th of what its owners have left, and the writes after it take from that without asking. What is reserved ahead and not used is taken back when a change of anyone would otherwise be refused, so a limit can be used up to the byte.

**`df` shows the limits, and the option for its size is gone.** `--capacity` was the size that the file system reported, 1 PiB by default, and limited nothing. Beside a limit that does limit it would be a second size, of which one is true. It is removed. A file system that counts reports what is counted as used, and a limit of the file system as its size. One without such a limit reports 4 EiB less a gibibyte: a size that nobody takes for one, where 1 PiB could be a real one. Amazon EFS reports 8 EiB for the same reason. Half of that is used here because twice the free space has to be an offset in a file: `ALLOCATE` is refused beyond the free space that is reported, and a program that tries that (xfstests generic/213) asks for twice of it. A gibibyte less keeps it so when a client has rounded the size up to its blocks; the client of Linux made 8 EiB less a block into 8 EiB, which is more than a signed number of 64 bits holds. `ALLOCATE` is refused also beyond what the owners of the file may still have. Where the clients are known to be one user, they see the limits of that user and that group, where those are smaller: with a FUSE mount the user who asks, with NFS the user that an export makes of its clients.

## Considered

- **Counting what the bucket holds.** It is what is paid for. It is known only after the garbage collection has looked, changes without anyone writing, and cannot be told to the user whose write is refused. A limit on the bucket would be another one, beside these.
- **Counts in memory, written now and then.** A crash would leave them wrong, and a takeover would need a recount of every inode before it serves.
- **A copy of the counts in memory, kept in step at every commit.** It would make a check free. The commits are made in some twenty-five places; the copy would be wrong after any that fails, and nothing would notice. Reserving ahead removes the reads where they cost.
- **Charging at the flush.** Exact, and too late: the write has been acknowledged, and the flush has nobody to refuse.
- **Limits by directory.** What a tenant with a directory wants. A count per tree has to be found from an inode by walking up, and moved on every rename across trees. Left for later; a tenant that is one user to the server is limited by that user now.
- **Soft limits with a time of grace, and limits on operations per second or on connections.** Not now.
- **The limits in a file of the server or in flags.** They would have to be the same on a standby and after a restore, which metadata is by itself.

## Modelled

Nothing. The counts are in the batch of the change they count, so there is no order between them and the change that a crash or a second actor could get wrong; the store applies a batch as one. The checks are a test and a reservation under one lock, in memory, of a server that is the only one. What they could get wrong is a limit that is passed, not data that is lost or given twice.

## Measured

Locally, on the SQLite store with the object store in memory, one writer, changes not waiting for S3:

| | not counting | counting | with limits on the file system, the user and the group |
|---|---|---|---|
| A write of 4 KiB at the end of a file | 20 to 22 µs | 20 to 22 µs | 21 to 23 µs |
| A file created | 4.5 to 4.6 ms | 4.7 ms | 4.7 to 4.8 ms |

Before files reserved ahead, a write with the three limits took 76 to 79 µs: three reads of the counts for each write.

That a guard is needed was checked once for each: without it a test fails. The counts are compared with a count of the inodes at the end of every test of the file system that checks its store, the tests of random operations and of crashes among them.

With clients: a FUSE mount in a container, where a user with a quota was refused with `EDQUOT` at `fsync` and at `touch`, saw the quota as the size of the file system, and could write again after removing a file (`make test-fuse-container`); and a Linux NFS client in a virtual machine (Ubuntu 24.04, kernel 6.8) against a server whose limiter is its own, where the tenant with a quota saw 8 MiB as the size, `dd` failed with `Disk quota exceeded` at `fsync`, and the other tenant wrote more (`make test-linux-export`).

With the size of 4 EiB less a gibibyte, `df -h` shows `4.0E` on a FUSE mount and on the NFS client, and xfstests generic/213, which allocates twice the free space and expects to be refused, and generic/130 pass over NFSv4.2. With 8 EiB less a block the client of Linux showed 9223372036854775808 bytes.

## Not verified

- No run on EC2, and none of the jobs of the benchmark with a file system that counts. The measurement above has one writer; many writers of one owner share the lock of the checks when they need more than they reserved.
- A file system with many owners: each has two counters and at most one record of limits. A million owners were not tried.
- A limiter of one's own that is slow. It is asked under the lock of the checks.
- The clients of FreeBSD and macOS, with a quota or with the size of 4 EiB.
