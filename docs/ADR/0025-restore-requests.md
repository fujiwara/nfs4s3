# ADR 0025: A restore holds no requests open

Date: 2026-12-18

## Context

In CI, the pynfs suite stopped for good in two runs of four. The log of one that was stopped: the server was killed right after a test with a thousand clients, started again, claimed the metadata store, and never finished restoring the database. It was alive and did not listen; the test waited for it.

Litestream restores by opening every file of its plan and then merging them. It opens 32 at a time, but keeps them all open until the merge has read them. Through our replica client an open file was a response of the object store that had not been read: a connection. The plan has a file for every commit since the last compaction, which runs every 30 seconds, and the thousand clients had made a few thousand commits in less.

The HTTP client of the AWS SDK allows 2,048 connections to a host. The request after that waits for one to come free, and none does, since their responses wait for the merge, which waits for all files to be open. Nothing fails and nothing is logged.

So a server that crashes within 30 seconds of more than about 2,000 commits could not start again, until someone removed the limit. A single client that creates a few thousand small files does that.

The stacks of a server that was stuck in CI show exactly this: a plan of 2,298 files, 2,048 connections open and idle, and the 32 requests that Litestream had under way all waiting for a connection. `TestRestoreWithFewConnections` shows the same end with the limit lowered to 4 and 100 commits.

## Decision

**`OpenLTXFile` gives the response back before it returns.** A file of up to 1 MiB is read into memory. A larger one is copied to a file in the local directory of the store, which has no name and goes when it is closed. A restore then has at most the 32 requests under way that Litestream opens at a time, whatever the number of files.

Reads of a part of a file, which Litestream does to resume a broken read, still hand out the response.

**`--s3-max-connections` sets the limit, 128 by default.** The 2,048 of the SDK is more than many S3-compatible servers accept from one client, and a connection that is refused costs a retry where a request that waits for its turn costs nothing. It is safe to lower now: none holds a connection while it waits for another.

128 leaves room for what runs at once by default and at its limits: the uploads of metadata (`--commit-pipeline`, 64 at most), the 32 requests of a restore, the uploads of file data, and the reads of clients. Reads beyond that wait.

## Consequences

- A restore needs memory for the small files of its plan and disk for the large ones, where it needed connections. The large ones are the snapshot and what the compactions made of the changes since, so a few times the size of the database at worst.
- The compaction of level 0 reads up to 128 files at a time through the same call, and now holds them in memory instead of connections.
- Not measured: whether 128 holds back the reads of many clients at once. Nothing in the tests comes near it.
- Not verified: the start of a server with a large database, where the large files matter, has not been timed.
