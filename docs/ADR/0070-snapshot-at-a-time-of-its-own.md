# ADR 0070: Each writer writes the snapshot of its metadata at a time of its own

Date: 2026-12-31

## Context

Litestream decides when a level is due from the wall clock: the last multiple of the interval of the level, counted from a fixed origin. It has no offset. So the schedule does not depend on when a server started, and every writer with the same intervals works at the same instant:

| Work | When, on every server | What is written, in a long run on EC2 |
|---|---|---|
| Snapshot, and the removal of what its retention expires | 00:00:00 UTC | The whole database: 19.5 MB compressed |
| Level 3 | Every hour at :00 | 0.5 to 1.3 MB |
| Level 2 | Every 5 minutes | 130 to 280 KB |
| Level 1 | Every 30 seconds | Tens of KB |

The log of that run has the snapshot at 00:00:02 UTC, sixteen hours after the server started.

With many file systems on one object store, all of them upload their whole database at the same instant, in parts when it is large, and delete with it. AWS S3 does not notice. A store that someone runs on a few nodes may, and by default a commit waits for the store: a slow store is a write of a client that waits.

## Decision

**The store writes the periodic snapshot itself, and each writer chooses when.** The first comes after a wait that the writer draws at random at its start, between an hour and the interval (24 hours), the following an interval apart. Writers of many file systems are spread over the day, also when all of them were started together, which a time taken from the start alone would not do.

- Litestream is given an interval of a hundred years for its snapshots. It still writes the one that a directory without a snapshot needs, at the start of a writer, which the cut of the chain waits for ([ADR 0068](0068-litestream-sees-one-directory.md)); it writes no other.
- The store asks Litestream for a snapshot the way Litestream asks itself: one piece of maintenance at a time, a snapshot only if there are transactions that the last one does not have, and then the removal of the snapshots that are older than the retention with what they alone were needed for. A failure is tried again with a growing pause, and warned of; without the snapshot a restore reads more, and nothing is lost.
- The first hour is left out because a writer writes a snapshot into its directory when it starts: a periodic one right after it would be the database uploaded twice, and two snapshots kept for a day. It would do no harm otherwise.
- The time is not kept across a restart. Every writer writes a snapshot into its own directory when it starts, so nothing waits for one.
- The lower levels stay on the wall clock. They are small, and Litestream has no other way to run them.

The store logs each snapshot it writes, with its size.

## Checked

- `TestSnapshotOnTheClock`, in which the test is the clock: the first wait is within the interval and not in its first twenty-fourth, and the following are the interval; after each tick there is one snapshot, it has the last transaction, and the one before is removed. Without the loop of the store the test ends with no wait asked for.
- `TestNoSnapshotOfLitestreamOnTheClock`: with an interval of 100 ms and a clock of the store that never ticks, the directory has its first snapshot and no second one after two seconds with new transactions. With the interval given to Litestream as before: a second snapshot, five times of five.
- `TestFirstSnapshotWait`: ten thousand writers wait an hour or more and less than a day, and choose every one of the 23 hours.
- `TestSnapshotRightAfterTheStart`: three writers in turn, each with its periodic snapshot due at the moment it starts, while Litestream writes the first snapshot of the directory and the chain is cut. Each cuts its chain and removes the directory before, nothing is logged at the level of a warning, and the next writer has everything.
- `TestPeriodicSnapshot` and the tests of the chain pass unchanged.

## Not verified

- What a small object store does when many writers snapshot together was not measured. The decision follows from the schedule, not from a failure that was seen.
- No writer has run for more than a day with this change. The long run on EC2 of that week was started before it.
- The levels of 30 seconds, 5 minutes and an hour still run at the same instants everywhere. An offset for them would have to be in Litestream.
