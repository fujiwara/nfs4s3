# ADR 0036: COPY, made by S3 for whole segments

Date: 2026-12-21

## Context

With NFSv4.2 a Linux client asks the server to copy: `cp` and every program that calls `copy_file_range` send `COPY` when source and destination are on the same mount. Without the operation the client reads the data and writes it back, which is twice the way through the network and, for the server, a read from S3 and an upload.

The data of a file is in records of segments, objects that are written once, and an extent of the file points to a record. There are two ways to copy without moving the data through the server:

- **Share**: the copy gets extents that point to the same records. One commit, no capacity. But then two files refer to the same bytes: the record of the bytes that a commit freed in a segment does not expect that, the repacking would copy shared bytes once per file, and the models of the garbage collection assume one owner.
- **Copy the object**: S3 copies the segment under a new ID (`CopyObject`), and the copy gets extents that point to the same places in the new segment. Every file has bytes of its own, as before.

## Decision

`COPY` copies objects; nothing is shared. Sharing is what `CLONE` means, and is left for when `CLONE` is done ([#28](https://github.com/fujiwara/nfs4s3/issues/28)).

- **A segment of which the range needs half or more is copied by S3.** Its data passes neither the client nor the server. Below half, the garbage collection would rewrite the new segment at once, so that part is read and written like a write, as are inline data (copied in the metadata) and a segment that S3 fails to copy. So the server also works on a store without `CopyObject`.
- **The order is that of a write**: the objects first, then one commit with the records of the new segments and the extents of the destination, under the lock of that file. The new objects exist before anything knows them, so the copy is a flight (ADR 0011): the garbage collection leaves its segments alone until it has ended. A crash in between leaves objects without a record, for the garbage collection.
- **The object of a copied segment is byte for byte the other one**: its header names the other segment, and its records the file they were written for. The record of the segment in the metadata says which segment the object is a copy of (of the first one, for a copy of a copy), and `fsck` checks the header against that. Nothing else reads the header or the records' owners.
- What the range does not need of a copied segment is recorded as freed in the same commit.
- **What is copied**: what the source held when its extents were read, after its buffered writes were stored. The copy is not atomic against writes to the source. The destination changes in one commit: the old extents of the range and what is buffered for it go, and holes of the source are holes of the copy. A read of the destination that runs meanwhile starts over, as for a truncation.
- **One request copies at most 1 GiB** and says how much it copied. The copy is made before the reply, also when the client would accept one in the background; there is no `OFFLOAD_STATUS` to ask and no callback. A copy from another server is refused with `NFS4ERR_NOTSUPP`.
- The set-ID bits of the destination go as for a write.

## Modelled

`tla/Gc.tla` has copies (`Copies`): a flush that reads what another file holds, has the object copied to a new segment, and commits. `Gc.copy.cfg` holds. `Gc.copy.fails.cfg` is a copy that is not a flight: the run takes the new object for a stray and deletes it before the commit. `TestCopyAgainstGC` is that sequence against the code: a run of the garbage collection between the copy of an object and the commit.

## Consequences

- A copy of a large file costs a `CopyObject` per 32 MiB, 16 at a time, and no transfer. It takes the capacity a second time.
- A copy of small files that share segments is read and written by the server. That saves the client's part, not the requests to S3.
- A client that mounts with 4.2 copies this way from now on without being asked. With 4.1 nothing changes.
- A copied segment that is mostly unreferenced is repacked like any other.

## Measured

Locally, a Linux client (Ubuntu 24.04, kernel 6.8) in a virtual machine, the server on the host, versitygw on a local disk as S3. `cp` of a file of 1 GiB of random data within the mount, followed by `sync`, caches of the client dropped before each run, three runs:

| Mount | Seconds | Requests of the client for three copies |
|---|---|---|
| `vers=4.2` | 0.5, 0.9, 0.8 | 3 `COPY` |
| `vers=4.1` | 16.3, 15.5, 15.1 | 12290 `READ`, 3072 `WRITE` |

The copies were compared with the original, and `fsck --verify-data` found no problems afterwards. A `CopyObject` of versitygw on a local disk is a copy of a file; on a real S3 it takes longer, and that was not measured.

With 4.2, the group `copy_range` of xfstests passes (8 tests, 2 not run), and the client test copies with `cp` and `copy_file_range` and checks that the client sent `COPY`.

## Not verified

- `CopyObject` on Amazon S3 and on stores other than versitygw. The tests of the object store run the copy against versitygw.
- How long a copy of 1 GiB takes on a real S3, against the timeout of a client (60 s with the options of the tests).
- Clients other than Linux.
