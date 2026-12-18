# ADR 0023: Uploads of commits may overlap

Date: 2026-12-18

## Context

The commits of the metadata went to S3 one after the other: a group of changes was applied to SQLite, uploaded, and answered, and only then was the next group taken up. Changes that arrive during an upload share the next one, so many writers still got through, but each waited twice: for the upload that was under way, and for its own ([ADR 0021](0021-write-latency.md): 16 writers that sync every write saw twice the latency of one).

Since [ADR 0022](0022-seal.md) a commit is one conditional upload of a file with a known name, and needs nothing after it. So the next can start before it has arrived.

## Decision

**`--commit-pipeline N`: up to N uploads of commits are on their way at a time.** The default is 1, which is the behaviour as before.

- The commit loop applies a group, lets Litestream write its file, and takes up the next group. The replica client returns to Litestream before a level 0 file is in S3: the upload goes on in the background and is tried again until it is through, or until something else is in its place. Until then the client answers for the file as if it were there, so that Litestream neither uploads it again nor finds it missing.
- A second loop answers the groups, in the order of their commits: each when its file has arrived, and with it all before it. After a group that failed, none is acknowledged.
- When all N slots are taken, the commit loop waits, and the changes that arrive meanwhile share the next group, as before.

**Files can now arrive out of order, and a writer can stop with one missing in the middle.** What is behind such a gap was acknowledged to no one. It also cannot be read, since the missing file is never coming. So:

- a listing of a replica leaves out the level 0 files behind the first gap, for a restore and for Litestream alike;
- the process that takes over seals the gap, not the place after the last file. The writer it replaces can then not complete the gap, and so can acknowledge nothing behind it.

Both hold for every listing, whatever N is.

## The model

`tla/Takeover.tla` with `Depth` above zero: files are created in any order, a commit is acknowledged when all files up to its own are there, a restore reads up to the first that is missing, and the seal goes there.

| Configuration | | Result |
|---|---|---|
| `Takeover.pipeline.cfg` | two files on their way, three processes, three commits, one write of the head with an unknown outcome | holds, 3.0 million states |
| `Takeover.early.fails.cfg` | a commit is acknowledged as soon as its own file is there | acknowledged commit lost |

## Measurement

fio on a Linux client, versitygw behind s3fault with `-delay-reply 50ms`, 4 KiB random writes with `fsync` after each, for 30 seconds.

| | `--commit-pipeline 1` | `--commit-pipeline 8` |
|---|---|---|
| One job | 15 IOPS, 65 ms | 15 IOPS, 66 ms |
| 16 jobs | 110 IOPS, 144 ms | 175 IOPS, 91 ms |
| Uploads of metadata for the 16 jobs | 450 | 1,596 |
| Changes per upload | 7.7 | 3.4 |

Buffered writes, and one writer alone, are as before.

## Consequences

- Many writers that sync wait once, not twice: 1.6 times the operations here.
- **It costs requests.** Changes share an upload when they arrive while the commit loop is busy, and with a pipeline it seldom is: 3.5 times the `PUT` requests for 1.6 times the work. That is why the default stays 1. `--group-commit-window` trades the other way and can be combined with it.
- A commit that is local and not yet in S3 is visible to readers for as long as its upload takes, as before; there are now up to N of them.
- More of Litestream is taken for granted: that it uploads the level 0 files of one sync from the goroutine that syncs, with the context it was given, and that it reads a level 0 file of the replica only through the client. The tests of the pipeline hold uploads back, let them fail, and take the store over at a gap.
- Not measured against a real S3.
