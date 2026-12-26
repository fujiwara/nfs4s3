# ADR 0060: Serving a snapshot, read-only, beside the file system

Date: 2026-12-26

## Context

A snapshot ([ADR 0059](0059-snapshots.md)) could only be restored: in the bucket of the file system, which puts the whole file system back, or in a copy of the bucket, which needs every segment copied first. To get one file back, neither is what one wants. What is wanted is the snapshot mounted beside the file system, so that a file is copied from one mount to the other.

The segments of a snapshot are under the ID of the file system, and its metadata names them by their ID alone. A second file system with another ID in the same bucket would not find them.

## Decision

**A snapshot is served as a view: its metadata in a store of its own, and the segments where they are.** No second file system is made in the bucket. A server is started with the ID of a snapshot (`serve --snapshot`); it loads the metadata of the snapshot into a metadata store that belongs to the view alone, and serves that, through NFS or a FUSE mount, while the server of the file system goes on. It takes nothing from that server: not the metadata replica, not its lock, and it is not a writer that the other is fenced by.

**The view changes nothing in the object store.** The file system that is a view

- refuses every change, whoever asks and whatever the modes allow, with the error of a read-only file system; a FUSE mount is mounted read-only;
- collects no garbage: it would take the segments that the file system got since the snapshot for objects that nobody knows;
- makes and deletes no snapshots;
- has the object store behind something that refuses to write, copy and delete, so that a mistake in the above does not reach the objects.

The store says that it is a view, with the snapshot it is of; opening the file system on such a store gives a view whatever it is asked for.

**The store of the view is any metadata store.** The metadata of a snapshot is keys and values, and the load goes through the interface of the store. The store need not be durable, since it can be loaded again, need not end a writer before, and need not show itself at one moment. A command of one's own passes what it likes. The command `nfs4s3` uses a SQLite file in the local directory, without a replica: the store in memory would need the whole metadata in memory.

**The load is done once.** A store that is the view of the snapshot already is served as it is, without a request to the object store. A load is marked like a restore: a store whose load did not finish is not opened, and is loaded again. A store that holds a file system, or the view of another snapshot, is refused, as is one that has the mark of a restore: a view is never loaded over metadata that is somebody's.

**The view has an identity of its own.** The numeric ID of the file system and the key of its file handles are made anew when the view is loaded, and stay for as long as the store does. A client that mounts both has two file systems, and a file handle of one is nothing to the other.

**The local directory of the command is one per snapshot**, apart from that of the file system: the metadata, the cache of data on disk and the temporary files. The server of the file system empties its own directory when it starts, and may run on the same host with the same `--dir`. One process at a time has the directory of a snapshot.

**Nothing keeps the snapshot while it is served.** Deleting it lets the garbage collection delete its segments, and reads of the view then fail. That was accepted; a guard can come later.

## Considered

- **A second file system ID in the bucket, restored from the snapshot.** Its segments would have to be copied, or the metadata would have to say where each segment is. A view needs neither, and leaves nothing in the bucket to clean up.
- **The view in memory.** A second for a million keys, and no file to keep. It needs the metadata in memory, which a large file system does not have; a command of one's own can still do it.
- **Reading the metadata of the snapshot in place, by ranges.** Needs another format of the object: sorted blocks with an index, instead of one compressed stream. It would start at once and need no local file, and each read of metadata would be a request to S3. Left for when it is needed.
- **Read-only by the credentials of each front end alone**, as an export is. A front end of one's own would have to remember it. The file system refuses instead.

## Modelled

Nothing new. The view writes no object, and its load is the load of a restore with its mark. What keeps the segments is the hold of the snapshot, which `tla/Snapshot.tla` has.

## Measured

Locally, a snapshot of a million keys (89 bytes each, values that do not compress; 10.7 MB as an object):

| | |
|---|---|
| Load into the SQLite file | 6.6 s |
| The directory afterwards | 111 MB |
| Opening it again, loaded | under a millisecond |
| Load into the store in memory | 1.0 s |

In a Linux virtual machine (Ubuntu 24.04, kernel 6.8), one NFS client with the file system and the snapshot mounted, in both orders: the snapshot had the files as they were while the file system was changed, every change of it failed as on a read-only file system, a file was copied back, and the server of the snapshot was started again under the mount (`make test-linux-snapshot`). The same with FUSE mounts in a container (`make test-fuse-container`).

A snapshot that is deleted while it is mounted, in the same two tests, after the garbage collection has deleted its segments: the mount stays and lists the files with their sizes, reading a file whose data only the snapshot had fails with `EIO` through NFS and through FUSE, without hanging, files whose data the file system still has are read, and the server goes on and logs the object that is missing.

The client kept the two apart also when the view had the identity of the file system: the test passed with that too. The identity of its own is a precaution, not something this client was seen to need.

## Not verified

- A snapshot that is deleted while it is served, when the client or the server has the data in a cache: the reads that were tried were of a file that had not been read before.
- Clients other than that of Linux with both mounted.
- A view of a large file system: how long the load takes with tens of millions of files, and the local file it leaves.
- On a real S3.
