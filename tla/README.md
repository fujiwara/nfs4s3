# Protocols, model-checked

Parts of nfs4s3 whose correctness depends on the order of steps across a restart, written in [TLA+](https://lamport.azurewebsites.net/tla/tla.html) with what they are meant to guarantee stated as properties. [TLC](https://github.com/tlaplus/tlaplus) checks each property over every behavior of its model: every order of the steps of the clients and the server, and the server going away at every step.

```console
$ make test-tla           # every configuration
$ tla/check.sh Replay     # those of one module
```

`check.sh` fetches the pinned TLC release once and holds it to its checksum; it needs Java 11 or later (`mise.toml`).

`<Module>.cfg` and `<Module>.<name>.cfg` must hold. `<Module>.fails.cfg` is a configuration that is known to be wrong, which TLC must find violated: it shows that the properties are ones the model can break, and what the design beside it is for.

## The models

| Specification | Of | Configurations |
|---|---|---|
| [`Replay.tla`](Replay.tla) | A call that is not idempotent (remove, rename, link, mkdir), sent again by its client after the server restarted | see below |
| [`Takeover.tla`](Takeover.tla) | Becoming the writer of the metadata store: the head object, generations, commits of a writer that was replaced, writes of the head whose outcome is not told | see below |
| [`Gc.tla`](Gc.tla) | The garbage collection of segments against flushes and restarts | see below |
| [`Clients.tla`](Clients.tla) | The records of the clients against expiry, the grace period and restarts | see below |

### Replay

Two clients create and remove one name. The server executes a call, which commits its change, and answers then. A client that loses its connection sends the call it waits for again.

The properties:

- `EffectOnce`: a call changes the directory once at most, however often it is sent.
- `ReplyMatches`: a client is told that its call succeeded exactly when the call made its change.

| Configuration | Server | Result |
|---|---|---|
| `Replay.fails.cfg` | replies in memory, can go away at any step: nfs4s3 before it stored replies | violated |
| `Replay.drain.cfg` | replies in memory, only ever stopped after the calls in progress were answered: `--shutdown-timeout` | holds |
| `Replay.cfg` | the reply of a call stored in the commit of its change, going away at any step: nfs4s3 as it is ([ADR 0018](../docs/ADR/0018-repeated-requests.md)) | holds |

The violations that TLC finds for `Replay.fails.cfg`:

- `ReplyMatches`: a client creates a name, the server goes away after the commit, the call is executed again and the client is told that the name exists. This is the error an application saw.
- `EffectOnce`: client `a` creates a name and client `b` removes it, the server goes away before it answers either, and the call of `a` is executed again: the name that `b` removed is back. With the calls the other way round, a repeated remove deletes what another client created meanwhile.

`Replay.cfg` stores a reply only for a call that changed the directory. That is enough: a call that failed and is executed again changed nothing the first time, and its client was told nothing.

### Takeover

Processes start one after another, or at the same time, and each becomes the writer of the metadata store: it claims the head with a conditional write, restores the database from the directory the head points to, replicates it into a directory of its own generation and points the head there. A writer commits by uploading into its directory. Either it looks at the head then, or the upload is a numbered file that is created only if it does not exist, and the process that takes over has created the next such file itself, empty, before it restored (the seal, [ADR 0022](../docs/ADR/0022-seal.md)). A writer removes the directories of earlier generations. A write of the head can fail without telling whether it was carried out; the process reads the head to find out. Processes stop at any step.

The properties:

- `AckedDurable`: what was acknowledged is in the directory that the head points to, so the next writer finds it.
- `OneWriter`, `OwnGeneration`: no two processes take the same head, or the same generation, for their own.
- `GenerationGrows`: the generation of the head never goes back.

| Configuration | Writer | Result |
|---|---|---|
| `Takeover.seal.cfg` | as it is: a seal, and a look at the head only for what is not a numbered file; three processes, two commits, one write of the head with an unknown outcome | holds |
| `Takeover.cfg` | every commit looks at the head ([ADR 0019](../docs/ADR/0019-head-writes.md)): three processes, two commits, two writes of the head with an unknown outcome | holds |
| `Takeover.fails.cfg` | looks at the head before the upload instead of after it | violated |
| `Takeover.noseal.fails.cfg` | neither a seal nor a look at the head | violated |
| `Takeover.blind.fails.cfg` | seals the file after the last one listed, without noticing that the writer created that file meanwhile | violated |
| `Takeover.dropseal.fails.cfg` | removes the seal with the directory of an earlier generation | violated |
| `Takeover.pipeline.cfg` | two commits on their way at a time ([ADR 0023](../docs/ADR/0023-commit-pipeline.md)): files arrive in any order, a commit is acknowledged when all files up to its own are there, and the seal goes at the first gap | holds |
| `Takeover.early.fails.cfg` | the same, with a commit acknowledged as soon as its own file is there | violated |

The violations:

- Head first: the writer finds the head its own, another process claims and restores, the writer uploads and acknowledges. The next writer has not got the commit.
- No seal, or a blind one: the file the replaced writer creates next is free, and it acknowledges a commit that the process which took over has not restored.
- Acknowledged early: a file arrives before the one in front of it, its commit is acknowledged, and the writer stops. The process that takes over reads up to the gap.
- Seal removed: the same, for a writer that was replaced generations ago and whose directory is gone. This one was found by the model before the code was written; the seals are kept.

The model showed that a process can claim two generations: its claim arrives without its knowing, another process claims on top of it, and it claims again. The first is never used, and the properties hold.

### Gc

Flushes upload a segment and commit its record and an extent of a file; a segment can hold the data of several flushes, which commit one by one. Files are removed. A run of the garbage collection reads the records, then the extents, deletes the segments without a reference, and deletes the objects without a record. The server restarts at any step, which ends the flushes and forgets what is in memory.

The properties:

- `NoDangling`: the segment that an extent points to exists.
- `Recorded`: it has a record, so the garbage collection knows it.

| Configuration | Garbage collection | Result |
|---|---|---|
| `Gc.cfg` | as it is, without the grace time | holds |
| `Gc.grace.cfg` | as it was until this model: asks which segments are in flight before it reads the records; with the grace time | holds |
| `Gc.early.fails.cfg` | the same without the grace time (`--gc-grace 0`) | violated |
| `Gc.fails.cfg` | without flights | violated |

`Gc.early.fails.cfg` is a mistake the model found in the code. A segment that is created after the run asked for the flights, and recorded by the commit of its first flush before the run reads the records, is unknown to the answer and yet among the records. If the file of that flush is removed, the segment has no reference, and the run deletes it while a second flush is about to commit an extent that points into it. The grace time covered it: it takes two runs to delete a segment, and by the second the segment is known to be in flight or has all its references. The grace time is there for readers, and nothing was meant to depend on it. The run now asks after it read the records; `TestGCLeavesNewFlightsAlone` is the case.

Time is not in the model: neither the readers that the grace time is for, nor the age below which an object without a record is kept.

The configurations are small so that the check takes seconds. `Gc.cfg` and `Gc.grace.cfg` were also checked once with three flushes (20 and 65 million states).

### Clients

The opens and locks of the clients are in memory. After a restart the clients that have a record may take back what they held, for a grace period; only the name of a client is recorded, so a reclaim is granted to whoever has a record. The record must therefore be gone, in S3, before another client hears that it was given what the first one held. The model has two clients and one lock; a client that held the lock and has not learned what became of it tries to reclaim when it reaches a server.

The properties:

- `Unbroken`: a client that holds the lock has held it without a break. Nobody else was given it in between; a client that lost it was told so, by a reclaim that was refused.
- `OneHolder`: one client at most holds the lock, and the server knows which.
- `Recorded`: a client that holds the lock has a record, so it can take the lock back after a restart.

| Configuration | Server | Result |
|---|---|---|
| `Clients.cfg` | as it is | holds |
| `Clients.fails.cfg` | answers a request while the record of a client whose lease ran out is being deleted | violated |
| `Clients.grace.fails.cfg` | the same, no lease runs out: a client does not come back in the grace period | violated |
| `Clients.session.fails.cfg` | records a client when it makes its session | violated |

All three are the server as it was, and each is a test in `internal/nfs4/records_test.go`.

- `Clients.fails.cfg`: the lease of client a runs out and its state goes, in memory. The deletion of its record waits for S3, outside the lock of the state table. Client b is given the lock and answered. The server goes away, and the next one finds the record of a, which takes the lock back.
- `Clients.session.fails.cfg`: a loses the lock to b, properly. Then a comes back and makes a session, which recorded it, and the server goes away before a has asked for anything. For the next server a is a client like b.

A record is now written when a client can hold something: when it has reclaimed, or has said that it has nothing more to reclaim (`RECLAIM_COMPLETE`), which a client does before it asks for anything new. The first version of that rule forgot the clients that have reclaimed and not yet said that they are done when the time of the grace period is up; `Recorded` is there because the model found that.

Time is not in the model. A client whose lease ran out stops using what it holds by its own clock; in the model it is stale from the moment the server discards it.

## What the models are not

They are models of the design, written by hand, and nothing holds the code to them. Tests state the same behavior of the code: `TestRepeatAfterRestart` in `internal/nfs4` (a call sent again after a restart is answered and not executed again) and `TestDrain` in `internal/rpc` (calls in progress are answered when the server stops). For the store, the tests of `internal/metastore/sqlitestore` around fencing and the head; for the garbage collection, `TestGCLeavesFlightsAlone` and `TestGCLeavesNewFlightsAlone` in `internal/vfs`.
