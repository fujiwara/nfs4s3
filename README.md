# nfs4s3

An NFSv4.1 and NFSv4.2 server that keeps everything in S3: Amazon S3, or a compatible store with conditional writes. A single Go process serves one file system; metadata is a SQLite database replicated to S3, and file data goes to immutable segments in S3. The local disk holds only caches and temporary files, so the machine is disposable.

The design is described in [docs/design.md](docs/design.md), and the decisions behind it in [docs/ADR/](docs/ADR/). How it compares with EFS, ZeroFS and Mountpoint for Amazon S3 is in [docs/comparison.md](docs/comparison.md).

## Status

Work in progress. The server can be mounted, clients keep their open files and locks across a restart of the server, it rides out failures of S3, and it deletes what is no longer needed. What it has not seen is time: the long-running tests are minutes long and run against an S3 server in a container, and on Amazon S3 it has run for the hours of a benchmark ([docs/bench-results.md](docs/bench-results.md)). Do not store data on it that you cannot lose.

The command is the root package, which opens S3 and the store on SQLite and hands them to `server`. They can be imported; while the version is 0, what they export changes without notice.

| Package | Contents |
| --- | --- |
| `objstore` | Object store abstraction with conditional writes (`If-None-Match`, `If-Match`), an in-memory implementation for tests, and wrappers that count requests and inject failures |
| `objstore/s3store` | The object store on S3 |
| `objstore/objstoretest` | Conformance suite that the object stores run |
| `metastore` | Interface of the metadata store: `Get`, `MultiGet`, `Scan`, `Commit`, `Close`, and the `ErrFenced` error |
| `metastore/sqlitestore` | Metadata store on SQLite, replicated by [Litestream](https://litestream.io/) embedded as a library. Pure Go |
| `metastore/memstore` | Metadata store in memory, for tests |
| `metastore/metastoretest` | Conformance suite and benchmark that the metadata stores run |
| `segment` | Format of the data segments: writer, range reads, checksums |
| `blockcache` | Cache of segments in blocks, in memory and on local disk |
| `vfs` | POSIX file system on the metadata store and the object store: inodes, directories, extents, write buffer and flush, reads with read-ahead, permission checks, file handles, the consistency check, the garbage collection, snapshots, and quotas |
| `xdr` | XDR encoder and decoder |
| `rpc` | ONC RPC server over TCP with AUTH_SYS |
| `nfs4` | NFSv4.1 and NFSv4.2 server: COMPOUND, sessions with a reply cache, attributes, named attributes, opens and share reservations, byte-range locks, leases, the grace period and reclaim |
| `fusefs` | FUSE front end on the same file system layer: a mount on the host of the process, with the kernel checking permissions and keeping locks |
| `server` | A server on stores that the caller opens: metrics, the admin endpoint, the file system, the front end (NFS, FUSE, or one that the caller brings), the stop |

What the system is and how its parts fit is in [docs/design.md](docs/design.md); why each thing was decided, and what was measured, in the ADRs of [docs/ADR/](docs/ADR/).

## Usage

The bucket must exist, and the S3 server must support conditional writes (`If-None-Match`, `If-Match`). With `CopyObject`, copies of large files are made by S3; without it the server reads and writes them. Credentials come from the usual AWS configuration.

```console
$ nfs4s3 --bucket my-bucket --fs-id fs1 init
$ nfs4s3 --bucket my-bucket --fs-id fs1 serve --listen 0.0.0.0:2049
```

`init` creates an empty file system under the key prefix `fs1/` of the bucket. `serve` serves it until it gets SIGINT or SIGTERM, and then uploads what clients wrote but did not commit. Every flag can also be set by an environment variable; see `nfs4s3 --help`. `--endpoint` and `--path-style` select an S3 compatible server.

Mount it from Linux with NFS version 4.1 or 4.2. With 4.2 the client can make and find holes in files (`fallocate --punch-hole`, `lseek` with `SEEK_HOLE` and `SEEK_DATA`), a copy within the mount (`copy_file_range`) is made by the server, for large files by S3 itself, and a clone (`cp --reflink`, which `cp` of a current Linux tries first) shares the data and copies nothing. Files and directories have extended attributes (`setfattr -n user.name`):

```console
# mount -t nfs4 -o vers=4.2 server:/ /mnt
```

To use the file system on the host of the process itself, mount it through FUSE instead of serving NFS. This is for a program that runs next to it and works on files, such as an S3 gateway or an SFTP server. It needs Linux with `fusermount3`, and no root:

```console
$ nfs4s3 --bucket my-bucket --fs-id fs1 serve --fuse-mount /mnt/fs1
```

In a container it takes the device and the right to mount, and where AppArmor confines containers, a profile that lets them mount: `docker run --device /dev/fuse --cap-add SYS_ADMIN --security-opt apparmor=unconfined`. The programs that use the mount run in the same container.

A server that runs as root lets the kernel read ahead a megabyte on the mount instead of 128 KiB, which reads a large file in order faster; without root the mount works as well.

The mount is there until the process ends. Everything else is as with NFS: what waits for S3, `--async`, a standby. Only one process has a file system, so it is NFS or a FUSE mount, not both; see the [design](docs/design.md#fuse) for what differs.

The kernel gathers the writes of programs and sends them later: when the file is synced or closed, or by itself. A file that is renamed while it is open can so have its new name in S3 before the server was sent its data. `--fuse-no-writeback-cache` turns the gathering off: every write is then a request, which the server has when the write returns, and small writes that are not synced cost more: locally they were an eighth as many a second ([ADR 0053](docs/ADR/0053-without-the-write-back-cache.md)).

#### NFS or FUSE

A process does one or the other. What is stored, and what an acknowledged change means, is the same.

| | NFS | FUSE mount |
|---|---|---|
| Who uses it | Other hosts over the network, any number of them | Programs on the host of the server |
| What they need | An NFSv4.1 or 4.2 client: Linux, FreeBSD, macOS | Linux with `fusermount3`; nothing to mount, no root |
| The server is restarted or replaced | Clients wait and go on, with their open files and locks | Open files are lost; the programs are started again |
| A standby | Takes over; the clients go on once the address of the service is moved to it | Takes over and mounts on its own host, for the programs there |
| Permissions | By the numbers the client sends | Checked by the kernel of the host |
| Missing | A rename that must not replace (the protocol has none) | A clone (`cp --reflink=always`), a rename that exchanges two names |
| Shared with Samba | Not tried | Works, with the access control lists of Windows (`security.NTACL`), which only Samba obeys |

In speed, on EC2 on 2026-12-29 with `--async all` ([comparison](docs/comparison.md#without-nfs-on-the-machine-of-the-server)):

| | NFS | FUSE mount |
|---|---:|---:|
| One read of 4 KiB that the server has cached | 0.20 ms | 0.16 ms |
| Such reads a second, 16 at a time | 30,600 | 29,700 |
| Synced writes of 4 KiB a second, one writer | 5,500 | 14,200 |
| The same where every change waits for S3 | 25 | 25 |
| Writes of 4 KiB a second, not synced | 60,900 | 29,500 |
| A large file read again, MiB/s | 592 | 359 |
| 10,000 small files: created / removed, s | 11.2 / 5.0 | 6.6 / 4.5 |

- **One request at a time is faster through FUSE**, a read by a fifth and a synced write two and a half times: there is no network and no RPC on its way. Many at a time are level.
- **Where a change waits for S3, the front end does not matter**: the request to S3 is what takes the time.
- **Slower through FUSE**: writes that are not synced, and reading again a file that is larger than the memory cache ([known issues](docs/known-issues.md#fuse)).
- The workload of the FUSE numbers shared the 4 CPUs of the server; that of NFS had an instance of its own.

Take the FUSE mount for one program beside the server that can be started again with it, and NFS for everything else.

From macOS, mount with `namedattr`. macOS sets extended attributes on the files it creates, and without that option its client keeps them in a file `._name` next to each file; with it they are named attributes on the server. FreeBSD reaches them with `runat`.

```console
$ sudo mount -t nfs -o vers=4.1,namedattr server:/ /mnt
```

Clients keep their open files and locks across a restart of the server: after a start, the server waits for the clients it knew to reclaim them, for up to the lease time (`--lease-time`, default 90s), and does not grant new opens and locks meanwhile. A client that is silent for longer than the lease time loses its state.

Only one server may serve a file system. A second `serve` for the same bucket and file system ID fails while the first has not stopped, and says where it runs. A server that was killed can be started again where it ran: on the same host, or wherever `--node-id` is the same. Elsewhere, or to replace a server that still runs, start with `--takeover`, and the first one stops.

Users are identified by the numeric UID and GID the client sends (AUTH_SYS), so restrict who can reach the port.

A server can show its clients less than the whole file system: one directory as the root, one user for every request, or no writing.

```console
$ nfs4s3 --bucket my-bucket --fs-id fs1 serve --export-root /projects/a --export-uid 1000 --export-gid 1000 --read-only
```

- Clients reach nothing above `--export-root`, whatever file handle they send, and are the user of `--export-uid` and `--export-gid`, whatever they send.
- Every connection gets the same, and anyone who reaches the port connects: this limits what a client can do, not who is one. A command of its own can decide [for each connection](#nfs-behind-tls-and-a-part-of-the-file-system-for-each-client), behind TLS.
- The directory must exist when the server starts. Only one server has a file system, also when it is read-only; a [snapshot](#getting-files-back-from-a-snapshot) is served beside it.
- Clients mount again after the server is started with other values of these: they are other clients then, and with another root their file handles are of no use. UID 0 is mapped to 65534 unless `--no-root-squash` is given.

`--dir` names a local directory for the working copy of the metadata and for the cache of file data (default: a directory in the user's cache directory). Its content is replaced at every start, so it needs no backup.

When the server is stopped (`SIGTERM`, `SIGINT`), it reads no more requests, finishes those in progress and answers them, for up to `--shutdown-timeout` (default 10s), and closes the connections then. A server that is killed or crashes answers nothing, and its clients send their requests again to the next one. A rename, a remove, a link or a create that was done is not done a second time then: its result is stored with the change, and the next server answers with it ([ADR 0018](docs/ADR/0018-repeated-requests.md)).

### Checking the file system

```console
$ nfs4s3 --bucket my-bucket --fs-id fs1 fsck
```

`fsck` reads the whole file system and reports what is inconsistent in it: directory entries without an inode and inodes without a name, wrong link counts, directories that cannot be reached, extents that overlap or lie outside their file, and data that the metadata refers to and S3 does not hold. It exits with an error when it found a problem, and changes nothing.

It reads a copy of the metadata as S3 has it, so it can run while a server serves the file system, and it then checks the state of the last change that was acknowledged when it started. With `--verify-data` it downloads every segment that is in use and verifies the checksums; without, it only asks S3 whether the segments exist.

The report also counts what a server that stopped at a bad moment may leave behind, which is not a problem and which the garbage collection removes: files that were removed while open, bytes of segments that nothing refers to, and objects that the metadata does not know.

### Garbage collection

Data in S3 is never overwritten. A file that is overwritten, truncated or removed leaves bytes in its segments that nothing refers to. The server reclaims them in the background, every `--gc-interval` (default 10m):

- A segment that nothing refers to is deleted, after it has been so for `--gc-grace` (default 1h). Until then the bucket holds what was overwritten or removed as well: count on the size of the files plus what is rewritten in an hour and a half.
- A segment of which less than `--repack-threshold` (default 0.5) is still in use is rewritten: what is in use is copied into a new segment, and the old one becomes unreferenced.
- Segments with less than `--gc-merge-below` (default 1MiB) in use are copied together into segments of the usual size, once there is that much to copy. Files that are written one at a time get a segment each, and without this a read of each that is not cached takes a request to S3.
- An object that the metadata does not know, which a server leaves behind when it stops right after an upload, is deleted when it is older than `--gc-stray-age` (default 24h).

`nfs4s3 gc` does the same once, without serving and without the waiting times. It opens the file system as `serve` does, so a server that serves it stops. To have a running server collect now, send `POST /gc` to its admin endpoint.

### Snapshots and backup

A snapshot keeps the file system as it is at one moment. It takes a second or so and copies no data: it is the metadata of that moment, in an object of its own, and the server keeps the segments that it needs for as long as the snapshot is there. A snapshot costs what the file system changes afterwards.

The server makes it while it serves. The commands ask it at its admin endpoint (`--admin-listen`):

```console
$ nfs4s3 snapshot create --admin 127.0.0.1:9090 --name before-upgrade
01a2b194-0e80-7c2d-95e6-f8a9b0c1d2e3
$ nfs4s3 --bucket my-bucket --fs-id fs1 snapshot list
ID                                    TIME                  STATE     SEGMENTS  BYTES       NAME
01a2b194-0e80-7c2d-95e6-f8a9b0c1d2e3  2026-12-26T09:00:00Z  complete  412       1288490188  before-upgrade
$ nfs4s3 snapshot delete --admin 127.0.0.1:9090 01a2b194-0e80-7c2d-95e6-f8a9b0c1d2e3
```

- A snapshot has what the server was sent before it was asked for. What a client still holds in its page cache is not in it: run `sync -f /mnt` on the clients first, or stop what writes.
- The ID of a snapshot is a UUID of version 7, which has the time it was made in it and sorts by it. The commands also take it without the hyphens, as it is in the keys of its objects (`<fs-id>/snap/<32 hex digits>/`) and in the name of its local directory.
- `snapshot list` reads the bucket and needs no server; `--json` prints a line of JSON for each snapshot. The admin endpoint answers the same requests itself: `POST /snapshots?name=...`, `GET /snapshots` and `DELETE /snapshots/<id>`.
- Deleting a snapshot frees nothing at once: the garbage collection deletes the segments that only it needed.
- `fsck` checks that every snapshot has its objects and its segments.

To put the file system back to a snapshot, stop the server and run:

```console
$ nfs4s3 --bucket my-bucket --fs-id fs1 snapshot restore --replace 01a2b194-0e80-7c2d-95e6-f8a9b0c1d2e3
```

It replaces the metadata and copies no data. What was written after the snapshot is gone, except for what later snapshots have: those stay, and can be restored in turn. Clients have to mount again. If the restore is interrupted, the file system cannot be served until it is run again.

#### What changed between two snapshots

```console
$ nfs4s3 --bucket my-bucket --fs-id fs1 snapshot diff 01a2b194-0e80-7c2d-95e6-f8a9b0c1d2e3 01a2b6ba-6a80-77aa-9c0e-9d1f2a3b4c5d
M	.
A	project/new.txt
M	project/report.txt
D	project/old.txt
```

It reads the metadata of the two snapshots from the bucket, and no file: half a second for 300,000 files. It needs no server and no mount. What it lists is what a comparison of the two trees would find: `A` for a path that only the second snapshot has, `D` for one that only the first has, `M` for one that differs in its content or in any attribute.

For an incremental backup, serve the newer snapshot and copy what the list names:

```console
$ nfs4s3 --bucket my-bucket --fs-id fs1 snapshot diff --removed -0 $OLD $NEW | (cd /backup && xargs -0 -r rm -rf --)
$ nfs4s3 --bucket my-bucket --fs-id fs1 snapshot diff --present -0 $OLD $NEW >changed
$ rsync -a --ignore-times --from0 --files-from=changed /mnt/snapshot/ /backup/
```

- What was removed goes first: a directory that became a file is in the way otherwise. `--ignore-times` because the list says what changed: `rsync` by itself takes a file of the same size and the same second for unchanged.

- `--present` prints only the paths that are there to copy, `--removed` only those that are gone; `-0` ends each with a zero byte, for names with a newline. Paths are relative to the root, which is `.`.
- The list has directories whose attributes changed. Tell the tool not to copy what is below a path that it is given: `rsync` does not with `--files-from`, `tar` needs `--no-recursion`.
- Below a directory that was renamed, every path is listed: removed at the old name, added at the new.
- `--json` prints an object per path: `change`, `path`, `type`, the inode `ino`, the inode `old_ino` that a modified path had, and `data`, which is false when the content of the inode is what that inode had in the first snapshot. A tool that remembers the inode of what it copied need not copy a file again that was only renamed or whose mode changed.
- Keep the older snapshot until the next backup is done: without it there is nothing to compare with.

#### Getting files back from a snapshot

A snapshot is served by a server of its own, read-only, while the server of the file system goes on. Mount both and copy what you need:

```console
$ nfs4s3 --bucket my-bucket --fs-id fs1 serve --snapshot 01a2b194-0e80-7c2d-95e6-f8a9b0c1d2e3 --listen 0.0.0.0:2050
$ mount -t nfs4 -o vers=4.1,port=2050,ro server:/ /mnt/snapshot
$ cp -a /mnt/snapshot/project/report.txt /mnt/fs/project/
```

- `--fuse-mount DIR` mounts the snapshot on this host instead, as for the file system.
- It changes nothing in the bucket, and needs no `--takeover`: it is not the server of the file system. Every change by a client fails as on a read-only file system.
- The first start loads the metadata of the snapshot into `--dir`, under `snapshots/<id>/`: about seven seconds and 110 MB for a million keys, where a file is about three keys. A later start uses what is there. Remove that directory when the snapshot is no longer served.
- The snapshot keeps the data. Do not delete it while it is served: the garbage collection then deletes the data, and reading a file that only the snapshot had fails with an I/O error.
- To clients it is another file system than the one it is a snapshot of.

#### A backup in another bucket

A snapshot is in the bucket of the file system, and is lost with it. For a backup, copy the objects under `<fs-id>/seg/` and `<fs-id>/snap/` to another bucket, with the replication of S3 or with any tool that copies objects, and do not copy deletions. Nothing else is needed there: not `<fs-id>/meta/`, which the snapshots replace.

In the copy:

```console
$ nfs4s3 --bucket my-backup --fs-id fs1 snapshot list
ID                                    TIME                  STATE                   SEGMENTS  BYTES       NAME
01a2b194-0e80-7c2d-95e6-f8a9b0c1d2e3  2026-12-26T09:00:00Z  complete                412       1288490188  nightly
01a2b6ba-6a80-77aa-9c0e-9d1f2a3b4c5d  2026-12-27T09:00:00Z  waiting for 3 segments  431       1341002211  nightly
$ nfs4s3 --bucket my-backup --fs-id fs1 snapshot prune --keep 7
$ nfs4s3 --bucket my-backup --fs-id fs1 snapshot restore 01a2b194-0e80-7c2d-95e6-f8a9b0c1d2e3
$ nfs4s3 --bucket my-backup --fs-id fs1 serve
```

- The objects arrive in any order. A snapshot can be restored when the list says it is complete.
- Nothing is deleted in the copy by itself. `snapshot prune --keep N` keeps the N newest complete snapshots and deletes the older ones, with the segments that no snapshot that is kept needs. It leaves every segment that is not older than the newest complete snapshot by `--margin` (default 24h): such a segment may belong to a snapshot that has not arrived. `--dry-run` says what it would delete. It refuses to run on a bucket that has `<fs-id>/meta/`.
- `snapshot restore` makes the file system there, which `serve` then serves. From then on the copy is a file system of its own: stop copying into it before.
- A snapshot that is made after the file system was put back to an older one can need segments that the copy has pruned. Copy `<fs-id>/seg/` again after a restore in the bucket of the file system.

With the replication of S3:

- Replicate the prefixes `<fs-id>/seg/` and `<fs-id>/snap/`, and leave the replication of delete markers off.
- Replication needs versioning on both buckets, which nfs4s3 does not use: every object that it deletes or replaces, the files of the metadata above all, stays as a noncurrent version. Give both buckets a lifecycle rule that expires noncurrent versions after a day or so and removes expired delete markers, or the bucket of the file system grows with every change.
- An object is replicated some time after it was written; a snapshot is complete in the copy later than in the bucket of the file system.

### Quotas

The file system, a user or a group can be held to a number of bytes and of files, and to a rate of bytes and of operations in a second. The file system has to count what is used first, which it does from its creation with `init --quota`, or from a count of what is there, with the server stopped:

```console
$ nfs4s3 --bucket my-bucket --fs-id fs1 quota init
counted 1203 inodes with 48211968 bytes; the file system counts what is used from now on
```

The limits are set at the server that serves the file system, through its admin endpoint, and are kept with the file system:

```console
$ nfs4s3 quota set --admin 127.0.0.1:9090 fs --bytes 500GiB --snapshots 14
$ nfs4s3 quota set --admin 127.0.0.1:9090 user:1000 --bytes 10GiB --inodes 100000
$ nfs4s3 quota set --admin 127.0.0.1:9090 group:50 --bytes 100GiB
$ nfs4s3 quota set --admin 127.0.0.1:9090 user:1000 --write-rate 20MiB --ops-rate 500
$ nfs4s3 quota list --admin 127.0.0.1:9090
SUBJECT    BYTES     LIMIT         INODES  LIMIT   SNAPSHOTS LIMIT  READ/S  WRITE/S   OPS/S
fs         48211968  536870912000  1203    -       14               -       -         -
group:50   1048576   107374182400  12      -       -                -       -         -
user:1000  40960000  10737418240   310     100000  -                -       20971520  500
$ nfs4s3 quota delete --admin 127.0.0.1:9090 group:50
```

- A subject is `fs`, `user:UID` or `group:GID`: what the file system holds, what the files of a user hold, and those of a group. Counted are the sizes of the files less their holes, as `du` shows them, and the files, directories and other inodes.
- `quota set` changes the limits that it names and leaves the others; `0` takes one away. `--json` makes `quota list` print a line of JSON for each subject. The list has every user and group that owns something.
- A write, a new file, a copy or a change of owner that would take a user or a group above a limit fails with `EDQUOT` (`Disk quota exceeded`), and above the limit of the file system with `ENOSPC`. Root is not exempt. A program whose writes are in the cache of its client is told at `fsync` or `close`.
- `df` shows the limit of the file system as its size, and what is counted as used. Without such a limit the size is 4 EiB, which is no size: S3 has none to report. On a FUSE mount each user sees their own limits where they are smaller, and so do the clients of a server that makes them one user (`--export-uid` and `--export-gid`).
- What is counted is what the files hold, not what the bucket holds: data that was overwritten or removed is in the bucket until the [garbage collection](#garbage-collection) has deleted it, and what a [snapshot](#snapshots-and-backup) keeps stays with it.
- `--read-rate`, `--write-rate` and `--ops-rate` say how fast they may go: bytes read and written in a second, and operations in a second, which are all requests and not only reads and writes. These count for who asks, not for who owns the file. Who goes faster waits and is not refused; a second of a rate can be used at once. `quota set user:1000 --write-rate 20MiB --ops-rate 500` holds a user, or a tenant whose export makes it that user, and `fs` everybody together. On a FUSE mount the kernel sends cached writes as the user 0, so the write rate of a user holds only with `--fuse-no-writeback-cache`.
- A restore of a snapshot brings back the limits and the counts of its moment. `fsck` checks the counts; `quota init` counts again.
- The admin endpoint answers the same requests itself: `GET /quotas`, `PUT /quotas/user:1000?bytes=...&inodes=...&write-rate=...` and `DELETE /quotas/user:1000`.

### Monitoring

With `--admin-listen 127.0.0.1:9090`, `serve` answers HTTP on that address:

| Path | |
| --- | --- |
| `GET /healthz` | `200` while the server can persist changes; `503` when a change has been waiting for S3 for longer than `--health-stall` (default 30s) |
| `POST /gc` | Runs the garbage collection now and answers with its summary |
| `POST /promote` | Tells a [standby](#a-standby) to take over. Answers `202` at once; `/healthz` says `ok` when it serves |
| `POST /snapshots?name=...` | Makes a [snapshot](#snapshots-and-backup) and answers with it, as JSON, when it is complete |
| `GET /snapshots` | Lists the snapshots of the file system, as JSON |
| `DELETE /snapshots/<id>` | Deletes a snapshot |
| `GET /quotas` | Lists what the file system, the users and the groups use, with their [limits](#quotas), as JSON |
| `PUT /quotas/<subject>?bytes=...&inodes=...&snapshots=...&read-rate=...&write-rate=...&ops-rate=...` | Sets the limits that are named, of `fs`, `user:<uid>` or `group:<gid>` |
| `DELETE /quotas/<subject>` | Takes the limits of a subject away |

A standby answers `/healthz` with `200` and `standby generation=... restored=... txid=...`.

With `--admin-pprof` the endpoint also has the profiles of the Go runtime below `/debug/pprof/`, to see where the memory or the CPU time of a server goes:

```console
$ go tool pprof http://127.0.0.1:9090/debug/pprof/heap
$ go tool pprof http://127.0.0.1:9090/debug/pprof/profile?seconds=30
```

The endpoint has no authentication. Keep it on an address that only the monitoring can reach.

### Metrics

`serve` sends metrics with [OpenTelemetry](https://opentelemetry.io/) (OTLP over HTTP) when the environment says where to:

```console
$ OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:4318 nfs4s3 serve --bucket my-bucket --fs-id fs1
```

Without `OTEL_EXPORTER_OTLP_ENDPOINT` or `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT`, nothing is measured or sent. The exporter reads the [standard variables](https://opentelemetry.io/docs/specs/otel/configuration/sdk-environment-variables/): `OTEL_EXPORTER_OTLP_HEADERS`, `OTEL_METRIC_EXPORT_INTERVAL` (milliseconds, 60000 by default), `OTEL_SERVICE_NAME` (`nfs4s3` by default), `OTEL_RESOURCE_ATTRIBUTES`, and so on. The only protocol is `http/protobuf`. The resource also carries `nfs4s3.bucket`, `nfs4s3.fs_id` and `host.name`.

The metrics, all prefixed `nfs4s3.`:

| Metric | |
| --- | --- |
| `nfs.operations{op,status}`, `nfs.operation.duration{op}` | NFSv4 operations. `status` is the number of the NFS status: `0` is success, `10008` (`NFS4ERR_DELAY`) is what clients get while S3 fails or the write buffer is full. The duration of `WRITE` also has `stable`: `unstable` writes only fill the buffer, `file_sync` and `data_sync` ones wait for S3 |
| `lock.wait.duration{lock}` | Time operations waited for a lock inside the server: `inode_read`, `inode_write` (a flush holds it while it waits for S3) and `file_flush` |
| `nfs.clients`, `nfs.sessions`, `nfs.opens`, `nfs.locks`, `nfs.grace` | State held for clients, and whether the grace period after a start is on. Not with a FUSE mount |
| `fuse.requests` | Requests of the kernel to a FUSE mount: with the write-back cache many writes of programs are one |
| `s3.requests{op,result}`, `s3.request.duration{op,size}` | Requests to S3 as the server makes them: a multipart upload is one `put`, and the retries of the SDK are not counted. `size` is the bound the uploaded or downloaded bytes are under: `64KiB`, `1MiB`, `16MiB` or `more` |
| `s3.attempts{operation,status,retry}`, `s3.attempt.duration{operation}` | The HTTP requests behind them, which is what S3 bills: every attempt, by operation of the S3 API (`PutObject`, `UploadPart`, ...) and HTTP status (`error` without a response). `retry="true"` are the attempts after the first of a call; a status of `503` or `429` is throttling |
| `meta.commits`, `meta.batches`, `meta.commit.duration`, `meta.sync_retries` | Uploads of metadata. Batches per commit is how many changes share one upload |
| `meta.commit.pending` | How long the change in progress has been waiting for S3, in seconds. While it grows, nothing can change the file system |
| `write_buffer.size`, `write_buffer.limit`, `write.refused` | Written data not uploaded yet, and writes that clients had to repeat because the buffer was full |
| `rate.waits`, `rate.waited` | Requests that waited because their user, group or the file system went faster than its [limit](#quotas) allows, and for how many milliseconds together |
| `cache.blocks{source}` | Blocks read from the cache in memory, from the cache on disk, and from S3 |
| `gc.runs`, `gc.failures`, `gc.last_run`, `gc.deleted.segments`, `gc.deleted.size`, `gc.deleted.strays`, `gc.repacked.segments`, `gc.repacked.size`, `gc.merged.segments`, `gc.merged.size` | What the garbage collection did |
| `standby.generation`, `standby.restored`, `standby.txid` | Of a [standby](#a-standby): the generation of the metadata it follows, whether it has a copy of it, and the last transaction it applied |
| `segments`, `segments.size`, `segments.live_size`, `segments.waiting`, `segments.by_live_ratio{ratio}`, `extents`, `file.extents.max` | What the last run of the garbage collection saw: how much is stored, how much of it is in use, and how fragmented the worst file is |

Durations are histograms in seconds, sizes are in bytes, and counters are cumulative. The metrics that Litestream (`litestream_`) and the Go runtime (`go_`, `process_`) keep for Prometheus are sent along, under their Prometheus names.

### Logs

Logs are written to the standard error output, one JSON object a line (`log/slog`), from `--log-level` (`debug`, `info`, `warn`, `error`; `info` by default) on. That includes the logs of Litestream, of which what it does on the clock (compactions, files that expired) is at `debug`, and the error that ends the process. `--log-format text` writes `key=value` lines instead. The reports of `fsck` and `gc` go to the standard output.

### Durability

- A change of metadata (create, remove, rename, chmod and so on), a write with `O_SYNC`, and `fsync` or `close` on the client are answered after S3 has the data. A server that is killed loses none of it.
- Other writes are answered when they are in the memory of the server. They are uploaded within `--flush-interval` (default 5s), and a client that has not committed them sends them again after a restart of the server.
- `--async` trades the first of these for speed; see [Acknowledging before S3 has it](#acknowledging-before-s3-has-it).
- While S3 fails, the server answers reads and writes that need it with `NFS4ERR_DELAY`, so clients wait and try again, and changes of metadata wait until S3 has them. Applications see a slow file system, not I/O errors.

### A standby

One server serves a file system at a time. A second one that is started on it with `--takeover` takes it over, and the first stops: that is how a server that still runs is replaced, and nothing that was acknowledged is lost by it. But a start restores the whole metadata database from S3, which takes as long as the database is large: 27 to 38 s for 1.3 GB on EC2.

A server started with `--standby` does that part in advance. It does not serve and does not touch the file system: it restores the database and then applies what the serving server adds, every `--standby-interval` (default 5s). When it is told to take over it applies what is left, a few requests, and goes on as any server that starts.

```console
$ nfs4s3 serve --bucket my-bucket --fs-id fs1 --standby --admin-listen 127.0.0.1:9090 &
$ curl -X POST http://127.0.0.1:9090/promote    # or: kill -USR1 <pid>
```

- **It takes over only when told to.** It does not watch whether the other server is alive. Whatever decides that, and moves the address that clients mount to the new server, is outside of `nfs4s3`.
- The server it replaces may still be running: it can no longer acknowledge a change from the moment the standby takes over, and it stops.
- When the serving server is replaced by another process (a restart, or another standby that took over), the standby keeps its copy and follows the new one.
- What remains of the start does not grow with the database: half a second on EC2 with 63 MB and with 1.3 GB, or 1.5 s when a client is writing. The Linux client went on 3.1 to 3.4 s after the server was killed, whatever it was doing: it waits that long before it connects again. No operation failed. The new server uploads a snapshot of the database in the background after it has begun to serve. The cache of file data starts empty.
- It needs a `--dir` of its own with room for the database, and makes one `LIST` request per interval.

### Tuning

| Flag | Default | Meaning |
| --- | --- | --- |
| `--fuse-mount` | | Mount the file system at this directory through FUSE, on this host, instead of serving NFS |
| `--fuse-no-writeback-cache` | | With `--fuse-mount`: the kernel does not gather the writes of programs before it sends them |
| `--export-root` | | Serve this directory of the file system as the root; clients reach nothing above it. NFS only |
| `--export-uid`, `--export-gid` | | Act as this user for every request, whatever the client sends. NFS only |
| `--read-only` | off | Refuse every change by clients. NFS only |
| `--snapshot` | | Serve the file system as this [snapshot](#getting-files-back-from-a-snapshot) has it, read-only, beside the server of the file system |
| `--takeover` | off | Take the file system over although its server has not stopped, which stops it if it still runs. Needed after a server was killed and is started on another node. Also for `gc` and `init` |
| `--node-id` | the name of the host | A name for where the server runs, such as a UUID kept on the host. After a kill, a start with the same name needs no `--takeover`. Set it where the name of the host changes or is shared, as in containers |
| `--async` | `none` | Which changes are acknowledged before they are in S3; see [Acknowledging before S3 has it](#acknowledging-before-s3-has-it) |
| `--async-interval` | `1s` | With `--async`, how long a change of the namespace may wait for its upload |
| `--s3-idle-timeout` | `5s` | How long a connection to S3 that no request uses is kept for the next one. It must be shorter than the time after which the server closes such a connection, which is 6 seconds for AWS S3: a write that is sent as the server closes its connection fails and is tried again, with a warning in the log. Lower it for a server that closes sooner |
| `--s3-max-connections` | `128` | How many connections to S3 there may be at a time. Requests that find them all in use wait. Lower it for a server that takes fewer; raise it when many clients read at once and the server takes more |
| `--buffer-limit` | `256MiB` | Memory for written data that is not uploaded yet. Above half of it uploads start before the flush interval; above all of it clients are told to wait |
| `--commit-pipeline` | `1` | How many uploads of metadata may be on their way to S3 at a time. With more than one, writers that sync every write no longer wait for the upload that is under way before their own begins; it costs more requests to S3, because fewer changes share an upload |
| `--group-commit-window` | `0s` | How long to wait for more changes before uploading, so that they share one segment and one upload of metadata. It trades latency for requests to S3. Without it, only changes that arrive while an upload is running share the next one |
| `--cache-memory` | `256MiB` | Memory for the cache of file data read from S3. `0` disables the cache |
| `--cache-disk` | `1GiB` | Disk space below `--dir` for the data that falls out of the memory cache. `0` disables it |
| `--segment-size` | `32MiB` | Size at which a segment, the object that file data is uploaded in, is closed |
| `--inline-threshold` | `4KiB` | Data up to this size is stored with the metadata instead of in a segment: at the head of a file, and anywhere when the writer waits for S3 (not with `--async all`). See [the size of the metadata](#the-size-of-the-metadata) |
| `--inline-limit` | `1MiB` | How much data of one file may gather with the metadata before it is moved to a segment in the background. `0` never moves it |
| `--read-ahead` | `32MiB` | How far ahead of a sequential read data is fetched from S3. `0` disables it |

Sizes take the units `KiB`, `MiB`, `GiB`, `TiB` and `PiB`.

The process takes more memory than `--buffer-limit` and `--cache-memory` together: data on its way to S3 is in memory a second time, and the Go runtime lets its heap grow to twice what is in use. With the defaults, expect 0.6 to 0.7 GB under load and more for moments. `GOMEMLIMIT` in the environment (`GOMEMLIMIT=1GiB`) makes the runtime free memory earlier. To see where the memory of a server goes, see `--admin-pprof` under [Monitoring](#monitoring).

#### The size of the metadata

The metadata is one database, which the server restores from S3 when it starts: its size is what a start costs. It takes about 200 to 300 bytes per file, so 200 to 300 MB for a million files, plus what is stored inline.

Up to `--inline-threshold` of data is stored in the database: what lies in the first bytes of a file, so that a small file is one request to S3 and not two, and, unless `--async all` is set, a small write anywhere, which saves the writer that syncs it one of two requests. Values of 1 to 4 KiB take a page of 4 KiB each there. In a tree of many small files (a tenth to a third of the files of a system or a source tree are that size) the database is then about 1.8 KB per file; with `--inline-threshold 900` it is 0.5 KB.

- Few, large files: leave the default.
- Many small files: `--inline-threshold 900`. Without `--async`, a writer that syncs every small write alone does about half as many a second (13 against 24 on EC2); 16 such writers do as many as before.
- With `--async all`, small writes into a large file are not stored in the database, whatever the threshold: nobody waits for them, and they filled it (1.3 GB in nine minutes on EC2, and 28 to 38 s for the next start).

The threshold can be changed at any start and holds for what is written from then on. The measurements are in [docs/sizing.md](docs/sizing.md).

### Acknowledging before S3 has it

By default a change is in S3 when the client gets its answer: creating, removing and renaming included, without `fsync`. Each such change waits for one upload, so a program that creates or removes files one after the other gets through one file per round trip to S3, or two when it also writes it.

`--async` gives that up for speed. What it acknowledges early, a crash of the server can take back; a server that is stopped uploads everything first.

| | `none` | `namespace` | `all` |
| --- | --- | --- | --- |
| Create, remove, rename, link, set attributes | in S3 when answered | in S3 within `--async-interval` | in S3 within `--async-interval` |
| `fsync`, `O_SYNC`, and the data a client sends when it closes a file | in S3 when answered | in S3 when answered, with every change made before | in S3 within `--flush-interval` |
| Other written data | in S3 within `--flush-interval` | in S3 within `--flush-interval` | in S3 within `--flush-interval` |

- After a crash the file system is consistent in every mode, and its names and attributes are as they were at some moment before: those changes are lost from one of them on, never one in the middle.
- Data that was written and not yet uploaded can be lost while a later change of the names is kept: a new file that was written and renamed can have its new name and no data. **A file that is renamed over another is the exception**: its data is uploaded before the rename, which waits for that. So a program that saves a document by writing a new file and renaming it over the old one finds the old one or the new one.
- With `namespace`, the Linux client still waits for S3 once per file that it writes and closes, because it sends the data of a small file as a synchronous write. Removing, renaming and creating empty files no longer wait.
- With `all` the server answers synchronous writes and `COMMIT` before the data is in S3, as the `async` export option of the Linux NFS server does. A program that relies on `fsync` can lose what it was told is safe.
- A client that holds a file open across a crash that took the file back gets `ESTALE`.

## Other stores

The command keeps a file system in S3 with its metadata in SQLite, and nothing else. A file system on other stores, such as a key-value store of your own for the metadata, or an object store that does not speak S3, is served by a command of your own that imports the packages ([ADR 0048](docs/ADR/0048-packages-for-other-stores.md)):

```go
var cli struct {
	FSID                string `name:"fs-id" required:""`
	server.Options `embed:""` // the flags of serve, with their defaults
}
kong.Parse(&cli)
opts := cli.Options
opts.FSID = cli.FSID
err := server.Serve(ctx, opts, func(ctx context.Context, env *server.Env) (*server.Stores, error) {
	meta, err := mykv.Open(ctx, env.Fenced) // a metastore.Store
	if err != nil {
		return nil, err
	}
	return &server.Stores{Meta: meta, Objects: myObjects}, nil // an objstore.Store
})
```

- The stores implement `metastore.Store` and `objstore.Store`, and pass `metastoretest.Run` and `objstoretest.Run`. What they must do beyond the methods is in the documentation of the two packages: above all, opening the metadata store ends the writer before, and a commit that returned is durable.
- The fields of `server.Options` are the flags of `serve` that do not depend on the stores. Filled by hand instead of parsed, they have no defaults.
- Neither `server` nor the packages of the two interfaces import an implementation of a store: such a command is built without the AWS SDK, SQLite and Litestream.
- The file system is created with `vfs.Mkfs`, checked with `vfs.Check` and collected with `(*vfs.FS).GC`.
- [Snapshots](#snapshots-and-backup) need a metadata store that implements `metastore.Viewer`: one that can be read as it is at one moment while it goes on. The admin endpoint makes them; `vfs.BucketSnapshots`, `vfs.RestoreSnapshot` and `vfs.PruneBucket` are what the commands of `nfs4s3` call.
- A snapshot is served with `Snapshot` of `server.Options` set (`--snapshot`). The function that opens the stores then returns, as the metadata store, one for the view alone: empty, or left by an earlier start. Any `metastore.Store` will do; it need not be durable, nor end a writer, nor implement `metastore.Viewer`. `sqlitestore.OpenLocal` is the one of `nfs4s3`.
- [Quotas](#quotas) need a file system that counts (`Quota` of `vfs.MkfsOptions`, or `vfs.InitQuota`). The limits are those that the admin endpoint sets, or with `Limiter` of `server.Options` what the command decides itself: a `vfs.Limiter` is asked what the file system, a user or a group may have, and how fast they may go, which it can say for a file system that does not count too. A front end that asks with other credentials than those of who asks says who that is with `vfs.WithCaller`. A metadata store adds to counters in a batch (`metastore.Batch.Add`), which the conformance suite checks.
- The standby, `--takeover` and the look for a server that has not stopped, and `fsck` on a copy of the metadata are parts of the store on SQLite. Such a command does not have them.

[examples/pebble-localdir](examples/pebble-localdir) is such a command: a file system on the local disk, with the metadata in Pebble and the data in files of a directory. It is a module of its own.

### Other front ends

Such a command can also serve the file system by another protocol than NFS and FUSE ([ADR 0049](docs/ADR/0049-front-end-interface.md)): it sets `Frontend` in the options to something with one method, which is given the file system (`*vfs.FS`) and serves it until the context ends.

```go
opts.Frontend = myFrontend{} // Serve(ctx context.Context, fs *vfs.FS, env *server.Env) error
```

The server then neither listens for NFS nor mounts. The front end calls the file system from the process of the server, keeps what its protocol has beyond those calls (open files, locks, paths), and calls `env.Fenced` when a call fails with `metastore.ErrFenced`.

### NFS behind TLS, and a part of the file system for each client

The NFS front end takes a listener and a function that says what each connection gets ([ADR 0050](docs/ADR/0050-exports-per-connection.md)): a directory as the root, credentials that every request acts as, read-only, what waits for S3, or an error, which closes the connection. With a listener of `crypto/tls` the function sees the certificate of the peer.

```go
opts.Frontend = server.NFS{
	Listen: func() (net.Listener, error) { return tls.Listen("tcp", ":2049", tlsConfig) },
	Export: func(conn net.Conn) (*nfs4.Export, error) {
		tc := conn.(*tls.Conn)
		if err := tc.Handshake(); err != nil { // within 10 s, or the connection is closed
			return nil, err
		}
		tenant, ok := tenants[tc.ConnectionState().PeerCertificates[0].Subject.CommonName]
		if !ok {
			return nil, errors.New("unknown client")
		}
		return &nfs4.Export{
			Root:     tenant.dir, // the inode of a directory
			Cred:     &vfs.Cred{UID: tenant.uid, GID: tenant.gid},
			ReadOnly: tenant.readOnly,
			Async:    tenant.async, // vfs.AsyncAll for a build directory; zero is what the server was started with
		}, nil
	},
}
```

- The clients of such a connection reach nothing above or beside their root, whatever file handle they send, and are who the function says, whatever they send.
- The client speaks plain NFS to a program on its own host that makes the TLS connection, such as `stunnel`, as the mount helper of Amazon EFS does. This is not RPC over TLS (RFC 9289).
- `Async` is [`--async`](#acknowledging-before-s3-has-it) for the clients of one connection ([ADR 0063](docs/ADR/0063-async-per-export.md)). A client that waits finds what it was answered after a crash, with every change before it; a client that does not can lose the latest of its changes, and its `fsync` with `vfs.AsyncAll`. It needs a metadata store that answers early: with `sqlitestore`, `LazyInterval` set, which is how long such changes may wait; and `vfs.AsyncAll` needs a flush interval. Without, every change waits.
- What a root does not keep in is in the [known issues](docs/known-issues.md#packages).

[examples/mount-helper](examples/mount-helper) is such a command with its client: a server for one tenant behind TLS, and a helper of `mount` for Linux that tells the server what a mount asks for, as options: the user that its requests act as, read-only, and what waits for S3. The server believes what it is told.

## Development

```console
$ make test
$ make bench         # commit benchmark of the metadata store
$ make test-linux-client  # mount the server from a Linux VM and run git on it
$ make test-pynfs         # run the pynfs NFSv4.1 protocol tests against the server
$ make test-linux-client CLIENT=alma-9  # the same with another distribution
$ make test-linux-mount-helper  # mount the example server behind TLS with its mount helper, from the Linux VM
$ make test-linux-export  # mount parts of one file system behind TLS, by client certificate, from the Linux VM, one of them with a quota
$ make test-linux-snapshot  # serve a snapshot beside the file system and mount both from the Linux VM
$ make test-fuse-samba    # share a FUSE mount with Samba in the Linux VM and use the share with smbclient
$ make test-fuse-soak     # work on a FUSE mount in the Linux VM for SOAK_SECONDS while the server is killed again and again
$ make test-fuse-container # mount through FUSE inside a container, with a snapshot, its mount and its restore, a quota and a rate; needs docker only
$ make test-freebsd-client  # the same from a FreeBSD VM
$ make test-macos-client  # the same on a Mac, with its own client
$ make test-pjdfstest     # run pjdfstest (POSIX semantics) on a mount in the Linux VM
$ make test-fuse-pjdfstest  # the same on a FUSE mount of a server inside the VM
$ make test-cthon         # run the Connectathon suite on a mount in the Linux VM
$ make test-nfstest       # run NFStest (posix, lock) in the Linux VM
$ make test-xfstests      # run xfstests on mounts in the Linux VM
$ make test-fuse-xfstests # the same on FUSE mounts of servers inside the VM
$ make test-soak          # the long-running test, SOAK_SECONDS (default 600) for each of its two parts
$ make test-stress        # the unit tests under load, to find the ones that fail now and then
$ make test-models        # check the models in models/
```

CI runs `make test` on every push, and `make test-models` where a pull request changes `models/`, on `main` and with the long test. The tests with a client, the soak test and the unit tests under load run in the `long test` workflow: once a week on `main`, and when started by hand (`gh workflow run "long test"`, with `-f soak_seconds=N` for another duration).

`make test-linux-client` boots an Ubuntu 24.04 cloud image in QEMU, which it downloads into `.cache/` the first time. It needs `docker`, `qemu-system-x86_64` with KVM, `curl` and `python3`, and no root. `CLIENT` chooses another distribution, and with it another kernel: `ubuntu-26.04`, `alma-9`, `alma-10` (AlmaLinux, for the kernels of RHEL) or `al2023` (Amazon Linux 2023). `NFS_VERS=4.2` mounts with NFSv4.2 instead of 4.1, here and in the other tests that run in this virtual machine, and adds checks of holes in files. `make test-freebsd-client` does the same from FreeBSD 15, whose NFSv4.1 client was written independently of the one of Linux; it also needs `xz`.

`make test-linux-client` also kills and restarts the server while a process in the VM holds a file open and locked, and checks that the client reclaims both. It ends with mounts of a server that is started with `--export-root`, `--export-uid` and `--export-gid`, and with `--read-only`. `make test-linux-export` starts a server that terminates TLS and gives each client what its certificate says (`internal/testutil/exportserver`), and mounts it in the VM through `stunnel` as several clients at a time. `make test-linux-mount-helper` mounts the server of [examples/mount-helper](examples/mount-helper) with its helper. `make test-pjdfstest` runs [pjdfstest](https://github.com/pjd/pjdfstest) in the same VM, `make test-cthon` the Connectathon suite (cthon04: its basic, general, special and lock tests), and `make test-xfstests` the tests of [xfstests](https://git.kernel.org/pub/scm/fs/xfs/xfstests-dev.git) for NFS in the group `quick`, and `make test-nfstest` the POSIX and lock tests of [NFStest](https://wiki.linux-nfs.org/wiki/index.php/NFStest). pjdfstest, NFStest and xfstests pass when exactly the tests listed at the end of their scripts fail. The group of xfstests takes an hour and a half in one virtual machine; `XFSTESTS_SHARD=2/4` runs the second of four parts of it, and the `long test` workflow runs the four parts as jobs of their own. `make test-fuse-xfstests` runs the same group on FUSE mounts, with a server inside the virtual machine for every mount; a part of it takes half an hour. `make test-macos-client` runs on a Mac, without a virtual machine and without docker: it starts the S3 server and the server there and mounts `127.0.0.1`. `scripts/macos-client-check.sh SERVER` does the checks alone, against a server that is running elsewhere. What macOS does not get through is in the [known issues](docs/known-issues.md). There is no virtual machine of Windows either: `scripts/windows-smb-server.sh` shares a FUSE mount with Samba from a container, for one user with a password, and `scripts/windows-smb-check.ps1` runs on a machine with Windows against that share (names without regard to case, long paths, times, attributes, an access control list, how open files are shared, locks, streams of a file, notifications, sparse files, `robocopy`, programs on the share, git). It is run by hand and is in no workflow.

Every test in the VM ends with `nfs4s3 fsck --verify-data`, a `nfs4s3 gc`, and the check again; a problem fails the test.

`make test-soak` first runs `TestSoak`: random operations on the VFS, checked against a model, while requests to the object store fail, the garbage collection runs back to back and the file system restarts, with the consistency check after every round. `TestAsyncCrashes` follows: random operations with `--async` and a crash after every round, after which the file system must be consistent and hold what was committed. Then it does the same kind of work as `TestSoak` from the Linux VM through a mount, while the server is killed and restarted every few minutes and collects garbage every 15 seconds. See [ADR 0013](docs/ADR/0013-long-running-test.md).

`make test-fuse-soak` is that with a FUSE mount, of a server inside the VM. A mount does not outlive its server, so the workers stop when the server is killed, every `FUSE_CRASH_SECONDS` (60) and every second time with its disk lost, and look on the new mount: what had completed is there (a change of a name when the call returned, what was written when the file was closed), and what the kill cut off is done, not done, or a write in part.

In the part with the Linux client the server reaches S3 through the [s3fault](https://github.com/fujiwara/s3fault) proxy, which holds every response back for 50 ms, as a distant S3 does, and fails or delays some requests (`SOAK_S3FAULT_ARGS`). Any test with a real client takes such a proxy with `S3FAULT_ARGS`, for example `S3FAULT_ARGS="-delay-reply 50ms" make test-linux-client`.

The tests with a real client start their own S3 server in a container. With `S3_BUCKET` set they use that bucket instead, which must exist, with the AWS credentials and region of the environment; every run creates a file system of its own in it and leaves it there. See [ADR 0015](docs/ADR/0015-real-s3-run.md) for a run on Amazon S3 and what it costs.

`make test-pynfs` builds [pynfs](https://git.linux-nfs.org/?p=cdmackay/pynfs.git) in a container and runs its NFSv4.1 tests, including those that restart the server. The tests that are expected to fail, with the reasons, are in `scripts/pynfs/expected-failures.txt`; the run fails if any other test fails. Arguments for pynfs go in `PYNFS_ARGS`, for example `make test-pynfs PYNFS_ARGS="open sequence"`.

`make test` includes a test that kills a server process while clients write to it and checks, after each restart, that everything the clients were promised is there; and tests that make requests to the object store fail at random.

Failures are also injected below the AWS SDK, into the HTTP requests of the S3 client ([`github.com/fujiwara/s3fault`](https://github.com/fujiwara/s3fault)), to check what the SDK's retries absorb and what they must not do, and through a proxy in front of the S3 server, to check what the commands as a whole make of an S3 that fails; see [ADR 0009](docs/ADR/0009-s3-transport-faults.md).

What depends on an order between concurrent actors or across a crash is also a model in Quint, which goint checks over every order of the steps: becoming the writer of the metadata, how commits reach S3, the garbage collection, the records of clients, and a request that a client sends again after a restart; see [models/](models/README.md).

It also runs scripted scenarios with a crash, and with a failure of S3, at every request the scenario makes (`TestExplore` in `vfs`; see [ADR 0008](docs/ADR/0008-crash-point-exploration.md)). A failure names its point, which can be run alone:

```console
$ NFS4S3_EXPLORE_POINT="crash after request 3" go test -run TestExplore/file -v ./vfs/
```

Tests that need S3 run against an S3 compatible server:

- When `NFS4S3_TEST_S3_ENDPOINT` is set, they use that endpoint with the credentials in `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`. The server must support conditional writes.
- Otherwise they run [versitygw](https://github.com/versity/versitygw) in a container, which needs `docker`.
- With neither, they are skipped.

The design is in [docs/design.md](docs/design.md) and is kept up to date with the code; decisions are recorded in [docs/ADR](docs/ADR). Open items are listed in [docs/known-issues.md](docs/known-issues.md).

## Security

How to report a vulnerability, and what the server trusts, is in [SECURITY.md](SECURITY.md).

## LICENSE

MIT

The archives of a release hold `CREDITS`, the licenses of the modules the binary is built from, which the release workflow writes with [gocredits](https://github.com/Songmu/gocredits).

## Author

fujiwara
