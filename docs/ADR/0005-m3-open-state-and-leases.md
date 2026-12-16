# ADR 0005: Open state, share reservations and leases (M3)

Date: 2026-12-16

## Context

Milestone M3 of the [design](../design.md) is state management: open stateids and share reservations, CLOSE, leases and their expiry, and files that are removed while open. It is done when the session and open tests of pynfs pass. This ADR records the decisions made in `internal/nfs4` and `internal/vfs`, and how pynfs is run.

## Decisions

### 1. pynfs runs in a container, with a list of expected failures

`scripts/pynfs-test.sh` (`make test-pynfs`) builds pynfs at a pinned revision in a container, starts the server on S3 (versitygw) as the Linux client test does, and runs the NFSv4.1 tests of the flag `all`. `scripts/pynfs/expected-failures.txt` lists the tests that are expected to fail, each group with its reason. The run fails when another test fails, and also when a listed test passes, so the list cannot go stale.

With this change 170 of the 184 tests pass. The 14 others are the three that need byte-range locks (M4) and the eleven that need a delegation, which the server never grants. The tests pynfs leaves out of `all` (pNFS, reboot, extended attributes, and others) are not run; the reboot tests belong to M4.

The start-up of the S3 server and of nfs4s3 moved from the Linux client test into `scripts/lib-test-server.sh`, which both scripts use.

### 2. Share reservations are enforced, for I/O without an open as well

An OPEN fails with `NFS4ERR_SHARE_DENIED` when its access is denied by another open of the file or its deny covers the access of one. "Another open" is any other open-owner, of the same client too. The table has an index of the opens by file for this.

READ, WRITE and SETATTR of the size are checked against the deny bits of the other opens as well, whatever stateid they use, and fail with `NFS4ERR_LOCKED`. Without that, the special stateids would be a way around a reservation.

An OPEN that truncates an existing file (`UNCHECKED` with size 0) now truncates only after the share check has passed.

OPEN_DOWNGRADE accepts only access and deny values that the owner has opened the file with before, as RFC 8881 section 18.18.3 asks; the open state records which values were seen.

### 3. Leases

A client's lease is renewed by every SEQUENCE and by CREATE_SESSION. A background task (ten times per lease period, at most every five seconds) discards the clients whose lease has run out, with their sessions and opens. This covers client IDs that were never confirmed, too. A client with a request in progress is never expired, so a request that takes longer than the lease does not lose its own state.

Expiry is immediate. A "courteous" server, which keeps the state of a silent client until someone else wants it, would be friendlier to clients behind a network partition, and can be added later without a change to the protocol.

Client records are still kept in memory only. The design stores them under `L/<clientid>`; that comes with the grace period and reclaim in M4, the only things that use it.

### 4. The cases of EXCHANGE_ID and CREATE_SESSION compare the principal

The principal of a request is its RPC flavor, UID and GID. A client record keeps the principal that created it:

- EXCHANGE_ID for an owner that another principal has confirmed fails with `NFS4ERR_CLID_INUSE` while that client has sessions or opens and a valid lease; otherwise the old record is replaced.
- An update (`EXCHGID4_FLAG_UPD_CONFIRMED_REC_A`) by another principal fails with `NFS4ERR_PERM`.
- CREATE_SESSION confirms a client ID only for the principal that asked for it.

With AUTH_SYS a principal proves nothing, so this guards against mistakes (two machines configured with the same owner string), not against attacks.

### 5. A client must send RECLAIM_COMPLETE before it opens files

RFC 8881 section 18.51.3 requires it, and pynfs checks it: until a client has sent RECLAIM_COMPLETE for the whole server, an OPEN that is not a reclaim fails with `NFS4ERR_GRACE`. A second RECLAIM_COMPLETE fails with `NFS4ERR_COMPLETE_ALREADY`. The form for one file system (`rca_one_fs`) is accepted and changes nothing. This is per client and is not the grace period of the server, which comes with M4.

### 6. The session's size limits are enforced

- A request larger than `ca_maxrequestsize` fails in SEQUENCE with `NFS4ERR_REQ_TOO_BIG`.
- A reply larger than `ca_maxresponsesize` fails with `NFS4ERR_REP_TOO_BIG`, and one that the client asked to cache and that is larger than `ca_maxresponsesize_cached` with `NFS4ERR_REP_TOO_BIG_TO_CACHE`. This also bounds the reply cache: one reply of at most the negotiated size per slot.
- CREATE_SESSION rejects channels whose sizes cannot hold a SEQUENCE (under 128 bytes, either channel) with `NFS4ERR_TOOSMALL`, and unknown flags with `NFS4ERR_INVAL`. It no longer rejects callback security parameters for RPCSEC_GSS: they are parsed and ignored, as the server makes no callbacks.

The reply size is checked after each operation ran, not predicted before. An operation whose result is too large has then already taken effect. The results that can be large (READ, READDIR, GETATTR) change nothing, and clients size their sessions from the limits the server announces, so the simple check is enough.

### 7. The current stateid follows the current filehandle

The current stateid is cleared when the current filehandle changes (PUTFH, PUTROOTFH, LOOKUP, and so on) and saved and restored with it by SAVEFH and RESTOREFH, as RFC 8881 section 16.2.3.1.2 describes. Before, it survived a change of the filehandle.

### 8. TEST_STATEID, FREE_STATEID, VERIFY and NVERIFY

TEST_STATEID reports on each stateid for the client that asks. FREE_STATEID never frees anything yet: the stateid of an open gets `NFS4ERR_LOCKS_HELD` (CLOSE is how it goes), anything else `NFS4ERR_BAD_STATEID`. It becomes useful with lock stateids in M4. VERIFY and NVERIFY encode the requested attributes of the file and compare the bytes with what the client sent.

### 9. Stateids are not table positions

The design suggests that the `other` field of a stateid holds a position in a table and a generation. It stays what M2 made it: the server's start-up epoch and a counter, looked up in a map. A map lookup under the table's lock is not what limits the server, and a stateid from before a restart is recognized by its epoch either way.

### 10. Files removed while open: holds in the VFS, a mark in the metadata

The VFS counts, per inode and in memory, who has a file open: `Hold` and `Release`. The NFS server takes one hold per open state and gives it back on CLOSE, on lease expiry, and whenever a client record is discarded.

- When the last name of a held file is removed, by REMOVE or as the target of a RENAME, the inode stays with a link count of zero, and the same commit writes the mark `O<ino>`. The file can be read and written as before. It cannot be linked again (`LINK` fails with `NFS4ERR_NOENT`).
- The last `Release` deletes the inode, its extents and the mark in one commit.
- On start-up the VFS deletes every marked file that still has no links. The design does this after the grace period, so that a client can reclaim its open of such a file; as nothing can be reclaimed before M4, it happens at once for now.

`Hold` takes the inode's lock shared, and removal holds it exclusively, so a removal sees either no hold and deletes the file (and the OPEN that raced with it fails with `NFS4ERR_STALE`), or the hold.

Releases are done after the state table's lock is given up, because they can take a commit: the functions that remove state collect the inodes, and `unlockState` releases them. A release uses a context of its own, so a cancelled request does not leak a hold.

## Verification

- Go tests for share reservations, downgrade, lease expiry with a fake clock, removal of open files, stateid operations, RECLAIM_COMPLETE, principals, session limits and VERIFY; the race detector and the COMPOUND fuzzer run clean.
- `make test-pynfs`: 170 pass, 14 expected failures.
- `make test-linux-client` passes with the stricter session checks, with a new step that removes a file while it is open. Note that the Linux client renames such a file itself instead of removing it, so that step does not reach the server's handling.
