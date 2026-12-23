# ADR 0044: A start leaves a server that is alive alone

Date: 2026-12-23

## Context

Every start is a takeover ([ADR 0002](0002-sqlite-fencing-and-compaction.md)): a process that opens the metadata store claims it, and the server that had it finds itself fenced and stops. That is what makes it safe to replace a server without knowing whether it still runs.

It also means that the command which starts a server is the command which stops another, without a question and without a word. A second `serve` for the same file system, started by mistake on the same host or on another, takes the file system from the server that has clients. So do `gc` and `init`. Nothing is lost that was acknowledged, but the clients of the server that was replaced lose their server, and the programs on a FUSE mount lose their mount. It was noticed when a test of xfstests mounted one file system at two directories.

A process that starts cannot see whether the server before it is alive: it has only the bucket.

## Decision

- **A server says in the bucket that it is alive**: it writes an object of its generation, `meta/alive/<generation>`, when it claims the store, and again every 5 seconds, with a counter, its host, its process ID and when it started. It deletes the object when it stops.
- **A command that needs the file system for itself looks first whether the writer that the head names is alive**, and fails if it is, naming the host and the process. It reads the object, waits, and reads it again: a counter that changed is a server that is alive. It waits three of the server's intervals, 15 seconds; nobody compares clocks.
- **A server that says nothing is replaced, as before**: one that stopped (no object, no wait), one that was killed or cannot reach the bucket (15 seconds), and one of a version that did not say it.
- **`--takeover` is the start as it was**: it does not look.
- **A standby that is told to take over does not look.** Being told is the decision.
- A writer removes the objects of the generations before its own, once it serves.

Considered and not done:

- **Looking only for a mount of the same file system on the same host.** It needs nothing in the bucket, and misses the second server on another host and every server of NFS.
- **Asking the server instead of having it speak**: a start leaves a question in the bucket, and the server, which looks for one now and then, answers. An idle server then writes nothing. A start after a kill waits as long as the server takes to look and answer, so the server must read as often as it writes now, and there are two objects with an order between them in place of one.
- **A lock with an expiry.** That needs clocks that agree, or a store that expires objects on time.

## Not modelled

`tla/Takeover.tla` lets any process claim at any time. A process that looks first and then does not claim takes steps away; it adds none. What the model shows therefore holds with the look and without it, and whatever the look gets wrong (a server that is alive and was taken for dead, or the other way) is a claim that the model has, or one claim less.

## Consequences

- A start by mistake fails and says who serves. `serve`, `gc` and `init` on a file system that is served need `--takeover` to do what they did.
- A start after a kill or a crash takes 15 seconds longer. After a stop it does not.
- A server that cannot write to the bucket for 15 seconds counts as gone. It could not have acknowledged anything in that time either.
- A server that hangs and still writes the object is not replaced without `--takeover`.
- A server writes one small object every 5 seconds: 17,280 requests a day.
- The look is no guarantee. Two processes that start at the same moment both find nobody alive and both claim; one of them is fenced, as before.

## Measured

- Tests of the metadata store: a start with a writer that is alive fails and names it, and the writer goes on committing; after a stop the next start does not wait and the object is gone; after a writer stopped saying it, the next start takes over and removes its object; without the look a start takes over as before. With the look taken out, the first fails; with the deletion at a stop taken out, the second.
- The test of the commands: `serve`, `gc` and `init` fail while a server is alive, which goes on answering; with `--takeover` the second server replaces it.

## Not verified

- A real S3, and a bucket that is slow: a server whose writes of the object take longer than 15 seconds counts as gone.
- The 15 seconds after a kill with clients that wait: the tests with a client restart the server after a kill, and were not run with this.
