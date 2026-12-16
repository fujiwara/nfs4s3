# nfs4s3

An NFSv4.1 server that keeps everything in Amazon S3. A single Go process serves one file system; metadata goes to an ordered key-value store persisted to S3, and file data goes to immutable segments in S3. The local disk holds only caches and temporary files, so the machine is disposable.

The design is described in [docs/design.md](docs/design.md) (in Japanese).

## Status

Work in progress. The server does not serve NFS yet. Milestones M0 (storage foundation) and M1 (VFS) of the design are implemented:

| Package | Contents |
| --- | --- |
| `internal/objstore` | Object store abstraction with conditional writes (`If-None-Match`, `If-Match`), an S3 implementation and an in-memory implementation for tests |
| `internal/metastore` | Interface of the metadata store: `Get`, `MultiGet`, `Scan`, `Commit`, `Close`, and the `ErrFenced` error |
| `internal/metastore/sqlitestore` | Metadata store on SQLite, replicated by [Litestream](https://litestream.io/) embedded as a library. Pure Go |
| `internal/metastore/slatedbstore` | Metadata store on [SlateDB](https://slatedb.io/). Needs cgo and a shared library, so it is only built with the `slatedb` build tag |
| `internal/metastore/metastoretest` | Conformance suite and benchmark that both metadata stores run |
| `internal/segment` | Format of the data segments: writer, range reads, checksums |
| `internal/vfs` | POSIX file system on the metadata store and the object store: inodes, directories, extents, write buffer and flush, reads, permission checks, file handles |

The server uses the SQLite metadata store. The SlateDB one is kept as an alternative and is not tested in CI; see [ADR 0001](docs/ADR/0001-m0-storage-foundation.md) and [ADR 0002](docs/ADR/0002-sqlite-fencing-and-compaction.md). The decisions of the VFS are in [ADR 0003](docs/ADR/0003-m1-vfs.md).

## Development

```console
$ make test          # everything except the SlateDB metadata store
$ make test-slatedb  # the SlateDB metadata store
$ make bench         # commit benchmark of both metadata stores
```

`make test-slatedb` and `make bench` first build the `slatedb_uniffi` shared library from the SlateDB sources into `lib/`, at the version `go.mod` requires. This needs `git` and `rustup`, and takes a few minutes the first time.

Tests that need S3 run against an S3 compatible server:

- When `NFS4S3_TEST_S3_ENDPOINT` is set, they use that endpoint with the credentials in `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`. The server must support conditional writes.
- Otherwise they run [versitygw](https://github.com/versity/versitygw) in a container, which needs `docker`.
- With neither, they are skipped.

Decisions are recorded in [docs/ADR](docs/ADR). Open items are listed in [docs/known-issues.md](docs/known-issues.md).

## LICENSE

MIT

## Author

fujiwara
