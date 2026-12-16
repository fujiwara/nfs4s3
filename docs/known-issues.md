# Known issues and open items

Things noticed during implementation that are not fixed yet. Each entry names the milestone of the [design](design.md) that should settle it. Remove an entry when it is resolved.

## VFS

- **Changes to one directory are serialized on a durable commit.** Creating or removing entries in the same directory holds the directory lock until the commit is durable, about 15 ms each in local tests (a group commit does not help, because the next operation cannot start). Measure in M5; the design's fallback is to release the lock early and delay the reply by commit sequence number. See [ADR 0003](ADR/0003-m1-vfs.md).
- **A read concurrent with a truncation can return a mix of both states.** `Read` copies the write buffer before it locks the inode, so a truncation in between leaves buffered data from before it over extents from after it. Fix by tagging the buffer with a truncation epoch and retrying the read when it changed. No milestone assigned; do it before M4 (pynfs, pjdfstest).
- **Files removed while open are deleted at once.** Needs the open state of M3 (`O/` keys).
- **No cache of inodes and directory entries, no `MultiGet`.** Every operation reads with single `Get`s (M5).
- **Segments are never deleted**, including those a failed flush uploaded without referring to them (M6).

## NFS server

- **Not yet verified with a Linux client.** `scripts/linux-client-test.sh` is written and has not been run; the server is only tested with the client in the tests of `internal/nfs4`. This is the completion condition of M2.
- **The state of a client never expires.** There is no lease expiry: clients, sessions and opens of a client that vanishes stay in memory until the server restarts (M3).
- **Nothing is reclaimed after a restart.** Opens are gone, `CLAIM_PREVIOUS` gets `NFS4ERR_NO_GRACE`, and a Linux client reports I/O errors on files it had open (M3, M4).
- **Share reservations are recorded and not enforced** (M3).
- **No locks**: LOCK, LOCKT and LOCKU get `NFS4ERR_NOTSUPP` (M4).
- **EXCHANGE_ID does not compare the principal** of a client with that of the record it updates. With AUTH_SYS a principal proves nothing anyway.
- **The reply cache is not bounded by `maxresponsesize_cached`**: a reply the client asks to cache is kept whatever its size, up to one per slot.
- **Verifiers of exclusive creates are kept in memory only**, so a retry of an exclusive create after a restart of the server fails with `NFS4ERR_EXIST`.

## Metadata store (SQLite + Litestream)

- **Request volume of background compaction is not measured.** See [ADR 0002](ADR/0002-sqlite-fencing-and-compaction.md) (M5).
- **Start-up cost grows with the database**: every start restores the whole database and uploads a new snapshot (M5).
- **LTX files are buffered in memory** by the replica client before upload.
- **The SlateDB store is not tested in CI** and may drift from the interface.

## Object store

- **A large conditional single-part PUT that fails early can break the connection** on some servers; see the comment on `S3.Put`.

## CI

- The workflows have never run: nothing has been pushed yet.
