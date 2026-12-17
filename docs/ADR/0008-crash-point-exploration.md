# ADR 0008: An in-memory metadata store and exploration of crash points

Date: 2026-12-17

## Context

The tests of [ADR 0007](0007-m5-data-path.md) inject failures at random and kill a server process at random moments. They find bugs, but they do not say which points they covered, and a failure cannot be run again: the order of the goroutines and the moment of the kill differ every time.

What matters most for this file system is that it is consistent wherever the sequence of requests to S3 stops. That can be checked without controlling the scheduler: count the requests of a scenario, and stop at each of them in turn. Tools that explore the interleavings of goroutines (such as detest) were looked at and left for later: they need the locks of the VFS to be replaceable, and they do not replace what is described here.

## Decisions

### 1. `memstore`, a metadata store in memory

`internal/metastore/memstore` implements `metastore.Store` on a map and a sorted list of keys, and passes the conformance suite of the other stores, fencing included.

- A `Disk` is what a real store keeps in S3. It outlives the writers opened on it, opening a writer fences the one before, and it can be copied.
- A hook runs before every commit. It can fail the commit, block it, or let it take effect and fail it all the same.
- The VFS tests use it instead of the SQLite store, except the one that needs failures of the object store to reach the metadata (`TestObjectStoreFailures`). The package's tests take 1.5 s instead of 22 s. The VFS on the SQLite store is still covered by the tests of the NFS server, which run on it.
- A commit is atomic and durable at once. The store does not model a change that is visible before it is persisted; that property belongs to the SQLite store and is tested there.

### 2. Scenarios are run with a crash, and with a failure, at every request

`TestExplore` (in `internal/vfs/explore_test.go`) takes scenarios written as lists of steps (create, write, commit, truncate, rename, link, remove, open and release), each of which says what it does to a model of the file system: at once (a write is visible), and when it takes effect (a commit makes the visible content durable).

- One run counts the requests that change the stores: uploads and deletions of objects, and commits of metadata.
- For every such request the scenario runs again with a crash right before it, and again with a crash right after it took effect. A crash makes that request and all later ones fail; then the old instance is dropped and fenced, a new one opens the file system and deletes the orphans, as a restart does.
- The state found must be one the steps promise. Steps that returned took effect. The step that was cut short may have taken effect or not, but nothing in between: this is what checks that every operation is one atomic commit, and that data is uploaded before metadata refers to it.
- After every run the metadata is checked: extents against inodes and segments, and (new) directory entries against inodes and link counts, with no file left waiting for deletion. Then a file is written and read back, to see that the file system still works.
- The same scenarios run again with a single failure at every request to the object store, reads included, once before the request and once after it took effect. The scenario goes on, everything is flushed at the end, and the state must be exactly what was written.
- A failure prints its point, such as `crash after request 3 (commit of 3 keys)`, and `NFS4S3_EXPLORE_POINT` runs that point alone.

Steps normally run one after another, so the requests come in the same order in every run. A scenario can let steps run together, to make flushes share a segment; the count is then the same but the order within the group is not, and a point may not hit the same request twice.

The harness was checked by breaking the code on purpose: committing the inode apart from the extents, and treating a failed upload as flushed, are both reported.

## Consequences

- The cases "stopped between the upload and the commit" and "the commit arrived but its reply did not" are covered for every operation in the scenarios, and reproducibly. New operations, the GC of M6 above all, get the same by adding steps.
- The exploration covers the order of requests, not the interleaving of goroutines. Races between operations are still the business of the hand-written tests, the random tests and `-race`.
- Crashes are simulated at the boundary of the stores. That the real process and the real stores behave the same is what `TestCrashDurability` checks.
