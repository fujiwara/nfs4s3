# ADR 0002: Fencing of the SQLite metadata store by a head object, and compaction

- Status: Accepted
- Date: 2026-12-16
- Supersedes decision 3 of [ADR 0001](0001-m0-storage-foundation.md)

## 1. A head object names the writer, and each writer generation has its own replica directory

### Context

ADR 0001 fenced writers only by writing level 0 LTX files with `If-None-Match`. That stops working once compaction removes level 0 files: a stale writer's next file no longer collides with anything, its upload succeeds, and it acknowledges a commit that is lost. Compaction could therefore not be enabled, and every start had to read every level 0 file ever written.

A stale writer is also not passive. Litestream compacts and expires files in the background, using its local copies of the files it uploaded. If a stale writer shared a directory with its successor, it could merge its own rejected transactions into a higher level file or delete files the successor still needs.

### Decision

The object `<prefix>/writer` is the head of a store. It holds the writer generation, a random writer ID and the generation whose directory `<prefix>/gen/<generation>/` contains the current replica.

`Open` proceeds in this order:

1. Replace the head with the next generation by a conditional write (`If-Match` on the ETag just read, or `If-None-Match` for a new store), keeping the pointer to the current replica.
2. Restore the database from the directory the head points to.
3. Replicate it, as a full snapshot, into the directory of the new generation.
4. Point the head at the new directory with `If-Match` on the ETag from step 1. If this fails, another writer has claimed the store and `Open` returns `ErrFenced`.
5. Delete the directories of all other generations in the background.

(Changed by [ADR 0022](0022-seal.md): a commit no longer reads the head.) After every sync, and before acknowledging the commits in it, the writer reads the head (one `HEAD` request) and compares the ETag with the one it wrote in step 4. If it differs, the writer reports `ErrFenced` and stays unusable. A background check does the same every 10 seconds, so that a fenced writer that commits nothing stops serving reads too.

Level 0 files are still written with `If-None-Match`, as a second line of defense. Higher levels and snapshots are not, because Litestream may rewrite them when it retries a compaction.

### Why this is safe

- A commit is acknowledged only if the head was still the writer's own after its upload finished. A new writer replaces the head before it starts to restore. So every acknowledged commit was completely uploaded before the new writer read the replica, and the new writer restores it.
- Only one writer ever writes into a generation directory. Whatever a stale writer still uploads, compacts or deletes stays in a directory that its successor has already copied from and no longer reads.
- If a writer dies between steps 1 and 4, the head still points to the old directory, which nobody has deleted, and the next writer restores from it.
- A commit that was uploaded but not acknowledged, because the check failed or the process died, may or may not survive. That is the contract of `Commit` for errors.

### Consequences

- A commit costs one `PUT` and one `HEAD`. `TestRequestsPerCommit` pins this.
- Every start downloads the database and uploads it again as a snapshot, so start-up time and cost grow with the size of the database. This is the price of keeping generations apart; SlateDB does not pay it.
- A writer that is fenced while it opens fails with `ErrFenced` instead of retrying, as SlateDB does.
- A stale writer can leave files behind in its directory after its successor has cleaned up. The next writer to open removes them.
- Losing a replica is detected: when the head points to a directory that holds no database, `Open` fails instead of starting empty.

## 2. Compaction is enabled

### Decision

The store runs Litestream's `Store`, which compacts level 0 into higher levels, expires compacted level 0 files and takes periodic snapshots. The defaults are compaction levels of 30 seconds, 5 minutes and 1 hour, level 0 retention of 1 minute, and a snapshot every 24 hours kept for 24 hours. `Options.Compaction` overrides them.

Level 0 retention is shorter than Litestream's default of 5 minutes because nothing reads the replica while the writer runs; fewer files make the next start faster.

### Consequences

- The number of files a restore reads no longer grows with the number of commits.
- Compaction and retention add background requests to S3 that are not tied to commits. They have not been measured yet.

## 3. The SlateDB store is no longer tested in CI

### Decision

Remove the SlateDB job from the test workflow until SlateDB is needed. The implementation, its tests and `make test-slatedb` stay.

### Consequences

- CI no longer builds the Rust library.
- The SlateDB store can silently fall behind changes to `metastore.Store` or the conformance suite. `make test-slatedb` has to be run by hand before relying on it again.

## 4. Conditional uploads that must report a lost condition stay small

### Context

When a conditional single-request upload of several megabytes loses, the test server answers 412 and closes the connection before it has read the body. The client then sometimes reports a connection error instead of `ErrPreconditionFailed`.

### Decision

Nothing depends on `ErrPreconditionFailed` for a large body: the head object is tiny, level 0 files are small, and segments have unique keys. The behavior is documented on `S3.Put`, and the multipart test now really uses a multipart upload (above the 16 MiB threshold of the transfer manager), where the condition is checked on completion.
