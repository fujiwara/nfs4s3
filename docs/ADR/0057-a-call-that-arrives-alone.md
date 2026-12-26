# ADR 0057: A call that arrives alone is answered by the reader of its connection

Date: 2026-12-26

## Context

A read of 4 KiB that the server has in its cache took 0.29 ms over NFS on EC2, one at a time; the NFS server of Linux took 0.18 ms, and the same read through a FUSE mount 0.16 ms ([#64](https://github.com/fujiwara/nfs4s3/issues/64)).

A profile of such reads, one client and one at a time:

- A goroutine reads the calls of a connection and starts another goroutine for each, so that a call that waits for S3 does not hold up those behind it. Starting a goroutine wakes a thread. With one call at a time that is a thread per call that is woken, finds the call or nothing, and goes to sleep again: a sixth of the time of a call.
- Below that, a read looks up the inode and the extents in the local database, which is a quarter of the time of a call, and the same through FUSE.

## Decision

**A call is answered by the goroutine that read it when no other call has arrived behind it.** Calls that arrive together have a goroutine each, as before.

**A watch looks at the calls that are answered that way, every 2 ms. One that it finds a second time has taken long, and another goroutine reads the connection on from there**; the goroutine of the call ends with its reply. So a call that waits for S3, for a lock or for a store that is down holds up the calls behind it for 2 to 4 ms, and not until it is answered.

- One goroutine at a time reads a connection. Who reads on, the goroutine of the call or the one that the watch started, is decided by one atomic step.
- The watch is one goroutine for all connections, with a timer of its own. A timer for each call would wake a thread as a goroutine for each call does: tried, and no gain was left.
- While no call has arrived alone for a second, the watch sleeps; the next such call wakes it.

## Considered

- **Answering every lone call in the reader, with no watch.** A call that waits for S3 would hold up its connection, and with a store that is down for as long as that lasts: a client with one connection could not renew its lease.
- **The reader hands the reading to a new goroutine and answers the call itself.** It wakes a thread as well: 4 % instead of 17 %.
- **Keeping the inode and the extents of a file in memory.** It would take the other quarter off a read, also through FUSE, and off every operation that reads an inode. It needs an order between a commit and the readers that is not there today; not done here.

## Not modelled

The reading of a connection passes from one goroutine to another; nothing that is stored depends on it. Tests run the handover with the race detector, at a watch as fast as the calls.

## Measured

Locally, the clients in a process of their own, random reads of 4 KiB of a file in the cache, three runs in turn:

| | before | after |
|---|---|---|
| 1 connection, ms a read | 0.288 to 0.292 | 0.239 to 0.240 |
| 4 connections, reads a second | 12,600 to 13,100 | 13,400 to 13,500 |
| 16 connections, reads a second | 32,300 to 33,900 | 35,000 to 35,100 |

With the NFS client of Linux over the loopback, client and server in one virtual machine with 2 processors, two runs each, reads of a file in the cache past the page cache of the client:

| | before | after |
|---|---|---|
| 4 KiB, one at a time, a second | 5,190 and 5,380 | 5,180 and 6,110 |
| 64 KiB, one at a time, a second | 3,420 and 3,750 | 4,250 and 4,430 |
| 4 KiB, 16 at a time, a second | 13,000 and 14,600 | 14,200 and 14,000 |
| 2,000 small files, one job: created, removed | 2.1 to 2.2 s, 0.8 s | 1.8 to 2.1 s, 0.8 s |

There client and server share the two processors, and the runs differ as much as the two columns do for the reads of 4 KiB.

## Not verified

- On EC2, where client and server are two machines.
