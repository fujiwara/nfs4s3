# Protocols, model-checked

Parts of nfs4s3 whose correctness depends on the order of steps across a restart, written in [Quint](https://quint-lang.org/) with what they are meant to guarantee stated as properties. [goint](https://github.com/ymmt2005/goint) checks each property over every behavior of its model: every order of the steps of the clients and the server, and the server going away at every step ([ADR 0069](../docs/ADR/0069-models-in-quint.md)).

```console
$ make test-models                        # every configuration and mutant
$ models/check.sh --run '^(replay|gc)_'   # those of the modules named
```

All of them take five minutes on sixteen cores, most of that for the configurations of `takeover`, and three gigabytes of memory. CI checks them in a pull request that changes this directory, on `main`, and weekly with the long test, with a job for `takeover`, one for `gc` and `snapshot`, and one for the rest (`.github/workflows/models.yml`): a module that grows to minutes gets a job of its own there.

`check.sh` builds goint once, from the commit pinned in it; that needs Go 1.27 or later, and nothing else.

A specification is a module with constants, and each configuration is a module that gives them values: `<module>_base` and `<module>_<name>` must hold, and `goint.yaml` lists them with the number of their states. `<module>_fails` and `<module>_<name>_fails` are configurations of something known to be wrong, of which `goint.yaml` names the property that goint must find violated: they show that the properties are ones the model can break, and what the design beside it is for.

A mutant is a mistake that is a comment above the line it changes (`//goint:mutant`), for a property that no configuration breaks. goint makes the change in a copy and must find the property violated. `goint check` fails when a property has neither: every property of every model is one that the model can break.

## Writing a model

- An action assigns every variable. One that it leaves alone is `x' = x`.
- A value that is chosen (`nondet`) is chosen where it is used, by the action or by the few actions that take it. Chosen once before all actions, every action is tried with every choice of every value: `gc` took twenty times as long that way.
- What may be nothing is a value that stands for nothing, of the same type: an empty name, a number that no step reaches. Where an empty set is a value too, it is a type with two cases (`Listing` in `snapshot.qnt`).
- `head`, `next`, `fail` and `from` are names of Quint.
- A specification that is new is also checked once by another checker, with the number of states compared, as these were when they were translated.

## The models

| Specification | Of | Configurations |
|---|---|---|
| [`replay.qnt`](replay.qnt) | A call that is not idempotent (remove, rename, link, mkdir), sent again by its client after the server restarted | see below |
| [`takeover.qnt`](takeover.qnt) | Becoming the writer of the metadata store: the head object, generations, commits of a writer that was replaced, writes of the head whose outcome is not told | see below |
| [`gc.qnt`](gc.qnt) | The garbage collection of segments against flushes and restarts | see below |
| [`snapshot.qnt`](snapshot.qnt) | Snapshots against the garbage collection and restarts, and the pruning of a copy of the bucket | see below |
| [`lazy.qnt`](lazy.qnt) | Which requests the commit loop of the metadata store answers, and what is in S3 by then | see below |
| [`early.qnt`](early.qnt) | Callers that wait for S3 beside callers that do not, on one file system: when the file system asks the store for an upload | see below |
| [`pending.qnt`](pending.qnt) | What the metadata store reports about the commit in progress, which the health check reads | see below |
| [`clients.qnt`](clients.qnt) | The records of the clients against expiry, the grace period and restarts | see below |
| [`save.qnt`](save.qnt) | A file that is written and renamed over another, against the flush of its data and a crash | see below |

### Replay

Two clients create and remove one name. The server executes a call, which commits its change, and answers then. A client that loses its connection sends the call it waits for again.

The properties:

- `effectOnce`: a call changes the directory once at most, however often it is sent.
- `replyMatches`: a client is told that its call succeeded exactly when the call made its change.

| Configuration | Server | Result |
|---|---|---|
| `replay_fails` | replies in memory, can go away at any step: nfs4s3 before it stored replies | violated |
| `replay_drain` | replies in memory, only ever stopped after the calls in progress were answered: `--shutdown-timeout` | holds |
| `replay_base` | the reply of a call stored in the commit of its change, going away at any step: nfs4s3 as it is ([ADR 0018](../docs/ADR/0018-repeated-requests.md)) | holds |

The violations that goint finds for `replay_fails`:

- `replyMatches`: a client creates a name, the server goes away after the commit, the call is executed again and the client is told that the name exists. This is the error an application saw.
- `effectOnce`: client `a` creates a name and client `b` removes it, the server goes away before it answers either, and the call of `a` is executed again: the name that `b` removed is back. With the calls the other way round, a repeated remove deletes what another client created meanwhile.

`replay_base` stores a reply only for a call that changed the directory. That is enough: a call that failed and is executed again changed nothing the first time, and its client was told nothing.

### Takeover

Processes start one after another, or at the same time, and each becomes the writer of the metadata store: it claims the head with a conditional write, restores the database from the directory the head points to, replicates it into a directory of its own generation and points the head there. A writer commits by uploading into its directory. Either it looks at the head then, or the upload is a numbered file that is created only if it does not exist, and the process that takes over has created the next such file itself, empty, before it restored (the seal, [ADR 0022](../docs/ADR/0022-seal.md)). A writer removes the directories of earlier generations. A write of the head can fail without telling whether it was carried out; the process reads the head to find out. Processes stop at any step.

A start that first looks whether the writer has stopped, and then does not claim ([ADR 0044](../docs/ADR/0044-leave-a-live-server-alone.md)), is not in the model: it takes claims away and adds no step.

The properties:

- `ackedDurable`: what was acknowledged is in the directory that the head points to, so the next writer finds it.
- `ownGeneration`: no two processes take the same generation for their own, and so not the same head either.
- `generationGrows`: the generation of the head never goes back.

| Configuration | Writer | Result |
|---|---|---|
| `takeover_seal` | as it is: a seal, and a look at the head only for what is not a numbered file; three processes, two commits, one write of the head with an unknown outcome | holds |
| `takeover_base` | every commit looks at the head ([ADR 0019](../docs/ADR/0019-head-writes.md)): three processes, two commits, two writes of the head with an unknown outcome | holds |
| `takeover_fails` | looks at the head before the upload instead of after it | violated |
| `takeover_noseal_fails` | neither a seal nor a look at the head | violated |
| `takeover_blind_fails` | seals the file after the last one listed, without noticing that the writer created that file meanwhile | violated |
| `takeover_dropseal_fails` | removes the seal with the directory of an earlier generation | violated |
| `takeover_pipeline` | two commits on their way at a time ([ADR 0023](../docs/ADR/0023-commit-pipeline.md)): files arrive in any order, a commit is acknowledged when all files up to its own are there, and the seal goes at the first gap | holds |
| `takeover_early_fails` | the same, with a commit acknowledged as soon as its own file is there | violated |
| `takeover_standby` | processes that follow the directory of the writer before they claim, and apply what they have not got after the seal ([ADR 0031](../docs/ADR/0031-standby.md)) | holds |
| `takeover_standby_pipeline` | the same with two commits on their way at a time | holds |
| `takeover_stale_fails` | a standby that takes its copy as it was when it last looked | violated |
| `takeover_chain` | a new directory continues the ones before it, and the chain is cut after a snapshot ([ADR 0032](../docs/ADR/0032-chain-of-generations.md)) | holds |
| `takeover_chain_pipeline` | the same with two commits on their way at a time | holds |
| `takeover_chain_standby` | the same with processes that follow before they take over | holds |
| `takeover_chain_remove_fails` | removes the directories of the chain once it serves | violated |
| `takeover_chain_cut_fails` | cuts the chain before its directory has a snapshot | violated |
| `takeover_removeany_fails` | the writer removes every directory but its own, also that of a process that claimed the store after it | violated |
| `takeover_any_fails` | a standby that does not ask whether the head still points to the directory it followed | violated |

The violations:

- Head first: the writer finds the head its own, another process claims and restores, the writer uploads and acknowledges. The next writer has not got the commit.
- No seal, or a blind one: the file the replaced writer creates next is free, and it acknowledges a commit that the process which took over has not restored.
- Acknowledged early: a file arrives before the one in front of it, its commit is acknowledged, and the writer stops. The process that takes over reads up to the gap.
- Stale standby: the standby looks, the writer commits and acknowledges, the standby claims, seals, and replicates what it had. `TestFollowerPromote` has commits that the follower did not see.
- Standby of another directory: a second process takes over from the writer and commits; the standby, which followed the first directory, claims and applies the numbered files of the second on top of its copy. What the first writer acknowledged after the standby last looked is in the snapshot of the second directory, which the standby does not read. `TestFollowerOfAnotherGeneration` is this sequence.
- Seal removed: the same, for a writer that was replaced generations ago and whose directory is gone. This one was found by the model before the code was written; the seals are kept.

The model showed that a process can claim two generations: its claim arrives without its knowing, another process claims on top of it, and it claims again. The first is never used, and the properties hold.

### Gc

Flushes upload a segment and commit its record and an extent of a file; a segment can hold the data of several flushes, which commit one by one. Files are removed. A run of the garbage collection reads the records, then the extents, deletes the segments without a reference, and deletes the objects without a record. The server restarts at any step, which ends the flushes and forgets what is in memory.

The properties:

- `noDangling`: the segment that an extent points to exists, for the extents the server sees and for those that are in S3, which the next server sees after a restart.
- `recorded`: it has a record, so the garbage collection knows it.
- `current`: a file holds what was written to it last, and nothing when it was removed. A move changes where the data is, not the data.

| Configuration | Garbage collection | Result |
|---|---|---|
| `gc_base` | as it is, without the grace time | holds |
| `gc_grace` | as it was until this model: asks which segments are in flight before it reads the records; with the grace time | holds |
| `gc_early_fails` | the same without the grace time (`--gc-grace 0`) | violated |
| `gc_fails` | without flights | violated |
| `gc_applied_fails` | deletes on what it read, without waiting until that is in S3; with the grace time | violated |
| `gc_move` | as it is, and one of the flushes is a move | holds |
| `gc_move_fails` | a move that commits without looking at the file again | violated |
| `gc_copy` | as it is, and one of the flushes is a copy of what another file holds | holds |
| `gc_copy_fails` | a copy that is not a flight | violated |
| `gc_clone` | as it is, one of the flushes is a clone, and the run reads the extents file by file | holds |
| `gc_clone_fails` | a clone that does not note the segment it refers to | violated |
| `gc_clone_once_fails` | a clone that notes it, and a run that asks only before it reads the extents | violated |
| `gc_gone` | as it is, and files are removed while flushes of them are under way | holds |
| `gc_gone_fails` | a flush that does not look whether its file is still there | violated |

`gc_early_fails` is a mistake the model found in the code. A segment that is created after the run asked for the flights, and recorded by the commit of its first flush before the run reads the records, is unknown to the answer and yet among the records. If the file of that flush is removed, the segment has no reference, and the run deletes it while a second flush is about to commit an extent that points into it. The grace time covered it: it takes two runs to delete a segment, and by the second the segment is known to be in flight or has all its references. The grace time is there for readers, and nothing was meant to depend on it. The run now asks after it read the records; `TestGCLeavesNewFlightsAlone` is the case.

`gc_applied_fails` is a second mistake the model found, once it told what is applied to the local database from what is in S3. Who changes the metadata waits for the upload under a lock; the run takes no such lock and reads what is applied. A file is removed, the run sees its segment without references, in two runs, and deletes the object; the server goes away before the removal has arrived, and the next one restores a file that points to the object that is gone. The run now waits, before it deletes an object, until what it read is in S3 (`WaitDurable`). It did so only with `--async`. `TestGCWaitsForWhatItRead` is this sequence up to the deletion.

Three parts of the server move data that a file holds into a new segment: the repacking of sparse segments, the merging of small ones, and the move of inline data. In the model they are flushes that write nothing new (`Moves`). A move reads what the file holds without a lock that lasts, uploads its copy as a flush does, and commits under the lock of the file only if the file still holds exactly what it read. In `gc_move_fails` it commits without looking: the file was removed in between, and has its data again. What a file holds is told by the flush that wrote it, not by the segment: two flushes of a file can share a segment. `TestGCRepackRace`, `TestGCMergeRace` and `TestInlineMoveMeetsChanges` are this in the code.

`COPY` has S3 copy the object of a segment to a new segment and then commits the extents that point into it (`Copies`). The new object exists before anything knows it, as after an upload, so the copy is a flight and its segment remembers the number of the next one. In `gc_copy_fails` it is not: the run lists the new object, finds no record, and deletes it before the commit, and the file points to nothing. The copy needs no check at its commit, unlike a move: its file gets what the other file held when it was read, whatever that file holds now. The object that is to be copied may be gone by then; the copy fails and reads the extents again.

`CLONE` uploads nothing: under the locks of both files it points one file to the segment that the other holds (`Clones`). Until clones, a reference could only appear to a segment that was in flight; now one appears to a segment that is long settled, and the file it came from can be removed right after. The run reads the extents file by file (`ScanByFile`; in the other configurations at once, to keep them small), so it can pass the first file before the clone and the second after its removal, and see no reference. In `gc_clone_fails` it deletes the segment that the clone points to. So a clone is a flight, and notes the segment before its commit, which makes the segment unsettled until the clone ends; and the run, after it has read the extents, leaves alone what was noted since it asked which segments are in flight. `gc_clone_once_fails` has only the first half: a clone that begins and ends while the run reads is not seen by the question before. Both mistakes were found by the model before the code was written.

A file that is removed is gone with its number, and a flush of it that was under way finds no file when it commits (`Removals`; in the other configurations a removal is a truncation, and a later flush writes the file again). It commits the record of its segment and no extent: the segment is known, and garbage unless another flush put the data of a file there. The commit is like any other of the model, applied first and in S3 later, so whoever made it need not hold a lock until then ([ADR 0066](../docs/ADR/0066-flush-of-a-removed-file.md)). In `gc_gone_fails` the flush does not look, and a file that was removed holds data.

Time is not in the model: neither the readers that the grace time is for, nor the age below which an object without a record is kept.

The configurations are small so that the check takes a minute. `gc_base` and `gc_grace` were also checked once with three flushes (20 and 65 million states), before the model told what is applied from what is in S3, and `gc_move` once with two writes and a move and one run (9 million states).

### Lazy

The commit loop of the metadata store takes requests: batches that wait for S3, batches that are answered when they are applied locally (`--async`), and `Sync`, which asks that everything applied before it be in S3. One upload is under way at a time, and the loop goes on taking and applying requests meanwhile. Those that wait form the next group, whose upload begins when the one under way has returned; it takes with it what was applied until then. A group in which nobody waits is not uploaded until a timer says so, and the loop counts its batches; a group with nothing to upload, by that count, is answered without an upload. An upload is tried until it succeeds, and given up only when the store is closed.

The properties:

- `syncDurable`: who was told that its batch, or everything before its `Sync`, is in S3 was told the truth.
- `closedDurable`: a store that ended without giving up an upload left nothing behind.

| Configuration | Loop | Result |
|---|---|---|
| `lazy_base` | refuses every request after an upload was given up; answers a request with an upload that began after it was applied | holds |
| `lazy_fails` | goes on after an upload was given up, as it was | violated |
| `lazy_joins_fails` | answers a request that it took during an upload with that upload | violated |

`lazy_fails`: a group is applied, its upload is given up because the store is closed, and its callers get the error. The count knows nothing of its batches, so a `Sync` that was waiting behind it is answered at once. That takes a `Sync` under way while the store is closed, which the server does not do; the garbage collection relies on `Sync` since it waits for what it read, so the loop is held to it. `TestSyncBehindAnUploadThatWasGivenUp` is this sequence.

`lazy_joins_fails`: an upload begins, a commit is applied, the upload arrives, and the commit is answered: it is not in S3. The loop could not do that while it took no request during an upload; the model had it before the loop was changed to do so ([ADR 0030](../docs/ADR/0030-apply-during-uploads.md)). `TestCommitDuringAnUpload` is this sequence.

### Early

One file system has callers that wait for S3 and callers that do not: `--async` for an export ([ADR 0063](../docs/ADR/0063-async-per-export.md)). The changes are applied in one order and reach S3 in it, which `lazy.qnt` has; here an upload carries what was applied before it. A caller that does not wait is answered when its change is applied. One that waits and has a change is answered when the change is in S3; one that waits and has nothing to change, as the commit of a file whose writes a flush has applied already, asks the store to upload what is applied. It asks only when the file system has the mark that a change was answered early: where nobody ever was, the question is a turn of the commit loop for nothing. A crash leaves what is in S3 and a process without the mark.

The property:

- `waitedDurable`: what a caller that waits was answered for, and every change before it, is in S3, whoever made it.

| Configuration | The mark is set | Result |
|---|---|---|
| `early_base` | before the change is applied | holds |
| `early_fails` | after it | violated |

`early_fails`: a change is applied and answered, a caller that waits commits a file with nothing to flush and finds no mark, and is answered; then the mark is set. The code cannot be made to take those steps in a test without taking the mark out; without it, `TestAsyncAllOfACaller` and `TestAsyncCommitPersistsTheCreation` fail.

### Pending

The store reports since when a commit has been waiting for S3, and `/healthz` calls the server stuck when that is too long ago. Two loops touch the value: the commit loop, which notes a group of commits and uploads it, and the settle loop, which answers the groups in order when they have arrived. A group is its number, which stands for the time it began.

The properties:

- `shown`: while a group waits for S3, the store says that something waits.
- `notLate`: what it reports began no later than any group that waits, so a wait never looks shorter than it is.
- `answeredIsGone`: a caller that was answered does not find its own commit in progress.
- `quiet`: when all is done, nothing is reported.

| Configuration | The value is | Result |
|---|---|---|
| `pending_base` | the first of a list of the groups that were noted and are not over: the store as it is | holds |
| `pending_fails` | one variable that both loops set, cleared after the callers of a group were answered: the store as it was | violated |
| `pending_before_fails` | the same variable, cleared before the callers are answered | violated |

The violations that goint finds:

- `pending_fails`, `answeredIsGone`: a commit is answered, and its caller reads that a commit is pending. A test did exactly this and failed now and then.
- `pending_before_fails`, `shown`: the settle loop ends group 1 while the commit loop uploads group 2. No group is queued, so the value is cleared: nothing is reported while group 2 waits, and if its upload never ends the health check never says so. `TestPendingSinceWhileTheNextGroupUploads` is this sequence. The same variable also breaks `notLate` and `answeredIsGone`.

The model was written after the first of these was found by a test, to see what else one variable shared by two loops gets wrong.

### Clients

The opens and locks of the clients are in memory. After a restart the clients that have a record may take back what they held, for a grace period; only the name of a client is recorded, so a reclaim is granted to whoever has a record. The record must therefore be gone, in S3, before another client hears that it was given what the first one held. The model has two clients and one lock; a client that held the lock and has not learned what became of it tries to reclaim when it reaches a server.

The properties:

- `unbroken`: a client that holds the lock has held it without a break. Nobody else was given it in between; a client that lost it was told so, by a reclaim that was refused.
- `oneHolder`: one client at most holds the lock, and the server knows which.
- `recorded`: a client that holds the lock has a record, so it can take the lock back after a restart.

| Configuration | Server | Result |
|---|---|---|
| `clients_base` | as it is | holds |
| `clients_fails` | answers a request while the record of a client whose lease ran out is being deleted | violated |
| `clients_grace_fails` | the same, no lease runs out: a client does not come back in the grace period | violated |
| `clients_session_fails` | records a client when it makes its session | violated |

All three are the server as it was, and each is a test in `nfs4/records_test.go`.

The server is also tested against the runs that goint chooses from `clients_base` (`TestRecordsFollowTheModel`, [ADR 0071](../docs/ADR/0071-a-model-tests-the-server.md)). For that the model says which locks the server must refuse (`//goint:refuses`) and whether a reclaim is granted (`//goint:answer`), and `historyStep` is the steps of the test: a client does something only when no record is to be deleted, since the server answers no request before.

- `clients_fails`: the lease of client a runs out and its state goes, in memory. The deletion of its record waits for S3, outside the lock of the state table. Client b is given the lock and answered. The server goes away, and the next one finds the record of a, which takes the lock back.
- `clients_session_fails`: a loses the lock to b, properly. Then a comes back and makes a session, which recorded it, and the server goes away before a has asked for anything. For the next server a is a client like b.

A record is now written when a client can hold something: when it has reclaimed, or has said that it has nothing more to reclaim (`RECLAIM_COMPLETE`), which a client does before it asks for anything new. The first version of that rule forgot the clients that have reclaimed and not yet said that they are done when the time of the grace period is up; `recorded` is there because the model found that.

Time is not in the model. A client whose lease ran out stops using what it holds by its own clock; in the model it is stale from the moment the server discards it.

### Save

A program writes a new file and renames it over an old one, as programs save a document. The server answers before S3 has the changes. A write stays in the buffer of the file; a flush uploads what the buffer holds and applies the commit that makes the file refer to it; the rename applies a commit; the commits reach S3 in their order, later. Another program may write the file once more while it is renamed.

The property:

- `oldOrNew`: what the next server finds under the name is the old file, or the new one with what was written to it: never the new one without its data.

| Configuration | The rename of a file over another | Result |
|---|---|---|
| `save_base` | waits until a flush of what the file held is applied ([ADR 0051](../docs/ADR/0051-flush-before-a-rename-that-replaces.md)) | holds |
| `save_fails` | does not look at what is buffered, as it was | violated |
| `save_uploaded_fails` | waits for the upload of the data, and not for its commit | violated |

`save_fails`: the file is written, the rename is applied and uploaded, and the server goes away before the timer flushes the file. `TestAsyncRenameOverKeepsADocument` in `vfs` is this sequence. The write of the other program is not waited for and need not be: what the buffer holds is the whole file, so whichever flush is applied before the rename has what the first program wrote.

### Snapshot

A snapshot is the metadata of one moment in an object, and a manifest that names the segments the metadata refers to; the garbage collection has to keep those. The server commits a record of the snapshot as pending, reads the metadata, commits a hold for each segment, writes the manifest and commits the record as complete. Files are written, cloned and removed meanwhile, the garbage collection runs, and the server restarts at any step; a server that starts takes away a snapshot that was not finished. Elsewhere a copy of the bucket gets the segments and the manifests, in any order and without the deletions, and is pruned: the snapshots from the newest complete one on are kept, and the segments that none of them names are deleted.

The properties:

- `noDangling`: the segment that a file refers to exists, now and after a restart.
- `snapshotWhole`: whatever a manifest names exists, for as long as the manifest does.
- `copyWhole`: pruning has deleted nothing that a snapshot from the one it kept from on names, whether its manifest has arrived yet or not.

| Configuration | | Result |
|---|---|---|
| `snapshot_base` | as it is, without the copy | holds |
| `snapshot_copy` | as it is, with the copy and its pruning, without the garbage collection | holds |
| `snapshot_pending_fails` | a run that deletes while a snapshot is pending | violated |
| `snapshot_holds_fails` | a run that does not look at the holds | violated |
| `snapshot_early_fails` | a run that reads the snapshots before the extents | violated |
| `snapshot_manifest_fails` | the manifest written before the holds are committed | violated |
| `snapshot_margin_fails` | pruning that deletes whatever the kept snapshots do not name | violated |

`snapshot_pending_fails`: the metadata is read while a file refers to a segment; the file is removed, and a run deletes the segment before the hold is committed. `TestGCDeletesNothingWhileASnapshotIsMade`.

`snapshot_early_fails`: a run reads the snapshots and finds none; a snapshot is made and its file removed; the run reads the extents and finds the segment without a reference. Read after the extents, the hold is there: and a snapshot that begins after the extents were read cannot need a segment that had no reference then, because such a segment never gets one again. `TestGCAsksForSnapshotsLate`.

`snapshot_manifest_fails`: the commits of a snapshot wait for S3, and what was applied before them is there with them. A file is removed, which is applied and not yet in S3; the metadata is read, without the file; the manifest is written and arrives in the copy, which is pruned by it and loses the segment of the file. The server goes away, and the next one has the file again; its next snapshot names a segment that the copy deleted. With the holds committed first, everything that was read is in S3 before the manifest exists. `TestSnapshotOrder` holds the code to the order.

`snapshot_margin_fails`: a segment is uploaded and no file refers to it yet when the metadata is read. The manifest does not name it; the next one does. Pruning by the first deletes it. So pruning deletes only the segments that were settled before the metadata was read, which in the code is an age: older than the newest complete snapshot by `--margin`. `TestPruneBucket`.

The copy and the garbage collection are in separate configurations to keep them small: the copy sees of the garbage collection only that nothing is deleted there. Not in the model: the order of the reads of a run against flushes, which is `gc.qnt`; a file system that is put back to a snapshot.

## What the models are not

They are models of the design, written by hand, and nothing holds the code to them. Tests state the same behavior of the code: `TestRepeatAfterRestart` in `nfs4` (a call sent again after a restart is answered and not executed again) and `TestDrain` in `internal/rpc` (calls in progress are answered when the server stops). For the store, the tests of `internal/metastore/sqlitestore` around fencing and the head; for the garbage collection, `TestGCLeavesFlightsAlone` and `TestGCLeavesNewFlightsAlone` in `internal/vfs`.
