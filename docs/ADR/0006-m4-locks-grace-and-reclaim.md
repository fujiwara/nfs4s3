# ADR 0006: Byte-range locks, grace period and reclaim (M4)

Date: 2026-12-17

## Context

Milestone M4 of the [design](../design.md) is locking: LOCK, LOCKT and LOCKU, the grace period with reclaim, and the stored client records. It is done when the lock tests of pynfs and pjdfstest pass, and locks can be reclaimed across a restart. This ADR records the decisions made in `internal/nfs4` and `internal/vfs`, and in the test scripts.

## Decisions

### 1. Locks are lists of ranges per lock-owner and file

A lock state belongs to one lock-owner (client and owner name) on one file, has its own stateid, and holds a sorted list of ranges that do not overlap. A range includes both ends, so "to the end of the file" is a range that ends at the largest offset, and no arithmetic can overflow.

- Locking or unlocking replaces whatever the owner held in the range, which gives the POSIX behaviour: splitting, merging of neighbours of the same kind, upgrade and downgrade. One function (`setRange`) does all of it and is tested as a table.
- Only locks of other lock-owners conflict. Another owner of the same client is another owner.
- `READW_LT` and `WRITEW_LT` are treated as the kinds that do not wait: the client gets `NFS4ERR_DENIED` and polls, as the design says.
- A lock needs the file open for what it protects (`NFS4ERR_OPENMODE` otherwise). Locks are advisory: READ and WRITE do not look at them. A lock stateid can be used for I/O and stands for the open it was created through.
- A LOCK that says "new lock-owner" for an owner that already has a lock state on the file uses that state. NFSv4.1 clients do this, and nothing is gained by refusing.
- CLOSE fails with `NFS4ERR_LOCKS_HELD` while a lock is held through the open. Lock states without locks go with the open; FREE_STATEID frees one earlier.
- The design has the list per inode; it is per owner, with an index of the lock states by file. Conflict checks walk the states of the file, which is as good for the numbers of locks a file sees.

### 2. A client record is the client's name, kept by the VFS

The design persists `L/<clientid>` with the owner ID. The record here is the owner ID alone, under the key `L` followed by a hash of it: the client ID of the previous instance means nothing after a restart, and a returning client is recognized by its owner ID. The VFS stores the records (`PutClientRecord`, `DeleteClientRecord`, `ClientRecords`), because it owns the metadata store; it does not interpret them.

A record exists exactly while its owner has a confirmed client, or may still reclaim:

- It is written when CREATE_SESSION confirms the client, before the reply is sent, so a client never holds state that a restart could not give back.
- It is deleted when the client's lease runs out, on DESTROY_CLIENTID, and at the end of a grace period for the clients that did not return.

Writes and deletes of one owner can race (a lease runs out while the same client registers again). All changes go through one function that decides under a lock, from the current state, whether the record should exist, so the last write is always the right one. It also skips writes that change nothing: a client that comes back after a restart costs no commit.

### 3. The grace period

When the server starts and finds client records, it is in its grace period for the lease time:

- Only reclaims are served: OPEN with `CLAIM_PREVIOUS` and LOCK with `reclaim`. Other OPENs and LOCKs, LOCKT, and READ, WRITE and SETATTR of the size with a special stateid get `NFS4ERR_GRACE`; the last three because an open that is not reclaimed yet could deny them.
- A reclaim by a client without a record, after the client's own RECLAIM_COMPLETE, or outside the grace period gets `NFS4ERR_NO_GRACE`.
- The period ends early when every recorded client has sent RECLAIM_COMPLETE.
- Each reclaim extends the period to at least a second from then, up to twice the lease time in total. A client that starts late or has much to reclaim is not cut off in the middle. The Linux server does the same, and pynfs tests it (REBT5).
- A reclaim is not compared with what the client held before: nothing but the names is stored, as the design decided. Reclaims are checked against each other like any open or lock, so of two that conflict the first wins.
- A reclaimed OPEN skips the permission check: it was allowed when the file was first opened.

At the end of the period the records of the clients that did not return are deleted, and then the files that were removed while open and were not reclaimed (`ReclaimOrphans`, which skips files that are held). Without records there is no grace period, and those files are deleted at once. This replaces the unconditional deletion at start-up of ADR 0005.

### 4. Lease time is a setting

`serve --lease-time` (default 90s) sets the lease time and with it the length of the grace period. Tests use short values.

### 5. Tests with real restarts

- `scripts/lib-test-server.sh` can kill the server with SIGKILL and start it again on the same port and directory, on request through a file in the work directory.
- pynfs: its reboot tests are run by default now, with a helper in the container that asks for the restart. The lease time is 15 seconds for the whole run, which also shortens the tests that wait for a lease.
- Linux client: the guest asks the HTTP server that serves its cloud-init seed. The default guest script holds an open file and an `fcntl` lock in a process, has the server killed and restarted, and lets the process go on writing. The Linux client checks locks of its own processes locally, so the test also requires the server's log to say that it reclaimed a lock.
- pjdfstest: `scripts/linux-client-pjdfstest.sh` builds it in the guest at a pinned revision and runs all of it on the mount. Expected failures are listed at the end of the script, and the script fails when the set of failing files differs.

### 6. chown by someone who is not the owner always fails

pjdfstest found that SETATTR of owner or group by a user who is neither root nor the file's owner succeeded when the values were those the file already had. It fails with `NFS4ERR_PERM` now, as POSIX has it.

## Verification

- Go tests: the range table, the lock operations between two clients, grace and reclaim across three restarts of the file system and the server with a fake clock, the extension of the grace period, client records; the race detector runs clean.
- pynfs (`make test-pynfs`): the `all` and `reboot` tests pass except for expected failures: the eleven tests that need a delegation, and three reboot tests with a thousand clients (REBT2c, REBT3c, REBT4c). Those create the clients one after the other without renewing their leases, which takes longer than the lease time; the server expires the first ones before the restart, as it should. The three pass with a lease time of 200 seconds; a server that keeps silent clients until someone conflicts with them ("courteous") would pass with any.
- Linux 6.8 client (`make test-linux-client`): passes, including the restart with a held lock; the server logs one reclaimed open and one reclaimed lock.
- pjdfstest (`make test-pjdfstest`): 8798 tests; all pass except one that cannot on NFS (`unlink/14.t`: the Linux client renames a file that is removed while open, so its link count stays 1).
