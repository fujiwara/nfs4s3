# ADR 0028: When a client is recorded, and when its record must be gone

Date: 2026-12-19

## Context

[ADR 0020](0020-more-models.md) left the state of clients across a restart to model. A review of the logic outside the models pointed at it: the record of a client was deleted after the lock of the state table was given up, so another request could be granted what the client had held, and answered, while the record was still in S3.

Only the names of the clients are recorded, and a reclaim is granted to whoever has a record ([known issues](../known-issues.md)). So a record stands for "this client may hold something that nobody else was given since". RFC 8881, 8.4.3, asks for exactly that: a client whose state was discarded, and then given to another, must not be able to reclaim after a restart.

## Decision

**`tla/Clients.tla`** states it with two clients and one lock: a client that holds the lock has held it without a break (`Unbroken`). It finds three sequences in the server as it was.

1. The lease of a client runs out; another client is given what it held before the deletion of the record has arrived; the server goes away; the first client reclaims.
2. The same at the end of a grace period, for a client that did not come back.
3. A client that lost its state comes back and makes a session, which recorded it; the server goes away before the client has asked for anything, and so before it was told; for the next server it is a client that may reclaim.

**No request that touches the state of clients is answered while a record is to be deleted** (1 and 2). The state table keeps the owners whose state was discarded (`forgetting`), and `unlockState`, which every such request goes through before its reply, deletes their records or waits for whoever does. That is later than the model asks, which grants nothing in that time: a grant in memory that nobody has heard of is gone with the server.

**A client is recorded when it can hold something** (3): when it has reclaimed an open or a lock, or has sent `RECLAIM_COMPLETE`, which it must before the server gives it anything new. Not when it makes its session. A client that reaches a server after it lost its state tries to reclaim first, is refused, and then says that it is done.

The first form of that rule recorded a client at `RECLAIM_COMPLETE` only. The model found what it forgot: a client that has reclaimed and has not said that it is done when the time of the grace period is up lost its record while it held its state.

## Measured

- The three sequences are tests (`internal/nfs4/records_test.go`); each fails on the server as it was: the second client is answered while the upload is held back, and in the third the client that lost the file reclaims it after the restart.
- The model: 6,392 states.
- `make test-pynfs` (181 pass, none fails that did not before) and `make test-linux-client`, which restarts the server under a mounted client and has it reclaim, pass with the change.

## Consequences

- After a lease has run out, requests on opens and locks wait for one commit per client that is forgotten. So does the end of a grace period, as before.
- A client that never sends `RECLAIM_COMPLETE` is never recorded. It never gets an open or a lock either.
- Not solved: a deletion that fails for good (the store is closed or fenced). The request is answered then. A server that is fenced also grants locks that the one that took over knows nothing of; that is outside this decision.
- Not in the model: time. That a client stops using what it holds when its own lease is over is assumed.
- Not verified: any client but those of the tests.
