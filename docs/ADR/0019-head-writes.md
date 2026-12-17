# ADR 0019: A failed write of the head is settled by reading the head

Date: 2026-12-17

## Context

A process becomes the writer of the metadata store by replacing the head object, twice, with conditional writes (ADR 0002). The S3 client does not send a conditional write again when its outcome is unknown, because the second attempt would fail its condition if the first was carried out, and the caller would take its own write for someone else's (ADR 0009). The caller gets the error instead.

For the head that meant that a start failed when the reply to one of the two writes was lost, or the connection broke before the request was sent. Starting again worked. The long-running test therefore injected no such failures into writes.

## Decision

After a write of the head failed, the head is read (`putHead`):

- It is the head that was written: the write was carried out. A head names its writer with a random ID, so this cannot be mistaken.
- It is the head that was to be replaced: the write was not carried out, and is sent again, five times at most.
- It is anything else: another process took over. For the claim that means claiming again on top of it, for the publication `ErrFenced`, as a refused condition did before.

The read and the next write are two requests. Another writer that takes over in between is safe: the next write is conditional on the head that was read.

A process can now have claimed two generations: its claim arrives without its knowing, another process claims on top, and it claims again. The first of the two is never used. `tla/Takeover.tla` has this case; see ADR 0020.

The other conditional writes are those of segments and of the files of the replica, with `If-None-Match`. They were not changed: a refused write of a replica file is compared with what is there, and the long-running test passed with failures on them too (below).

## Checks

- `TestOpenWithFailedHeadWrite`, `TestOpenGivesUpOnHeadWrites`, `TestHeadReplacedAfterFailedWrite`: starts with lost replies and refused requests on the claim and the publication, on a new and an existing store, and with a rival that takes over in between. `TestCommitWithLostReply` does it for the claim through the SDK against versitygw.
- The long-running test now fails requests of every kind (`SOAK_S3FAULT_ARGS`), writes included. One run of ten minutes with the server killed every 30 seconds (18 starts) passed, with no problems found by the check of the file system. Whether one of its 36 writes of the head met a failure is not known; at the rates of the test that is one run in five.

## Consequences

- A start no longer fails for one lost reply. It still fails when the head cannot be written five times in a row, or cannot be read after a failed write.
- One more request to S3 for a write of the head that failed.
