# ADR 0027: The garbage collection waits until what it read is in S3

Date: 2026-12-19

## Context

A review of the logic that the TLA+ models did not cover pointed at the garbage collection in the default mode.

A change of the metadata is applied to the local database, where every reader sees it, and uploaded then. Whoever makes the change holds the lock of the inode until the upload has arrived, so no other operation acts on a change that a crash can take back. The garbage collection takes no such lock: it scans the records of the segments and the extents as they are applied.

So it could see a file as removed whose removal was still on its way, find its segment without references, and delete the object. If the server went away before the upload arrived, the next one restored a file that pointed to an object that was gone.

[ADR 0024](0024-async.md) had seen this for `--async`, where a removal is acknowledged before it is in S3, and made the run wait there. Without `--async` the wait did nothing, on the argument that every commit that has returned is in S3. That says nothing about a commit that has not returned.

With the default `--gc-grace 1h` the upload must fail for an hour while deletions go through. With `--gc-grace 0` any upload under way is enough.

## Decision

**`tla/Gc.tla` tells what is applied from what is in S3.** A change is applied first and reaches S3 in a later step; a restart restores what S3 has. `NoDangling` must hold for both. The model then finds the sequence above (`Gc.applied.fails.cfg`), also with the grace time, and holds when the run waits (`WaitDurable`).

**The run waits in every mode.** Before it deletes the object of a segment it calls `Sync` of the metadata store, which now waits also on a store without lazy commits: the request goes through the commit loop and the settle loop behind every group that was taken up before it. `metastore.Syncer` is the interface; a store whose changes are in S3 when a reader sees them does not have it.

**`Sync` is modelled on its own**, since the deletion of objects now rests on it: `tla/Lazy.tla`. It found a `Sync` that is answered while a group before it is applied and not in S3: the upload of that group was given up because the store was being closed, and the loop went on with the next group. The loop now refuses every request after it has given up an upload. The server closes the store after everything that calls `Sync` has ended, so this could not happen there.

## Measured

- `TestGCWaitsForWhatItRead`: with the upload of a removal held back, the run as it was deleted the segment; it now waits and deletes it when the upload has arrived.
- `TestSyncWaitsForACommitOnItsWay`: `Sync` as it was returned at once.
- `TestSyncBehindAnUploadThatWasGivenUp`: failed without the refusal.
- The model: `Gc.cfg` 1.2 million states, `Gc.grace.cfg` 4.1 million, a minute together.

## Consequences

- A run that has something to delete while S3 does not take the metadata waits, as every change of the metadata does.
- One more request through the commit loop per segment that is deleted; it uploads nothing when nothing is on its way.
- Not looked at: the other readers that take no lock of an inode. The file system check and the statistics only read. The repacking reads without a lock and then compares under the lock of the inode before it commits.
- Not verified on a real S3.
