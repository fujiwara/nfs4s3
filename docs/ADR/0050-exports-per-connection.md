# ADR 0050: What a connection gets of the file system

Date: 2026-12-25

## Context

The NFS server gave every connection the whole file system, and took the UID and GID that the client sent with `AUTH_SYS`; the only mapping was that of the user 0. Whoever reached the port was any user, everywhere.

To give a part of a file system to clients that are not trusted to say who they are, as an access point of Amazon EFS does, three things are needed: a directory that is the root for them, credentials that every request of theirs acts as, and no writing. The first plan (issue 29) had them as options of the command, with a process in front that terminates TLS, finds out who the peer is, and passes the limits along at the start of a connection.

Since [ADR 0049](0049-front-end-interface.md) a command of its own can bring the front end, so that process can be the server itself: a listener with TLS, and the limits decided from the certificate of the peer. What has to be in this repository is then only what cannot be done outside the NFS server: the credentials are taken from the RPC call there, the file handles are turned into inodes there, and the state of clients is kept there.

One process has a file system, so limits per process would mean one set of limits per file system. They are per connection.

## Decision

**The NFS server asks its caller, once for every connection and before the first request, what the connection gets**: a root directory, credentials, read-only, or nothing, which closes the connection. The answer holds as long as the connection. The caller is given the connection as the listener returned it, so with a listener of TLS it sees the certificate of the peer. Without a caller that answers, every connection gets the whole file system, as before. The caller has ten seconds to read from and write to the connection, for a handshake; then, and when the server stops, the connection is closed under it, so a peer that connects and says nothing keeps nothing. The NFS front end of the server is exported with these two openings: the listener and the answer.

**The command has flags for one answer that every connection gets**: `--export-root`, `--export-uid` with `--export-gid`, and `--read-only`. That is a server that shows one directory, as one user, or without writing, to whoever reaches it: who reaches it is still for the network to limit, and there is no TLS. Telling clients apart is the policy of whoever runs a command of their own.

- The path of the root is looked up when the server starts, without following symbolic links; a server whose root is missing does not start. The directory that had the path then is the root, wherever it is moved later.
- What is wrong with the flags without looking at the file system is said before the stores are opened, so that such a server takes the file system from nobody.
- The flags are refused with a FUSE mount, where the kernel says who asks, and with a front end that decides for each connection.
- With these flags no connection sees more than the root, so nobody is there to move a directory out of it.

### The root

- **The file handles of a root are bound to it.** The MAC of a handle covers the inode of the root as well. A handle that was given under one root is `NFS4ERR_BADHANDLE` under another and for the file system as a whole, and the other way around, also for a file that is below both. So the only handles a client can use are the ones it was given under its own root: by a lookup from that root, or by a listing.
- **The handles under the root of the file system are what they were**, so the clients of a server that is given exports keep theirs. Under one root the handles are the same for every connection and after a restart: a client that connects again, or reclaims, uses the ones it has.
- **Nothing is above the root.** `PUTROOTFH` is the root of the export. The parent of that root is not there, and neither is the parent of a directory that is not below the root: before the parent of a directory is given, its ancestors are followed up to the root, with the renames that move directories held off. That costs a read for every level, in `LOOKUPP` only.
- A rename or a link needs the handles of both directories, so neither leads out of the root.

### The credentials

- Every request acts as the credentials of the export, whatever the client sends. The mapping of the user 0 applies to them as to any others.
- The attributes of a file name the owner that is stored, not the credentials. The server answers what may be done (`ACCESS`, and each operation) by the credentials, so a client whose own UID is another still works.

### Read-only

- **Credentials can be read-only, and the file system refuses every change by them** (`NFS4ERR_ROFS`), whatever the modes allow and also for root; `ACCESS` grants no writing. This is in the file system layer and not a list of NFS operations, because an operation that is missing from such a list would be a way to write. Another front end has it by setting the same mark.
- An `OPEN` that creates, or asks to write, is refused with the same status before anything is looked at.

### The state of clients

- **A client is its owner ID under what its connection was given**: the root, the credentials and read-only together. Two clients that give the same name under two of these are two clients: neither is "the other one, restarted", whose state is discarded. The record of a client, by which it reclaims after a restart, is kept under the same name.
- **Not under the root alone.** That was the first form, and the client of Linux showed why it is wrong: one host that mounts a root twice, once read-only, gives one name for both, was told by the server that it is one client, and then used one of its two connections for both mounts. It wrote through the mount that was given read-only. A client that is given another client ID keeps the connections apart.
- The clients of the whole file system, as whoever they say they are, keep the names they gave, so their records stay valid. A name of theirs that looks like the name kept for a client of an export is kept apart from it.
- **A session, and a client ID, is used only by the connections that were given the same.** For others it does not exist (`NFS4ERR_BADSESSION`, `NFS4ERR_STALE_CLIENTID`).

