# ADR 0056: A write does not wait for the lock of its inode

Date: 2026-12-26

## Context

On a FUSE mount with `--async all`, writes of 4 KiB at random places of a large file that are not synced were less than half of what NFS does: 25,700 a second against 57,700 on EC2 ([#59](https://github.com/fujiwara/nfs4s3/issues/59)). Looked at locally, with S3 50 ms away:

- **The kernel sends such writes one by one.** It limits the pages of a FUSE mount that wait to be written to one hundredth of what it allows otherwise, and holds the program to the rate at which the server answers. Each write of the program was one request of 4 KiB; 150,000 of them had 8 questions for an extended attribute between them, and more requests in the background (12, 64, 256) changed nothing.
- **The server answered them one after the other.** Samples of what its goroutines did showed the writers in a queue, with the others waiting:
  - Before a write goes into the buffer, the permission is checked against the inode, under the shared lock of the inode. The commit of a flush holds that lock exclusively until its change is stored. A file that was written at 17,000 places since the last flush takes 0.25 s there, every second: a quarter of the time no write was answered.
  - The copy of the data was made with the lock of the buffer held.
  - A read copied all the buffered pieces of the file, tens of thousands, to look at the few it touches.

## Decision

**The check of a write reads the inode without its lock.** The inode is read in one piece, as it was before a change under way or after it; a check a moment later would have found the latter. The check stores nothing, and the write goes into the buffer under the buffer's own lock, as before.

**The data of a write is copied before the locks, and a read takes the buffered pieces it touches.**

## Considered

- **Keeping the buffered pieces in leaves of 512**, so that a write does not move tens of thousands of them. Written and measured: 5 % more, for 300 lines. Not kept.
- **Waiting for the buffer of a file without the lock of the table of buffers.** 6 % more, and a buffer that is forgotten while a writer waits for it becomes a way to lose a write. Not kept.
- **Not checking a write of a FUSE mount**, where the kernel has checked. The read of the inode is 15 % of the processor time; without it 7 % more writes. It is the same code for NFS, where the check is needed. Not done.
- **Letting the attributes be read while a flush commits.** The kernel asks for them from time to time and waits; no gain was measured.
- **A shorter commit of a flush.** Most of the quarter second is the store applying tens of thousands of extents. Smaller flushes, more often, would spread it; they would also make more segments.

## Not modelled

Nothing is stored in another order. A write that passed the check went into the buffer without the lock of the inode before as well: the lock was let go between the two.

## Measured

Locally, `rand-write-buffered` of `bench/fio` on a file of 256 MiB for 15 s, `--async all`, S3 behind a proxy that answers after 50 ms, three runs each.

| | writes a second |
|---|---|
| before | 25,100 to 26,500 |
| after | 30,300 to 31,100 |

A test holds the lock of an inode and writes the file; before, the write waited.

## Not verified

- On EC2, and against NFS there. The limit that is left is the kernel's: one request for each write, each answered by a thread of the server that the kernel has to wake, which costs about 30 µs. NFS sends such writes gathered, a megabyte at a time.
- Allowing the mount more pages that wait (`max_ratio` of the mount's device set to 100, by root in a virtual machine) changed nothing: 13,800 and 13,600 writes a second there. The kernel goes on applying its strict limit to a FUSE mount.
