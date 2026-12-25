# ADR 0052: A FUSE mount stores the times that the kernel shows

Date: 2026-12-25

## Context

On a FUSE mount the kernel keeps the modification time and the change time of a regular file itself, and goes on showing its own while it has the file ([ADR 0043](0043-fuse.md)). What the server stores is seen at the next mount, or when the kernel has dropped the inode. Since [ADR 0045](0045-the-time-of-a-write-with-the-write.md) the modification time that the kernel sends for its gathered writes is stored with those writes.

The two differed ([#65](https://github.com/fujiwara/nfs4s3/issues/65)), by the time between a request and its answer, or between a write of the program and the moment the kernel sent it:

- **The change time was always the server's.** The kernel sends its change time with every change of the attributes of a file and with the time of its writes, and it was ignored.
- **The times of a write were the server's when the kernel sent them before the data.** Before it asks for a sync of a file, or to close it, the kernel sends the data without waiting for the answers, and the times in a request that it waits for. The times can arrive before the last of the data, and each write that arrived then was given the time of the server's clock. Seen in a trace of the requests: a file of 400 kB that was written and closed had the times first and 26 writes after them.

## Decision

**The change time that the kernel sends is stored as it is**, with a change of attributes and with the time of the writes. The file system layer takes a change time only from a front end; no client of NFS can set one.

- With writes that are buffered, the change time goes where the modification time goes: into the commit of their flush, and it is what the file shows until then. A change time that is set later replaces it, so that the flush does not put the earlier one back.
- A write that arrives after the times were given has the time of the server's clock again, as before.

**The front end keeps the times that the kernel sent for a file until the next sync or close of that file, and gives them to the buffered writes once more there.** By then the kernel has sent the times that belong to all the data it has sent, whichever came first.

- A write past the page cache has no time of the kernel. It forgets the times that are kept, and so does a change of other attributes: the time of the server, or the one that was set, is then the later one.
- Times are kept for 4,096 files at most. Those of a file that is never synced or closed again stay; beyond that number all are forgotten, and the writes that would have got them have the time of the server.

## Considered

- **Giving the kept times to a write when it arrives.** A write that the program made after those times would have a time that is too early until the kernel sends the next ones; after a crash in between, a file that changed could have the modification time it had before, and a program that compares times would miss the change. At a sync the kernel has said what the times are.
- **Leaving the change time alone.** It is off by milliseconds. But a program that keeps the change time to see whether a file changed, as `git` and backup programs can, sees a change after every mount.

## Not modelled

The order of commits is not changed. The times travel where the times of the server's clock travelled.

## Measured

- A test compares what `stat` shows through the mount with what the inode holds, after a write, a write of 400 kB that is closed later, a change of the mode, a truncation, a link, a rename, the removal of a link and a change of the times. Before, all but the first differed in the change time, by 1 to 38 ms.
- A test sends the requests in the order that the kernel cannot be made to choose: the times, then the write, then the flush. The file has the times that were sent; with a write past the page cache, or a change of the mode in between, it has those of the server.

## Not verified

- Other kernels than Linux 6.8: whether they send the change time, and the times before a sync, in the same way.
- Data that the kernel writes out by itself while the file stays open, and a sync of the whole file system (`syncfs`): there the kernel was seen to send the data without the times. The server flushes such data with the time of its own clock, and the times of the kernel arrive with the next sync or close of the file, in a commit of their own. In between the two differ.
