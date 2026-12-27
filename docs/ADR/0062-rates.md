# ADR 0062: Limits of how fast a user may go

Date: 2026-12-27

## Context

The quotas of [ADR 0061](0061-quotas.md) limit what a file system, a user or a group holds. Nothing limited how fast they go: one user, or one tenant of a file system that several share, could take the bandwidth and the commits of the server from the others. ADR 0061 left limits on operations in a time for later.

What is to be protected is the users of one file system from each other. What the server asks of S3 is another matter, and is not limited here.

## Decision

**Three rates, for the subjects of the quotas.** The limits of a subject, which are the file system, a user or a group, also have bytes read in a second, bytes written in a second, and operations in a second. Zero is no limit, as for the others.

**A rate counts for who asks.** The bytes and the inodes of a quota count for the owners of a file; a rate counts for the user and the group of the credentials of the request, and for the file system. A tenant that is one user to the server, as the clients of an export with credentials are, is limited by the rates of that user. The group is the one of the credentials, and not the other groups of the user.

**An operation is every request of a client that has credentials**, those that change nothing and those that fail too: on S3 what costs is a change of the metadata, which is a commit, and not only reads and writes of data. A request for attributes, the commit of a file, and what the server does by itself (flushes, the garbage collection, compaction) have no credentials and are not counted.

**Who goes too fast waits, and is not refused.** Over NFS the other answer would be `NFS4ERR_DELAY`, after which a client comes again when it likes: the rate that results is far below the limit, and uneven. The wait is in the file system, before it takes any lock for the request, so that nobody waits behind a request that waits: it works for NFS, for a FUSE mount and for a front end of one's own alike.

**A bucket for each rate of a subject.** It fills at the rate, up to what a second gives, and a request draws from it. A request waits until the buckets it draws from are not in debt and then draws whatever it costs, so that one that costs more than a bucket ever holds passes, and those after it wait for it. Requests that arrive together draw at once and wait one after another, each for those before it, without waking each other. What a read returns is known afterwards: a read waits for the debt that is there and draws when it is done. A copy on the server draws what it copied as read and as written; a clone moves no data and is an operation.

**A write is counted when the server takes it**, as for a quota, not when it is stored.

**The buckets are in memory.** A server that starts, or a standby that takes over, has them full: the worst is a second of each rate more than was due. Nothing is stored for a rate but the limit itself, so there is no order across a crash to get wrong.

**The limits are where the others are.** They come from what the server was given to ask; by default the limits that `quota set` stores in the metadata, which the server has in memory and which are changed while it runs (`--read-rate`, `--write-rate`, `--ops-rate`). A rate that is taken away and set again starts full.

**A FUSE request names its caller.** A FUSE mount reads and writes an open file with the rights of whoever opened it; the request still says who asks, and that is who the rates count for. A request that waits for its rate is given up when its process gets a signal, as one that waits for room in the write buffer is.

## Considered

- **Limiting in each front end.** A front end knows its connections, and could limit one. Each would have its own copy, and the FUSE mount and the NFS server would count differently. Per connection is not what is limited here; the user of an export with credentials is.
- **Refusing instead of waiting.** `NFS4ERR_DELAY`, or `EAGAIN` on a mount. Programs do not expect it from a file, and clients retry at their own pace.
- **Counting only reads and writes as operations**, as a block device does. The costly requests of this file system would be free.
- **Limiting the requests to S3.** It would protect the bill and the request rate of the bucket, and hold up everyone alike, the server's own work too. A wrapper of the object store can do it; it is not this.
- **Fair queueing without limits**, so that nobody needs a number. More than is needed now.
- **`golang.org/x/time/rate` for the buckets.** It refuses a request that costs more than a bucket holds, where a read of a megabyte has to pass a rate below that and leave a debt. It has no drawing without waiting, which a read needs when it is done. And a request draws from up to nine buckets, under one lock, and sleeps once for the longest of their waits. Reservations with tokens below zero come close, with more code around them than the bucket is: some twenty lines, with the clock and the sleep passed in, so that the tests count waits and take no time.
- **A separate interface for the rates.** The limits of a subject come from one place already; a command of its own answers with all of them.
- **Rates in a file system that does not count.** Rates need no counters. The limits that are set are stored and listed with the quotas, which a file system that does not count does not have; a command of its own can give rates to one all the same.

## Modelled

Nothing. The buckets are in the memory of the one server that has the file system, under one lock, and are not kept across a crash. A wait happens before the request has taken or changed anything.

## Measured

Locally, with the metadata and the objects in memory, a lookup and a buffered write of 4 KiB in turn:

| | no rates | rates on the file system, the user and the group |
|---|---|---|
| one caller | 1.32 µs for each | 1.78 to 1.80 µs |
| lookups from 16 threads | 0.74 to 0.75 µs | 0.92 to 0.96 µs |

A file system without a rate asks one number in memory for each request. With rates, a request asks for the limits of its three subjects and draws under one lock: half a microsecond.

The tests have a clock that waits move, so they count the waits and compare no durations: 30 operations at 10 in a second wait 2 seconds in 20 waits, and 500 that arrive together at 100 in a second wait 10 ms more each. That each part is needed was checked once: without it a test fails. One test has a request wait while another user writes the same file, commits it and renames in its directory.

With clients: over NFS in the tests of the server, where a client above the rate of its user waited and one of another user did not, and the client of an export with credentials waited for the user of the export. On a FUSE mount in a container (`make test-fuse-container`), 60 lookups of a user with 20 operations in a second took two seconds, where they take milliseconds without.

Which user the kernel names for a write of a FUSE mount was looked at once: with the cache of the kernel for writes it is the user 0, without it (`--fuse-no-writeback-cache`) the one who writes.

## Not verified

- No run on EC2 and no job of the benchmark with rates; no measurement of how close to a rate a real client stays, or of how even.
- Many requests that wait at once. Each holds a slot of its NFS session, or a thread of the kernel's FUSE queue, while it waits.
- A client of NFS in a virtual machine, and the clients of FreeBSD and macOS.
- A snapshot that is served: it has the limits of its moment, and its requests are paced by them.
- A limiter of one's own that is slow. With one, every request asks it three times.
