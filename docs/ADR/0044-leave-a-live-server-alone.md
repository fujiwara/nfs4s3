# ADR 0044: A start leaves a server that has not stopped alone

Date: 2026-12-23

## Context

Every start is a takeover ([ADR 0002](0002-sqlite-fencing-and-compaction.md)): a process that opens the metadata store claims it, and the server that had it finds itself fenced and stops. That is what makes it safe to replace a server without knowing whether it still runs.

It also means that the command which starts a server is the command which stops another, without a question and without a word. A second `serve` for the same file system, started by mistake on the same host or on another, takes the file system from the server that has clients. So do `gc` and `init`. Nothing is lost that was acknowledged, but the clients of the server that was replaced lose their server, and the programs on a FUSE mount lose their mount. It was noticed when a test of xfstests mounted one file system at two directories.

A process that starts cannot see whether the server before it still runs: it has only the bucket.

## Decision

- **A server leaves a note in the bucket when it claims the store**, `meta/owner/<generation>`, with its node, its process ID and when it started, **and takes it back when it stops.** It writes nothing while it serves.
- **A command that needs the file system for itself looks first for the note of the writer that the head names, and fails when it is there**, naming the node and the process. That is `serve`, `gc` and `init`.
- **A node is named by `--node-id`**, which whoever starts the servers chooses, such as a UUID that is kept on the host; without it, it is the name of the host. Names of hosts depend on the surroundings: containers get new ones or share one, and two hosts can have the same.
- **A note whose process is known to be gone does not count.** Only a process of the node of the note can know: the note is of this node and there is no process with that ID, or the host has booted since, or the ID is that of the process which looks. So a server that is started again on its node after it was killed, by hand or by whatever supervises it, starts.
- **`--takeover` is the start as it was**: it does not look. It is for a server that was killed on a node where no start follows, and for one that hangs. Whether the old server is gone is for whoever starts the new one to know.
- **A standby that is told to take over does not look.** Being told is the decision.
- A writer removes the notes of the generations before its own, once it serves.

Considered and not done:

- **A server that says every few seconds that it is alive**, and a start that waits to see whether it still does. A server that was killed is then replaced from any host without a flag, after the wait. It costs a write to the bucket every few seconds for as long as a server runs, a wait at every start after a kill, and a decision that rests on a time: a server whose writes are late counts as gone. This was written first and replaced by the note.
- **Looking only for a mount of the same file system on the same host.** It needs nothing in the bucket, and misses the second server on another host and every server of NFS.
- **A lock with an expiry.** That needs clocks that agree, or a store that expires objects on time.

## Not modelled

`tla/Takeover.tla` lets any process claim at any time. A process that looks first and then does not claim takes steps away; it adds none. What the model shows therefore holds with the look and without it, and whatever the look gets wrong (a server that was taken for gone and is not, or the other way) is a claim that the model has, or one claim less.

## Consequences

- A start by mistake fails and says who serves. `serve`, `gc` and `init` on a file system that is served need `--takeover` to do what they did.
- After a server was killed, or its host was lost, a start on another node fails until it is given `--takeover`. Something that moves a server to another node by itself has to pass the flag, and with it has to know that the old server is gone, or accept that it is stopped.
- Two servers that are given the same node and do not see each other's processes, on two hosts or in two containers, take each other's notes for their own: a note of the other then counts as gone when no process here has its ID. Without `--node-id` that is two hosts of the same name.
- The look is no guarantee. Two processes that start at the same moment both find no note and both claim; one of them is fenced, as before.
- One more object is written at a start and deleted at a stop.

## Measured

- Tests of the metadata store: a start with a writer that has not stopped fails and names it, and the writer goes on committing; after a stop the note is gone and the next start succeeds; a note of this node whose process has ended, whose process ID is that of another process now, or from before a boot does not count, and one of another node or of a process that is there does; the node is the one that was given; without the look a start takes over as before. Each fails with its part taken out: the look, the deletion at a stop, the knowledge of a process that is gone.
- The test of the commands: `serve`, `gc` and `init` fail while a server runs, which goes on answering; with `--takeover` the second server replaces it.

## Not verified

- Containers: a server in a container that is started again, with `--node-id` and without, was not tried.
- macOS and FreeBSD: built, not run.
