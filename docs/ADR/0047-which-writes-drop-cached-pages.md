# ADR 0047: Which writes on a FUSE mount drop cached pages

Date: 2026-12-25

Corrects the second half of the decision of [ADR 0046](0046-asynchronous-direct-io.md).

## Context

Since ADR 0046 the front end tells the kernel to drop its pages of a range before it answers a write that went past the page cache, and it took every write that the kernel does not mark as coming from the page cache for one.

There is another write without that mark. The kernel does not gather the writes to a file with a set-ID bit by someone who may not keep the bit: it sends each at once, so that the server clears the bit with the write. Such a write comes from the pages of the cache, and a page that it fills in part stays locked until the write is answered. Told to drop that page, the kernel waits for its lock, in the request of the server that would answer the write: the write is never answered, the server cannot be stopped, and neither can the program that wrote.

pjdfstest does this (`chmod/12.t`: a user who is not the owner writes one byte to a file with the set-user-ID bit) and hung, in the run of the long tests of 2026-12-24 and again locally. It had not run on a FUSE mount between ADR 0046 and that run. xfstests, which did run, has no such write. ADR 0046 names the possibility under "Not verified".

## Decision

The kernel is told to drop its pages only for a write to a file that is open for direct I/O. Every write says how its file was opened.

## Considered

- **Dropping the pages after the answer**, for the writes that are not direct ones. They come from the page cache, which has what was written: there is nothing to drop.
- **Telling the kernel from another request than the one of the write**, and answering the write when it has been told. For a write that holds its page locked that waits the same way.

## Not modelled

The lock is the kernel's. Nothing of the order of commits changes.

## Consequences

- A write to a file with a set-ID bit is answered as before ADR 0046.
- A direct write costs a notification, as before.

## Measured

- pjdfstest on a FUSE mount: passes; without the change it stops at `chmod/12.t`, with the server in `invalidate_inode_pages2_range` under `fuse_reverse_inval_inode`.
- A test writes a part of a page to a file with the set-user-ID bit, as a user who is not root. Without the change the write is not answered, and the test aborts the connection to end it.
- xfstests on a FUSE mount, generic/451 and the group `aio`: as with ADR 0046.

## Not verified

- A direct write that the kernel finishes through the page cache because the server wrote less than it was asked to, on a file with a set-ID bit, would be such a write with the file open for direct I/O. The server does not write less than it is asked to.
- Other kernels than Linux 6.8.
