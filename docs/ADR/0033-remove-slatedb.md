# ADR 0033: The SlateDB metadata store is removed

Date: 2026-12-20

## Context

[ADR 0001](0001-m0-storage-foundation.md) chose SQLite with Litestream for the metadata and kept a second store on SlateDB behind the `slatedb` build tag, "so that switching later remains possible". [ADR 0002](0002-sqlite-fencing-and-compaction.md) took it out of CI. Since then:

- **Everything was built on the SQLite store only**: lazy commits and `--async` (ADR 0024), the pipeline (ADR 0023), the seal (ADR 0022), the standby (ADR 0031), the chain of generations (ADR 0032), and the models in `tla/`. The SlateDB store has none of it, and nobody checked that it still builds.
- **The layers above assume local reads.** The VFS reads with single `Get`s and has no cache of inodes and directory entries, because the SQLite database is on the local disk. On SlateDB a read can go to S3.
- **What SlateDB had ahead is mostly answered otherwise.** Its start does not grow with the database; a start of the SQLite store does (27 to 38 s for 1.3 GB on EC2), but a standby takes over in half a second whatever the size, and `--inline-threshold` keeps the database small ([bench-results.md](../bench-results.md), [sizing.md](../sizing.md)). Fencing is the head and the seal.
- **It costs.** `go.mod` requires `slatedb.io/slatedb-go`, which whoever imports this module gets in the graph; the store needs cgo and a shared library built from Rust; `make bench` needed both to run at all.

## Decision

Remove `internal/metastore/slatedbstore`, `scripts/build-slatedb.sh`, the targets `test-slatedb` and the SlateDB half of `bench`, and the requirement in `go.mod`.

The interface `metastore.Store`, the conformance suite and the store in memory stay: the VFS and its tests use them, and another store would start there.

## Not measured

SlateDB was not measured again. What is said about it here is from ADR 0001 (v0.18.1) and from ZeroFS, which is built on it and started in 1.6 to 3.7 s where `nfs4s3` took 40 s.

## Consequences

- The build has one metadata store and no optional cgo part.
- Whoever needs a start that does not grow with the database, without a standby, has no path prepared. The removed store is in the history of the repository (the commit before this one), and would need the work listed above before it could serve.
- `make bench` measures the commits of the SQLite store alone.
