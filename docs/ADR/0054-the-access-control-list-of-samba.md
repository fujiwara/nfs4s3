# ADR 0054: A FUSE mount keeps the access control list of Samba

Date: 2026-12-26

## Context

Samba keeps the access control list that a client of Windows sets on a file in the extended attribute `security.NTACL` of the file (`vfs objects = acl_xattr`, which is what a share for Windows is usually given). A FUSE mount took the attributes of the `user` namespace only ([ADR 0043](0043-fuse.md)), and refused this one: on a share of a mount, setting the permissions of a file from Windows failed with `NT_STATUS_NOT_SUPPORTED` ([#78](https://github.com/fujiwara/nfs4s3/issues/78)). The test of Samba on a FUSE mount showed it.

The extended attributes of a file are those of NFSv4.2 ([ADR 0038](0038-extended-attributes.md)): whoever may write the file may set them, over NFS too. An access control list is not that kind of data. The kernel lets only a privileged process set an attribute of the `security` namespace, and Samba relies on it: a user who could write the attribute would write themselves into the list.

## Decision

**A file has system attributes beside its extended attributes, and a FUSE mount keeps `security.NTACL` as one.**

- A system attribute is stored as the extended attributes are: a key of the metadata under the inode, counted by the inode, within the same limits, deleted with the inode in the same commit, and a change of one changes the change time of the file. What sets it apart is its key: the name follows a byte of zero. No name of an extended attribute may contain that byte, so no request for an extended attribute, of NFS or of a mount, reaches a system attribute, and a list of the extended attributes leaves them out.
- The file system layer does not check who asks for a system attribute. The front end that offers one has had that checked. On a FUSE mount the kernel does it: it refuses a change of `security.NTACL` by a process without the privilege of an administrator, and asks for the right to read the file before it is read.
- NFS has no system attributes. A client of NFS does not see the list, cannot change it, and a copy that it makes does not have it.
- Of the names outside of the `user` namespace only this one is taken. The others of the `security` namespace mean something to the kernel: the capabilities of a program, the label of a security module. A mount that stored them would have the kernel act on what any server of the bucket wrote. They are refused as before, and so are `trusted` and the access control lists of POSIX.
- The server gives the list no meaning. It decides nothing by it: Samba does, for its clients. A program on the mount and a client of NFS are checked by the mode of the file as before.

## Considered

- **Storing it as the attribute `security.NTACL` of the `user` kind**, the name as it is. Then a client of NFS that may write the file sets `user.security.NTACL`, and the next client of Windows gets the permissions that it wrote.
- **Telling Samba to keep the list elsewhere** (`acl_xattr:security_acl_name = user.NTACL`). The share works without a change of the server, and every user who may write a file may then change its list on the mount itself. It stays possible for whoever wants that.
- **Taking the whole `security` namespace.** See above: capabilities and labels are obeyed by the kernel.
- **A key of its own kind in the metadata.** Deleting an inode, counting its attributes, the limits and the check of the file system would each need the second kind. With the name behind a byte of zero they are the code that is there.

## Not modelled

Nothing depends on an order here. A system attribute is set, removed and deleted as an extended attribute is, in one commit each.

## Measured

- A test sets, reads, lists and removes a system attribute, and looks for it as an extended attribute: under its name, under its stored name, in the list, as the owner and as a caller that is not checked. It is not there. An extended attribute of the same name is another one. The check of the file system finds nothing, and nothing is left when the file is removed.
- A test of NFS sets the system attribute behind the server and sends `LISTXATTRS`, `GETXATTR`, `SETXATTR` and `REMOVEXATTR` with its name and with its stored name.
- A test on a FUSE mount sets it as the kernel does (the test is not privileged, and the kernel refuses it the system call, which the test checks too), reads and lists it through the mount, and sends six other names outside of the `user` namespace, which are refused.
- Each of these tests failed when what it checks was taken away: the list of extended attributes with the system attributes in it, a name with a byte of zero accepted, every name of `security` taken, the system attributes missing in the list of the mount.
- `make test-fuse-samba`, with Samba 4.19 and `acl_xattr`: `smbcacls --add` of an entry that the mode of a file cannot say (a denial for everyone) succeeds, the entry is in the list afterwards and still when Samba was started again, and the file has `security.NTACL`. Before, it failed with `NT_STATUS_NOT_SUPPORTED`. On the mount, root sets and reads the attribute, another name of the namespace is refused, and so is another user.

## Not verified

- A client of Windows. The test uses the tools of Samba (`smbclient`, `smbcacls`).
- That Samba enforces the list that it reads back. The test checks that it is stored and returned.
- Lists that are longer than a value may be (64 KiB).
