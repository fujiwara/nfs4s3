# ADR 0039: Named attributes, as inodes

Date: 2026-12-22

## Context

The client of macOS sets extended attributes on nearly every file it creates. Its NFS client keeps them on the server only as the named attributes of NFSv4 (`OPENATTR`), and only when the mount has the option `namedattr` and the server lists the attribute `named_attr` and does not fail `OPENATTR` on the root. Otherwise it keeps them in a file `._name` next to each file, which git and everything that reads whole directories trips over ([#32](https://github.com/fujiwara/nfs4s3/issues/32)). FreeBSD 15 has named attributes as well (`runat`, `O_NAMEDATTR`). The client of Linux has none.

A named attribute is not a value: `OPENATTR` gives a directory, and an attribute is a file in it that the client opens, reads and writes at offsets, truncates and locks. macOS keeps resource forks there, which have any size.

[ADR 0038](0038-extended-attributes.md) left open whether these could share the store of the extended attributes of NFSv4.2, a key of the metadata with a value of up to 64 KiB.

## Decision

- **A named attribute is an inode**: a regular file whose data is in extents, inline when it is small. The directory of the attributes of an inode is an inode too. Both have a role that says so, and `GETATTR` reports the types `NF4ATTRDIR` and `NF4NAMEDATTR` from it. Everything that works on a file works on an attribute without knowing: opens, share reservations, locks, reads, writes, `SETATTR`, the buffer of writes, the garbage collection.
- **Not the store of ADR 0038.** A value in the metadata is replaced as a whole and ends at 64 KiB; an attribute here is written in pieces and has no such end, and a file handle and the state of an open need an inode to name. So there are two stores, and what one client sets as a named attribute another does not see as an extended attribute of 4.2. One store with two ways in would have put the extended attributes of Linux into inodes as well, an inode and a directory entry for each instead of a key.
- **The inode names its directory, the directory and the attributes name the inode.** No directory entry leads to the directory, so no listing shows it. `LOOKUPP` from the directory gives the inode.
- **The inode decides the access.** Whoever may read it may look up, list and read its attributes; whoever may write it, and its owner, may create, write and remove them, as with the data of a file (ADR 0003). The mode and the owner of an attribute are stored and reported as they were at its creation, and decide nothing. So a file that is given away or whose mode changes takes its attributes with it, without a change of each of them. ZFS decides the same way.
- **A directory of attributes holds attributes only.** A create of anything but a regular file fails with `NFS4ERR_PERM`; a link to an attribute or into the directory and a rename across its border fail with `NFS4ERR_XDEV`. A rename within the directory works. `OPENATTR` on an attribute or on a directory of attributes fails with `NFS4ERR_INVAL`, and they have no extended attributes of 4.2.
- **At most 1024 attributes for an inode**, as for extended attributes. It bounds the commit that deletes the inode.
- **The attributes are deleted in the commit that deletes their inode**: the directory, the entries, the inodes and their extents. For a file that is removed while open that is the commit of its last close, or of the reclaim after a restart.
- **That commit holds the locks of the directory and of every attribute.** A write to an attribute commits under the lock of the attribute; without that lock the deletion could pass between its read of the inode and its commit, and the write would put back an inode and extents that belong to nothing. The attributes are only known after a look at the inode, so whoever deletes looks, locks, looks again and starts over when the two differ, as a removal does for the inode a name leads to.
- **An attribute does not outlive its name or its file while it is open.** A file that is removed while open stays until its last close (ADR 0005). For an attribute that would need a mark that the deletion of the file finds; instead it is deleted at once and the open gets `NFS4ERR_STALE`.
- **The directory is made by the first `OPENATTR` with `createdir`**, which takes the right to change the attributes, and stays when the last attribute is removed.
- **`named_attr` is true for everything that can have attributes, whether it has any.** A first version said true for an inode with a directory. The client of macOS keeps the attributes of a file for up to a minute, answers "no such attribute" by itself while they say `named_attr` is false, and does not drop them when it sets an attribute: on the runner, an attribute of a new directory could be set and not read back. (For a file that was just written it went unnoticed, because the client drops the attributes of a file after a write.) With true the client sends `OPENATTR`, which answers `NFS4ERR_NOENT` for a file without attributes: one request for each question about such a file.
- `OPENATTR` may be in a request that is sent again after a restart (ADR 0018): it needs nothing of the state of the client, and making the directory twice makes it once.
- The check knows the two roles: a directory of attributes belongs to exactly the inode that names it, has no name and holds attributes only, and an attribute has one name and belongs to the inode of its directory.

## Not modelled

A deletion is one commit under the locks of everything it deletes, and the creation of the directory is one commit under the lock of the inode. Nothing here is done in several steps across which a crash or another actor could come; the order that matters, that the deletion waits for a write to an attribute, is a lock and has a test.

## Consequences

- A Mac that mounts with `namedattr` writes no `._name` files. A file with attributes costs two more inodes, and one more for each further attribute, instead of a `._name` file and its lock.
- Removing a file costs one more read of its inode before the locks are taken, twice: to find its attributes.
- A file with many attributes takes many locks when it is deleted, and its deletion is a large commit.
- An inode that never has attributes pays nine more bytes, and a request from a client that asks for its attributes.

## Measured

Locally, the client of FreeBSD 15.2 in a virtual machine, with `runat`:

- It copies a file of 72 kB and one of 80 MiB into the attributes of a file, lists, compares and removes them, moves the file and reads the attributes under the new name and after a new mount, and does the same for a directory. `fsck` found no problems afterwards, as the server left it and after a garbage collection.
- The run took 5 minutes with everything else the client test does; the bucket had 186 MB and the server 376 MB of memory at most.

The test of the operations sends what the source of the client of macOS shows that it sends (`apple-oss-distributions/NFS`): the check at the mount, `OPENATTR` with `OPEN`, `WRITE`, `LOOKUP`, `READ`, `READDIR` and `REMOVE`. The client test of macOS mounts with `namedattr` and sets, lists, reads, replaces and removes attributes with `xattr`, one of them of 200 kB; it runs in the `long test` workflow.

By hand, a Mac in use mounted with `namedattr` ran `scripts/macos-client-check.sh` against a server on another machine, with no error and no `._name` file. That Mac sets attributes on the files it creates: of 75,696 requests, 1,543 created or opened an attribute for writing, far more than the script sets itself, 746 looked one up, and 1,563 asked for the attributes of a file that had none and got `NFS4ERR_NOENT`, which is what saying `named_attr` of every file costs: 2% of the requests. The server logged no warning.

No timings were taken.

## Not verified

- A Mac in daily use beyond the check script: the Finder, and applications that keep much in attributes.
- Whether a file costs more or fewer requests with `namedattr` than with `._name` files.
- Clients other than those of macOS and FreeBSD. Solaris was not tried.
- Locks and share reservations on attributes, beyond that they are files.
- What many attributes do to the time of a removal.
