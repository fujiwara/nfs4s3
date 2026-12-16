# Known issues and open items

Things noticed during implementation that are not fixed yet. Each entry names the milestone of the [design](design.md) that should settle it. Remove an entry when it is resolved.

## VFS

- **Changes to one directory are serialized on a durable commit.** Creating or removing entries in the same directory holds the directory lock until the commit is durable, about 15 ms each in local tests (a group commit does not help, because the next operation cannot start). Measure in M5; the design's fallback is to release the lock early and delay the reply by commit sequence number. See [ADR 0003](ADR/0003-m1-vfs.md).
- **A read concurrent with a truncation can return a mix of both states.** `Read` copies the write buffer before it locks the inode, so a truncation in between leaves buffered data from before it over extents from after it. Fix by tagging the buffer with a truncation epoch and retrying the read when it changed. No milestone assigned; do it before M4 (pynfs, pjdfstest).
- **Files removed while open are deleted at once.** Needs the open state of M3 (`O/` keys).
- **No cache of inodes and directory entries, no `MultiGet`.** Every operation reads with single `Get`s (M5).
- **Segments are never deleted**, including those a failed flush uploaded without referring to them (M6).

## Metadata store (SQLite + Litestream)

- **Request volume of background compaction is not measured.** See [ADR 0002](ADR/0002-sqlite-fencing-and-compaction.md) (M5).
- **Start-up cost grows with the database**: every start restores the whole database and uploads a new snapshot (M5).
- **LTX files are buffered in memory** by the replica client before upload.
- **The SlateDB store is not tested in CI** and may drift from the interface.

## Object store

- **A large conditional single-part PUT that fails early can break the connection** on some servers; see the comment on `S3.Put`.

## CI

- The workflows have never run: nothing has been pushed yet.
