# ADR 0042: Data is stored inline where that saves someone a wait

Date: 2026-12-23

## Context

A write up to `--inline-threshold` (4 KiB) was stored in the metadata instead of in a segment, wherever in a file it landed ([ADR 0026](0026-read-path-and-flush-cost.md)). That is there for two things:

- A small file is one upload, the commit of the metadata, instead of two.
- A writer that syncs a small write and waits for S3 waits for one upload instead of two.

On EC2 with `--async all`, where no writer waits, the second did harm and no good ([the run of 2026-12-22](../bench-results.md#the-inline-threshold-where-nothing-waits-for-s3-2)). Random writes of 4 KiB to a large file went into the database by thousands a second. The move of that data to segments in the background did not keep the file of the database small, which does not shrink: 1.37 GB after nine minutes. The next start restored it in 29 to 40 s, and the server took 5.8 GB of memory. With `--inline-threshold 900` it was 60 MB, 1.6 s and 2.1 GB; but then a small file of 1 to 4 KiB is two uploads, and a lone writer that waits for S3 creates one in 119 ms instead of 82.

The threshold is one number for two things that have nothing to do with each other: how large a file is, and where in a large file a small write lands.

## Decision

Up to the threshold, data is stored inline:

- **when it lies within the first bytes of the file, as many as the threshold**: always. A file that small is inline as a whole; a larger file holds at most the threshold inline, whatever is written to it.
- **anywhere in a file, when the writer waits for S3**: without `--async` and with `--async namespace`, as before.

With `--async all`, a small write beyond the head of a file goes to a segment.

The default of the threshold stays 4 KiB.

## Considered

- **The head of a file only, in every mode.** A writer that waits for S3 then syncs half as many small writes (measured below). In those modes the writes come by tens a second, not thousands, and the move to segments keeps up.
- **Whether the file is small, by its size.** The size of a file changes while a flush is under way, and the place of a write does not; and the first bytes say the same for a file that is small.
- **900 bytes as the default.** It makes small files cost what large ones cost, to save what this saves.

## Not modelled

Where the data of an extent is does not change the order in which a flush uploads and commits: data in a segment is in S3 before the metadata refers to it, as before, and inline data is in the commit itself.

## Consequences

- With `--async all` the database no longer grows with small writes to large files. The move of inline data to segments (`--inline-limit`) has nothing to do there; it still serves the other modes.
- A file system holds what was stored by the old rule until it is written again.
- A small write that crosses the threshold of its file, such as an append that takes a file from 4,000 to 5,000 bytes, goes to a segment with `--async all`.
- Copies made by the server follow the same rule.

## Measured

A Linux client in a virtual machine, every answer of S3 delayed by 35 ms; random writes of 4 KiB to a file of 256 MiB for 30 s each, appends of 200 bytes with `fsync` for 20 s, 300 files of 3 KiB.

| | every small write | the head only |
|---|---:|---:|
| **`--async all`** | *before* | *now* |
| Database after the run, MB | 70.8 | 4.1 |
| Writes with `fsync`, 1 / 16 jobs, per second | 1,374 / 4,670 | 1,483 / 5,545 |
| Buffered writes, per second | 18,100 | 22,100 |
| Appends with `fsync`, per second | 1,222 | 1,087 |
| 300 small files created / read / removed, s | 1.16 / 0.35 / 0.23 | 1.14 / 0.37 / 0.23 |
| **Every change waits for S3** | *now, as before* | *not chosen* |
| Database after the run, MB | 14.7 | 1.5 |
| Writes with `fsync`, 1 / 16 jobs, per second | 21 / 85 | 11 / 66 |
| Appends with `fsync`, per second | 19 | 11 |
| 300 small files created / read / removed, s | 15.7 / 0.37 / 14.8 | 15.4 / 0.36 / 14.6 |

- A test writes pieces at the head of a file, across the threshold and far into it, in each of the three modes, and looks at where each was stored. With every small write inline it fails for `--async all`.

## Not verified

- On EC2: the size of the database, the start and the memory of the server after the random writes of the benchmark, with the rule as it is now. The numbers of 2026-12-22 with `--inline-threshold 900` are what to expect, since with it those writes went to segments too.
- Many small segments from small synced writes with `--async all`, and what the garbage collection makes of them over hours.
- Each trial ran once.
