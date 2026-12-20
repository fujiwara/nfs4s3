# ADR 0032: A new generation continues the directory before it

Date: 2026-12-20

## Context

Every writer replicates into a directory of its own ([ADR 0002](0002-sqlite-fencing-and-compaction.md)), and began it with a snapshot of the whole database: about 20 s for 1.7 GB on EC2, at every start, before the server serves. A standby ([ADR 0031](0031-standby.md)) saves the restore and left this.

Litestream uploads everything after a restore because it cannot tell that the file it finds is the one it replicated: it knows no position in a write-ahead log for it. That has nothing to do with the directories.

Measured with a client ([ADR 0031](0031-standby.md)): of a takeover, what does not grow with the database is under a second in the server and 2 to 3 s in the client. So with a large database the snapshot was most of it.

## Decision

**A writer that takes over does not copy the database. Its directory continues the one before.** The head names, besides the directory of the writer, a chain: the directories before it, each with the last transaction that is read from it. The replica is what the chain holds, each directory up to that transaction, and then the directory of the writer. The numbers of the transactions go on from one directory to the next.

1. Replace the head, seal the directory it points to, list it: as before. The last transaction that can be read is where the chain link ends. Only what that listing named is read.
2. Restore, or apply what a standby has not got: now from the chain and the directory together.
3. Tell Litestream where the database is: a level 0 file for that last transaction is written beside the database, which says that nothing of the write-ahead log is replicated yet. Litestream goes on from it with the next number and uploads what is written from then on, not the file.
4. Upload the first transaction into the new directory, and publish the head with the chain: the one that was there, and the directory that was sealed.

**The chain is cut in the background.** After its start the writer puts a snapshot into its directory, and then writes the head without the chain, conditionally. Only then are the directories before it removed. A writer that was replaced fails at that write, and removes nothing.

**One replica client shows Litestream the chain as one directory.** It lists the directories of the chain with the own one, leaves out of a link what is beyond its last transaction, reads a file where the listing found it, and writes and deletes only in the own directory. So the restore, the follower and the compaction of the writer need not know. A compaction of the writer takes in level 0 files of the directory before it and writes the result into its own.

**A standby goes on across a takeover by another process.** When the head points to a directory that continues the one it followed, and its copy is not beyond the end of that link, it keeps the copy. It takes over the same way.

Details:

- The file of step 3 holds the pages of that last transaction, when it is a level 0 file in the store: a compaction prefers the local file to the one in the store. Otherwise it holds the first page only and is never read for pages.
- When the directory before holds only its first transaction, the database is copied as before: Litestream treats that number as a snapshot of its own kind. The database is as good as empty then.
- When the directory that is sealed has a snapshot of its own (its writer did not come to cut the chain), the new chain is that directory alone.
- The directories of a chain are listed every time. Their writers, until they learn that they were replaced, still compact and delete what they compacted.
- **A writer removes only directories of generations before its own.** It removed every directory but its own, also that of a process that claimed the store after it: found while reading this code. A writer that had been replaced and was still removing could delete what the new writer had acknowledged.
- A start that fails for any reason after the head was replaced by another process reports that it was fenced: that process removes the directories this one reads.

## The model

`tla/Takeover.tla` has `Chain`: the head carries the chain, `AckedDurable` asks that what was acknowledged is in the chain or the directory of the head, and the writer has two more steps, `Snapshot` and `Cut`.

| Configuration | | States |
|---|---|---:|
| `Takeover.chain.cfg` | three processes, two commits, one write of the head with an unknown outcome | 8,334,860 |
| `Takeover.chain.pipeline.cfg` | two commits on their way at a time | 1,473,057 |
| `Takeover.chain.standby.cfg` | processes that follow before they take over | 10,440,990 |
| `Takeover.chain.remove.fails.cfg` | removes the directories before it once it serves, as it did without a chain | violates `AckedDurable` |
| `Takeover.chain.cut.fails.cfg` | cuts the chain before its directory has a snapshot | violates `AckedDurable` |
| `Takeover.removeany.fails.cfg` | removes every directory but its own | violates `AckedDurable` |

The Go tests of these sequences (`chain_test.go`), each checked once to fail with the wrong variant in the code:

- `TestChain`: a writer is replaced before its directory has a snapshot; the third writer reads both directories; after the cut the directories are gone and a fourth has everything. Fails when directories are removed before the cut, and when the chain is cut without a snapshot.
- `TestChainOfAReplacedWriter`: the snapshot of a replaced writer arrives; it neither cuts nor removes. Fails when the write of the head is not conditional.
- `TestChainCompaction`: the last transaction before a takeover fills pages of its own, and the next writer compacts over it. Fails when the file of step 3 holds the first page only.
- `TestChainFollower`: a follower keeps its copy across a takeover and the cut, reads no snapshot, and takes over with everything.
- `TestFollowerContinues`: a follower keeps its copy only of the directory of the head, or of one in the chain that does not end before the copy. Fails when it keeps any copy, and when it does not look at the end of the link.
- `TestRemoveOtherGenerations`: a later directory stays.

## Measured

Locally, a store in memory with 30 ms added to every request, a database of 535 MB, one run each:

| | Before | With the chain |
|---|---:|---:|
| A standby takes over (`Promote`) | 4.1 s | 0.54 s |
| A start that restores (`Open`) | 13.1 s | 9.6 s |
| The directory has its snapshot | at the start | 4 s after it |
| Commits in the 4 s after the start, slowest | 136 ms | 43 ms |

The requests cost no time by their size here, so the upload of the snapshot is only what the machine takes to read and compress the file; on EC2 it was about 20 s for 1.7 GB. Commits were not held up while the snapshot was written in the background (median 31 to 36 ms, as without it).

## Consequences

- A takeover by a standby no longer grows with the database. A start without a standby still restores all of it.
- Until the chain is cut, a restore and every listing read more than one directory, and the directories before are kept. A server that is restarted again and again before its snapshot is through adds a link each time; nothing bounds that.
- The snapshot still takes memory and bandwidth, now beside the service instead of before it.
- The head has a new field. A server of before this change that reads a head with a chain would restore from the last directory alone: do not go back while a chain is there.
- Not verified: on a real S3; with a database of gigabytes; a takeover while the snapshot of the one before is still being written, other than in the tests above; days of a standby across several takeovers.
