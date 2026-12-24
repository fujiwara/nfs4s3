# ADR 0046: Asynchronous direct I/O on a FUSE mount

Date: 2026-12-24

## Context

A program that opens a file with `O_DIRECT` and submits several requests together (`io_submit`, `io_uring`) expects them to be under way together. On a FUSE mount the kernel sends them one after the other, each when the one before was answered, unless the server asks for asynchronous direct I/O when the mount is made.

The benchmark on EC2 of 2026-12-24 uses such requests for its random reads, and showed it: at a depth of 16 a FUSE mount read 6,500 blocks of 4 KiB a second from the cache and 12 from S3, the same as at a depth of 1, where the same job over NFS has 31,000 and 16,000.

Asking for it alone made xfstests generic/451 fail: with it, a direct write that the program does not wait for returns when it is submitted, and when it is answered the kernel does not drop the pages it has of that range, as it does when a direct write returns to the program. A page that was read through the page cache while the write was under way stays, with what was there before.

## Decision

- The mount asks for asynchronous direct I/O.
- Before a write that went past the page cache is answered, the front end tells the kernel to drop its pages of that range. The data is in the file system by then, so whatever is read from then on is what was written. The kernel says with every write whether it comes from the page cache.

## Considered

- **Leaving it off**, and saying so in the known issues. Programs with threads are not held up; those that queue requests, databases mostly, are.
- **Dropping the pages after the answer.** A read between the answer and the notification would still find the old page.

## Not modelled

Nothing of the order of commits changes.

## Consequences

- Every direct write costs a notification to the kernel, also one that the program waits for, for which the kernel drops the pages itself.
- More requests of one program are under way together: the write buffer and the block cache bound the memory as they do for many programs.

## Measured

- Locally, a virtual machine with 4 CPUs, S3 behind 50 ms of latency, `--async all`, `fio` with `libaio`, `direct=1`, reads of 4 KiB at random from the cache: 4,562 a second at a depth of 1, 49,800 at a depth of 16. Before: the same at both depths.
- Two tests: two reads that are submitted together are at the server together; a block that is read through the page cache while a direct write of it is held at the server is the written one after the write completed. Each fails without its half of the decision.
- xfstests, the group `aio` (26 tests, 14 run): generic/451 passes. generic/551 fails as it does without this change: the test fills the memory that is free with its own buffers, and the kernel kills it.

- On EC2 the same day, the same instances, before and after ([bench-results.md](../bench-results.md#through-fuse)), `--async all`: reads of 4 KiB from the cache at a depth of 16 went from 6,522 to 28,708 a second, and those that are not in the cache from 12 to 15,843; NFS has 31,008 and 16,488. Reads one at a time were 6 to 10 % fewer after the change, in all four runs that have both.
- xfstests, the group `quick` on a FUSE mount: the same tests fail as before, those that the script expects to.

## Not verified

- Other kernels than Linux 6.8.
- A notification from within the request for the same inode can wait for a page that this request holds; none of the tests that ran showed that, and none was written to look for it.
- `io_uring`.
