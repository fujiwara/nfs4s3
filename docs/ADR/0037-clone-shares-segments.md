# ADR 0037: CLONE, by sharing the bytes of segments

Date: 2026-12-21

## Context

`CLONE` of NFSv4.2 makes a range of a file the same as a range of another file, atomically, and is what a client sends for `cp --reflink`. `cp` of coreutils 9 tries it first for every copy. ADR 0036 made copies by copying objects and left sharing for this.

A file is extents that point to places in segments. Nothing in the format says that a byte of a segment belongs to one extent only: an extent names the segment, the record, and where in the record it begins. Segments already hold the data of several files, and the garbage collection deletes a segment when no extent points to it, which it finds by reading all extents.

Two things assumed one reference per byte:

- The bytes that commits freed in a segment are recorded, and the check of the store verifies that the bytes referenced and the bytes freed are not more than the segment has.
- **The garbage collection.** It reads the extents page by page, not at one moment. That was safe because a new reference could only appear to a segment that is in flight (ADR 0011, ADR 0020), which a run does not judge. A clone gives a file a reference to a segment that is long settled, and the source can be removed right after. A run that passed the clone's file before the clone and reaches the source's file after its removal counts no reference, and deletes a segment that is in use.

## Decision

A clone copies the extents of the range, pointing to the same segments. Nothing is copied and nothing is uploaded.

- **One commit, under the locks of both files**, after the buffered writes of the source were stored. The old extents of the range of the destination, and what is buffered for it, go as for a copy.
- **A clone is a flight, and notes the segments it refers to before its commit.** A noted segment is unsettled until the clone has ended. And a run of the garbage collection, when it has read the extents and the freed bytes, leaves alone every segment that was noted since it asked which are unsettled. The first half covers a clone that is under way when the run asks; the second one that begins and ends while the run reads.
- **The bytes that a clone gives one more reference are recorded**, in the same place as freed bytes and with the opposite meaning. Each file frees its references as before. The check verifies that the bytes referenced and freed are not more than those of the segment and those shared.
- **No block size.** A range may begin and end anywhere; `clone_blksize` is not reported.
- The count of a clone must lie within the source (`NFS4ERR_INVAL` otherwise), and 0 means up to its end, as the RFC says.
- Inline data is copied in the metadata.

This replaces what ADR 0036 said about sharing: files can now share bytes. `COPY` is unchanged and still makes bytes of its own.

## Modelled

`tla/Gc.tla` has clones (`Clones`) and a run that reads the extents file by file (`ScanByFile`). `Gc.clone.cfg` holds. `Gc.clone.fails.cfg` is a clone that notes nothing, `Gc.clone.once.fails.cfg` one that notes and a run that does not ask again: in both the run deletes the segment the clone points to. The model was extended first and found both before the code was written. `TestCloneAgainstGC` is the sequence against the code, and fails with either half removed.

## Consequences

- `cp` within a 4.2 mount of a client with coreutils 9 is a clone: it takes no time and no capacity. `copy_file_range` is still `COPY`.
- **Repacking unshares.** The repacking and the merging move what one file has of a segment, file by file. Bytes that clones share are copied once for each file, and take that much more afterwards. Nothing is lost by it; a store of many clones grows when its segments become sparse.
- The share of a segment that is in use counts every reference, so it can be above 1, and a segment with shared bytes is repacked later than its garbage would call for.
- Space used is per file: `du` counts shared bytes for each file.
- A clone of a large file is a large commit: an extent per 4 MiB at least.
- A segment that is cloned from during every run of the garbage collection is never judged by one. It is judged by the first run in which nothing clones from it.

## Measured

Locally, a Linux client (Ubuntu 24.04, kernel 6.8, coreutils 9.4) in a virtual machine, the server on the host, versitygw on a local disk as S3. `cp --reflink=always` of a file of 1 GiB within the mount, followed by `sync`, three runs: 35, 31 and 32 ms, one `CLONE` each. The third clone was compared with the original. (A copy of the same file with `COPY` took 0.5 to 0.9 s, read and written by the client 15 s; ADR 0036.)

xfstests, the tests that are in the groups `clone` and `quick`, with 4.2: 168 tests, 64 passed, 103 not run (they need a block device, `fiemap`, deduplication or other calls NFS does not have), and one fails, as expected: generic/518 wants a clone of the last, partial block of a file into the middle of another one refused, which a file system of blocks must do and this server need not. `fsck --verify-data` found no problems afterwards.

These tests size their files in blocks, and the client takes the size of a write for the block size, 1 MiB: files of 2 GiB, which filled the disk of the machine. The tests of 4.2 now mount with `bsize=4096`.

## Not verified

- Clients other than Linux.
- A clone of a file of many gigabytes: how long the commit takes, and how long both files are locked.
- How much repacking adds to a store with many clones.
