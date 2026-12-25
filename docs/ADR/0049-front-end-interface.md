# ADR 0049: The front end is an interface

Date: 2026-12-25

## Context

The file system layer knows nothing of NFS: it is a POSIX file system with calls on inodes, and both front ends, NFS and the FUSE mount ([ADR 0043](0043-fuse.md)), are translations to those calls. The FUSE one is a thousand lines.

Since [ADR 0048](0048-packages-for-other-stores.md) a command of its own can bring the stores. It could not bring a front end: the server started NFS or mounted through FUSE, by a flag, and whoever wanted another protocol on the file system (9P, SMB, SFTP, an HTTP API) had to do without the server: its metrics, its admin endpoint, its start and its stop.

The two front ends were also in the server in two ways. The NFS server was made in every server, a mount included, because the metrics of its state were read with those of the file system.

## Decision

- **A server has a front end, and the front end is an interface with one call**: serve this file system until the context ends. NFS and the FUSE mount are its two implementations in the server, chosen by the flags as before. The options of the server can name another.
- **The front end returns when it is done**: when the context ended and the requests in progress are answered or given up; or before that, without an error, when there is nobody left to serve, as when a mount was unmounted. Then the server stops. With an error, the server stops and reports it.
- **It is given what the function that opens the stores is given**: the logger, a meter for metrics of its own, and what to call when a call of the file system says that another server has taken the file system over.
- **The server does not close the file system before the front end has returned**, and the front end does not close it.
- **The metrics of the state of NFS belong to the NFS front end.** A server that mounts through FUSE, or has another front end, no longer has `nfs4s3.nfs.clients`, `sessions`, `opens`, `locks` and `grace`; it had them, always 0.
- **One front end per server**, as before. Two would need something that both ask about locks and open files, which the file system does not have: each front end keeps those itself, or leaves them to the kernel.

What a front end has to keep itself, because the file system does not: which files are open, locks, what a path names (the file system looks a name up in a directory), who calls and whether that was checked already, and what to do with a write when the buffer of the file system is full.

Considered and not done:

- **A registry of front ends by name, and a flag that chooses.** The command has two, and a command of its own sets a field.
- **Moving NFS and FUSE out of the server package**, so that a command with another front end is built without them. They are small beside what such a command links anyway, and the flags of the server are theirs.

## Not verified

- No front end other than NFS and FUSE has been on the file system. The tests use one that writes a file and waits.
- Nothing about a front end with a protocol of paths, or without the notion of an open file, was tried.

## Consequences

- A command of its own can serve the file system by another protocol and keep everything else of the server.
- The NFS server is no longer made in a server that mounts through FUSE.
- The metrics named above are gone from a server without NFS. A dashboard that showed them for a FUSE mount shows nothing where it showed 0.
