# ADR 0011: Garbage collection by counting references

Date: 2026-12-17

## Context

Segments are immutable, so overwrites, truncations and removals leave bytes in them that nothing refers to. The design names three things to reclaim: segments that are no longer referenced, segments that never were (uploaded, then no commit), and segments that have become sparse. It keeps, per segment, the number of live bytes in the `S/` record, updated in the batch that changes the extents, and decides by that number.

That number cannot be trusted. Since M5 the flushes of several files share a segment and each commits on its own (ADR 0007). A server that stops after the upload and before one of those commits leaves bytes that are neither referenced nor recorded as freed. By the records, such a segment never becomes empty.

## Decisions

### 1. The GC counts the references itself

Every run scans all extents and sums, per segment, the bytes they refer to. A segment with a sum of zero is unreferenced; the ratio of the sum to the size of the segment decides about repacking. The free records are not used for decisions.

The scan is not a snapshot: it reads the extents page by page while the file system changes. It is still safe, because of what can happen to the references of a segment that is *settled* (decision 2): they only go away. An overwrite replaces an extent by pieces of it at the same or higher offsets of the same file, so a scan in key order sees a byte that stays referenced at least once. The count can be too high, never too low, and a count that is too high only delays a deletion to the next run.

On the way the GC sets the records right: where the bytes referenced plus the bytes recorded as freed are less than the size of the segment, it records the difference as freed. It reads the free records after the extents, so that a byte freed in between counts on both sides and the correction errs on the side of too little. After a run without concurrent changes, the records are exact, which is what lets `fsck` and the tests insist on it.

The price is a scan of all extents per run. With the SQLite store that is a local read. It is not measured on a large file system.

### 2. Flights: which segments the GC must not judge yet

A segment is uploaded before the metadata refers to it, and with shared segments the references arrive commit by commit. Until the last flush that has data in a segment has committed or failed, the references in the metadata are not all there will be.

The design protects such segments by age. That breaks when a commit waits for S3 longer than the age, which the server allows without limit. Instead, every flush is a *flight*, numbered in the order they begin, and a segment remembers the number of the next flight when it is created: only flights with lower numbers can have data in it. A segment is settled when all of those have ended. The GC takes the set of unsettled segments first and judges only the others.

For this to hold, a commit that refers to a segment must not happen after its flight ended. A flush therefore no longer gives up on its commit when the caller's context ends.

After a restart no flight is in the air, and everything in the metadata is settled.

### 3. Unreferenced segments wait a grace time, and reads start over if they come too late

A read finds its extents under the lock of the file and fetches the data without it. The GC could delete the segment in between. As in the design, a segment is deleted only after it has been seen unreferenced for a grace time (`--gc-grace`, 1 hour).

The grace time alone would make correctness depend on no read ever taking that long. So a read that finds a segment missing reads its extents again and starts over, twice at most: if the data was moved, the extents say where it is now. Data that is really gone still fails the read, as corruption and not as something to retry.

When a segment was first seen unreferenced is kept in memory. After a restart the time starts again. That is safe, because a restart leaves no reads behind, and it means a server that restarts more often than the grace time deletes nothing by itself.

The object is deleted first and the records of the segment after. A stop in between leaves records of a segment without references and without an object, which `fsck` accepts and the next run removes.

### 4. Stray objects: no record, no flight, old enough

The GC lists the segment prefix. An object is deleted when no flight can still have data in it, the metadata has no record of it, and it is older than `--gc-stray-age` (1 day). The first two are exact for this process; the age guards against what it cannot know, the upload of a server that was taken over and has not noticed yet.

### 5. Repacking

Segments below the threshold (`--repack-threshold`, 0.5) are rewritten, emptiest first, up to 1 GiB of copies per run. For one segment the GC

1. reads the bytes each extent refers to, and only those,
2. packs them into new segments through the same packer that flushes use, as a flight,
3. per file, under the lock of the file, replaces each extent that is still byte for byte what it was by one that points to the copy, and commits. An extent that has changed keeps its place; its copy is recorded as freed in the new segment.

The old segment loses its references and is deleted by a later run. An extent that referred to a part of a record becomes a record of its own, so repacking also sheds the unused parts of records.

Repacking does not change the inode: no time, no change attribute. Clients cannot see it.

### 6. The `gc` command runs offline

`nfs4s3 gc` opens the file system as `serve` does, runs the GC until a run finds nothing to do, and exits. Because it takes the file system over, nothing reads or writes meanwhile, and it deletes without the grace time and, by default, without the stray age. A running server stops when it is taken over; asking a running server for a run is left for the admin endpoint that comes with the metrics.

It does not delete the files that were removed while open. That is for the server to do after its grace period, when clients have had their chance to reclaim their opens.

## Tests

- Unit tests of each path, with a clock the test moves: the grace time, the stray age, repacking of whole and partial records, the limit per run, an interrupted deletion, the accounting of bytes a crash left, and the background loop.
- Races made on purpose: files truncated, removed and rewritten while their data is being copied; a GC run while one of two flushes that share a segment is held before its commit; a read whose segment is repacked and deleted between its two halves.
- `TestGCUnderLoad`: writers, truncations, removals and reads on several files while the GC runs back to back without any waiting time. Every read is compared with a model, and at the end no garbage and no inconsistency may be left.
- A scenario of `TestExplore` (ADR 0008) with four GC runs, so that a crash is tried before and after every upload, deletion and commit the GC makes.
- Each guard was removed in turn (the flights, the comparison before an extent is moved, the check for a record before a stray object is deleted, the retry of reads, the grace time, the direction of the correction); a test fails for each.

## Consequences

- `fsck` reports unaccounted bytes and stray objects as counts; after a run of the GC at rest they are zero.
- Free records accumulate, one per change that frees bytes, until their segment is deleted.
- Fragmented files stay fragmented; the GC reports the largest number of extents of one file, as the design asks.
