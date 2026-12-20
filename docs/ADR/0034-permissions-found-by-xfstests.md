# ADR 0034: Execute permission lets a file be read, and setting the owner clears the set-ID bits

Date: 2026-12-21

## Context

xfstests ran on the server for the first time (Linux 6.8 client, NFSv4.1, the group `quick`). Of the tests that apply, two failed because of what the server does:

- **generic/126**: a user who may execute a file but not read it could not run it. To run a program the client opens it for reading and reads it; the server refused both, going by the read bit alone ([ADR 0003](0003-m1-vfs.md)). A local file system lets the kernel read what a user may only execute; over NFS the server cannot tell a read for running from another read. The Linux NFS server and others therefore allow the read.
- **generic/193**: `chown root file` on a file that root already owned left the set-user-ID and set-group-ID bits. The server cleared them only when the owner or the group changed. Linux clears them on every `chown` of a file that is not a directory, also when nothing changes.

## Decision

- Whoever may execute a regular file may open it for reading and read it. Writing still needs the write bit. `ACCESS` reports the read permission as the mode bits give it, as before.
- A request that sets the owner or the group of a file that is not a directory clears the set-ID bits as a change of owner does, whatever the values.

## Consequences

- A file with mode `0711` can be read by everyone who can reach the server with any UID, not only run. That is so with every NFS server that programs can be run from; a file that must not be read must not be executable for those users either.
- `cp -p` and the like set the owner before the mode, so the bits they set stay.

## Not verified

The two tests were not run again on a client before this was written; unit tests of the VFS and of `OPEN` cover both changes. Clients other than Linux were not checked for what they send when a program is run.
