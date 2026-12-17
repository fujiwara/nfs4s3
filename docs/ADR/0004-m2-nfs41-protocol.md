# ADR 0004: Minimal NFSv4.1 (M2)

Date: 2026-12-16

## Context

Milestone M2 of the [design](../design.md) is a minimal NFSv4.1 server: RPC, XDR, COMPOUND, sessions, and the basic operations without locks. It is done when a Linux client mounts the file system and `ls`, `cp` and `git clone` work. This ADR records the decisions made in `internal/xdr`, `internal/rpc`, `internal/nfs4` and the command line.

## Decisions

### 1. XDR is written by hand

The design left open whether to generate the XDR code from the `.x` files of the RFCs or to write it by hand. It is written by hand:

- The server implements 31 of the operations, and decodes only their arguments and encodes only their results. A generator would have to be written first (no maintained one for Go covers unions and the NFSv4 definitions), and most of what it generates would not be used.
- The decoder (`xdr.Decoder`) keeps its first error, so an operation decodes all its arguments and checks once. Every variable-length item has an explicit limit, and array lengths are checked against the bytes that are left, so a forged length cannot cause a large allocation.
- An operation's arguments are decoded right before it runs, not for the whole COMPOUND up front. An operation the server does not implement ends the COMPOUND with `NFS4ERR_NOTSUPP` anyway, so its arguments never need to be skipped.

The decoders are covered by fuzz targets for XDR, for the RPC header, and for whole COMPOUND requests against a server on an in-memory file system.

### 2. RPC

`internal/rpc` implements ONC RPC version 2 over TCP with record marking, for one program and version, with AUTH_NONE and AUTH_SYS. Other flavors are rejected with `AUTH_TOOWEAK`.

- One goroutine reads a connection; each call runs on its own goroutine, and replies are written under a lock. A connection has at most as many calls in progress as a session has slots; beyond that the server stops reading from it.
- A record larger than the largest request (maxwrite plus 64 KiB) closes the connection.
- A panic in a handler fails the call with `SYSTEM_ERR` and is logged.
- The package also has a minimal client, which the tests use.

### 3. COMPOUND and sessions

- Minor versions other than 1 get `NFS4ERR_MINOR_VERS_MISMATCH`.
- SEQUENCE must come first. EXCHANGE_ID, CREATE_SESSION, DESTROY_SESSION, BIND_CONN_TO_SESSION and DESTROY_CLIENTID may be sent without it, as the only operation.
- Reply cache: a slot keeps the encoded reply of its last request, and a retry with the same sequence ID gets it back without running anything. When the client did not set `sa_cachethis`, the slot keeps only the result of SEQUENCE and answers a retry with `NFS4ERR_RETRY_UNCACHED_REP`, so that a READ reply of 1 MiB is not held per slot.
- Sessions negotiate the smaller of what client and server offer: request and response size of maxread/maxwrite (1 MiB) plus 64 KiB, 64 operations, 64 slots. The backchannel is accepted and never used.
- Any connection may use any session (no state protection, `SP4_NONE` only), so BIND_CONN_TO_SESSION has nothing to record.
- Client IDs, session IDs and stateids contain the start time of the server. After a restart they are unknown, which clients see as `NFS4ERR_STALE_CLIENTID`, `NFS4ERR_BADSESSION` and `NFS4ERR_BAD_STATEID`.
- The server owner and scope are derived from the ID of the file system, so every instance that serves it presents the same server.

### 4. Open state is minimal until M3

The design implements the read and write operations in M2 and their state in M3. M2 keeps, in memory, one open state per open-owner and file, because a Linux client depends on getting the same stateid for the same owner and file and on its sequence ID.

- OPEN supports `CLAIM_NULL` and `CLAIM_FH`, and the create modes UNCHECKED, GUARDED, EXCLUSIVE4 and EXCLUSIVE4_1. `CLAIM_PREVIOUS` gets `NFS4ERR_NO_GRACE`: nothing survives a restart yet.
- READ, WRITE and SETATTR of the size check that a stateid is valid, belongs to the client and the file, and allows writing. The special stateids are accepted. Share reservations are recorded and not enforced.
- An exclusive create does not store its verifier in the file. Within a session a retry is answered from the reply cache; for a retry on a new session the server remembers the verifier of recent exclusive creates in memory. (Superseded by [ADR 0013](0013-long-running-test.md): the verifier is stored with the file.)
- No delegations. A client that says which delegation it wants is told `OPEN_DELEGATE_NONE_EXT`.
- Not yet: lease expiry (state of a client that vanishes stays until the server restarts), TEST_STATEID, FREE_STATEID, and keeping a file that is removed while open.

### 5. Attributes

GETATTR returns the mandatory attributes and the recommended ones the design lists, plus the ones a client needs to describe the file system (`cansettime`, `case_*`, `chown_restricted`, `homogeneous`, `no_trunc`, `maxlink`, `rawdev`, `files_*`, `space_*`, `time_delta`). Attributes the server does not support are left out of the reply, as the protocol asks.

`owner` and `owner_group` are numeric strings in both directions; anything else is `NFS4ERR_BADOWNER`. Settable are `size`, `mode`, `owner`, `owner_group`, `time_access_set` and `time_modify_set`.

### 6. READDIR never splits entries that share a cookie

The cookie of an entry is the hash of its name (ADR 0003). When the reply is full, it is cut back to the last point where the cookie changes, so that resuming after the last cookie skips nothing.

### 7. The VFS reports how directories changed

The operations that change a directory now return the change attribute of the directory before and after, read under its lock. The server returns them as an atomic `change_info4`, which lets a client keep its cache of the directory across its own changes. Without it, every create would make a Linux client drop the cached directory.

### 8. Identity of the file system

`init` stores a random 64-bit ID and the 256-bit key of the file handles in the metadata store. The design names an object `<fs-id>/fsconfig` for this, and allows the metadata store as an alternative. The metadata store needs no extra object and no extra failure mode at start, and the key is covered by the same fencing as everything else. The numeric ID is what clients see as `fsid`, and it authenticates the handles together with the key.

PUTFH verifies the MAC of a handle and does not look the inode up; a handle of a removed file fails with `NFS4ERR_STALE` in the operation that uses it. Inode numbers are never reused, so a handle cannot come to name another file.

### 9. Command line

`nfs4s3 init` creates the file system, `nfs4s3 serve` serves it. Global flags name the bucket, the file system ID, the endpoint and a local directory for the SQLite working copy (a subdirectory `meta` of it, because the metadata store empties its directory at start).

`serve` stops when the metadata store finds that another server has taken over the file system. The SQLite store got a callback for this, so that a server without requests stops as well. On a signal, `serve` stops accepting, flushes the buffered writes and closes the metadata store.

### 10. Tests

- `internal/nfs4` has a small NFSv4.1 client in its tests, which talks to the server over TCP: sessions, the reply cache, every operation and its errors.
- `scripts/linux-client-test.sh` boots an Ubuntu cloud image in QEMU, mounts the server with `vers=4.1` through QEMU's user-mode network, and runs file operations, `tar` and `git clone` on the mount. It needs KVM and no root. It is not part of `go test` or CI. It passes with Ubuntu 24.04 (kernel 6.8), which negotiates `rsize` and `wsize` of 1 MiB; that is the completion condition of M2.
