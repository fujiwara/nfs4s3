# ADR 0031: A standby follows the metadata and takes over when told to

Date: 2026-12-20

## Context

A server that starts takes the file system over from the one that serves it, safely ([ADR 0002](0002-sqlite-fencing-and-compaction.md), [0022](0022-seal.md)): that is the failover. But it restores the whole metadata database first, and uploads a snapshot of it for its own generation. On EC2 a start with 1.7 GB took 62 s, 44 of them the restore ([bench-results.md](../bench-results.md)).

The design left more than one node out. This does not change that: one server serves. It lets a second one prepare.

## Decision

**`serve --standby` keeps a copy of the metadata database and does nothing else.** It reads the head, restores from the replica directory the head points to, and applies the files that the writer adds there, every `--standby-interval` (5 s). It writes nothing to S3 and does not listen for NFS. The restore and the applying are Litestream's follow mode, through the replica client of the store, which leaves out what is behind a gap of the pipeline ([ADR 0023](0023-commit-pipeline.md)).

**It takes over when told to, by `SIGUSR1` or `POST /promote`, and never by itself.** What makes a server count as dead, and where clients are sent, differs from one installation to the next.

**Taking over is the start of any server, with what is left to apply in place of the restore** (`Follower.Promote`):

1. Replace the head.
2. If the head does not point to the directory that was followed, or the copy is not complete, throw the copy away and restore.
3. Seal that directory, as before. Only then list it: the last transaction that can be read is where the copy must be, and the following goes on until it is.
4. Go on as before: replicate into a directory of the new generation, publish the head.

If anything about the copy is not as expected (the following failed, it is past the end of the directory), the server restores as if it had none.

*([ADR 0032](0032-chain-of-generations.md) changes step 4 and the next paragraph: the new generation no longer copies the database, and a standby keeps its copy across a takeover.)*

**When the head points elsewhere, the standby starts over.** The files of a generation do not continue those of another: each begins with a snapshot numbered 1. A standby that sees the head point to another directory restores from it.

**The model has it.** `tla/Takeover.tla` has processes that follow a directory before they claim (`Standby`). Two ways to get it wrong are kept: `Takeover.stale.fails.cfg` takes the copy as it was when the standby last looked, without reading the directory after the seal, and loses what the writer acknowledged in between; `Takeover.any.fails.cfg` does not ask which directory was followed, and misses what the snapshot of the new one holds.

## Measured

In the store alone, an object store in memory with 30 ms per request, a database of 535 MB, one run:

| | |
|---|---:|
| `Open`, which restores | 8.8 s |
| `Promote` of a follower | 1.8 s |
| of that, applying what was left | under 1 ms |
| The restore of the follower, in advance | 6.3 s |

The rest of `Promote` is the snapshot for the new generation. Nothing limits the transfer in this setup, so the restore is cheaper here than on S3.

- `TestFollowerHasWhatARestoreHas`: a writer puts, replaces and deletes values of up to 6 KB for 4 s, with one and with four files on their way at a time and a compaction that removes level 0 files after a second, while the follower is stopped for longer than that now and then. The database of the follower that then takes over has the same keys and values as a restore of the same directory, passes the integrity check of SQLite, and no snapshot was read for it.
- `TestFollowerPromote` fails when the copy is not brought up to the end after the seal, `TestFollowerOfAnotherGeneration` when the directory is not compared: checked once each.
- `TestStandby`: servers that stand by take over by the endpoint and by the signal, the server they replace ends as fenced, and one that is stopped while standing by leaves the file system alone.
- The model: `Takeover.standby.cfg` 6.8 million states, `Takeover.standby.pipeline.cfg` 0.7 million.

## With a client

Measured on 2026-12-20: a Linux client in a virtual machine, 40 ms per request to S3, a small database. Programs append to an open file with `fsync`, create files, and call `stat`, each 50 times a second. The server is killed and the standby told to take over at the same moment; later the server is killed and started again. One run each.

**The first run showed that the standby applied what it was behind one file after the other**, a request each: 101 commits behind (5 s of them, the interval) took 5.4 s, and the takeover 5.9 s, against 1.5 s for a start that restores. Litestream's follow mode reads a level 0 file when it applies it. A standby also kept up with no more commits a second than a request takes.

The replica client of a follower now reads the next level 0 files ahead, 16 at a time and up to 64 held in memory, and the last step answers the listings from the one that was taken after the seal, which no longer changes: a dozen of them were asked for.

| Standby | Applying what is left | Takeover, until it serves |
|---|---:|---:|
| as it was, 101 commits behind | 5.4 s | 5.9 s |
| reading ahead, 77 behind | 0.93 s | 1.4 s |
| and without the listings, 32 behind | 0.27 s | 0.76 s |
| a start that restores (61 KB) | | 1.5 to 1.6 s |

Of the 0.76 s: the claim 0.09 s, the seal and its listing 0.14 s, applying 0.21 s, and 0.32 s for what every start does after its restore. The programs of the client were held up for 3.2 to 3.9 s in every run, with a standby or without: the client takes about 1.5 to 3 s to connect again and reclaim, and the grace period ended 1.5 to 2.3 s after the server began to serve.

- `TestFollowerReadsAhead`: a follower 200 commits behind, 20 ms per request, takes over with 16 requests at a time in half the time of one after the other or less; it fails without the reading ahead.
- The file system check found no problems after the run.

## Consequences

- A takeover by a standby that is up to date costs the claim, the seal, a listing, the files of the last interval, and then what every start costs after its restore.
- The snapshot for the new generation remains: about 20 s for 1.7 GB on EC2. Removing it means that a generation continues the files of the one before, which changes what the directories and their removal rest on. Not done.
- After the writer was replaced, a standby is not ready until it has restored again. With two standbys, the one that did not take over is in that state.
- `--standby-interval` is a `LIST` of the replica directory each time. A longer one only means more files to apply when taking over.
- The admin endpoint of a standby is up before the server has the file system; `POST /gc` answers `409` until then. It still has no authentication, and `POST /promote` stops the serving server.
- The follower relies on Litestream's follow mode: on its file with the last transaction applied (`-txid`) to know where the copy is, and on its rewriting the header of the database to rollback-journal mode, which the store turns back when it opens the file.
- Not verified: on a real S3; with a client and a database of more than kilobytes, where the restore that the standby saves is what a start takes; a database of gigabytes; a standby that runs for days (the compaction of the writer and the retention of its files against a follower that lags).
