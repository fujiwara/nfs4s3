# ADR 0048: The packages are public, and other stores get a command of their own

Date: 2026-12-25

## Context

The layers above the stores have reached them through two interfaces since [ADR 0001](0001-m0-storage-foundation.md): an object store, and an ordered key-value store for the metadata. The tests run them on stores in memory. But only this repository could use that:

- every package was below `internal/`, so a program outside could neither implement an interface nor build a server from the layers;
- the command opened S3 and the store on SQLite itself, and everything of a server that comes after (the metrics, the admin endpoint, the file system, NFS or FUSE, the stop) was in one function with it.

Someone who has a durable key-value store, or an object store that does not speak S3, had to fork.

What is tied to the store on SQLite, beyond the interface: the standby ([ADR 0031](0031-standby.md)), the look for a server that has not stopped ([ADR 0044](0044-leave-a-live-server-alone.md)), the snapshot that `fsck` reads, and the counts for the metrics. The standby is there because a start of that store restores the database from S3, which takes longer the larger it is; the chain of generations and the seal come from how its replica is laid out. A store that is a service has none of these to make up for: a new process connects to it.

## Decision

- **The packages are moved out of `internal/`.** The helpers of the tests stay there. While the version is 0, what they export changes without notice.
- **The command `nfs4s3` stays what it is: S3, and the metadata in SQLite.** It gets no flag that chooses a store.
- **A file system on other stores is served by a command of its own**, built from the packages. For that, serving is split: what does not depend on the stores is a package of its own, whose function is given the stores by a function of the caller, called once the metrics are set up, so that the stores can be measured. The command `nfs4s3` is that function with S3 and SQLite.
- **Neither that package nor the packages of the two interfaces import an implementation.** The store on S3 is a package beside the interface of the object store, as the store on SQLite is beside that of the metadata store. A command on other stores is then built without the AWS SDK, SQLite and Litestream. What a standby needs of the server (the admin endpoint before there is a file system, and metrics of its own) it gets through what the function that opens the stores is given.
- **The standby, the look for a live server and the snapshot are not made into interfaces.** They are of the store on SQLite, and stay with the command that uses it. A command on another store does without, or does them its own way: creating a file system, the garbage collection and the check are calls of the file system layer on the stores.
- **The counts of the metadata store are optional.** A server without them has no metrics of the store, and its health check, which goes by how long a commit has been waiting, always says healthy.
- **Each interface has a conformance suite that is public**: the one of the metadata store was, the one of the object store was inside its tests.

What a store must do is what the layers above rely on, and it is the store's to keep:

- *Metadata.* A commit is atomic and durable when it returns, and does not return while it cannot be made durable. Opening the store ends the writer before: none of its commits is acknowledged from then on. Reads are fast, because the file system reads key by key and keeps no cache of its own. A store whose readers see a commit before it is durable can be asked to wait until everything applied is durable; the garbage collection asks before it deletes ([ADR 0027](0027-gc-waits-for-what-it-read.md)). `--async` needs a store that can acknowledge before it is durable ([ADR 0024](0024-async.md)).
- *Objects.* A write that only succeeds when the object does not exist, reads of a range, a listing by prefix in the order of the keys with the time of the last change, a copy inside the store, and an object that can be read as soon as its write has returned. The write that depends on the version of an object is used by the store on SQLite alone, for its head.

Considered and not done:

- **An interface for opening a metadata store, with the standby and the snapshot as optional parts, and a flag that chooses.** There is no second store to shape it by: SlateDB was removed ([ADR 0033](0033-remove-slatedb.md)) and nothing else that keeps its data in S3 is in sight. An interface made from one implementation would be that implementation.
- **Only a hook for the object store.** That would do for an object store that is not S3, with the metadata still in SQLite on it, and not for a key-value store.

## Not verified

- No store other than the ones in this repository has been put below the file system. The test of the new function runs on the stores in memory.
- The models in `tla/` are of the store on SQLite. Whether another store ends its previous writer is for that store to show; the conformance suite starts several writers and requires that one of them can commit, and that is all it checks of it.
- How the file system does on a metadata store whose reads cross a network was not measured. It was built on reads from a local database ([ADR 0041](0041-reads-of-the-metadata.md)).

## Consequences

- The import paths change, and nothing else of the command: its flags are the same; the help lists three of them in another place.
- Whoever imports the module can build a server on other stores. The promise that an acknowledged change is in S3 is then the promise of those stores.
- "S3 is the only durable store" remains what the command `nfs4s3` is.
- The exported names are now seen from outside. They were not chosen for that, and will change.
