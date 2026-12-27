# Security Policy

## Reporting a vulnerability

Report a vulnerability privately through [GitHub's private vulnerability reporting](https://github.com/fujiwara/nfs4s3/security/advisories/new). Do not open a public issue for it.

Include the version or commit, how the server was started (flags, front end, S3 implementation), and the steps that show the problem.

This is a project of one maintainer, with no guaranteed time of response. A report is acknowledged as soon as it is read, and a fix is released with an advisory that credits the reporter, unless they ask not to be named.

## Supported versions

`nfs4s3` is at v0. Only the latest release and `main` get fixes; there are no backports.

## What the server trusts

`nfs4s3` has no authentication of its own. The following are how it is designed, and not vulnerabilities:

- **NFS clients are trusted.** Users are identified by the numeric UID and GID that the client sends (AUTH_SYS). Anyone who reaches the port can act as any user. There is no Kerberos and no RPC over TLS. Restrict who can reach the port, or put the server behind TLS with a command of your own (see the [README](README.md#nfs-behind-tls-and-a-part-of-the-file-system-for-each-client)).
- **The export flags limit what a client can do, not who is one.** `--export-root`, `--export-uid`, `--export-gid` and `--read-only` give every connection the same.
- **The admin endpoint has no authentication and no TLS.** It is off unless `--admin-listen` is given. Anyone who reaches it can make and delete snapshots, change quotas, start the garbage collection and tell a standby to take over; with `--admin-pprof`, read profiles of the process. Bind it to a loopback address.
- **Whoever can write to the bucket owns the file system.** The server does not encrypt or sign what it stores; encryption at rest and access to the bucket are those of the S3 server. Someone who changes the objects some other way than through the server can do anything to the file system already, so a server that then fails, crashes or serves a damaged file system is not a vulnerability. One that runs code of theirs, or reads or writes files of its host outside `--dir`, is.
- **The local directory (`--dir`) holds a copy of the metadata and cached data in the clear.**

## What is a vulnerability

Among others:

- A client that reads or changes what the permissions of its UID and GID, or of its export (root directory, credentials, read-only), do not allow.
- A request from a client that crashes the server, makes it use memory without bound, or makes it corrupt the file system.
- An object in the bucket that makes the server run code, or reach files of its host outside `--dir`.
- A quota that a user can exceed without limit.
- Credentials of S3 in logs, metrics or the admin endpoint.

Other limits that are known are in [docs/known-issues.md](docs/known-issues.md).
