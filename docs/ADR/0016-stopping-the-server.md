# ADR 0016: A server that stops answers the requests in progress

Date: 2026-12-17

## Context

A client that gets no reply to a request, because the server went away, sends it again to the next instance, which has none of the replies of the last one. A rename, a remove or a link that was done is executed a second time (ADR 0015).

That was found with a server that is killed. The server that is stopped with a signal did the same: it closed its connections at once and canceled the requests in progress, some of which had committed already. Every planned restart of the single node had that window, as long as a commit takes: 75 ms on S3.

## Decisions

### 1. The requests in progress are finished and answered

When its context is done, the RPC server stops reading requests from its connections, lets those in progress run to their end with a context that is not canceled, writes their replies, and closes the connections then (`rpc.Server.DrainTimeout`). A request that was sent but not read yet is not executed; its client sends it again, which is harmless.

The file system and the metadata store are closed after the RPC server has returned, as before, so the requests that finish find them open.

### 2. For ten seconds

`--shutdown-timeout` (default 10s) limits the wait. After it the requests are canceled and the connections are closed, as before; 0 does that at once. A request that waits for an S3 that is down would hold the stop up for ever otherwise. Whoever stops the server with a time limit of their own (systemd, a container runtime) has to leave it more than that.

### 3. A kill and a crash stay as they are

Nothing can be answered then. That needs replies that outlive the server: a persistent session, with the reply of an operation stored in its commit. It is not built. [`tla/Replay.tla`](../../tla/Replay.tla) is a model of the three cases and says what would be enough (ADR 0017).

## Measured

The long-running test with the Linux client, against versitygw behind a proxy that holds every response back for 50 ms, with the server stopped by `SIGTERM` every 20 seconds (`RESTART_SIGNAL=TERM`):

| `--shutdown-timeout` | Stops | Requests executed twice |
|---|---|---|
| `0s` | 27 | 16 |
| `0s` | 27 | 20 |
| `0s` | 11, then the run ended | 6 |
| `0s` | 14, then the run ended | 6 |
| `10s` | 27 | 0 |

## What the runs without the wait found

Two of the runs with `0s` ended with a file whose content was not what the test had written. The file system was consistent, and nothing was wrong in the server: it is what the Linux client makes of the error.

1. `rename("f234", "f223")`, where `f223` exists and its file has a second link, `f232`. The server commits it and is stopped.
2. The next instance answers the repeated request with `NFS4ERR_NOENT`.
3. The client takes the rename for failed and leaves its cache alone: `f223` still is the old file there. It opens `f223` by the file handle it has (an OPEN without a lookup, in the log of the server), which is valid because of the other link.
4. A write to `f223` lands in the old file, which is `f232`.

So the damage of a request that is executed twice is not only an error for something that was done. The workload of the test now empties the cache of the client after such an error, to go on; an application cannot know that it has to.

## Consequences

- A stop takes up to the timeout longer.
- Clients see fewer errors after a planned restart, none in the measurement. After a kill, a crash, or a stop that ran into the timeout, nothing changed.
- The canceled requests of a server that stops still answer `NFS4ERR_DELAY` into connections that are closed.
