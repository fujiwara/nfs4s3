# ADR 0040: A restore lists the sealed directory again when a file is gone

Date: 2026-12-22

## Context

A server that takes over seals the replica directory of the writer before it, lists it, and restores the database from the files that it listed ([ADR 0022](0022-seal.md)). Nothing but what was listed is read, so that a file the replaced writer adds afterwards is not taken.

The seal keeps that writer from adding transactions. It does not keep it from the maintenance of its directory: until it learns that it was replaced, at its next commit or its next look at the head, it goes on compacting level 0 files into level 1 and removing the level 0 files it has compacted, after their retention. The transactions are all still there, in other files. But the restore reads the listing it has, finds a file gone, and fails: Litestream plans again, from the same listing, and gives up after three more attempts. The start of the server fails, and the next start succeeds.

This was found with the tests under load (`make test-stress`): with a retention of a second, a restore failed in 2 of 384 runs on an overloaded machine. With the retention of a minute that the server uses, the window is the time of the restore after the listing; it was not seen there.

A writer that does not know that it was replaced cannot be told to stop. The reader has to cope.

## Decision

- **When a restore finds that a file is gone, the directory is listed again and the restore begins again**, at most five times.
- **The new listing must be sealed and end at the same transaction** as the first. Then it holds the same transactions in other files, and everything that was decided from the first listing still holds. Otherwise the start fails.
- **What the listing decides is decided again from the new one**: whether the directory holds a snapshot of its own, and with it the chain that the new directory continues.
- A standby that cannot apply what it has not got restores, as before, and that restore does the same.

## Not modelled

`tla/Takeover.tla` has the transactions of a directory and the last one that was listed, not the files that hold them. A listing that ends at the same transaction is the same state there, and a restore that begins again is the same step. A listing that is taken later is also what the model allows already: nothing bounds the time between the seal and the listing.

## Consequences

- A takeover from a server that still runs and compacts no longer fails for that reason. It takes longer by the listings and the restores that were begun in vain.
- A file that is gone for another reason, lost from the bucket, makes the start fail as before, after five listings that all name it or that end elsewhere.

## Measured

- A test takes over from a writer that compacts every second and holds the restore, at its first read, until that writer has removed its level 0 files. Without the change the start fails every time with `restore plan retries exhausted`; with it the start succeeds and the database has every key.

## Not verified

- With the retention of a minute and a database that takes long to restore.
- On a real S3.
