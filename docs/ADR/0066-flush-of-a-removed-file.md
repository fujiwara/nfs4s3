# ADR 0066: The flush of a removed file does not wait for S3 under a lock

Date: 2026-12-29

## Context

On EC2, removing the tree of Linux 6.8 through a FUSE mount with `--async all` took 248 s, and 125 s over NFS, where everything else of the tree is slower over NFS ([bench-results.md](../bench-results.md), 2026-12-24, and the run of 2026-12-29). Per entry that is 1.4 ms, three times what removing small files costs.

Locally, with 50 ms per request to S3, a part of that tree (6,400 files, 12,694 entries with those of git) is unpacked, added to git and removed, as the benchmark does. The removal took 17 to 19 s, and 8 s of it were 85 requests that waited 20 to 300 ms each: `UNLINK`, and `READDIRPLUS` for the attributes of an entry. Removed after everything written had reached S3, 6,400 files took 5 s where they took 15 s.

They waited for the lock of an inode. A flush whose file was removed while its data was uploaded commits no extent: it records the segment, and that the bytes in it are free. That commit was made as a commit that waits for S3, under the lock of the inode, also where the flush of a file that is there is applied under the lock and uploaded without it ([ADR 0056](0056-a-write-does-not-wait-for-the-inode.md), [ADR 0063](0063-async-per-export.md)). The locks are 256, shared by all inodes: every inode with the same lock stood still for the upload. A tree that is removed right after it was written has such a flush for every file that had not been stored yet.

What was looked at first and is not the cause: the retries of SQLite when the database is busy (a retry every 0.2 ms instead of its own steps changed nothing; the waits to begin a transaction are 2 s of the whole run, 55 ms at most), the checkpoint of SQLite on the connection that writes, and `fsync` (the same with the local directory in memory). Without the checkpoints of Litestream the waits were fewer, because an upload with a checkpoint takes longer.

## Decision

**The flush of a file that was removed commits as the flush of a file that is there**: where a write of it was answered before S3, the commit is applied under the lock and the caller waits for the upload without it.

Nothing is promised less. The commit holds the record of a segment and a count of free bytes, for the garbage collection. When it is lost in a crash, the segment is an object without a record, as after any upload whose commit never happened, and the garbage collection deletes it.

Where every change waits for S3, the flush of a file that is there waits under the lock too, and so does this one, as before.

## Checked

- `tla/Gc.tla` had the removal of a file as a truncation: a later flush wrote the file again. It now has files that are removed while a flush of them is under way (`Removals`), whose commit is the record of the segment alone, applied first and in S3 later like every commit of the model. `Gc.gone.cfg` holds (4.7 million states). `Gc.gone.fails.cfg` is a flush that does not look whether its file is still there, and gives data to a file that was removed.
- A test removes a file while its data is uploaded, holds the upload of the metadata, and asks for the attributes of the inode: without the change it waits for the upload.
- The measurement above after the change, two runs: the removal takes 10.7 and 10.8 s, 0.85 ms per entry; 40 requests wait, 0.8 s together and 20 ms each but one.

## Left as it is

After the change 40 requests of the removal still wait, 20 ms each: a change that begins while Litestream holds the database for a checkpoint waits for it ([ADR 0030](0030-apply-during-uploads.md) left that unmeasured). Litestream checkpoints when the write-ahead log has 1,000 pages, which the removal fills four times a second. Two ways to have less of it were measured, one run each, and neither makes the removal faster:

| | Requests that wait | Each | The removal |
|---|---:|---:|---:|
| As it is: a checkpoint at 1,000 pages | 42 | 20 ms | 10.8 s |
| At 10,000 pages | 7 | 35 ms | 12.5 s |
| At 50,000 pages | 2 | 12 and 83 ms | 11.1 s |

- A later checkpoint is a longer one: the waits are fewer and each is longer.
- Asking SQLite again every 0.2 ms, instead of after 1, 2, 5 and 10 ms as it does by itself, made a wait 14 ms instead of 19 (measured before the change above). That is how long the database is held.

So the threshold stays. Not to wait at all, the checkpoint would have to leave the database to the writer, which is in Litestream, or run only when nothing is written.

## Not verified

- On EC2. That the files of the tree were not all stored when the removal began there is concluded from the time per entry, which is that of the local run.
- Over NFS after the change. Before it the same part of the tree was removed in 13.0 s by a client in a virtual machine, where adding it to git took 86 s and not 25: more of it was stored by then.
- Through FUSE, the kernel sends three requests for a file it removes: the removal, the times it kept for the file, and the attributes of the directory. The second is for a file that is gone. It costs 0.07 ms.
