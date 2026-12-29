# ADR 0067: The read-ahead asks for what a segment has of the window together

Date: 2026-12-30

## Context

On EC2, four programs that each read a file of 2 GiB from S3 got 361 MiB/s together when the client had mounted with `nconnect=4`, and 536 MiB/s with one connection ([bench-results.md](../bench-results.md), 2026-12-29). One reader was the same, and what the cache has was read twice as fast with four connections.

It is not the reading. Files that were written with one connection are read at 514 MiB/s with one connection and at 585 with four. Files that were written with four connections are read at 327 to 368 MiB/s right after, with either.

The read-ahead has 16 requests to S3 under way at a time, each for up to four blocks of 1 MiB, and four readers keep all 16 busy: what a request brings is what the readers get. Counted on the server during the reads, per second:

| Written with | Requests for one block | Requests for more | MiB |
|---|---:|---:|---:|
| one connection | 35 | 145 | 530 |
| four connections | 240 | 60 | 365 |

A client with several connections sends the writes of a file over all of them, and they do not arrive in order. A write that continues the one before it joins its extent; one that arrives before its predecessor stays an extent of its own. So the file is in extents of a megabyte, where one that is written in order has extents of 4 MiB. And what had not arrived when a flush took the file is in the segment of the next flush: the file goes back and forth between two segments.

The read-ahead asked for an extent at a time. It meant to ask for extents together that follow each other in a segment, and never did: the header of a record lies between two records, so no extent begins where the one before it ends.

## Decision

**The read-ahead gathers what the window has in each segment, and asks for what lies close together there as one range**, whatever the order in the file. Close is within 64 KiB: the header of a record, or a small record of another file. What is between two pieces is loaded with them.

The segments are asked for in the order in which the file comes to them. When the cache takes no more requests, the next read-ahead begins at the first byte of the file that was not asked for.

## Checked

- A test writes a file in small extents, in one segment and back and forth between two, reads its first two blocks, and counts the requests of the read-ahead: four blocks with one request. Without the change it is a request for every block, and the read-ahead stops when its 16 requests are under way.
- On EC2, files written with four connections and read right away, four readers, with the server restarted in between so that it has nothing in its cache: 327 and 360 MiB/s before, 511 MiB/s after. With the first form of the change, which only stepped over the header between two records of one segment, 376 MiB/s.
- On EC2 with the benchmark (`seq`, the large files of `full` and little else), `nconnect=4`, before and after: see below.

| `nconnect=4`, MiB/s | Before | After |
|---|---:|---:|
| Read 8 GiB from S3, 1 job | 267 | 253 |
| Read 4 files of 2 GiB from S3, 4 jobs | 362 | 534 |
| the same from the cache, 4 jobs | 1,390 | 1,429 |

With one connection, from S3 with one and four jobs: 275 and 518 MiB/s before, 237 and 539 after. One reader of a file of 8 GiB that was written with one connection, the two servers in turn: 259, 287 and 296 MiB/s before, 263, 285 and 289 after.

In the run after the change the writes of the target with four connections were slow, 126 to 188 MiB/s where they are 260 to 280: a program of an earlier test that could not be stopped was still on the client when the run began. The reads came minutes later.

## Not verified

- The size of the extents of a file that was written with four connections was not counted. It is concluded from the requests of the read-ahead.
- The same files, read some minutes after they were written, were read at 483 to 561 MiB/s by the server without the change, and at 368 right after. What changes in those minutes was not looked into.
- With the change and four connections the files that were read some minutes later came at 930 MiB/s: more than the 16 requests of the read-ahead bring at four blocks each. Reads that find a block missing ask for it themselves, beside the read-ahead; how much of the 930 that is was not counted.
- The mount helper with `nconnect=4`, which had 374 MiB/s, was not measured again. Its server is the same.
- The limit of 16 requests of four blocks is what four readers get, with one connection or four. It was not changed here.
