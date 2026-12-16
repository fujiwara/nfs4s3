# Known issues and open items

Things noticed during implementation that are not fixed yet. Each entry names the milestone of the [design](design.md) that should settle it. Remove an entry when it is resolved.

## VFS

- **Changes to one directory are serialized on a durable commit.** Creating or removing entries in the same directory holds the directory lock until the commit is durable, about 15 ms each in local tests (a group commit does not help, because the next operation cannot start). Measure in M5; the design's fallback is to release the lock early and delay the reply by commit sequence number. See [ADR 0003](ADR/0003-m1-vfs.md).
- **A read concurrent with a truncation can return a mix of both states.** `Read` copies the write buffer before it locks the inode, so a truncation in between leaves buffered data from before it over extents from after it. Fix by tagging the buffer with a truncation epoch and retrying the read when it changed. No milestone assigned; do it before M4 (pynfs, pjdfstest).
- **Files removed while open are deleted when the server starts**, not after a grace period: nothing can be reclaimed yet, so nobody could use them (M4).
- **No cache of inodes and directory entries, no `MultiGet`.** Every operation reads with single `Get`s (M5).
- **Segments are never deleted**, including those a failed flush uploaded without referring to them (M6).

## NFS server

- **The client tests are not automated.** `make test-linux-client` (Ubuntu 24.04, kernel 6.8) and `make test-pynfs` pass when run by hand; they are not in CI, and no other kernel version has been tried.
- **Nothing is reclaimed after a restart.** Client records are not stored, opens are gone, `CLAIM_PREVIOUS` gets `NFS4ERR_NO_GRACE`, and a Linux client reports I/O errors on files it had open (M4).
- **No locks**: LOCK, LOCKT and LOCKU get `NFS4ERR_NOTSUPP` (M4). The pynfs tests that need them are listed in `scripts/pynfs/expected-failures.txt`.
- **A client that misses its lease loses its state at once**, even if nobody else wants what it holds. The server is not "courteous".
- **Removing a file that the same Linux client has open is not tested with a real client**: Linux renames such a file instead (`.nfsXXXX`). The server's own handling is covered by the Go tests only.
- **The size of a reply is checked after the operations ran.** `NFS4ERR_REP_TOO_BIG` and `NFS4ERR_REP_TOO_BIG_TO_CACHE` can therefore follow an operation that already took effect. Clients size their sessions so that this does not happen.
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
