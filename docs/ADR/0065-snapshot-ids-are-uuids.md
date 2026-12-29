# ADR 0065: The ID of a snapshot is a UUID of version 7

Date: 2026-12-29

## Context

The ID of a snapshot was that of a segment: 48 bits of the time in milliseconds and 80 random bits, written as 32 hex digits ([ADR 0059](0059-snapshots.md)). It is what people and tools pass around: to delete a snapshot, to serve it, to compare two. A UUID of version 7 (RFC 9562) is the same thing with six bits fixed, and is what other systems have a type and a column for.

## Decision

**A new snapshot gets a UUID of version 7**, from the `uuid` package of the standard library, which Go has since 1.27. The time is where it was, so the IDs sort as before and the time of a snapshot is read from its ID as before.

**It is shown as a UUID is written**, 8-4-4-4-12 hex digits with hyphens: by the commands, by the admin endpoint, in logs and in errors. It is read in that form, and in the others that the package reads, among them the 32 hex digits without hyphens.

**What is stored does not change.** In the keys of the objects of a snapshot, in its manifest, in the mark of a restore and of a view, and in the name of the local directory of a served snapshot, the ID is the 32 hex digits. A file system of before is read as it is, and its snapshots keep their IDs: those are shown and read in the form of a UUID too, although the bits where a UUID has its version and its variant are random in them.

**A snapshot ID is a type of its own**, apart from that of a segment, so that the form in which each is written cannot be mixed up: a segment is never shown to a user and stays 32 hex digits.

**Go 1.27 is needed to build**, for the package.

## Considered

- **Only the bits, and 32 hex digits as before.** A UUID to whoever adds the hyphens. The point was that nobody has to.
- **Hyphens in the keys of new snapshots.** Two forms of keys in one bucket, and every reader of the bucket would have to know both.
- **Segments as UUIDs as well.** Nobody sees their IDs, and a segment gets one for every flush: the package orders the IDs of one process, which is a lock that nothing needs there.
- **Setting the six bits ourselves**, to build with Go 1.26. Twenty lines in place of a package of the standard library.

## Modelled

Nothing: no order of steps is changed.

## Measured

Nothing.

## Not verified

- A bucket of a release before this one, with its snapshots, against this one: the tests make IDs of the old kind and show, parse and find them; no old bucket was opened.
- The package orders the IDs that one process makes. Two servers of one file system do not make snapshots at the same time; two IDs of the same millisecond from two processes are apart by their random bits, as before.
