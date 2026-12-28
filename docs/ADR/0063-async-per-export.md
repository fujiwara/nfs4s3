# ADR 0063: What waits for S3, for each export

Date: 2026-12-28

## Context

`--async` ([ADR 0024](0024-async.md)) is one setting of the process: every client gets the same promise. A mount option of a client cannot change it, since the server never sees mount options. So a file system that holds a build directory, where an answer before S3 is welcome, and documents, where it is not, had to choose for both (issue 67).

Since [ADR 0050](0050-exports-per-connection.md) a command of its own says for each connection what it gets: a root, credentials, read-only. That is where such a choice can be made.

## Decision

**An export says which of the changes of its clients are answered before they are in S3**: none, those of names and attributes, or all, as the values of `--async`. An export that does not say gets what the file system was opened with. Either can be the exception: an export that waits in a file system that does not, or the other way round.

**The setting is one of the caller, beside its credentials.** The file system is asked with it at every call that changes something, by NFS and by a front end of one's own alike. A FUSE mount is one caller and has the setting of the process.

**A caller that waits is answered when its change is in S3, with every change before it, whoever made those.** The changes are applied and uploaded in one order ([ADR 0024](0024-async.md)), so the upload that a caller waits for carries the changes that nobody waited for. A crash takes back the latest of what was answered early, and nothing that a caller that waits was answered. `tla/Lazy.tla` had groups of requests of both kinds already and needed no change.

**A sync of a file is the sync of who asks.** A file that both kinds write is one file with one buffer:

- A synchronous write or a commit by a caller that waits stores what is buffered for the file, also what a caller that does not wait wrote, and returns when that and every change before is in S3: also when a flush for someone else has taken the data already.
- A synchronous write or a commit by a caller for which nothing waits returns at once, as with `--async all`, whatever the others have written to the file.

**A flush that has a write that nobody waits for is committed as with `--async all`**: its change is applied under the lock of the file and uploaded without it, and its small pieces go to segments and not into the metadata ([ADR 0042](0042-inline-where-it-saves-a-wait.md)). The buffer of a file remembers that such a write is in it. A caller that waits behind that flush waits for the upload.

**Clients of exports that differ in what waits are different clients.** A client that mounts a server twice is told by the server whether both are one server, and uses one connection for both when they are ([ADR 0050](0050-exports-per-connection.md)): the requests of a mount that waits would then go through the export of one that does not. So the setting is part of what tells the clients of an export from those of the others, with the root, the credentials and read-only. An export that does not say is what it was before, and its clients reclaim their state across the update.

**What a caller that waits reads can be lost.** It sees the changes of the others when they are applied: a name that it found, or that kept it from creating a file, can be gone after a crash. Only what it changed itself is promised.

**A file system where nobody was answered early does not ask the metadata store to upload such changes.** The file system has the means to answer early whenever the store has, not only when it is opened with `--async`; a commit with nothing to flush would then take a turn of the commit loop for nothing. The file system keeps a mark that a change was answered early, set before the first such change is applied, and asks only with the mark. Set after the change, a caller that waits comes between the two and is answered without an upload: `tla/Early.tla`, where that order is `Early.fails.cfg`.

**Without a metadata store that answers early, every change waits**, whatever the export says: a store that cannot, or the one on SQLite without a time that such changes may wait.

**No flag of the command.** The command of this repository has `--async` for everybody, as before. The setting per export is for a command of its own, as the other answers per connection are. A setting per address of a client needs nothing more: the function that is asked about a connection sees the address.

## Checked

- A test fails without each of these: that the setting of the caller is looked at; that a caller that waits behind a flush that was committed early waits for the upload; the mark; that the buffer remembers a write that nobody waits for; that the setting tells clients apart.
- The tests make changes as both kinds of callers in one file system, in both directions, then open the file system from what is in S3: what a caller that waited was answered is there, with what came before it, and what came after is not.
- Over NFS, the clients of two exports of one file system: the changes of the one take no upload, a synchronous write included, and those of the other do.
- `make test-tla`.

## Not verified

- **No client has mounted such an export.** The tests speak NFS themselves. What a request does with the setting of an export is what it does with `--async`, which the clients were tested with.
- **Not measured.** Nothing was measured with both kinds at work together: how long a caller that waits is held up by the changes of the others that its upload carries.
- **A file system that is opened to wait and has exports that do not** moves small pieces that are stored with the metadata to segments with a commit that waits, where one that is opened with `--async all` does not wait. That is work in the background, and was left as it was.

## Consequences

- A command of its own can serve a part of a file system that answers early beside parts that wait.
- `Commit` of the file system takes the credentials of who asks.
- The exports of one file system are not kept apart in what they cost each other: a caller that waits uploads what the others left, and the write buffer and the commit loop are shared.
- Issue 67 is done in this form.
