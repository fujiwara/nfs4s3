# ADR 0038: Extended attributes of NFSv4.2, in the metadata

Date: 2026-12-22

## Context

NFSv4.2 has extended attributes (RFC 8276): `GETXATTR`, `SETXATTR`, `LISTXATTRS`, `REMOVEXATTR`, the attribute `xattr_support`, and three bits of `ACCESS`. A client of Linux (5.9 and later) uses them for the attributes of users, `user.*`, when the server says it has them. This is the third stage of [#28](https://github.com/fujiwara/nfs4s3/issues/28).

They are not the named attributes of NFSv4 (`OPENATTR`), which the client of macOS wants ([#32](https://github.com/fujiwara/nfs4s3/issues/32)): those are files in a directory per file, of any size, with opens and locks.

## Decision

- **An attribute is a key of the metadata**, the inode and the name, and its value is the value of the key. The limits are those of Linux for a name (255 bytes) and a value (64 KiB), and an inode has at most 1024 attributes, which bounds what one inode puts into the metadata. (xfstests expects 1000 of a server; a first limit of 256, chosen so that every list fits the 64 KiB a client of Linux takes, failed generic/020.) As on a local file system, names that are together longer than 64 KiB can be set and not listed by that client.
- **The inode counts its attributes.** An inode that counts none is deleted without a look for them, so that removing files costs nothing more. The check verifies the count, and that no attribute is left without its inode.
- Attributes are deleted in the commit that deletes the inode: for a file that is removed while open, when it is closed.
- **Only regular files and directories** have them, as Linux has it for the attributes of users: for other kinds of files the mode does not say who may change the file. `NFS4ERR_PERM` otherwise.
- **Reading and listing take the right to read, setting and removing the right to write.** `ACCESS` answers the three bits the same way; the client of Linux asks before it sends an operation.
- A change of an attribute is a change of the inode like a change of the mode: the change attribute and the time of the last change move, the modification time does not.
- **`SETXATTR` and `REMOVEXATTR` are not carried out twice.** Their results are stored like those of `REMOVE` and `LINK` (ADR 0018), and all four operations may be in a request that is sent again after a restart: they need nothing of the client's state. Without that, a repeated `SETXATTR` that must create would fail with `NFS4ERR_EXIST`.
- **The cookie of `LISTXATTRS` is the number of names before**, in the order of the names. A list that changes between two requests can lose or repeat a name. With 1024 names at most there is little to gain from more.
- `xattr_support` is reported as true.

One store for these and for the named attributes of #32 is possible later: a named attribute of up to 64 KiB could be the same key. That is not decided here.

## Not modelled

Nothing here depends on an order between concurrent actors or across a crash that is not modelled already: a change is one commit under the lock of the inode, attributes go in the commit that deletes their inode, and the stored results are those of `tla/Replay.tla`.

## Consequences

- An attribute costs no request to S3 but the commit, and is in the metadata that every read of the replica restores.
- 1024 values of 64 KiB are 64 MiB of metadata for one inode at most.
- `COPY` and `CLONE` do not copy attributes; `cp --preserve=xattr` reads and sets them.
- The client of macOS gains nothing: it speaks 4.1.

## Measured

Locally, a Linux client (Ubuntu 24.04, kernel 6.8) in a virtual machine with a 4.2 mount:

- The client test sets, replaces, reads, lists and removes attributes of a file and of a directory, with a value of 64 KiB and with 201 names of 200 bytes, whose list comes in several replies, and checks that the client sent each of the four operations.
- xfstests, the tests that are in the groups `attr` and `quick`: 32 tests, 14 pass and 18 are not run (they need ACLs, the namespace `trusted`, a block device or other things NFS does not have). `fsck` found no problems afterwards.

No timings were taken.

## Not verified

- Clients other than Linux.
- What many large attributes do to the size of the metadata replica and to the time of a restore.
