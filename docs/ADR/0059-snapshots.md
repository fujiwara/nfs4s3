# ADR 0059: Snapshots, and a backup in a copy of the bucket

Date: 2026-12-26

## Context

A file system could not be kept as it was at one moment. Two things were asked for: a point to go back to, and a backup in another bucket, which S3 fills by replication or any tool that copies objects.

What is in the bucket is not such a point by itself:

- The metadata is a replica that changes all the time. A copy of its files taken while they change need not be one that can be restored.
- A segment is deleted when no file refers to it. A copy of the metadata of yesterday refers to segments that are gone.
- A copy of the bucket gets the objects in any order and some time later. Without a deletion that is copied, it keeps every segment for ever; with it, it loses what the garbage collection deleted, and a mistake with it.

## Decision

**A snapshot is two objects, and holds on segments.** `<fs-id>/snap/<id>/meta` has the metadata of one moment; `<fs-id>/snap/<id>/manifest` says what the snapshot is, with the size and the checksum of the first object and the segments that the metadata refers to. No segment is copied. In the metadata of the file system a snapshot has a record and, for each of its segments, a hold. The manifest is written last: a snapshot that has one is whole, and that is how a copy of the bucket knows.

**The metadata of a snapshot does not depend on the metadata store.** It is every key and value, in the order of the keys, compressed. What belongs to a server is left out: the records of clients, the results of requests, and the snapshots themselves. The metadata store shows itself as it is at one moment while it goes on; a store that cannot has no snapshots.

**The server makes it, without stopping.** A command asks the server at its admin endpoint. The steps:

1. The server persists what it has buffered.
2. It commits the record, as pending. While a snapshot is pending, the garbage collection deletes no segment.
3. It reads the metadata of one moment, into a local file.
4. It commits the holds, and waits until they are in S3.
5. It uploads the metadata, then the manifest.
6. It commits the record as complete.

A server that starts takes away what a server before it left of a snapshot that was not finished.

**The garbage collection asks what the snapshots need after it has read the extents.** A segment that is held is neither deleted nor rewritten. Objects of a snapshot that the metadata does not know are deleted when they are older than the stray age.

**A snapshot is deleted by the server**: the record says so first, then the manifest goes, then the record with the holds, then the metadata. The segments that only it needed go with the next runs of the garbage collection.

**A restore replaces the metadata, where the segments are.** It needs the file system for itself, as `gc` does. It marks the metadata store, removes what is there, loads the metadata of the snapshot, and removes the mark; a store with the mark is not opened, and restoring again makes it whole. The file system keeps the snapshots whose objects are all in the bucket, later ones included, with their holds; a segment that only a later snapshot needs gets a record. The same command puts a file system back in its own bucket and makes one in a copy of the bucket.

**A copy of the bucket gets `<fs-id>/seg/` and `<fs-id>/snap/`, and no deletions.** There a snapshot is complete when its manifest, its metadata and all its segments have arrived, which the list of snapshots shows, reading only the objects. Pruning keeps the newest complete snapshots and deletes the segments that no snapshot that is kept names, of those that are older than the newest complete snapshot by a margin (24 h). It refuses where the metadata of a file system is.

## Why the orders are what they are

- **Pending before the view.** The view refers to segments that are not held yet. A file that is removed then leaves a segment that nothing refers to and nothing holds.
- **The snapshots are read late by a run.** A segment that a run found without references never gets one again: a flush points to a new segment, and a clone to one that a file refers to. So a snapshot that begins after the run has read the extents cannot need what the run deletes; one that began earlier is pending, or has its holds. Read before the extents, a snapshot made in between would hold what the run takes for garbage.
- **The holds are in S3 before the manifest is written.** With them, everything that the view saw is in S3. A restart cannot bring back a file that refers to a segment that the view did not see, which pruning in the copy could have deleted by a manifest that arrived.
- **The margin of pruning.** A segment that the newest complete snapshot does not name was either given up before it, and then nothing later names it, or it was uploaded and not yet referred to, and then a later snapshot names it. The margin is longer than the second takes.

## Considered

- **Copying the files of the replica of the metadata.** It needs no code in the server. It ties a snapshot to the store on SQLite and to Litestream's files, and a copy taken while they are compacted need not restore.
- **A snapshot from the replica in S3**, restored by another process as `fsck` does. The server is not involved, but nothing keeps the garbage collection from deleting between the moment that was restored and the holds.
- **Versioning of the bucket instead of holds.** nfs4s3 does not depend on versioning, and a restore would have to find the version of each segment.
- **Reference counts for segments shared with snapshots.** The garbage collection counts references itself ([ADR 0011](0011-garbage-collection.md)); holds are counted the same way, by reading them.
- **Copying the segments into the snapshot.** A snapshot would cost the size of the file system.
- **A scheduled snapshot in the server, a read-only mount of a snapshot, a copy to another file system ID.** Not now; see the known issues.

## Modelled

`tla/Snapshot.tla`: writes, clones and removals of files, snapshots made step by step and deleted, runs of the garbage collection, restarts at any step, and a copy of the bucket where segments and manifests arrive in any order and are pruned. `SnapshotWhole`: whatever a manifest names exists, for as long as the manifest does. `CopyWhole`: pruning has taken nothing that a snapshot from the one it kept from on names.

The wrong ways are kept: a run that deletes while a snapshot is pending, one that ignores the holds, one that reads the snapshots before the extents, a manifest before the holds are committed, and pruning without the margin. The sequences are tests: `TestGCDeletesNothingWhileASnapshotIsMade`, `TestGCKeepsHeldSegments`, `TestGCAsksForSnapshotsLate`, `TestSnapshotOrder` and `TestPruneBucket`.

Not in the model: the order of the reads of the garbage collection against flushes (`Gc.tla`), and a file system that was put back to a snapshot.

## Measured

Locally, with the metadata in SQLite and the objects in memory, so without the time of S3:

| | 60,000 keys (20,000 files) | 1,000,000 keys |
|---|---|---|
| The snapshot | 0.4 s | 1.1 s |
| of which the metadata is read (the view is held) | 0.07 s | 1.0 s |
| The object with the metadata | 1.2 MB | 19.8 MB |
| Restore into an empty store in memory | 0.06 s | 1.4 s |
| Restore in place, SQLite | 1.4 s | 18.4 s |

A writer that committed one small write after the other made 184 commits a second alone and 142 while the snapshot of a million keys was made. The keys of the larger one were made up, about 130 bytes each with values that do not compress; a file is about three keys.

With a mount through FUSE in a container, a file that was written and synced, a snapshot, changes, and a restore gave the file as it was (`make test-fuse-container`).

## Not verified

- On a real S3, and with replication between buckets. The copy of the tests is made by copying the objects.
- With an NFS client. The restore was tried with a FUSE mount only; what a client that stays mounted across a restore sees was not looked at.
- A view that is held for minutes while clients write: the metadata store keeps what the view needs until it is closed, and what that costs with Litestream was measured for a second only.
- A file system with tens of millions of files. The metadata is written whole each time, and the holds are a key per segment and snapshot.
- Pruning when the clocks of the servers that made the segments and the snapshots differ by more than the margin.
