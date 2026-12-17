# ADR 0018: A request that is sent again after a restart is carried out once

Date: 2026-12-17

## Context

A client that gets no reply sends its request again. While the server runs, the reply cache of the session answers it. A restart loses the cache with the session, the client is told `NFS4ERR_BADSESSION`, makes a new session and sends the request as a new one. A `REMOVE`, `RENAME`, `LINK` or `CREATE` that the earlier instance had committed was carried out a second time: an error for something that was done, a Linux client that goes on with stale names, and in the worst case the removal of a file that another client had just created (ADR 0015, ADR 0016, `tla/Replay.tla`).

Stopping the server answers the requests in progress first (ADR 0016). A kill and a crash were left.

## Decisions

### 1. The result of an operation is stored in the commit of its change

The operations of the VFS that are not idempotent (`Remove`, `Rename`, `Link`, `Mkdir`, `Symlink`, `Mknod`) take a name for the request from their context (`vfs.Once`: an ID and a tag). With one, they add a record to the batch that commits their change: key `R <ID>`, value the tag and what the operation returned (the change information of the directories; for a create also the inode number, generation and type). Asked again as a replay, they look for the record first, and with a matching tag return what is stored and change nothing.

It costs one more key in a commit that happens anyway, and no read unless the request is a replay.

The server names an operation by session, slot and position in the request, and tags it with the sequence ID and a digest of the encoded request (without `sa_highest_slotid`, see the measurement). A later request on the slot replaces the record of an earlier one at the same position, so a session holds a bounded number of records.

Only an operation that changed something leaves a record, as the model in `tla/Replay.tla` showed to be enough: one that failed changed nothing, and its client was told nothing, so it runs again.

### 2. The next instance answers for the sessions of the earlier ones, and for nothing else

This is less than the persistent session of RFC 8881 (2.10.6.5). The session does not outlive the server: clients still get `NFS4ERR_BADSESSION`, make a new client ID and reclaim their state, on the path that was there and tested.

At its start the server reads the records. A `SEQUENCE` for a session it does not know whose slot, sequence ID and digest match a record is accepted, and the request is carried out as a replay: operations with a record return it, the others run as usual. That covers the operations before and after the change (`PUTFH`, `SAVEFH`, `GETFH`, `GETATTR`), and a second change in the request that the earlier instance had not reached.

Every other request for an unknown session gets `NFS4ERR_BADSESSION` as before. In a replay, an operation that needs the state of the client (`OPEN`, `READ`, `WRITE`, locks) gets `NFS4ERR_DELAY`: the client sends the request again with the next sequence ID, which is refused, and goes on with a new session.

This relies on what the Linux client does: after it has connected again, it retransmits the requests in progress as they were, on the session it had, before it learns that the session is gone.

### 3. Records end with their session

- A session that is destroyed, or that goes with its client, has its records deleted.
- The records of the sessions of earlier instances are deleted two lease times after the start. A client that comes later has lost its state anyway.
- A record that escapes this (written by a request that was in progress when its session ended) is found and deleted after the next start.

### 4. What is left

- `OPEN` that creates a file with `GUARDED4` is carried out again and fails with `NFS4ERR_EXIST`. It cannot be replayed, since it needs the state of the client. The Linux client creates with `UNCHECKED4`, whose repetition opens the file, or with `EXCLUSIVE4_1`, whose verifier is stored in the inode.
- A request that an NFS client sends again after it made a new session (not a retransmission, but a new request for the same change) is not recognized. The Linux client does that only for requests that got `NFS4ERR_BADSESSION`, which were not carried out.
- Nothing tells a client that changed its request from one that sends it again, beyond the digest: a different request with the sequence ID of a record is refused with `NFS4ERR_BADSESSION`, not `NFS4ERR_SEQ_FALSE_RETRY`.

## Measurement

The long-running test with the Linux client, versitygw behind the s3fault proxy with `-delay-reply 50ms`, the server killed with `SIGKILL` every 20 seconds, for ten minutes:

| Server | Kills | Requests carried out twice | Answered from a stored result |
|---|---|---|---|
| before (ADR 0016, stopped without waiting, same interval) | 27 | 29 | - |
| results stored, digest of the whole request | 27 | 3 | not counted |
| results stored, digest without the highest slot | 27 | 0 | 9 |

The three of the second row showed what the digest must leave out: the Linux client encodes a request again when it sends it again, and `sa_highest_slotid` is then the highest slot it uses at that time. The requests of the last row that matched no stored result (98) are those that had not reached their commit; they got `NFS4ERR_BADSESSION` and were carried out once, on the new session.

The file system check found no problems after any of the runs. One run of ten minutes each: the numbers show the effect, not a rate.

## Consequences

- A new kind of key in the metadata store (`R`). An older server ignores it; a file system that was written by this one can be opened by an older one, which then lacks the protection.
- `TestRepeatAfterRestart` now states that the repeated request succeeds and changes nothing, also after two restarts, and that the records go.
- `tla/Replay.cfg` is the model of what is built: the reply stored with the commit, only for the calls that changed something.
