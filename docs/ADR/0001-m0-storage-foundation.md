# ADR 0001: Storage foundation (M0)

- Status: Accepted
- Date: 2026-12-16
- The SlateDB store was removed by [ADR 0033](0033-remove-slatedb.md).
- Decision 3 is superseded by [ADR 0002](0002-sqlite-fencing-and-compaction.md), which also takes the SlateDB store out of CI

This ADR records the decisions made while implementing milestone M0 of [the design](../design.md): the object store abstraction, the metadata store and the data segment format.

## 1. The metadata store is SQLite replicated by Litestream

### Context

The design left the choice between SlateDB and SQLite + Litestream to a prototype. Both were implemented behind the `metastore.Store` interface and both pass the same conformance suite (`internal/metastore/metastoretest`), on an in-memory object store and on an S3 compatible server.

| | SlateDB v0.18.1 | SQLite + Litestream v0.5.21 |
| --- | --- | --- |
| Fencing | Built in (writer epoch) | Has to be built on conditional writes; see decision 3 |
| One commit at a time, local S3 server | about 11 ms (including the 10 ms flush interval) | about 18 ms |
| Commits from 64 goroutines, local S3 server | about 32,000 /s | about 12,800 /s |
| Start on a new machine | Immediate | Restores the whole database first |
| S3 requests per group commit | one PUT | one PUT |
| S3 client | A second one on the Rust side (`object_store`) | The Go client shared with the data segments |
| Build | cgo and a shared library. No prebuilt library is published for v0.18.1, and building it from source takes about 3 minutes with Rust 1.91 | Pure Go (`modernc.org/sqlite`), about 25 s from a cold cache |

### Decision

Use SQLite + Litestream. A single S3 client in Go and a fast, cgo-free build weigh more at this stage than the higher throughput and the built-in fencing of SlateDB.

The SlateDB implementation stays in the repository behind the `slatedb` build tag and keeps running the conformance suite in CI, so that switching later remains possible.

### Consequences

- Release builds stay `CGO_ENABLED=0`.
- The fencing gap of decision 3 must be closed before compaction is enabled.
- Switching to SlateDB later needs a migration tool that copies every key, because the two stores share no on-disk format. Upper layers must depend only on `metastore.Store`.

## 2. Litestream writes through the object store abstraction

### Context

The design says the metadata store writes to `meta/` with its own S3 client, bypassing the ObjectStore abstraction. Litestream's own S3 client cannot add `If-None-Match` to its writes.

### Decision

Implement Litestream's `ReplicaClient` interface on top of `objstore.Store` instead of using `litestream/s3`.

### Consequences

- One S3 client serves both data segments and metadata.
- The metadata store runs on the in-memory object store in tests, and fault injection in Go covers it too.
- LTX files are buffered in memory before upload. This is fine for the small level-0 files but has to be revisited for snapshots of a large database.

## 3. Fencing of the SQLite store

### Context

Only one process may commit to a file system. Litestream names each level-0 LTX file after the single transaction ID it holds.

### Decision

- Every LTX file is written with `If-None-Match: *`. A writer whose next transaction ID has already been written by another writer gets `412`, reports `metastore.ErrFenced` and stays unusable.
- `Open` always discards the local files, restores from the object store, and then commits a bump of a writer generation. That claims the next transaction ID, so the previous writer is fenced as soon as the new one has opened, not at the new one's first user commit.
- A writer that loses this claim during `Open` restores again and retries. SlateDB behaves differently here: the loser fails to open with `ErrFenced`. The conformance suite accepts both, and requires that exactly one of several concurrently started writers can commit.
- A `412` for a file whose stored content equals what was being written is treated as success, so that a retry after a lost response is not taken for another writer.

### Consequences

- **Known gap:** the scheme relies on level-0 files never being deleted. Once compaction or retention removes the file of the transaction ID a stale writer uses next, the stale writer's upload succeeds and it acknowledges a commit that is lost. This was reproduced by deleting the file by hand. Compaction is therefore not enabled yet.
- Without compaction, every start reads all level-0 files (102 GETs to restore 100 commits), so start-up time grows with the number of commits.
- The planned fix is a writer generation object that the new writer replaces with a conditional write before restoring, and that every writer re-reads after each sync before acknowledging. This costs one GET per group commit.
- Restoring on every start makes start-up time proportional to the size of the database.

## 4. Semantics of the metadata store interface

### Decision

- `Commit` returns after the batch is persisted to S3. On an error other than `ErrFenced`, the batch may or may not have been applied. In the SQLite store such a batch is already committed locally and reaches S3 with the next successful sync.
- Within a batch, the last mutation of a key wins.
- `Get` returns nil for a missing key and a non-nil empty slice for an empty value.
- `Scan(prefix, start, limit)` returns keys in bytewise order that have the prefix and are not less than `start`.
- After `ErrFenced`, reads fail as well, not only commits.
- Group commit needs no timer in the SQLite store: the batches that arrive while one sync is running form the next group.

## 5. Object store abstraction

### Decision

- `objstore.Store` offers `Put` with `IfNoneMatch` or `IfMatch`, `Get`, `GetRange`, `Head`, `Delete` and `List`.
- The S3 implementation uses `aws-sdk-go-v2` with `feature/s3/transfermanager`; the older `feature/s3/manager` is deprecated. Large bodies go multipart, and the condition is then checked when the upload completes.

## 6. Data segment format

### Decision

- A segment ID is 128 bits: 48 bits of Unix milliseconds followed by 80 random bits, written as 32 hex digits. The object key is `<fs-id>/seg/<shard>/<segment-id>`, where the shard is one byte of an FNV-1a hash of the ID.
- Format version 1 is a header, the records, a record index and a fixed-size footer, with CRC-32C checksums. The layout is documented in `internal/segment/segment.go`.
- The metadata store keeps the location and checksum of each record, so a read is a single range request. The index and the header in front of each record exist for fsck and compaction.
- Segments are uploaded with `If-None-Match: *` and never overwritten.
- A checksum covers a whole record. How to verify a read through an extent that was split by a later overwrite is left to M1.

## 7. Test S3 server

### Context

Tests need an S3 compatible server with conditional writes, including on multipart completion. MinIO was ruled out because its open source edition is no longer maintained.

versitygw, RustFS, SeaweedFS and Adobe S3Mock were each run in a container against the S3 tests of this repository. All four passed.

| | Start | Test time (objstore / sqlitestore) | Image |
| --- | --- | --- | --- |
| versitygw v1.12.0 | 1.3 s | 0.3 s / 2.7 s | 84 MB |
| RustFS 1.0.7 | 1.2 s | 0.6 s / 2.9 s | 358 MB |
| SeaweedFS 4.58 | 3.4 s | 8.1 s / 10.2 s | 822 MB |
| S3Mock 5.2.3 | 5.7 s | 1.8 s / 4.6 s | 134 MB |

### Decision

Use versitygw (Apache-2.0, written in Go). The test helper runs a pinned image with `docker`, uses `NFS4S3_TEST_S3_ENDPOINT` instead when it is set, and skips the tests when neither is available.

### Consequences

- The S3 tests run in CI, where docker is available.
- versitygw is a gateway over a local directory, not a model of S3's behavior under load or failure. Fault injection needs its own tooling in M5.
