# ADR 0055: Fewer requests, and fewer waits, for a small file on a FUSE mount

Date: 2026-12-26

## Context

On a FUSE mount, removing files took twice as long as over NFS ([#61](https://github.com/fujiwara/nfs4s3/issues/61)), and where every change waits for S3 a small file was created 1.5 times slower ([#63](https://github.com/fujiwara/nfs4s3/issues/63)). The requests of the kernel were traced and timed, with S3 50 ms away.

- **A removal waited for the flush of the file it removed.** After it removes, renames or links a file, the kernel sends the times it keeps for that inode, and waits for the answer. A change of attributes waits for a flush of the file that is under way, and the flush of a file that was just written holds the file until its commit is stored. Of 8.4 s for 3,000 removals with `--async all`, 5.4 s were these requests.
- **The front end looked the name up before it removed it**, to say whether it was a directory: a second read of the directory for every removal.
- **The kernel asked for every name again after a second.** Names were kept as long as attributes. A tree that is written and removed later was looked up file by file.
- **A file that is created, written and closed was three waits for S3**: the creation, the times, and the data. The kernel sends the times of its gathered writes before it sends the last of the data ([ADR 0052](0052-times-of-the-kernel.md)), so they found no writes to travel with ([ADR 0045](0045-the-time-of-a-write-with-the-write.md)) and were committed by themselves.

## Decision

**The times that the kernel sends for a file that is open for writing are not committed when they arrive.** The kernel marks such a request with the open file. No program waits for it: it is the kernel that writes out what it keeps, before a sync or a close, and both follow. The front end keeps the times, answers with them, and stores them at the next sync or close of the file: with the buffered writes when there are some, which is one commit, and by themselves when there are none.

- Times that a program sets (`utimensat`, `touch`) come without that mark, and are committed before they are answered, as before.
- A change of other attributes stores the times that are owed first, unless it sets the modification time or the size itself.
- The end of the mount stores what is still owed. Times are kept for 4,096 files; when all of them are owed, the next are committed when they arrive.
- Without the write-back cache ([ADR 0053](0053-without-the-write-back-cache.md)) the kernel keeps no times, and nothing changes.

**The times of a file that is gone are not waited for.** A change of nothing but times looks first whether the inode is still there, without waiting for its flush.

**Removing a name is one step of the file system layer**, which refuses a directory for `unlink` and anything else for `rmdir` under the locks it removes with.

**The kernel keeps a name for an hour**, and also that a name does not exist. Every change of a name passes through the kernel of the one host that mounts the file system, which corrects what it keeps; nothing else changes names. Attributes are kept for a second, as before.

## Considered

- **Committing the times with the creation.** The creation is answered before the times exist.
- **Not flushing a file in the background while it may be removed.** The flush is what `--async all` promises within its interval.
- **Keeping attributes for an hour too.** The size and the times of a file that is flushed are the server's to say; a second costs a request now and then, not one per file.

## Not modelled

No order between commits changes. The times that are owed are in memory, as the buffered writes are, and reach S3 no later than those: at the sync or close that a program waits for. A crash before that loses times that nobody was told were stored.

## Measured

Locally, S3 behind a proxy that answers after 50 ms, files of 4 KiB written by `fio` and removed.

| | before | after |
|---|---|---|
| `--async all`, 10,000 files, one job: create | 18.2 s | 11.7 s |
| remove | 19.4 s | 7.4 s |
| `--async all`, 10,000 files, 8 jobs: create | 8.4 s | 4.8 s |
| remove | 7.3 s | 7.0 s |
| changes wait, 200 files, one job: create | 34.9 s | 24.6 s |

- Where changes wait, a file that is created, written and closed is two commits; a test counts them.
- Tests send the requests as the kernel does: the times before the data, with no data, before a change of the mode, a truncation and a write past the page cache, and at the end of the mount. Each fails without the part it is for.
- `pjdfstest` passes on a mount with the change, and the `xfstests` that passed before do.

## Not verified

- On EC2, and against NFS there: the numbers of [bench-results.md](../bench-results.md) are from before.
- Removing with 8 jobs gained little: the removals of one directory wait for each other, and that is not changed.
- Other kernels than Linux 6.8.
