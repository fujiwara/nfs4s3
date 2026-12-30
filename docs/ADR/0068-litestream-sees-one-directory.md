# ADR 0068: Litestream sees the directory of the writer alone

Date: 2026-12-30

## Context

A server that takes over logged warnings and now and then an error although nothing was wrong. In the logs of the servers of the benchmarks on EC2 (132 logs), and the same on Cloudflare R2:

| Message of Litestream | Lines | Logs |
|---|---:|---:|
| `snapshot baseline adopted; historical continuity abandoned` | 166 | 74 |
| `stopping compaction at TXID gap` | 140 | 48 |
| `txid gap detected in remote L0 files, resuming replication before gap` | 92 | 48 |
| `compaction failed`, `open ltx file: file does not exist` | 8 | 7 |

A writer continues the directory of the writer before it ([ADR 0032](0032-chain-of-generations.md)), and one replica client showed Litestream the chain as one directory, so that the compaction of the writer need not know. Then the chain is cut and the directories before are removed, and Litestream is not told:

- It remembers the last file of each level. After the removal that is a file of a directory that is gone, and the level 0 files that came after it there are gone too: the files of the writer begin later. Litestream takes that for transactions that are missing, and goes on from the snapshot, with a warning. When it does not find the snapshot yet, it stops the compaction and asks for the files to be uploaded again from the local disk, where they never were.
- A compaction that has listed files of a directory before reads them one by one. Removed in between, one is not there: the error.

No data was lost: the snapshot that the cut waits for has what the removed files had. But a server that warns when nothing is wrong hides the warnings that mean something.

Found while a test of the snapshot that Litestream writes once a day was written: the test of this ADR is the sequence that it showed.

## Decision

**Litestream is shown the directory of the writer and nothing else.** It compacts there, removes there, and remembers only files that stay. The chain is read by a restore, by a standby, and by the process that takes over, each with a client of its own, as before.

What Litestream got from the chain it is now told:

- **Where to go on.** Litestream works out from the files of a replica which transaction it uploads next. The directory of a new writer has none, so the first sync is given the last transaction of the chain, again at every attempt, because a failed one makes Litestream forget. Afterwards the directory has files, and Litestream works it out from them.
- **Where the directory begins.** A listing leaves out the level 0 files behind a gap ([ADR 0023](0023-commit-pipeline.md)), and counts from the files of the higher levels. A directory that continues another has none of those until its first compaction: the listing counts from the last transaction of the chain.

**The cut asks for its snapshot the way Litestream asks.** Litestream writes a snapshot by itself into a directory that has none, which the directory of a writer now is from its start. The cut therefore does not write one beside it: it asks Litestream for the snapshot of the day, which waits its turn behind a compaction, writes one if there is none, and otherwise says that there is one. The cut goes on when the directory has a snapshot that ends at or after the last transaction of the chain. A snapshot holds an index of all pages, and two at a time were possible before.

This replaces, of ADR 0032: "One replica client shows Litestream the chain as one directory", and "A compaction of the writer takes in level 0 files of the directory before it".

What does not change: the head, the chain, the seal, the order of snapshot, cut and removal, and so `tla/Takeover.tla`, which has no compaction.

## Checked

- `TestTakeoverLogsNoWarning`: three writers in turn, each ending with level 0 files that were not compacted; the next one cuts its chain, sees the directory before removed, and compacts. Nothing is logged at the level of a warning. Without the change: `snapshot baseline adopted` at every takeover.
- `TestChainCompaction`, rewritten: the snapshots of the new writer fail, so the chain stays; its compaction has only transactions of its own, and the next writer has everything of both directories. It waited for a compaction over the last transaction of the directory before, which no longer exists.
- `TestPeriodicSnapshot`: the steps of a day (compaction of every level, snapshot, removal of the snapshots before and of what they replace), on a first writer and on one that took over; the next writer has everything.
- The tests of the chain, of the standby and of fencing pass unchanged, also with the race detector, eight copies at a time on two CPUs.
- The test with a Linux client, which restarts the server four times: no warning and no error in the log of the server. On R2 before the change it had two.

## Not verified

- The error of a compaction that reads a file while its directory is removed was not reproduced in a test. It is gone by construction: the compaction lists no file of another directory.
- The file that tells Litestream where the database is ([ADR 0032](0032-chain-of-generations.md), step 3) still holds the pages of the last transaction of the chain. No compaction reads them any more. Whether anything else of Litestream does was not looked into, and the file is as it was.
- When the snapshot of the directory before is from an earlier day, Litestream wrote one at the takeover and the cut wrote another. That is one now. How long a takeover of a large database keeps compactions waiting behind the snapshot was not measured: 20 s for 1.7 GB of snapshot on EC2 ([ADR 0032](0032-chain-of-generations.md)).
- A sync that fails after the first one makes Litestream work out its position from the files of the directory. With a snapshot and level 0 files there and no level 1 yet, which is the first 30 seconds after a cut, it goes on from the snapshot and warns of it once. Not seen in a test.
