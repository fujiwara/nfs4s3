# nfs4s3 design

This document describes the current design of nfs4s3. The decisions and their reasons are in [docs/ADR](ADR/); this document is updated with every ADR. The milestones M0 to M6 that the earlier ADRs name are those of the first design, which is in the history of this file.

## Overview

nfs4s3 is an NFSv4.1 and NFSv4.2 server, written in Go, that runs as a single process and keeps a file system in an S3 bucket. S3 is the only durable store. Metadata is an ordered key-value store, held in a SQLite database that is replicated to S3; file data is in immutable segments in S3. The local disk holds a working copy of the metadata and caches, all of which are rebuilt from S3, so the machine is disposable. Instead of serving NFS, the process can mount the file system on its own host through FUSE.

### What it promises

- By default, a change that was acknowledged is in S3: a change of the namespace or of attributes, a synchronous write, and a `COMMIT`. A server that is killed loses none of them. Weakening this is an option that is off by default (`--async`, [ADR 0024](ADR/0024-async.md)).
- Only one server serves a file system. A server that starts on a file system takes it over, and the server it replaces can acknowledge nothing from then on.
- A failing S3 shows to applications as a slow file system, not as I/O errors.
- Clients keep their open files and locks across a restart of the server.
- A request that is not idempotent and is sent again after a restart is carried out once.

### Scope

