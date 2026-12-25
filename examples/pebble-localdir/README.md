# pebble-localdir

An example of nfs4s3 on other stores than its own ([ADR 0048](../../docs/ADR/0048-packages-for-other-stores.md)): a server that keeps a file system on the local disk, with the metadata in [Pebble](https://github.com/cockroachdb/pebble) and the data in files of a directory. No S3, no SQLite.

It is a module of its own, so that nfs4s3 does not depend on Pebble; and it is built without the AWS SDK, SQLite and Litestream, which the packages it imports do not need. It shows what a command on other stores has to write, and it is a file system without the round trips to S3, which shows what the layers above the stores cost. It is not meant to keep data: nothing but its tests has run on it.

| Part | Contents |
| --- | --- |
| `pebblestore` | `metastore.Store` on Pebble: one writer, by a lock on a file; lazy commits for `--async` |
| `dirstore` | `objstore.Store` on a directory: an object is a file, written under another name first |
| `main.go` | The command: `init`, `serve`, `gc`, `fsck`. `serve` is `server.Serve` with the two stores |

## Usage

```console
$ go build -o pebble-localdir .
$ ./pebble-localdir --dir /var/lib/fs1 init
$ ./pebble-localdir --dir /var/lib/fs1 serve --fuse-mount /mnt/fs1
$ ./pebble-localdir --dir /var/lib/fs1 serve --listen 0.0.0.0:2049   # or over NFS
```

`serve` has the flags of `nfs4s3 serve` that do not depend on the stores, with the same defaults. Those for the cache of data read from S3 (`--cache-memory`, `--cache-disk`) are among them and of little use here: the data is on the local disk, and the kernel caches it. `--cache-memory 0` turns the cache off.

The directory holds `meta/` (Pebble, the lock and the claim), `data/objects/` (the segments, at the paths their keys name), `data/tmp/` and `cache/`.

## One writer

Pebble is opened by one process. A lock on `meta/writer.lock` (`flock`) says which: it is held for as long as the process has the file open, and is gone with the process, however that ends.

- A command fails while another process has the file system, and says so. Unlike with nfs4s3, that needs no note and no guess: the lock is there exactly as long as the process.
- `--takeover` makes it take the file system. It writes the next generation into `meta/claim` and waits for the lock. The writer looks at the claim every 20 ms; when it finds one that is not its own, it lets the commits in progress end, closes Pebble, gives the lock up, and the server stops.
- A commit that was acknowledged was made while the lock was held, and is on the disk (the log of Pebble is written with `fsync`) before the lock is given up. What makes this safe is the lock alone; the claim only asks the writer to let go.
- A writer that hangs keeps the lock, and a takeover waits until the process is killed.
- This works between processes of one host. On a directory that several hosts share it is as good as `flock` is there.

`fsck` needs the file system for itself: there is no snapshot to read beside a running server.

## What the stores do

- **A commit** is one batch of Pebble, applied with a write of the log to the disk. Pebble lets readers see a batch whose commit still waits for the disk, so the store implements `metastore.Syncer`, which the garbage collection calls before it deletes.
- **`--async`** uses commits that do not wait for the disk; a loop writes the log every `--async-interval`.
- **An object** is written to `data/tmp/`, written to the disk, and then linked to its path (which fails if the path exists: the write that must not replace) or renamed to it. The directory is written to the disk after that. A write with `IfMatch`, which only the metadata store of nfs4s3 makes, is one step for this process only.
- **The ETag** of an object is its inode, its time and its size, not a hash of its content: every write makes a new file.
- **A copy** stays inside the kernel, and shares the blocks on a file system that can.
- **Keys** are paths. A key that is the beginning of another (`a` and `a/b`) cannot be stored; nfs4s3 has none.

## Tests

```console
$ go test ./...
```

Both stores run the conformance suites of nfs4s3 (`metastoretest`, `objstoretest`). The tests of the command create, serve, take over and check a file system, and write files through the file system layer.