### What it does not keep them from

- **A directory that is moved out of the root stays within reach.** Only someone who sees more of the file system can move it: an export above, or a connection with no limits. The clients that hold its handle then still read and write it and what is below it; they get no further up. Closing this would mean following the ancestors of the directory of every request, a read for every level each time. The NFS server of Linux has the same choice (`subtree_check`) and leaves it off by default.
- **A file below the root that has another name outside it is the same file.** Links across directories are not refused.
- **Two exports with the same root share file handles**, whatever their credentials: a handle is bound to the root, and names an inode that both may reach.
- **A client that may only read can still keep others from a file**: by an `OPEN` that denies writing or reading to others, and by a read lock. Both are what a reader may do on any file system; here the reader may be a tenant with a read-only export of a directory that others write.
- **To its clients, a server whose answer changes is a new server.** With another root their handles are of no use, and with another root, user or read-only they are other clients, who do not get back what they had open. That is so for a server that is started again with other flags.
- The limits are those of the connection. Nothing in a request says who sent it, beyond what the caller found out about the connection.

Considered and not done:

- **Only limits for the process, as flags.** One process has a file system: the tenants of one file system would have had one set of limits. The flags are there as the simple case of the answer per connection.
- **Passing the limits at the start of a connection from a process in front** (PROXY protocol with its extension fields). Not needed when the front is in the process; a command that wants such a front reads that header in its listener.
- **Handles that are only valid for one connection**, from a table in memory. A client keeps handles across connections and across a restart of the server.
- **Refusing links across directories**, to make "everything of a tenant is below its root" true for files. It would be a change for everyone, for a case that needs someone outside the root to make the link.
- **A list of the NFS operations that write**, for read-only: see above.

## Checked

- For each of these, a test fails when the code that does it is taken out: the root in the MAC of a handle; the codec of the export in `PUTFH` and `GETFH`; the root of `PUTROOTFH`; the look at the ancestors; the credentials; read-only at each of the calls of the file system that change something, in `ACCESS`, in `OPEN` and in the status; the name of a client under its export, with each of the root, the user, the group, the other groups and read-only, also for a reclaim after a restart, and the name that looks like another; the export of a client in `SEQUENCE`, `CREATE_SESSION`, `DESTROY_SESSION`, `BIND_CONN_TO_SESSION` and `DESTROY_CLIENTID`; and that a connection that gets nothing is closed.
- A test serves NFS behind TLS with the front end of the server, and decides by the certificate of the peer what it gets.
- `make test-linux-client` (Ubuntu 24.04, NFSv4.1) mounts a server with `--export-root`, `--export-uid` and `--export-gid`, and one with `--export-root` and `--read-only`: the root is the directory and nothing beside it is there, `..` of a directory in the root is the root, what root does on the client is owned by the user of the export, and every change through the read-only one fails with `EROFS` on a mount that is not read-only.
- `make test-linux-export` mounts exports per connection behind TLS: a server that terminates TLS and decides by the certificate, and `stunnel` on the client.
  - Two tenants mounted at a time from one host each see their directory as the root and nothing of the other, and are their user. The client keeps them apart, as two servers: the client IDs it is given differ.
  - The root of a tenant mounted twice at a time, by two certificates of which one is read-only, in both orders: the one writes and the other is refused. This failed while a client was its owner ID under its root alone.
  - A certificate without an export does not mount. The client connects again at once, thousands of times in the seconds before the mount gives up; each costs the server a TLS handshake.
  - A process that is in a directory when someone moves it out of the root stays in it and writes there; `..` twice from it is the root of its own tenant, by the names the client remembers.
  - After a new mount, a handle of a directory in the root opens it (`open_by_handle_at`: the client asks for the parents up to the root), and a handle of one tenant is stale for another and for the whole file system. A handle of a directory that has left the root is stale to the client, with or without the check of the server.

## Not verified

- **Only the client of Linux has mounted exports**, on Ubuntu 24.04 with NFSv4.1.
- **That the server gives no parent to a directory that left the root does not show on a client of Linux**: without that check the client fails in the same way (below). Only the tests that speak NFS themselves fail without it.
- **No model.** The look at the ancestors is one step under the lock that renames of directories take, and the records of clients are the ones of before under another name; nothing here depends on an order across a crash or between two actors that the models of the records and of the replay do not have already. That is an argument, not a check.
- The cost of the look at the ancestors in a deep tree was not measured.
- Nothing was tried with many exports: each connection keeps a small record, and nothing is kept per root.

## Consequences

- A command of its own can serve parts of one file system to clients that it tells apart by their certificate, each with a root, credentials and read-only, over TLS.
- The command of this repository serves as before unless it is given the flags.
- Issue 29 is done in this form.