- NFSv4.1 and NFSv4.2. Of what 4.2 adds: the operations for sparse files ([ADR 0035](ADR/0035-nfs42-sparse-files.md)), copies and clones within the server ([ADR 0036](ADR/0036-copy-on-the-s3-side.md), [ADR 0037](ADR/0037-clone-shares-segments.md)) and extended attributes ([ADR 0038](ADR/0038-extended-attributes.md)). A Linux client that names no version mounts with 4.2.
- Reads, writes and POSIX semantics with mode bits.
- Share reservations and byte-range locks.
- One file system per process. Several file systems are several processes, each with its own key prefix.
- `AUTH_SYS` and `AUTH_NONE`. The server can give its clients [a part of the file system](#what-a-connection-gets), as one user or read-only; a command of its own can decide that for each connection.
- Instead of NFS, a [FUSE](#fuse) mount on the host of the process.
- [Snapshots](#snapshots) of the file system, to go back to and to restore from in a copy of the bucket.

### Not in scope

- More than one serving node. A standby prepares to take over and serves nothing.
- NFS and a FUSE mount from one process, or any two front ends.
- NFSv3, NFSv4.0, NFSv4.2.
- Delegations, pNFS.
- Kerberos, RPC over TLS. A command of its own can put a listener with TLS in front of NFS.
- NFSv4 ACLs.

### What it needs from S3

- Conditional writes: `If-None-Match` and `If-Match` on `PutObject`, and on the completion of a multipart upload.
- `CopyObject` within the bucket, for copies of files. A server that does not have it works: the data of a copy is then read and written.
- Nothing that only AWS has. The server must run on S3-compatible storage; S3 Express One Zone and directory buckets are not used.

## Architecture

```
  NFS clients (NFSv4.1, NFSv4.2)
        |
+-------|----------------------------------------------------------+
|  Transport: TCP, ONC RPC, XDR, AUTH_SYS                          |
|       |                                                          |
|  NFSv4: COMPOUND, sessions, reply cache                          |
|       |                    |                                     |
|  Client state              |                                     |
|  (clients, leases,         |                                     |
|   opens, locks, grace)     |                                     |
|       |                    |                                     |
|  VFS: POSIX semantics, permissions, file handles, inodes,        |
|       garbage collection, consistency check                      |
|       |                              |                           |
|  Metadata store                 Data path                        |
|  (ordered key-value,            (write buffer, segments,         |
|   SQLite + Litestream)           block cache, read-ahead)        |
|       |                              |                           |
|  Object store: one S3 client, conditional writes                 |
+-------|-------------------|----------|---------------------------+
        |                   |          |
   S3 bucket           local disk (working copy of the metadata,
   <fs-id>/meta/       cache of file data; emptied at every start)
   <fs-id>/seg/
```

- The NFS layer calls only the VFS, which is a POSIX file system that knows nothing of NFS. The semantics are tested without NFS.
- The client state (clients, sessions, opens, locks) is in memory. What must survive a restart goes to the metadata store through the VFS.
- Metadata and file data go to S3 through the same object store layer and the same S3 client ([ADR 0001](ADR/0001-m0-storage-foundation.md)). Failures are injected at that layer and below it in tests.
- The data path uploads a segment first and commits the metadata that refers to it afterwards. This order holds everywhere data is written or moved.

### Other stores

The layers are packages that a program outside this repository can import, and they reach the two stores through interfaces only ([ADR 0048](ADR/0048-packages-for-other-stores.md)). The command `nfs4s3` is these layers on S3 with the metadata in SQLite, and has no other choice. A command of its own can serve a file system on other stores: a durable key-value store for the metadata, any object store for the data. This document describes the command `nfs4s3`; where it says S3, such a command has its stores, and what is promised about S3 is then theirs to keep.

What the layers need from a metadata store:

- what is listed under [The store](#the-store): reads, ordered scans, and an atomic commit that returns when the batch is durable and not before;
- that opening it ends the writer before, whose commits fail from then on;
- reads that are fast: the file system reads key by key and has no cache of metadata of its own;
- for [snapshots](#snapshots) only: that it can be read as it is at one moment while it goes on.

The counters are part of the contract whether or not a file system counts.

And from an object store: a write that only succeeds when the object does not exist, reads of a range, a listing by prefix in key order with the time of the last change, a copy inside the store, and an object that can be read once its write has returned. Each interface has a conformance suite.

What belongs to the store on SQLite and not to the layers: the [standby](#standby), the [look for a server that has not stopped](#a-server-that-has-not-stopped-is-left-alone), the copy of the metadata that the consistency check of the command reads, the chain of generations, and the counts of commits for the metrics and the health check. A command on another store has them only if it brings them.

### Other front ends

The server has one front end, which is given the file system and serves it until the server stops ([ADR 0049](ADR/0049-front-end-interface.md)). NFS and the [FUSE mount](#fuse) are the two that the command has; a command of its own can bring another, and keeps the rest of the server: the stores, the metrics, the admin endpoint, the start and the stop.

A front end runs in the process of the server, because the file system keeps its locks there. What a protocol has that the file system does not, the front end keeps: open files, locks, the meaning of a path. A front end that ends, as a mount that was unmounted does, ends the server.

There is one front end per server. Two would have to agree about locks and open files, and nothing is there that they could ask.

### What a connection gets

By default every NFS connection gets the whole file system, as the user that the client says it is. Options of the server give every connection the same part of it instead: a directory as the root, a user that every request acts as, no writing. They say nothing about who may connect. A command of its own can decide for each connection, before its first request, what it gets ([ADR 0050](ADR/0050-exports-per-connection.md)): the command brings the listener, which can terminate TLS, and is asked about every connection that the listener accepts. Its answer holds as long as the connection:

- **A root.** A directory that the clients of the connection see as the root. Nothing above it or beside it can be reached: its parent is not there, and a file handle from elsewhere is not a handle here.
- **Credentials.** Every request acts as them, whatever the client sends.
- **Read-only.** Every change is refused.
- **What waits for S3.** Which changes of its clients are answered before they are in S3, instead of what the server was started with ([below](#acknowledging-before-s3-has-it)).
- **Nothing.** The connection is closed.

A client is one of what its connection was given: the root, the credentials, read-only and what waits for S3 together. It is another client than one of the same name on a connection that was given something else, and its sessions are of use only to connections that were given the same. A client that mounts one root twice, once read-only, is therefore two clients, and keeps its two connections apart.

Two things a root does not do. A directory that someone who sees more of the file system moves out of the root stays within reach of the clients that hold its handle, though they get no further up. And a file that has a name outside the root as well is one file.

## What is stored in S3

A file system is everything under the key prefix `<fs-id>/` of the bucket.

| Key | Content | Written |
| --- | --- | --- |
| `<fs-id>/meta/writer` | The head: which generation is the writer, and where the replica of the metadata is | Replaced with conditional writes, only at a takeover and when a chain is cut |
| `<fs-id>/meta/owner/<generation>` | The note of the writer of a generation: its node, its process and when it started | Once, at its claim; deleted when it stops, or by a later writer |
| `<fs-id>/meta/gen/<generation>/` | The replica directory of one generation: the files of Litestream (snapshots and files of transactions in levels) | Only by the writer of that generation; one empty file by the process that seals it |
| `<fs-id>/seg/<shard>/<segment-id>` | A data segment | Once, with `If-None-Match`; never overwritten; deleted by the garbage collection |
| `<fs-id>/snap/<snapshot-id>/meta` | The metadata of a [snapshot](#snapshots) | Once, when the snapshot is made; deleted with the snapshot |
| `<fs-id>/snap/<snapshot-id>/manifest` | What the snapshot is, and the segments it needs | Once, after everything else of the snapshot; deleted first |

There is no other object. The identity of the file system (its numeric ID and the key of the file handles) is in the metadata, under the same fencing as everything else ([ADR 0004](ADR/0004-m2-nfs41-protocol.md)).

### Segments

- A segment ID is 128 bits, 48 bits of time followed by random bits, so IDs sort by time and are unique without coordination. The shard is one byte of a hash of the ID.
- A segment holds records, each the data of one range of one file, with a checksum per record, and an index at its end. The metadata keeps the location and the checksum of each record, so a read is one range request. The index exists for the consistency check.
- A segment is closed at `--segment-size` (32 MiB). Records of several files share a segment.
- Segments are neither compressed nor encrypted. The format has a version.
- The object of a segment can be a copy of the object of another, made by S3. It then names the other segment inside, and so do its records the file they were written for; the metadata says which segment it is a copy of ([ADR 0036](ADR/0036-copy-on-the-s3-side.md)).

### The replica of the metadata

- The head names a generation, a random ID of its writer, the replica directory of the writer, and a chain: the directories before it, each with the last transaction that is read from it. The replica is what the chain holds, each directory up to that transaction, and then the directory of the writer ([ADR 0032](ADR/0032-chain-of-generations.md)).
- Only one writer ever writes into a replica directory ([ADR 0002](ADR/0002-sqlite-fencing-and-compaction.md)). What a replaced writer still uploads, compacts or deletes stays in its own directory.
- Every commit is one file of the lowest level, which holds one transaction and is named after its number. It is created with `If-None-Match`.
- Litestream compacts the files in the background (levels of 30 seconds, 5 minutes and 1 hour; the lowest level is kept for 1 minute) and the writer has a snapshot written every 24 hours, the first at a time that it draws at random at its start, between an hour and a day from then: the writers of many file systems do not upload their databases at the same instant ([ADR 0070](ADR/0070-snapshot-at-a-time-of-its-own.md)). Litestream sees the directory of the writer alone, and compacts and removes only there; the directories of a chain are read by a restore, a standby and a takeover ([ADR 0068](ADR/0068-litestream-sees-one-directory.md)).
- A seal is an empty file with the name of the next transaction, left in a directory by the process that took over from it. Seals are never removed ([ADR 0022](ADR/0022-seal.md)).

### The bucket

A server that is killed during a multipart upload leaves its parts in the bucket. A lifecycle rule that aborts incomplete multipart uploads removes them; the server does not.

## Metadata

### The store

The metadata store is an ordered key-value store with a small contract ([ADR 0001](ADR/0001-m0-storage-foundation.md)):

- reads of one key and scans in the byte order of the keys;
- a commit of a batch of changes to any keys, which is atomic and returns when the batch is in S3;
- among the changes of a batch, adding a number to a counter: the sum is right whoever else adds at the same time, and nobody reads the counter to change it ([ADR 0061](ADR/0061-quotas.md));
- an error that says the store was taken over, after which it stays unusable and the process ends.

Nothing above the store depends on more than this: no transactions with conflict detection, no SQL beyond one table of keys and values.

The store is SQLite, replicated by Litestream, which is embedded as a library. The build is pure Go, and this is the only store that the command has ([ADR 0033](ADR/0033-remove-slatedb.md)); the layers above reach it through an interface, behind which [another store](#other-stores) can be.

- SQLite has one table of keys and values. All writes go through one loop, the commit loop.
- A commit is applied to the local database first and uploaded then. A reader sees it when it is applied. The VFS keeps this from mattering: whoever makes a change holds the locks of the inodes it changes until the upload has arrived ([ADR 0003](ADR/0003-m1-vfs.md), [ADR 0007](ADR/0007-m5-data-path.md)).
- Reads are answered from the local database, many at a time, each over a connection that stays open ([ADR 0041](ADR/0041-reads-of-the-metadata.md)). A read that has begun is not cancelled with its request: it looks up a key or a bounded range.
- The local database is thrown away at every start and restored from S3, so SQLite does not `fsync` ([ADR 0030](ADR/0030-apply-during-uploads.md)).
- The size of the database is what a start without a standby costs. See [sizing.md](sizing.md).

### Keys

Keys are binary: one byte for the kind, then big-endian integers, so that the byte order of the keys is the order the VFS scans in. Values start with a version byte.

| Kind | Key | Value |
| --- | --- | --- |
| `I` | inode number | The inode: type, mode, owner, size, link count, times, change attribute, generation, device numbers, target of a symbolic link, parent of a directory, verifier of an exclusive create, the directory of its named attributes, or the inode that a named attribute belongs to |
| `D` | parent inode, hash of the name, name | Inode number and type of the entry |
| `E` | inode, offset in the file | An extent: where the data is in a segment, or the data itself (inline) |
| `S` | segment ID | Size and creation time of the segment |
| `S` | segment ID, an ID per commit | Bytes of the segment that one commit freed, or that a clone gave one more reference |
| `C` | name | Format version, inode counter, identity of the file system, the mark of a restore that has not finished, the mark of a file system that counts what is used |
| `O` | inode | Mark of a file that was removed while open |
| `L` | hash of the client's owner ID | Record of a client that may reclaim after a restart |
| `X` | inode, name | Value of an extended attribute. The name of a system attribute follows a byte of zero |
| `R` | ID of a request | Result of an operation that is not idempotent |
| `P` | snapshot ID | Record of a snapshot: its name, its time, and whether it is being made, complete or being deleted |
| `H` | snapshot ID, segment ID | A hold: the snapshot needs the segment |
| `Q` | what, kind of subject, ID | A [quota](#quotas): the bytes or the inodes that the file system, a user or a group uses, as a counter, or the limits that were set for it |

### Inodes and directories

- The root directory is inode 1. Inode numbers are reserved 1024 at a time with a commit that waits for S3, and are never reused, so a file handle cannot come to name another file. A crash leaves a gap.
- One NFS operation changes the metadata in one commit.
- Directory entries are ordered by a 63-bit hash of the name, and the hash is the `READDIR` cookie. A listing resumes with a scan from the next hash, stays correct while entries come and go, and needs no state. Entries whose hashes collide are never split across two replies ([ADR 0003](ADR/0003-m1-vfs.md)).
- The change attribute of an inode is larger after every change of content or attributes, and for a directory after every change of its entries. It is tied to the clock, so that values are not reused after a crash that lost buffered writes.
- A read does not update the access time.

### Extents

- An extent maps a range of a file to a record of a segment, or to a part of one: an overwrite or a truncation cuts extents and rewrites no data. An extent is at most 4 MiB long, so the extents of a range are found with one scan.
- A range without an extent is a hole and reads as zeros. A file that is made longer gets one, and `DEALLOCATE` makes one by cutting the extents of its range, as a truncation does at the end of a file. `SEEK` finds data and holes by the extents and the buffered writes, so a range that was written with zeros is data. `ALLOCATE` only makes a file longer: there is no space to reserve. A hole shorter than 4 KiB is sent as zeros by `READ_PLUS`.
- A read of a whole record verifies its checksum. A read of a part of a record does not.
- Data up to `--inline-threshold` (4 KiB) is stored in the extent itself, in the metadata, in two places ([ADR 0042](ADR/0042-inline-where-it-saves-a-wait.md)). At the head of a file, that is within its first 4 KiB: a small file is then one upload and is read without a segment. And anywhere in a file when the writer waits for S3, which saves it one of two uploads; with `--async all` nobody waits, and it is not done. Once a file has gathered `--inline-limit` (1 MiB) of inline data, the data is moved to a segment in the background ([ADR 0026](ADR/0026-read-path-and-flush-cost.md)).
- Bytes that a commit frees in a segment are recorded as a key of their own, not as a counter, because operations on different files free bytes of one segment at the same time. The garbage collection does not decide by these records.

## Becoming the writer: takeover and fencing

The correctness of everything else rests on one statement: **what was acknowledged as persisted is in the replica that the next writer reads, and a writer that was replaced acknowledges nothing more.** It is modelled in `models/takeover.qnt`.

### A start

Every start is a takeover, whether another server ran before or not ([ADR 0002](ADR/0002-sqlite-fencing-and-compaction.md), [ADR 0022](ADR/0022-seal.md), [ADR 0032](ADR/0032-chain-of-generations.md)):

0. **Look**, unless `--takeover` is given or a standby was told to take over: when the writer that the head names has left its note and is not known to be gone, the start fails ([ADR 0044](ADR/0044-leave-a-live-server-alone.md)). See below.
1. **Claim.** Replace the head with the next generation, by a conditional write on the head that was read. The head still points to the replica as it was.
2. **Seal.** List the replica directory the head points to, and create the file of its next transaction, empty, with `If-None-Match`. If the writer created that file meanwhile, list again. Then list once more: the last transaction that can be read is where this directory ends.
3. **Restore.** Read the database from the chain and the sealed directory, up to that transaction. A standby applies only what it has not got. The writer that was sealed may still compact its directory and remove files that were listed: when one is gone, list again, which must end at the same transaction, and begin again ([ADR 0040](ADR/0040-restore-lists-again.md)).
4. **Continue.** The new replica directory continues the one before: transaction numbers go on, and the database is not copied. Only a directory that holds nothing but its first transaction is not continued; the database, as good as empty then, is copied.
5. **Publish.** Upload the first transaction into the new directory, and replace the head, conditionally on the claim, so that it points to the new directory with the chain: the chain that was there, and the directory that was sealed. If this write is refused, another process has claimed, and this one ends as fenced.
6. **Cut, in the background.** Once the server serves and its own directory has a snapshot, which Litestream writes into a directory that has none, it writes the head without the chain, conditionally, and only then removes the directories of the generations before its own. The seals are left.

### Why it is safe

- A commit is acknowledged when its file, and every file before it, was created by the writer. The seal takes the name of the next file, so a writer whose directory was sealed fails at its next upload and finds itself fenced. Every acknowledged commit therefore lies in front of the seal, and the process that takes over reads up to the seal.
- A commit needs no request besides its upload. The head is read after an upload only when the upload was not such a file (a snapshot in its place, or nothing to upload).
- With several uploads on their way (`--commit-pipeline`), files arrive out of order. What is behind a gap was acknowledged to no one: a listing of a replica leaves it out, and the seal goes into the first gap ([ADR 0023](ADR/0023-commit-pipeline.md)).
- A seal is kept after its directory was removed. A writer that was replaced long ago would otherwise find its next file free.
- A directory is removed only after the head no longer names it, and the head drops the chain only after the directory of the writer has a snapshot. A writer removes only directories of generations before its own, and a writer that was replaced fails at the conditional write of the head and removes nothing.
- A process that stops between the claim and the publication leaves the head pointing to the replica as it was. The next start reads it.
- A write of the head whose outcome is unknown is settled by reading the head: it names its writer by a random ID ([ADR 0019](ADR/0019-head-writes.md)).
- The S3 client does not send a conditional write a second time when its outcome is unknown, because the second attempt would be refused for the writer's own first one ([ADR 0009](ADR/0009-s3-transport-faults.md)). The caller decides: a file of the replica that is refused is compared with what is there.
- A writer also reads the head every 10 seconds, so that a replaced writer that commits nothing stops serving reads.

### A server that has not stopped is left alone

A takeover is safe whoever does it, so the command that starts a server would stop another one that was started by mistake for the same file system. A start therefore looks first:

- A writer leaves a note of its generation at its claim, with its node and its process, and deletes it when it stops. It writes nothing in between. The node is what `--node-id` names, or the name of the host.
- A start that finds the note of the writer that the head names fails, and names the node and the process.
- A note does not count when its process is known to be gone, which only a process of the same node can know: no process there has that ID, or the host has booted since. A server that was killed starts again on its node.
- `--takeover` does not look. It is how a server is replaced that was killed on another node, or that hangs. Neither does a standby look that is told to take over.
- This keeps a mistake from doing harm and promises nothing: two processes that start together both find no note and both claim, and one is fenced.

A server that finds itself fenced exits. It has no other state than serving or gone.

Versions of the server that seal and continue directories must not be mixed with older ones on one file system; see [ADR 0022](ADR/0022-seal.md) and [ADR 0032](ADR/0032-chain-of-generations.md).

## How commits reach S3

- **Group commit.** One upload is under way at a time by default. The commit loop goes on applying changes meanwhile; those that wait for S3 form the next group, which is one upload. So changes share uploads in proportion to the load, at no cost in latency otherwise ([ADR 0030](ADR/0030-apply-during-uploads.md)).
- **A request is answered with an upload that began after it was applied**, never with the one that was under way.
- **`--commit-pipeline N`** lets up to N uploads be on their way. Groups are answered in the order of their commits, each when its file and all before it have arrived. Many writers that sync wait once instead of twice; fewer changes share an upload, so it costs requests ([ADR 0023](ADR/0023-commit-pipeline.md)).
- **`--group-commit-window`** makes the loop wait for more changes before it uploads. It trades latency for requests. The default is zero.
- **A commit waits for S3 without limit.** An upload that fails is tried again, with a wait that doubles up to 5 seconds, until it succeeds, the store is fenced, or the server stops. A commit that was applied is never reported as failed while readers may have seen it ([ADR 0007](ADR/0007-m5-data-path.md)).
- **Lazy commits** are answered when they are applied. They exist for `--async`, and for the exports that say the same for themselves. Changes are applied and uploaded in one order, so any later upload carries the lazy commits before it, and what a crash loses is always a tail. A timer uploads what gathered (`--async-interval`, 1 s). A sync returns when everything applied before it is in S3 ([ADR 0024](ADR/0024-async.md)).
- After an upload was given up, because the store is being closed, every further request is refused ([ADR 0027](ADR/0027-gc-waits-for-what-it-read.md)).

The commit loop is modelled in `models/lazy.qnt`, and what it reports to the health check in `models/pending.qnt`.

## Data path

### What waits for S3

In the default mode:

| Operation | Answered when |
| --- | --- |
| `WRITE`, unstable | The data is in the write buffer |
| `WRITE`, `FILE_SYNC` or `DATA_SYNC` | The data and the metadata that refers to it are in S3 |
| `COMMIT` | All buffered data of the file is in S3 |
| A change of the namespace or of attributes | Its commit is in S3 |
| A reclaim or a `RECLAIM_COMPLETE` that makes a client one that may reclaim | The record of the client is in S3 |

The write verifier is random at every start. A client that sees it change sends its uncommitted writes again.

### Writes

1. A write goes into a buffer per file. Buffered writes are visible at once: reads lay the buffer over the extents, and attributes show the buffered size and times. A flush changes nothing a client can observe, and a write does not wait for one: it goes into the buffer while the commit of a flush of its file is stored ([ADR 0056](ADR/0056-a-write-does-not-wait-for-the-inode.md)).
2. A flush is started by a `COMMIT`, a synchronous write, the background flush (`--flush-interval`, 5 s), or a buffer above half of its limit.
3. The flush hands its data to a packer, which fills segments with the records of whatever files are waiting and uploads them, four at a time. Data that is stored inline goes into the extent instead.
4. After the upload, the flush replaces the extents and updates the inode in one commit, under the lock of the inode. A flush whose file was removed meanwhile commits the record of the segment and no extent. Where a write of the flush was answered before S3, either commit is applied under the lock and uploaded without it ([ADR 0066](ADR/0066-flush-of-a-removed-file.md)).
5. A flush that fails leaves its data in the buffer.

- Flushes of one file are serialized with each other and with truncation, so a flush never brings back data beyond a new size.
- A flush looks only at the extents under its writes ([ADR 0026](ADR/0026-read-path-and-flush-cost.md)).
- A segment whose upload was not followed by a commit is garbage. A retry uploads a new segment under a new ID.
- A truncation removes or shortens extents and drops the buffered data beyond the size. The data stays in its segments until the garbage collection.

### Reads

1. What is in the write buffer is returned from it.
2. The rest is found by a scan of the extents of the range. A range without an extent is a hole and reads as zeros.
3. Data in segments is read through the block cache.

- A read that finds a segment missing reads the extents again and starts over, twice at most: the garbage collection may have moved the data. Data that is really gone fails the read with an I/O error ([ADR 0011](ADR/0011-garbage-collection.md)).
- **Block cache.** Segments are cached in blocks of 1 MiB, in memory (`--cache-memory`, 256 MiB) and, for what falls out of memory, on the local disk (`--cache-disk`, 1 GiB). A block that is shorter than 1 MiB, the last of a segment or a small segment, takes its own length of the memory. Segments never change, so nothing is invalidated. The disk tier is emptied at every start and checks what it reads ([ADR 0007](ADR/0007-m5-data-path.md)).
- **Read-ahead.** The server follows the furthest read of a file. A read near it counts as sequential, and the next window (`--read-ahead`, 32 MiB) is fetched in the background, several blocks per request. What the window has in one segment is asked for together where it lies close together there, whatever the order of the file: a file whose writes did not arrive in order is in many small extents, which go back and forth between segments ([ADR 0067](ADR/0067-read-ahead-by-segment.md)). Read-ahead is a hint: its errors are left to the read that needs the data ([ADR 0026](ADR/0026-read-path-and-flush-cost.md)).

### Backpressure and failures

- The write buffer is bounded by `--buffer-limit` (256 MiB), in memory. Above all of it an unstable write is answered with `NFS4ERR_DELAY`, and the client tries again. Nothing spills to the local disk.
- An upload or a download of a segment that fails is answered with `NFS4ERR_DELAY`, after the retries of the S3 client. A missing segment or a wrong checksum is `NFS4ERR_IO`.
- Connections to S3 are bounded (`--s3-max-connections`, 128); requests beyond wait. Nothing holds a connection while it waits for another ([ADR 0025](ADR/0025-restore-requests.md)).
- A connection to S3 that no request uses is given up after `--s3-idle-timeout` (5 s), before the server closes it: a write that is sent as the server closes its connection fails, and is not sent again without the caller knowing ([ADR 0072](ADR/0072-idle-connections-to-s3.md)).

### Copies

`COPY` copies a range of a file to another file, or to another place of the same one, without the data passing through the client ([ADR 0036](ADR/0036-copy-on-the-s3-side.md)).

- A segment of which the range needs half or more is copied as an object by S3, under a new ID, and the copy of the file points into the new segment at the same places. No data passes through the server either. What the range does not need of the new segment is unreferenced from the start. A segment that S3 fails to copy is read and written with the rest.
- The rest, small files and the ends of a range, is read and written by the server like a write. Inline data is copied in the metadata. Holes stay holes.
- A copy has bytes of its own, and takes the capacity a second time. A clone does not.
- The new objects exist before anything points to them, like an upload: the copy is a flight, and the garbage collection leaves its segments alone until it is over. A crash in between leaves objects without a record, which the garbage collection removes.
- The range of the destination changes in one commit, which waits for S3 like any other. What was buffered for the source is stored first; writes to the source during the copy may or may not be in it.
- One request copies at most 1 GiB and answers with what it copied; the client asks for the rest. The copy is made before the answer, whether the client would take one in the background or not. From another server it is refused.

### Clones

`CLONE` makes a range of a file the same as a range of another file, or of another place of the same one, at once and without copying ([ADR 0037](ADR/0037-clone-shares-segments.md)). It is what `cp --reflink` asks for, and what `cp` of a current Linux tries first.

- The extents of the clone point to the same places of the same segments as those of the source. No request goes to S3 but the commit of the metadata. Inline data is copied in the metadata; holes stay holes.
- It is one commit under the locks of both files, after what was buffered for the source was stored: the clone is the source as it was at one moment.
- The two files share bytes from then on, and neither knows. A write to one replaces its own extents; a segment lives as long as any extent points to it.
- The ranges need no alignment: an extent can begin anywhere in a record.
- Space used is counted per file, so shared bytes count for each file that has them.

## Acknowledging before S3 has it

`--async` gives up part of the default promise for speed ([ADR 0024](ADR/0024-async.md)).

| | `none` (default) | `namespace` | `all` |
| --- | --- | --- | --- |
| Create, remove, rename, link, set attributes | in S3 when answered | in S3 within `--async-interval` | in S3 within `--async-interval` |
| Synchronous writes and `COMMIT` | in S3 when answered | in S3 when answered, with every change made before | in S3 within `--flush-interval` |
| Unstable writes | in S3 within `--flush-interval` | the same | the same |

- After a crash the metadata is as it was at some earlier moment: its changes are lost from one of them on, never one in the middle. Consistency does not depend on the mode.
- Written data becomes such a change when it is flushed. Until then a later change of the namespace can be in S3 without it: a file that was created, written and renamed can have its new name and not its data.
- **A file that a rename puts in the place of another is flushed first**, and the rename is applied after the change of the flush. A program that saves a document by writing a new file and renaming it over the old one finds the old one or the new one after a crash ([ADR 0051](ADR/0051-flush-before-a-rename-that-replaces.md)). That rename waits for the upload of the data, where there is some. A rename that replaces nothing and a link do not.
- A server that is stopped uploads everything first.
- Unchanged in every mode: data is uploaded before the metadata that refers to it; inode numbers are reserved with a commit that waits; the records of clients and of repeated requests are committed as in the default mode; the garbage collection waits until what it read is in S3.
- A client that holds a file open across a crash that took the file back gets `ESTALE`.

The mode is that of the server, and an export can have another ([ADR 0063](ADR/0063-async-per-export.md)): clients that wait and clients that do not then share one file system.

- A change of a client that waits is in S3 when it is answered, with every change before it, whoever made those: the changes reach S3 in the order in which they were applied. A crash takes back the latest of what was answered early and nothing of what a client that waits was answered.
- What a client that waits reads can be lost: it sees the changes of the others when they are applied.
- A sync of a file is the sync of who asks. That of a client that waits stores what anybody wrote to the file; that of a client for which nothing waits returns at once.
- With a metadata store that cannot answer early, every change waits.

## NFSv4.1 and NFSv4.2

The protocol is implemented in this repository, from RPC and XDR up ([ADR 0004](ADR/0004-m2-nfs41-protocol.md)). The XDR code is written by hand, with a limit on every variable-length item, and the decoders are fuzzed.

### Transport

- ONC RPC version 2 over TCP with record marking; program 100003, version 4, procedures `NULL` and `COMPOUND`.
- `AUTH_SYS` and `AUTH_NONE`. Users are the numeric UID and GID the client sends, so access to the port must be restricted, unless the connection was given [credentials](#what-a-connection-gets).
- Requests of a connection run in parallel, up to the number of slots of a session. One that arrives with no other behind it is answered before the next is read, which is faster for a client that sends one at a time; when it takes more than a few milliseconds, the next are read meanwhile ([ADR 0057](ADR/0057-a-call-that-arrives-alone.md)).
- `READ` and `WRITE` are up to 1 MiB.

### COMPOUND and sessions

- Minor versions 1 and 2 are accepted; others get `NFS4ERR_MINOR_VERS_MISMATCH`. An operation that is not implemented ends the request with `NFS4ERR_NOTSUPP`, and an operation of 4.2 in a request of 4.1 with `NFS4ERR_OP_ILLEGAL`. Nothing else depends on the minor version: a client and a session are the same in both.
- `SEQUENCE` comes first, except for the operations that set up clients and sessions.
- A session has 64 slots. A slot keeps its last reply, and a retransmission gets it back without anything being run. The negotiated sizes of requests and replies are enforced.
- No state protection (`SP4_NONE`). The backchannel is accepted and never used.
- Client IDs, session IDs and stateids contain the start time of the server, so those of an earlier instance are recognized as stale.
- The server owner and scope are derived from the ID of the file system: every instance that serves it is the same server to its clients.
- There is no pseudo file system. `PUTROOTFH` gives the root of the file system.

### Operations

| Group | Operations |
| --- | --- |
| Clients and sessions | `EXCHANGE_ID`, `CREATE_SESSION`, `SEQUENCE`, `DESTROY_SESSION`, `DESTROY_CLIENTID`, `BIND_CONN_TO_SESSION`, `RECLAIM_COMPLETE` |
| File handles and lookup | `PUTROOTFH`, `PUTFH`, `GETFH`, `SAVEFH`, `RESTOREFH`, `LOOKUP`, `LOOKUPP`, `OPENATTR`, `GETATTR`, `ACCESS`, `SECINFO`, `SECINFO_NO_NAME`, `VERIFY`, `NVERIFY` |
| Namespace | `CREATE`, `REMOVE`, `RENAME`, `LINK`, `READDIR`, `READLINK`, `SETATTR` |
| Files | `OPEN`, `OPEN_DOWNGRADE`, `CLOSE`, `READ`, `WRITE`, `COMMIT` |
| Sparse files (4.2) | `SEEK`, `DEALLOCATE`, `ALLOCATE`, `READ_PLUS` |
| Copies (4.2) | `COPY`, `CLONE` |
| Extended attributes (4.2) | `GETXATTR`, `SETXATTR`, `LISTXATTRS`, `REMOVEXATTR` |
| State | `TEST_STATEID`, `FREE_STATEID` |
| Locks | `LOCK`, `LOCKT`, `LOCKU` |

### Attributes

- The mandatory attributes, and the recommended ones a client needs for POSIX semantics and to describe the file system. Attributes that are not supported are left out of a reply.
- File handles are persistent.
- `owner` and `owner_group` are numeric strings in both directions.
- Settable: size, mode, owner, group, access time and modification time. The bits of the file type in a mode, which the client of macOS sends, are dropped ([ADR 0034](ADR/0034-permissions-found-by-xfstests.md)).
- Operations that change a directory return its change attribute before and after, atomically, so that a client keeps its cache of the directory across its own changes.
- The space the file system reports in all is 4 EiB less a gibibyte, a size that cannot be taken for one: S3 has no limit, and a compatible store does not tell its own. What is reported as used is the data in the segments as the last run of the garbage collection found it. Neither limits what is written. `ALLOCATE` that would make a file grow by more than is reported as free fails with `NFS4ERR_NOSPC`. The number of files is a fixed value. A file system with [quotas](#quotas) reports what it counts, and its limits as its size; there `ALLOCATE` that would make a file longer by more than its owners may still have fails as a write would, though it takes nothing.
- The space a file uses is the bytes its extents hold, so holes take none. The inode keeps the number, and every change of the extents changes it in the same commit. Writes that are still buffered are added, which can count bytes twice until they are stored; never more than the size.

### Extended attributes

A regular file and a directory have extended attributes: pairs of a name and a value that the server stores and gives no meaning to ([ADR 0038](ADR/0038-extended-attributes.md)). They are those of NFSv4.2 (RFC 8276), which a client of Linux shows as `user.<name>`. The named attributes of NFSv4 are another store (below): neither shows what the other holds.

- An attribute is a key of the metadata, and its value is in the metadata: no segment, no request to S3 but the commit. A name has up to 255 bytes, a value up to 64 KiB, an inode up to 1024 attributes.
- Reading and listing take the right to read the file, setting and removing the right to write it. `ACCESS` answers for both.
- A change of an attribute changes the change attribute and the time of the last change of the inode, not its modification time. The inode counts its attributes, and they are deleted with it in the same commit.
- A file has **system attributes** beside them ([ADR 0054](ADR/0054-the-access-control-list-of-samba.md)): attributes that are not for everyone who may write the file. They are stored in the same way and within the same limits, under a name that begins with a byte of zero, which no name of an extended attribute may contain. So no request for an extended attribute reaches one, and no list of them has one. NFS has none. Who may use one is checked by the front end that offers it.
- A list is returned in the order of the names, in as many replies as the client's limit asks for. A list that changes between two replies can miss or repeat a name.

### Named attributes

An inode has named attributes, those of NFSv4 (`OPENATTR`), which the clients of macOS and FreeBSD use ([ADR 0039](ADR/0039-named-attributes.md)). `OPENATTR` gives the directory of the attributes of a file, and each attribute is a file in it that is looked up, listed, opened, read, written, locked and removed with the operations for files. The types of the two are reported as attribute directory and named attribute.

- The directory and the attributes are inodes. The inode of the file names its directory; the directory and each attribute name the file. No listing of a directory shows them.
- An attribute has any size: its data is in extents like that of a file, inline when it is small.
- **The file decides who may use its attributes.** Whoever may read the file may look up, list and read them; whoever may write it, and its owner, may create, write and remove them. The mode and the owner that an attribute reports are those of its creation and decide nothing, so the attributes follow a change of the mode or the owner of the file.
- A directory of attributes holds attributes only: no directory, no link, no other kind of file, and no rename into it or out of it. An attribute has no attributes. An inode has up to 1024.
- **The attributes are deleted in the commit that deletes their inode**, with their data: for a file that is removed while open, when it is closed. That commit takes the locks of the attributes, so a write to one of them that happens at the same time leaves nothing behind.
- An attribute that is removed while open is deleted at once, and so is one whose file is deleted: the open gets `NFS4ERR_STALE` from then on.
- The directory is made by the first `OPENATTR` that asks for it, and stays when the last attribute is removed.
- **`named_attr` is true for every file and directory**, whether it has attributes: a client that is told "none" may keep that answer and not ask again when it has set one. A client that asks about a file without attributes gets `NFS4ERR_NOENT` from `OPENATTR`.

### A request that is sent again after a restart

A session does not outlive the server, and with it the reply cache is lost. For `REMOVE`, `RENAME`, `LINK`, `CREATE`, `SETXATTR` and `REMOVEXATTR` the result is stored in the commit of the change, under the session, slot and position of the request, with a digest of the request ([ADR 0018](ADR/0018-repeated-requests.md)).

- The next instance answers a retransmission that matches a stored result with that result, and changes nothing. Every other request for a session it does not know gets `NFS4ERR_BADSESSION`.
- Only an operation that changed something leaves a result. One that failed may run again.
- The results end with their session, and those of earlier instances two lease times after a start.
- The verifier of an exclusive create is stored in the inode, so a repeated create finds its file after any restart ([ADR 0013](ADR/0013-long-running-test.md)).
- A server that is stopped answers the requests in progress first ([ADR 0016](ADR/0016-stopping-the-server.md)).

This is modelled in `models/replay.qnt`.

## Client state

Opens, locks and sessions are in memory. Only the names of the clients that may reclaim are stored. What a restart loses, the clients take back during the grace period.

### Clients and leases

- A client is its owner ID, under [what its connection was given](#what-a-connection-gets). The same owner with another verifier is a client that restarted, and its old state is discarded.
- The lease is `--lease-time` (90 s), renewed by every `SEQUENCE` and again when its request is answered, so that it runs from the last answer. A client whose lease ran out loses its sessions, opens and locks at once; the server is not courteous. A client with a request in progress is not expired ([ADR 0005](ADR/0005-m3-open-state-and-leases.md)).
- A client must send `RECLAIM_COMPLETE` before it is given a new open.

### Opens

- Claims: by name, by file handle, and the reclaim of an open from before a restart. Create modes: unchecked, guarded and exclusive.
- Share reservations are enforced, also for I/O with the special stateids.
- `READ`, `WRITE` and a `SETATTR` of the size check the stateid and the share reservations.
- No delegation is ever granted.

### Byte-range locks

- A lock state belongs to one lock-owner on one file and holds a list of ranges. Locking and unlocking split, merge, upgrade and downgrade as POSIX has it ([ADR 0006](ADR/0006-m4-locks-grace-and-reclaim.md)).
- Only locks of other lock-owners conflict.
- Locks are advisory: `READ` and `WRITE` do not look at them.
- The blocking kinds are answered like the others. The client gets `NFS4ERR_DENIED` and polls.

### The grace period

- A server that starts and finds records of clients is in its grace period for the lease time. It serves reclaims, and answers other opens and locks with `NFS4ERR_GRACE`.
- A reclaim by a client without a record gets `NFS4ERR_NO_GRACE`.
- The period ends early when every recorded client has sent `RECLAIM_COMPLETE`. Each reclaim extends it a little, up to twice the lease time.
- A reclaim is not compared with what the client held: only the name is stored.

### The records of clients

A record stands for "this client may hold something that nobody else was given since" ([ADR 0028](ADR/0028-client-records.md)). Two rules follow, and both are modelled in `models/clients.qnt`:

- **A client is recorded when it can hold something**: when it has reclaimed an open or a lock, or has sent `RECLAIM_COMPLETE`. Not when it makes its session.
- **No request that touches the state of clients is answered while a record is to be deleted.** A record is deleted when the lease of its client runs out, when the client is destroyed, and at the end of a grace period for a client that did not come back. Until that deletion is in S3, nobody hears that it was given what the client held.

### Files removed while open

When the last name of an open file is removed, the inode stays with no links, and the same commit marks it. The file is read and written as before. The last close deletes the inode, its extents and the mark in one commit. Marked files that are left after a restart are deleted at the end of the grace period, when clients have had their chance to reclaim their opens; with a FUSE mount, at the start ([ADR 0005](ADR/0005-m3-open-state-and-leases.md), [ADR 0006](ADR/0006-m4-locks-grace-and-reclaim.md)).

## FUSE

With `--fuse-mount` the process mounts the file system at a directory of its own host instead of serving NFS ([ADR 0043](ADR/0043-fuse.md)). It is for a program that runs on that host and works on files: an S3 gateway, an SFTP server, a batch job. Everything below the front end is the same: what is stored where, what waits for S3, takeover and fencing, the garbage collection, the standby.

- **One or the other.** A process serves NFS or mounts through FUSE. The kernel of the host caches names, attributes and data of the mount, and nothing would tell it of a change that came in over NFS.
- **No state of clients.** A node of the kernel is an inode. The front end keeps which files are open, and nothing else; there are no sessions, no leases, no grace period and nothing to reclaim.
- **Permissions are checked by the kernel**, against the mode bits, before it asks. The file system layer takes the caller only as the owner of what is created. Root is root: there is no squashing.
- **What is acknowledged.** A change of the namespace or of attributes waits for S3 as it does for NFS. Written data is in S3 when `fsync` returns and when `close` returns. `--async` weakens both as it does for NFS.
- **Small writes are gathered by the kernel** in its page cache and sent together, a megabyte at a time; it sends them before a file is synced or closed. Until then the server does not know of them: a rename of a file that is open can reach S3 before the data that a program wrote to it. An option turns the gathering off ([ADR 0053](ADR/0053-without-the-write-back-cache.md)): every write is then a request that is answered before the write returns, and what a mount promises is otherwise the same. The set-ID bits of a file are cleared by the front end when the kernel says that a write, a truncation or a change of owner calls for it, and after an allocation, a hole or a copy by anyone but root, for which the kernel says nothing. The bit of the group goes when the group may execute the file, or when the one who changed it is neither root nor of that group by the one group that the kernel names. The kernel is told not to keep the attributes of a file that has such a bit: it does not ask for the mode again after those changes.
- **The time of a write comes apart from the write**: the kernel keeps the modification time of what it has gathered, and sends it before it asks for a sync and when it writes the data out. For a file that has writes waiting for their commit, that time is committed with them and not before them: a synced write is one commit, as over NFS. A time that the kernel sends for a file that is open for writing and has no such writes yet, as it does before the data of a small file, is kept by the front end and stored at the next sync or close of the file, with the writes that have come by then: a file that is created, written and closed is two commits. A time that a program sets is committed when it is set ([ADR 0045](ADR/0045-the-time-of-a-write-with-the-write.md), [0055](ADR/0055-what-the-kernel-asks-for-a-small-file.md)).
- **The times that are stored are those that the kernel shows.** The kernel keeps the modification time and the change time of a regular file itself; the next mount shows what the server stored. The change time that the kernel sends, with a change of attributes and with the time of its writes, is stored as it is. The times that it sends for its writes are kept until the next sync or close of the file and given to the buffered writes there, since they can arrive before the last of the data; a write past the page cache has the time of the server ([ADR 0052](ADR/0052-times-of-the-kernel.md)).
- **The kernel keeps names for an hour**, those that exist and those that do not, and attributes for a second. Every change of a name passes through it, and it corrects what it keeps; the size and the times of a file change when the server flushes it ([ADR 0055](ADR/0055-what-the-kernel-asks-for-a-small-file.md)).
- **The kernel reads ahead a megabyte**, as much as one request holds, when the server is root: it sets that for its mount. Otherwise the kernel reads ahead 128 KiB, and a file that is read in order takes eight times the requests ([ADR 0058](ADR/0058-read-ahead-of-a-fuse-mount.md)).
- **Requests without the page cache** (`O_DIRECT`) that a program submits together reach the server together. The kernel does not drop the pages it has of a range when a write that the program did not wait for is answered, so the front end tells it to, before it answers a write to a file that is open that way: a read after the write gives what was written. It does not for another write that the kernel sends at once, that to a file with a set-ID bit: the kernel holds the page of such a write until the answer ([ADR 0046](ADR/0046-asynchronous-direct-io.md), [0047](ADR/0047-which-writes-drop-cached-pages.md)).
- **A failing S3 is a slow file system**, as for NFS: a request waits until the store is reachable or the write buffer has room, and is not failed. A signal ends such a wait with `EINTR`; a request that is under way is finished.
- **A rename that must not replace** (`renameat2` with `RENAME_NOREPLACE`) is one step of the file system layer: it looks for the name and moves under the same locks, so nothing that appears meanwhile is replaced. NFS has no such operation.
- **Locks** (`flock`, `fcntl`) are kept by the kernel. One host is all there is.
- **Extended attributes** are those of the `user` namespace, the same that a client of NFS sees. Beside them there is `security.NTACL`, where Samba keeps the access control list of Windows of a file: a system attribute, which the kernel lets only a privileged process change, and which a client of NFS neither sees nor changes. The server gives it no meaning. Others are refused.
- **A directory that is removed while open** is gone, unlike a file. The front end remembers what an open directory was, and answers a question for its attributes with that and no link. The kernel writes the times it keeps for an inode later, also for one that was removed in between: that is answered as done, without waiting for a flush of the file, so that a sync of the file system after a removal does not fail and a removal does not wait for the data of what it removed.
- **A listing has `.` and `..`**, and both can be looked up, so that the kernel can hand out file handles (`open_by_handle_at`) and find a file again that it has forgotten.
- **The mount is named after the file system**: its device, as `/proc/mounts` and `df` show it, is the `--fs-id`, and its type is `fuse.nfs4s3`.
- **Times** that an inode cannot hold, before 1678 or after 2262, become the nearest that it can.
- **A file without a name** (`O_TMPFILE`) is an inode with no link and the mark of a file removed while open. Giving it a name removes the mark in the same commit.
- **When the process ends**, it unmounts. While programs have files open, the directory is detached instead and their requests are answered until `--shutdown-timeout`. When the process dies, the mount is dead: programs get `ENOTCONN` until the next start, which clears the dead mount and mounts again. Their open files are gone; an NFS client would have waited and reclaimed.
- **A start** deletes the files that were removed while open, or never named, before the last process stopped: nobody has them open any more.
- **Fenced**, the process unmounts and ends, as a server of NFS does.

## VFS

### File handles

A file handle holds a version, the ID of the file system, the inode number, the generation of the inode, and a truncated HMAC-SHA256 over them: 37 bytes. A handle with a wrong MAC is `NFS4ERR_BADHANDLE`; one of a file that is gone is `NFS4ERR_STALE` in the operation that uses it. The key is created by `init` and stored in the metadata; it never changes.

For the clients of a connection that was given [a root](#what-a-connection-gets), the MAC also covers the inode of that root. Their handles are of no use under another root, nor are others of use under theirs; under one root they are the same on every connection and after a restart.

### Semantics

- Regular files, directories, symbolic links, FIFOs, sockets and device files. Hard links, but not to directories.
- A rename replaces an existing target of a fitting type, within a directory and across directories. A directory cannot be moved below itself.
- Names are up to 255 bytes.
- For NFS, permissions are checked against the mode bits with the credentials of the request, after root squash: UID 0 and GID 0 become 65534 unless `--no-root-squash` is given. For a FUSE mount the kernel has checked them.
- The owner of a file may always read and write it, because NFS clients check permissions at open. Whoever may execute a file may read it, because a client reads a program to run it and the server cannot tell that from another read. Sticky directories, set-group-ID directories, and the rules for changing owner, group, mode and times follow Linux. A write by anyone but root clears the set-ID bits, and so does a request that sets the owner or the group of a file, also to what they are ([ADR 0003](ADR/0003-m1-vfs.md), [ADR 0034](ADR/0034-permissions-found-by-xfstests.md)).

### Locking inside the server

- An operation takes the locks of all inodes it changes, in one total order, and holds them until its commit is in S3. So no other operation acts on a change that a crash can take back. The cost is that changes to one directory go one upload after the other.
- An operation that deletes an inode takes the locks of its named attributes and of their directory as well. It finds them before it has the locks, so it looks again under the locks and starts over when they changed.
- A rename across directories first takes one lock for the whole file system, which keeps the check against loops and the change of parents apart.
- Background work that moves data (repacking, merging, the move of inline data) reads without a lock, uploads its copy, and commits under the lock of the file only where the file still holds exactly what it read.

## Garbage collection

Segments are immutable, so overwrites, truncations and removals leave bytes in them that nothing refers to. The server reclaims them in the background, every `--gc-interval` (10 min). The design is in [ADR 0011](ADR/0011-garbage-collection.md), and modelled in `models/gc.qnt`.

### How it decides

- **It counts the references itself.** Every run scans all extents and sums, per segment, the bytes they refer to; bytes that clones share count once for each file. A count that is too high only delays a deletion.
- **It does not judge a segment that gained a reference while it read.** The scan is not of one moment. A flush points only to a segment that is not settled, but a clone gives a file a reference to an old segment, and the file it came from can lose its own right after: the scan may have passed the first file before and reach the second after, and count nothing. So a clone names the segments before its commit, and a run leaves alone those that were named since it began to read ([ADR 0037](ADR/0037-clone-shares-segments.md)).
- **It does not judge a segment that is not settled.** A segment is uploaded before the metadata refers to it, and the flushes that share it commit one by one. The server knows which flushes are under way, and a run leaves alone every segment that one of them can still refer to. It asks for them after it read the records of the segments ([ADR 0020](ADR/0020-more-models.md)).
- **It waits until what it read is in S3 before it deletes an object.** What makes a segment garbage may be a removal that is applied and still on its way; a crash would bring the file back ([ADR 0027](ADR/0027-gc-waits-for-what-it-read.md)).
- **It deletes the object first and the records of the segment after.** A stop in between leaves records without an object, which the next run removes.
- **It asks what the snapshots need after it has read the extents.** A segment that a snapshot holds is neither deleted nor rewritten, and while a snapshot is being made no segment is deleted ([Snapshots](#snapshots)).

### What it does

| | When | Default |
| --- | --- | --- |
| Delete a segment that nothing refers to | It has been seen so for the grace time. The grace time is for reads that found their extents before | `--gc-grace` 1 h |
| Delete an object that the metadata does not know | No flush under way can refer to it, and it is older than the stray age. The age guards against the upload of a server that was taken over and has not noticed. The same for an object of a snapshot that has no record | `--gc-stray-age` 24 h |
| Repack a sparse segment | Less than the threshold of it is in use: what is in use is copied into a new segment, and the old one loses its references. Bytes that files share are copied for each of them | `--repack-threshold` 0.5 |
| Merge small segments | Segments with less than this in use are copied together into segments of the usual size, so that files written one by one do not take a request each to read ([ADR 0029](ADR/0029-merge-small-segments.md)) | `--gc-merge-below` 1 MiB |

- Repacking and merging change no time and no change attribute. Clients cannot see them.
- A run copies at most 1 GiB.
- When a segment was first seen without references is kept in memory. After a restart the grace time starts again, which is safe because a restart leaves no reads behind.
- The compaction of the metadata replica is Litestream's.

## Snapshots

A snapshot is the file system of one moment, kept for as long as the snapshot is. It copies no data ([ADR 0059](ADR/0059-snapshots.md)); the orders below are modelled in `models/snapshot.qnt`.

- **Its ID** is a UUID of version 7 ([ADR 0065](ADR/0065-snapshot-ids-are-uuids.md)): the time it was begun, then random bits. It is shown as a UUID is written, and is 32 hex digits, without the hyphens, in the keys of its objects and wherever it is stored.
- **What it is.** Two objects: the metadata of that moment, and a manifest with the name and the time of the snapshot, the size and the checksum of the metadata, and the segments that the metadata refers to. In the metadata of the file system, a record and a hold on each of those segments. The manifest is written last, so a snapshot that has one is whole.
- **The metadata of a snapshot** is every key and value, in the order of the keys, compressed. It does not depend on what the metadata store is. Left out is what belongs to a server: the records of clients, the results of requests, the snapshots.
- **What it has.** What was written to the server before the snapshot was asked for; the server persists what it has buffered first. What a client has not sent is not in it.

### Making and deleting

The server makes a snapshot while it serves, one at a time:

1. It commits the record, as pending.
2. It reads the metadata as it is at one moment after that, into a local file. The metadata store shows itself so while it goes on; a store that cannot has no snapshots.
3. It commits the holds and waits until they are in S3, and with them everything that it read.
4. It uploads the metadata, then the manifest.
5. It commits the record as complete.

A snapshot is deleted in the other order: the record says that it is being deleted, the manifest goes, then the record with the holds, then the metadata. A server that starts, and each run of the garbage collection, takes away what is left of a snapshot that was not finished or not fully deleted.

The garbage collection deletes no segment while a record is pending: what was read refers to segments that are not held yet. It never deletes or rewrites a segment that is held. It reads the records and the holds after the extents: a segment that it found without references never gets one again, so a snapshot that begins later cannot need it.

### Restoring

A restore makes the metadata store hold what a snapshot has. It needs the file system for itself, like `gc`, and copies no data: the segments are where they were.

- It checks the metadata of the snapshot against the manifest, and that every segment is there, before it changes anything.
- It marks the store, removes what is there, loads the metadata, and removes the mark. A store with the mark is not opened; restoring again makes it whole.
- The identity of the file system and the key of its file handles are those of the snapshot. Clients have to mount again: the server knows none of them.
- The file system keeps every snapshot whose objects are all in the bucket, with its holds, also those made after the one it was put back to. A segment that only such a snapshot needs gets a record. What was written after the last snapshot is garbage.

### Serving a snapshot

A snapshot is served, read-only, beside the file system, without a restore ([ADR 0060](ADR/0060-serving-a-snapshot.md)): a view.

- **What it is.** The metadata of the snapshot, loaded into a metadata store of its own, and the segments where they are. The store belongs to the view alone and to no file system: it need not be durable, and it ends no writer. Nothing of the view is in the bucket, and the server of the file system goes on.
- **It changes nothing in the object store.** A view refuses every change, collects no garbage, and makes and deletes no snapshots. The store says that it is a view, and the file system on it is one whatever it is asked for.
- **The load.** Once: a store that is the view of the snapshot already is served as it is. A store whose load did not finish is not opened and is loaded again. A store that holds a file system or the view of another snapshot is refused.
- **Its identity** is its own, made when it is loaded: a client that mounts the file system and the view has two file systems, and the file handles of one are nothing to the other.
- **What keeps it.** The holds of the snapshot keep the segments. A snapshot that is deleted while it is served takes them away from the view: its names and attributes stay, and reading data that is gone fails.

### What differs between two snapshots

The paths that differ between two snapshots are listed from the metadata of the two alone ([ADR 0064](ADR/0064-snapshot-diff.md)): no file is looked at and no data is read, nothing is changed, and no server is needed.

- **What is listed** is what a comparison of the two trees, path by path, would find: the paths that one has and the other has not, and the paths at which they differ in anything a client can see. A file with several names is listed at each. Below a directory that was renamed, every path is listed, removed at the old name and added at the new.
- **With each path**: the inode there, the inode that was there before, and whether the data of the inode may differ from what that inode had in the older snapshot. The inode numbers are the same in all snapshots of a file system, so a file that was only renamed, or whose attributes alone changed, can be told.
- **How.** The metadata of a snapshot is in the order of its keys, so two are read side by side and only what differs is kept, with the directories of both, to make paths. An inode differs when its value does: every change that a client can see changes it. Data may differ when the inode is new, when it says so itself, or when its extents differ; the garbage collection moves no data that a snapshot holds.
- **What it costs** is the size of the metadata of the two, in time, and the directories of the two and what differs, in memory.

### A copy of the bucket

A backup is a copy of the objects under `<fs-id>/seg/` and `<fs-id>/snap/` in another bucket, made by the replication of S3 or by any tool, without the deletions. The metadata replica is not copied: the snapshots have the metadata.

- The objects arrive in any order. A snapshot is complete there when its manifest, its metadata and all its segments have arrived. The list of snapshots reads the objects alone and says which are.
- A complete snapshot is restored there as anywhere, into a metadata store that is empty. From then on the copy is a file system, and nothing must be copied into it any more.
- Nothing is deleted in the copy until it is pruned. Pruning keeps the newest complete snapshots, as many as it is told, and those that may still become complete; it deletes the other snapshots, and the segments that no snapshot that is kept names and that are older than the newest complete snapshot by a margin (24 h). A segment is uploaded before a file refers to it: one that is younger may be named by a snapshot that has not arrived.
- Pruning refuses where the metadata of a file system is: there the files need segments that no snapshot names.

## Quotas

A file system can count what is used, and hold the file system, a user or a group to a limit ([ADR 0061](ADR/0061-quotas.md)), and to a rate.

- **What is counted.** For the file system as a whole, for each user and for each group, by the owner and the group of the inodes: the bytes that the extents of regular files hold, which is their sizes less their holes, and the number of inodes. A named attribute and its directory are inodes of the owner of the file. Not counted: extended attributes, and what the bucket holds beyond the files, which is data that waits for the garbage collection and data that only a snapshot needs. Bytes that clones share are counted for each file.
- **Where the counts are.** In the metadata, as counters. The commit that stores or deletes an inode adds what that changes, for the three subjects of the inode, so a count is right whenever the metadata is: after a crash, after a takeover, with `--async`, and in a snapshot.
- **A file system counts once it is told to**, at its creation or later, by a count of all inodes while no server has it. One that does not count has no counters, and nothing is limited in it.
- **The limits** are bytes, inodes, and for the file system a number of snapshots. They come from what the server was given to ask. The command `nfs4s3` keeps them in the metadata, where the admin endpoint sets them, and its server has them in memory; a restore brings back those of the snapshot. A command of its own can decide them itself.
- **What is refused.** A new inode, a write, a copy, a clone and a change of owner that would take a subject above a limit, and a snapshot beyond the number. For a user or a group the error is that of a quota, for the file system that of a file system that is full. Nobody is exempt. What a subject has above a limit that was lowered stays, and it can only shrink.
- **A write is refused when the server takes it**, not when it is stored, and is charged to the owners of the file. What it will add is bounded by what it newly buffers and by what the file can still take below its end; for a file with holes the extents of the range are read. An overwrite adds nothing.
- **Changes that run together do not share what is left.** A change reserves in memory what it is about to add, and gives it back when it is committed or given up; buffered writes reserve until they are stored. A check counts what is reserved. A file that is written reserves somewhat ahead, so that its writes do not each read the counts, and what it has not used is taken back when another change needs it: a limit can be used up to the byte.
- **What clients see.** The size and the free space of the file system are the limit of the file system and what is counted. Clients that are known to be one user see the limits of that user and its group where they are smaller: on a FUSE mount whoever asks, over NFS the clients of a [connection that was given credentials](#what-a-connection-gets). A client that keeps writes in its cache is told at `fsync` or `close` that they were refused.
- **The consistency check** counts the inodes and compares.
- **How fast.** The limits of a subject also have rates: bytes read, bytes written, and operations in a second ([ADR 0062](ADR/0062-rates.md)). They count for who asks, the user and the group of the credentials of a request and the file system, and not for the owners of the file. An operation is every request with credentials, whatever it does. Who goes faster is not refused: the request waits, before the file system has taken any lock for it, until what its subjects drew before is paid for by the time that passed. A second of a rate can be used at once. What was drawn is in memory only: after a start everybody has that second again. A file system without a rate pays nothing for them.

## Start, stop and failures

### Start

1. Become the writer of the metadata, as described above. Without a standby this restores the whole database.
2. Read the identity of the file system, the records of clients, and the stored results of requests. Make a new write verifier.
3. If there are records of clients, begin the grace period.
4. Listen for NFS.
5. At the end of the grace period, delete the records of clients that did not come back, and the files that were removed while open and were not reclaimed.
6. In the background: cut the chain of the replica, flush, collect garbage.

### Stop

On `SIGTERM` or `SIGINT` the server reads no more requests, finishes those in progress and answers them, for up to `--shutdown-timeout` (10 s), and closes the connections ([ADR 0016](ADR/0016-stopping-the-server.md)). Then it uploads the buffered writes and everything that was acknowledged early, and closes the metadata store.

### Failures

| Event | Lost | What happens |
| --- | --- | --- |
| The process is killed or crashes | Unstable writes that no `COMMIT` covered; opens and locks in memory | The write verifier changes and clients send their writes again. Opens and locks are reclaimed in the grace period. Repeated requests are answered from stored results |
| The machine is lost | The same; the local disk held only copies | Start on another machine and point the clients' address to it |
| S3 fails for a moment | Nothing | The S3 client retries; what still fails is retried by the commit, or answered with `NFS4ERR_DELAY`. A start tries its writes a few times before it gives up |
| S3 is away for long | Nothing | Changes of metadata wait, and with them whatever needs their locks. Writes fill the buffer and are then told to wait. `/healthz` reports it |
| A second server starts | Nothing | It takes over. The first one fails at its next upload, or at its next look at the head, and exits |
| A stop between the upload of a segment and its commit | Nothing | The segment, or the part of it that was not committed, is garbage |
| A stop between the claim and the publication of the head | Nothing | The head points to the replica as it was |

## Standby

A start restores the whole metadata database, which takes as long as the database is large. A server started with `--standby` does that in advance ([ADR 0031](ADR/0031-standby.md)).

- A standby keeps a copy of the database and does nothing else. It restores from the replica that the head names, and applies what the writer adds, every `--standby-interval` (5 s). It writes nothing to S3 and does not listen for NFS.
- **It takes over only when told to**, by `SIGUSR1` or `POST /promote`. It does not watch the serving server and does not move the address that clients mount. What decides that is outside of nfs4s3.
- Taking over is the start of any server, with what is left to apply in place of the restore. The copy is brought up to the end only after the seal: what the writer acknowledged before the seal is then in the listing, and nothing can be added.
- A standby keeps its copy across a takeover by another process when the new replica directory continues the one it followed and its copy is not beyond the end of that link ([ADR 0032](ADR/0032-chain-of-generations.md)). In every other case, and whenever anything about the copy is not as expected, it restores as a server without a copy does.
- A takeover by a standby that is up to date does not grow with the database. The clients then go through the grace period as after any restart.
- A standby needs a local directory of its own with room for the database.

## Local disk

The local directory (`--dir`) holds only what can be lost at the cost of speed. Its content is replaced at every start.

| Content | When it is lost |
| --- | --- |
| The working copy of the metadata database | The next start restores it, as every start does |
| The disk tier of the block cache | Reads go to S3 until it is filled again |
| Temporary files of a restore | Nothing |

What must not be local is in the metadata: the key of the file handles, the identity that the server owner and scope are derived from, the records of clients, the inode counter. Which process is the writer is in the head.

## Operations

### Configuration

Every setting is a flag with an environment variable. There is no configuration file ([ADR 0012](ADR/0012-metrics-and-health.md)). Credentials come from the usual AWS configuration. The flags are listed in the [README](../README.md) and by `nfs4s3 --help`; those that shape the design:

| Setting | Default | |
| --- | --- | --- |
| `--bucket`, `--fs-id` | required | The bucket, and the key prefix of the file system in it |
| `--endpoint`, `--path-style` | | An S3-compatible server |
| `--takeover` | off | Take the file system over although its server has not stopped |
| `--node-id` | the name of the host | Where the server runs, for a start that is to know whether the server before it was its own |
| `--lease-time` | 90 s | The lease of clients, and the length of the grace period |
| `--async` | `none` | Which changes are acknowledged before they are in S3 |
| `--flush-interval` | 5 s | How long unstable writes may stay in memory |
| `--commit-pipeline`, `--group-commit-window` | 1, 0 | Latency of commits against requests to S3 |
| `--segment-size` | 32 MiB | Size at which a segment is closed |
| `--inline-threshold`, `--inline-limit` | 4 KiB, 1 MiB | What is stored with the metadata, and for how long |
| `--buffer-limit`, `--cache-memory`, `--cache-disk` | 256 MiB, 256 MiB, 1 GiB | Memory and disk for data |
| `--gc-interval`, `--gc-grace`, `--gc-stray-age` | 10 min, 1 h, 24 h | The garbage collection |
| `--standby` | off | Follow and wait instead of serving |
| `--fuse-mount` | | Mount at this directory through FUSE instead of serving NFS |

The inline threshold decides the size of the metadata database, and with it the time of a start; see [sizing.md](sizing.md).

### Commands

| Command | |
| --- | --- |
| `init` | Creates an empty file system: its identity and its root directory. `--quota` makes it count what is used |
| `serve` | Serves the file system over NFS, or mounts it through FUSE. Takes it over from a server that serves it |
| `fsck` | Checks the consistency of the file system and changes nothing. It reads a copy of the metadata as S3 has it, without becoming the writer, so a running server is not disturbed. `--verify-data` also downloads every segment and verifies its checksums ([ADR 0010](ADR/0010-fsck.md)) |
| `gc` | Runs the garbage collection until nothing is left to do, without serving and without the grace time. It needs the file system for itself: it fails while a server runs, and with `--takeover` that server stops |
| `snapshot create`, `snapshot delete` | Ask the server that serves the file system, at its admin endpoint, to make or to delete a [snapshot](#snapshots) |
| `snapshot list` | Lists the snapshots that the bucket has objects of, and whether they are complete. Reads the objects alone |
| `serve --snapshot` | Serves a [snapshot](#serving-a-snapshot) read-only, beside the server of the file system. Its metadata is loaded once into a file of the local directory, in a directory of its own |
| `snapshot restore` | Makes the file system what a snapshot has. It needs the file system for itself; where there is one already, it must be told to replace it |
| `snapshot prune` | In a copy of the bucket, deletes the snapshots beyond those to keep and the segments that they alone needed |
| `quota init` | Counts what the file system, the users and the groups use, after which the file system goes on counting and can be limited. It needs the file system for itself. On one that counts it counts again |
| `quota set`, `quota delete`, `quota list` | Ask the server that serves the file system, at its admin endpoint, to set or take away the [limits](#quotas) of the file system, a user or a group, or for what they use |

`fsck` also checks that every snapshot has its objects and holds the segments that its manifest names, and that those exist, and that the counts of the quotas are what the inodes add up to.

`fsck` reports as problems the states that cannot arise. What a crash may leave behind (files removed while open, bytes of a segment that nothing accounts for, objects that the metadata does not know) is counted and left to the garbage collection. There is no repair.

### Monitoring

- **Health.** With `--admin-listen`, the server answers `GET /healthz`. Healthy means that changes can be persisted: it reports failure when a commit has been waiting for S3 for longer than `--health-stall` (30 s). A failing check makes the server do nothing; what to do is for whoever watches ([ADR 0012](ADR/0012-metrics-and-health.md)).
- **Admin endpoint.** The same endpoint takes `POST /gc`, which runs the garbage collection now, `POST /promote`, which tells a standby to take over, and the requests that make, list and delete snapshots. It has no authentication and is off by default. On request it also gives the profiles of the Go runtime.
- **Metrics** are sent with OpenTelemetry, OTLP over HTTP, when the environment names a collector, and not measured otherwise ([ADR 0014](ADR/0014-opentelemetry-metrics.md)). They cover the NFS operations with their latency and status, the state held for clients, the requests to S3 as the server makes them and as S3 bills them, the commits of the metadata, the write buffer, the cache, the garbage collection and what it saw of the segments, and the standby. The list is in the [README](../README.md).
- **Logs** are structured and go to the standard error output.

## How correctness is checked

Decisions that depend on an order between concurrent actors, or across a crash, are modelled before they are written or changed ([ADR 0017](ADR/0017-tla-models.md)), in Quint ([ADR 0069](ADR/0069-models-in-quint.md)). Each model states what must hold as properties, and keeps the ways that are wrong as configurations and mutants that must fail. A sequence that a model finds becomes a test of that sequence. The server is also made to take the runs that the checker chooses from the model of the client records, and is compared with the model after every step ([ADR 0071](ADR/0071-a-model-tests-the-server.md)). The models are described in [models/README.md](../models/README.md).

| Model | Of |
| --- | --- |
| `Takeover` | Becoming the writer: the head, the seal, the pipeline, the standby, the chain of generations |
| `Lazy` | Which requests the commit loop answers, and what is in S3 by then |
| `Early` | Callers that wait for S3 beside callers that do not: when the file system asks for an upload |
| `Pending` | What the metadata store reports about the commit in progress |
| `Gc` | The garbage collection against flushes, moves, removals and restarts |
| `Snapshot` | Snapshots against the garbage collection and restarts, and the pruning of a copy of the bucket |
| `Clients` | The records of clients against expiry, the grace period and restarts |
| `Replay` | A request that is not idempotent, sent again after a restart |

The models are written by hand and are not connected to the code. Time is not in them.

| Kind of test | What it checks |
| --- | --- |
| Unit and semantics | XDR, RPC, ranges of locks, extents, each VFS operation, each NFS operation and its errors, on stores in memory |
| Conformance of the metadata store | The contract of the store, fencing included |
| Fuzzing | The decoders of XDR, of the RPC header and of whole `COMPOUND` requests |
| Crash points | Scripted scenarios with a crash, and with a failure of S3, at every request that changes a store ([ADR 0008](ADR/0008-crash-point-exploration.md)) |
| Failures of S3 | Injected at the object store, below the AWS SDK in the HTTP requests, and through a proxy in front of the S3 server ([ADR 0009](ADR/0009-s3-transport-faults.md)) |
| A killed process | A server process is killed while clients write, and everything they were promised must be there |
| Takeover | Starts with lost replies, rivals, gaps of the pipeline, standbys and chains |
| NFSv4.1 conformance | pynfs, including its tests that restart the server, with a list of expected failures |
| POSIX conformance | pjdfstest and xfstests on a mount from a Linux client, and on a FUSE mount |
| A real client | A Linux client in a virtual machine: file operations, `git`, locks held across a restart of the server |
| Long-running | Random operations checked against a model while S3 fails, the garbage collection runs and the server is killed and restarted, with and without a client ([ADR 0013](ADR/0013-long-running-test.md)) |

- The S3 server of the tests is versitygw, in a container. Latency and failures of a real S3 are imitated by a proxy in front of it.
- Every test with a client ends with `fsck --verify-data`, a `gc`, and the check again.
- A test for a guarantee is checked once to fail when the code that gives the guarantee is removed.
- Measurements on Amazon S3 are in [bench-results.md](bench-results.md) and in the ADRs.

## Limits

What is open, limited or not verified is listed in [known-issues.md](known-issues.md). The limits that follow from the design itself:

- One server serves. Failover is a takeover that something outside of nfs4s3 decides.
- By default every change of the namespace waits for one upload to S3, and changes to one directory go one after the other.
- A start without a standby restores the whole metadata database.
- A reclaim is granted to any recorded client, whatever it held before.
- Only metrics leave the server: no traces.
