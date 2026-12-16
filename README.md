# nfs4s3

An NFSv4.1 server that keeps everything in Amazon S3. A single Go process serves one file system; metadata goes to an ordered key-value store persisted to S3, and file data goes to immutable segments in S3. The local disk holds only caches and temporary files, so the machine is disposable.

The design is described in [docs/design.md](docs/design.md) (in Japanese).

## Status

Work in progress. Milestones M0 (storage foundation), M1 (VFS), M2 (minimal NFSv4.1), M3 (open state, share reservations and leases) and M4 (byte-range locks, grace period and reclaim) of the design are implemented: the server can be mounted, and clients keep their open files and locks across a restart of the server, but it is not tuned for a real S3 yet and has no garbage collection. Do not store data on it that you cannot lose.

| Package | Contents |
| --- | --- |
| `internal/objstore` | Object store abstraction with conditional writes (`If-None-Match`, `If-Match`), an S3 implementation and an in-memory implementation for tests |
| `internal/metastore` | Interface of the metadata store: `Get`, `MultiGet`, `Scan`, `Commit`, `Close`, and the `ErrFenced` error |
| `internal/metastore/sqlitestore` | Metadata store on SQLite, replicated by [Litestream](https://litestream.io/) embedded as a library. Pure Go |
| `internal/metastore/slatedbstore` | Metadata store on [SlateDB](https://slatedb.io/). Needs cgo and a shared library, so it is only built with the `slatedb` build tag |
| `internal/metastore/metastoretest` | Conformance suite and benchmark that both metadata stores run |
| `internal/segment` | Format of the data segments: writer, range reads, checksums |
| `internal/vfs` | POSIX file system on the metadata store and the object store: inodes, directories, extents, write buffer and flush, reads, permission checks, file handles |
| `internal/xdr` | XDR encoder and decoder |
| `internal/rpc` | ONC RPC server over TCP with AUTH_SYS |
| `internal/nfs4` | NFSv4.1 server: COMPOUND, sessions with a reply cache, attributes, and the operations without locks |

The server uses the SQLite metadata store. The SlateDB one is kept as an alternative and is not tested in CI; see [ADR 0001](docs/ADR/0001-m0-storage-foundation.md) and [ADR 0002](docs/ADR/0002-sqlite-fencing-and-compaction.md). The decisions of the VFS are in [ADR 0003](docs/ADR/0003-m1-vfs.md), those of the NFS server in [ADR 0004](docs/ADR/0004-m2-nfs41-protocol.md) , [ADR 0005](docs/ADR/0005-m3-open-state-and-leases.md) and [ADR 0006](docs/ADR/0006-m4-locks-grace-and-reclaim.md).

## Usage

The bucket must exist, and the S3 server must support conditional writes (`If-None-Match`, `If-Match`). Credentials come from the usual AWS configuration.

```console
$ nfs4s3 --bucket my-bucket --fs-id fs1 init
$ nfs4s3 --bucket my-bucket --fs-id fs1 serve --listen 0.0.0.0:2049
```

`init` creates an empty file system under the key prefix `fs1/` of the bucket. `serve` serves it until it gets SIGINT or SIGTERM, and then uploads what clients wrote but did not commit. Every flag can also be set by an environment variable; see `nfs4s3 --help`. `--endpoint` and `--path-style` select an S3 compatible server.

Mount it from Linux with NFS version 4.1:

```console
# mount -t nfs4 -o vers=4.1 server:/ /mnt
```

Clients keep their open files and locks across a restart of the server: after a start, the server waits for the clients it knew to reclaim them, for up to the lease time (`--lease-time`, default 90s), and does not grant new opens and locks meanwhile. A client that is silent for longer than the lease time loses its state.

Only one server may serve a file system. A second `serve` for the same bucket and file system ID takes it over, and the first one stops.

Users are identified by the numeric UID and GID the client sends (AUTH_SYS), so restrict who can reach the port. UID 0 is mapped to 65534 unless `--no-root-squash` is given.

`--dir` names a local directory for the working copy of the metadata (default: a directory in the user's cache directory). Its content is replaced from S3 at every start, so it needs no backup.

## Development

```console
$ make test          # everything except the SlateDB metadata store
$ make test-slatedb  # the SlateDB metadata store
$ make bench         # commit benchmark of both metadata stores
$ make test-linux-client  # mount the server from a Linux VM and run git on it
$ make test-pynfs         # run the pynfs NFSv4.1 protocol tests against the server
$ make test-pjdfstest     # run pjdfstest (POSIX semantics) on a mount in the Linux VM
```

`make test-slatedb` and `make bench` first build the `slatedb_uniffi` shared library from the SlateDB sources into `lib/`, at the version `go.mod` requires. This needs `git` and `rustup`, and takes a few minutes the first time.

`make test-linux-client` boots an Ubuntu cloud image in QEMU, which it downloads into `.cache/` the first time. It needs `docker`, `qemu-system-x86_64` with KVM, `curl` and `python3`, and no root.

`make test-linux-client` also kills and restarts the server while a process in the VM holds a file open and locked, and checks that the client reclaims both. `make test-pjdfstest` runs [pjdfstest](https://github.com/pjd/pjdfstest) in the same VM.

`make test-pynfs` builds [pynfs](https://git.linux-nfs.org/?p=cdmackay/pynfs.git) in a container and runs its NFSv4.1 tests, including those that restart the server. The tests that are expected to fail, with the reasons, are in `scripts/pynfs/expected-failures.txt`; the run fails if any other test fails. Arguments for pynfs go in `PYNFS_ARGS`, for example `make test-pynfs PYNFS_ARGS="open sequence"`.

Tests that need S3 run against an S3 compatible server:

- When `NFS4S3_TEST_S3_ENDPOINT` is set, they use that endpoint with the credentials in `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`. The server must support conditional writes.
- Otherwise they run [versitygw](https://github.com/versity/versitygw) in a container, which needs `docker`.
- With neither, they are skipped.

Decisions are recorded in [docs/ADR](docs/ADR). Open items are listed in [docs/known-issues.md](docs/known-issues.md).

## LICENSE

MIT

## Author

fujiwara
