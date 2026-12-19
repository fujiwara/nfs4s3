# ADR 0020: Models of the takeover of the metadata store and of the garbage collection

Date: 2026-12-17

## Context

ADR 0017 named three more parts whose correctness depends on the order of steps. Two of them are modelled now. The third, the state of clients across a restart (grace period and reclaims), is not.

## Decisions

### 1. `tla/Takeover.tla`: becoming the writer

The four steps of a start (claim, restore, replicate, publish), the commit of a writer (upload, then look at the head), processes that stop at any step, and writes of the head whose outcome is not told and is found out by reading the head (ADR 0019).

It holds with three processes: what was acknowledged is in the directory the head points to, no two processes own a head or a generation, the generation never goes back. A writer that looks at the head before its upload, instead of after, loses an acknowledged commit; that configuration is kept as the one that must fail.

It showed one thing that was not written down: a process can claim two generations (ADR 0019).

### 2. `tla/Gc.tla`: the garbage collection against flushes

Flushes that share a segment and commit one by one, removals, runs of the garbage collection step by step (records, extents, deleting the object and then the record, objects without a record), and restarts.

It found a mistake in the code. A run asked which segments were still in flight, and read the records of the segments then. A segment that was created in between, and recorded by its first flush, was judged by the extents while its second flush had yet to commit: with the file of the first flush removed, it was deleted, and the second flush committed an extent that pointed nowhere.

The grace time covered this. A segment is deleted only when two runs found it without a reference, and by the second run it is known to be in flight. So it could only happen with `--gc-grace 0`; the default is an hour, and the long-running tests use 20 seconds. But the grace time is there for readers, and the comment in the code claimed that the flights alone were enough.

The run now asks for the flights after it read the records. `TestGCLeavesNewFlightsAlone` reproduces the case with a grace time of zero, and failed before the change.

The model has four configurations: as it is without the grace time (holds), as it was with the grace time (holds), as it was without (violated), and without flights (violated).

### 3. Time stays outside

Neither model has a clock. What is argued with time is not checked: that a reader which found a segment referenced gets it within the grace time, and that an upload of a server that was taken over and still runs is older than the stray age when it is judged.

### 4. The configurations are small

`make test-tla` runs all configurations in about half a minute. The models of the garbage collection were checked once with three flushes (20 and 65 million states, ten minutes); the configurations in the repository have two.

## Consequences

- Three models, none of them connected to the code (ADR 0017, decision 3). The mistake in the garbage collection was found by writing down what the code does step by step, and then confirmed with a test.
- Left to model: the grace period and reclaims of client state. Done in [ADR 0028](0028-client-records.md).
