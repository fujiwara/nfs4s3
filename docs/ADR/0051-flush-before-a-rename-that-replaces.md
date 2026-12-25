# ADR 0051: A file that replaces another is flushed before the rename

Date: 2026-12-25

## Context

Many programs save a document by writing a new file and renaming it over the old one, so that a crash leaves the old version or the new one. Samba does the same for its clients.

With `--async all` a crash could leave neither ([#75](https://github.com/fujiwara/nfs4s3/issues/75)). A write stays in the buffer of the server, and closing or syncing the file waits for nothing; the data is uploaded within `--flush-interval` (5 s). The rename is a change of the metadata, which is in S3 within `--async-interval` (1 s). A server that was killed in between left the name with the new file, without its data, and the old file gone.

With `none` and `namespace` the same happened to a file that was renamed without being closed or synced first, which POSIX allows to lose its data.

[ADR 0024](0024-async.md) says that after a crash the changes are lost from one of them on. That holds for the commits of the metadata. The data of a write is not a commit until it is flushed, so a write was lost and a later rename kept.

## Decision

**A rename that puts a regular file in the place of another entry first flushes what is buffered for that file**, in every mode. The data is uploaded and the commit that makes the file refer to it is applied; then the commit of the rename is applied. Commits reach S3 in the order in which they were applied, so the next server finds the rename only with the data.

- The rename waits for the upload of the data, and not for the commit of the flush to be in S3: that is one upload where the file had something buffered, and none where it had not. In the modes where the rename itself waits for S3, the flush waits as it always does.
- **What is flushed is what the file held when the rename was asked for.** A write that arrives while the rename is under way is not waited for: it was not finished before the rename, and may be lost as any write of the last seconds.
- A flush that fails fails the rename, and the data stays in the buffer.
- **A rename that replaces nothing, and a link, are left as they were.** They take nothing away: after a crash the new name may have a file without its latest data, and the old one is where it was. Flushing for them too would cost an upload for each file that a program writes under a temporary name and then renames, which is how `rsync` copies every file; the mode exists to not wait there.

This is the rule that ext4 has for the same pattern (`auto_da_alloc`).

## What was measured

- `tla/Save.tla`: a program writes a file and renames it over another, another one writes the file meanwhile, flushes and uploads happen at any moment. The name never has the new file without data when the rename waits for the commit of the flush to be applied (45 states). It has when the rename waits for nothing, as it was, and when it waits for the upload of the data only.
- The sequence of the issue as a test: with `all` the document held 0 bytes after the crash, before the change. The test with random changes and crashes now renames files over others and compares what they hold afterwards; before the change it failed with `all` and with `namespace`.
- Counted in a test, with `all`: a rename of a written file over another takes one upload, a rename that replaces nothing takes none, and one of a file with nothing buffered takes none.
- With Samba on a FUSE mount in a virtual machine (`make test-fuse-samba`), `--async all` and a server that keeps data for a minute: a document of 300 kB that was stored through the share over another one was empty after the server was killed three seconds later. With the change it is the new one.

## Not verified

- What the upload costs on a real S3 for a program that replaces many files one after another, such as `rsync` over a tree that exists. Each waits for an upload of its own, where before all of them shared the uploads of the timer.
- A FUSE mount with the write-back cache of the kernel, where a file that is renamed while it is open can have data that the server was not sent yet ([#76](https://github.com/fujiwara/nfs4s3/issues/76)). Samba closes the file before it renames it in what was tried here.
