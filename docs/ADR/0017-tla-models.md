# ADR 0017: Models in TLA+ for what depends on the order of steps

Date: 2026-12-17

## Context

The request that is executed twice after a restart (ADR 0015, ADR 0016) was no mistake in the code. It was a hole in the design, and it was found late, by a test on a real S3 where a step takes long enough for a kill to fall between two of them. The tests find such a thing when their timing happens to reach it.

## Decisions

### 1. Such designs are written as TLA+ specifications and checked with TLC

`tla/` holds them, laid out as in [s3rp](https://github.com/fujiwara/s3rp): a module per protocol, `<Module>.cfg` for configurations that must hold, `<Module>.fails.cfg` for one that is known to be violated, and `check.sh`, which fetches a pinned TLC and runs them all. `make test-tla` runs it. It needs Java.

A configuration that must fail is part of each model: it shows that the properties can be broken at all, and it keeps the reason for a design in the repository.

### 2. The first model is the repeated request

`Replay.tla`: two clients, one name, calls that create and remove it, a server that commits and answers then, and clients that send a call again after they lost their connection. Two properties: a call changes the directory once at most (`EffectOnce`), and a client is told of success exactly when its call made its change (`ReplyMatches`).

| Server | Result |
|---|---|
| replies in memory, goes away at any step | violated |
| replies in memory, stopped only after it answered the calls in progress (ADR 0016) | holds |
| the reply stored in the commit of the change, goes away at any step | holds |

What it gave beyond the tests:

- A second violation, which no test had reached because the workers of the long-running test have a directory each: client `a` removes a name, the server goes away, client `b` creates the name, and the repeated remove of `a` deletes the file of `b`. A repeated request is not only an error for its sender.
- For a persistent session it is enough to store the reply of a call that changed something. One that failed changed nothing, and its client was told nothing, so it may be executed again.

### 3. The models are not connected to the code

They are written by hand and say what the design does. Tests state the same behavior of the code (`TestRepeatAfterRestart`, `TestDrain`). Checking traces of the server against a specification would connect the two; it is not done.

## Candidates for further models

The first two were written later; see [ADR 0020](0020-more-models.md).

- Taking over the metadata store: the head object, generations, conditional writes whose reply is lost.
- Garbage collection against flushes and reads: the grace time, which a restart forgets, and the retries of a read.
- State of the clients across a restart: the grace period and reclaims.

## Consequences

- A check that needs Java and is not part of `go test`. It takes seconds.
- A model proves nothing about the code. It is cheap where the question is whether a design can work at all, and it was the place to try storing replies before building it (ADR 0018).
