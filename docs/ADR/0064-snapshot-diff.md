# ADR 0064: What differs between two snapshots, from their metadata

Date: 2026-12-29

## Context

A backup to another medium copies a snapshot from a read-only mount of it ([ADR 0060](0060-serving-a-snapshot.md)). The next backup wants only what changed since. Through a mount that is found by looking at every file: no data is read, but every name and every inode is.

The metadata of a snapshot is one object with every key and value in the order of the keys ([ADR 0059](0059-snapshots.md)). Two of them can be read side by side, which costs what the metadata is long and not what the tree is deep, and needs no server and no mount.

## Decision

**A command lists the paths that differ between two snapshots**, from the metadata of the two in the bucket and nothing else (`snapshot diff`, issue #109). It reads no segment, changes nothing, needs no server, and works on a copy of the bucket where the metadata of both has arrived.

**What it lists is what a comparison of the two trees, path by path, would find**: a path that only the newer snapshot has is added, one that only the older has is removed, and one that both have is modified when what is there differs in anything a client can see, its content, its attributes, its extended and named attributes, or which file it is. Nothing else is listed.

- A file with several names is listed at each of them.
- A directory that was renamed is every path below the old name removed and every path below the new name added. A list of paths is then all that a tool needs: nothing has to be walked to follow a rename.
- The root is `.`.

**With each path come the inode and whether its data may differ.** The inode number at the path, the one the path had before when it was modified, and whether the content of that inode, the bytes of a file or the target of a symbolic link, may differ from what the same inode had in the older snapshot. A tool that keeps what it copied by inode finds a file that was only renamed, or whose mode alone changed, and does not copy it again. Inode numbers are those of the file system and the same in all its snapshots.

**How.** Both snapshots are read once, side by side, and what differs is kept: the directory entries that one has and the other has not, the inodes that differ, and the inodes whose extents differ. The directories of both, with their names, are kept as well, to make paths. Then the directory entries of both, which are at the start of the metadata, are read a second time, for the entries of the inodes that differ and for those below a directory whose own entry differs.

- An inode differs when its value does. Every change that a client can see changes it: the change attribute grows. Extended attributes are not compared for that reason.
- A named attribute, and the directory of the named attributes, count as their file.
- Data may differ when the inode is new, when the inode says so (size, type, target), or when its extents differ. The garbage collection moves no data that a snapshot holds, so between two snapshots other extents are other data.

**The command prints** a letter and the path per line, as tools for version control do; or only the paths that are there to copy; or only those that were removed; each ended by a newline or a zero byte; or a JSON object per path with everything above. The lists of paths are what `rsync --files-from`, `tar -T`, `cpio`, `rclone --files-from-raw` and others take.

## Considered

- **Listing a renamed directory once, as renamed.** Shorter, and a tool that cannot rename copies everything below anyway; one that can finds the rename by the inode numbers. The list would not be what a comparison of the trees gives, and a tool would have to walk the mount to act on it.
- **Ranges of a file that changed, from the extents.** The extents have them. Few tools write ranges; left out until one asks.
- **Comparing a snapshot with the file system as it is.** Needs the metadata at one moment, which is what a snapshot is: make one.
- **An index from inode to names in the metadata**, which would make paths without keeping the directories. A change of the format for one command.
- **Loading both into a database and asking it.** Seven seconds and 110 MB per million keys each ([ADR 0060](0060-serving-a-snapshot.md)), where reading them side by side takes under a second.

## Modelled

Nothing. It reads two objects that do not change, and writes nothing.

## Measured

Locally, with the metadata in memory and the objects in memory. A tree of 3,000 directories with 100 files each, a tenth of them with data: 638,802 keys, 8.9 MB per snapshot. Between the two snapshots 3,000 files were written, a directory of 100 files was renamed and 100 files were removed: 3,302 paths.

| | |
|---|---|
| The diff, both objects read and checked | 0.5 s |
| Memory allocated while it ran | 146 MB |

The tests compare the result with a walk of both trees, for trees that were changed at random (files written, truncated, linked, renamed over each other, directories moved, attributes of every kind set, the garbage collection run), for every two of four snapshots in both directions.

## Not verified

- A large file system: tens of millions of files. The directories of both snapshots are in memory, and the paths that differ.
- With a tool, on a mount of a snapshot. Lists of this form were given to `rsync` 3.2.8 for two plain directories (what was removed first, then `rsync -a --ignore-times --from0 --files-from`), with a directory that was renamed, a directory that became a file and a file that became a directory: the copy was the newer tree. No other tool was run.
- On a real S3. It makes two requests for objects and one listing.
- Two snapshots of which one was made after the file system was put back to an older one. Inode numbers are then used again for other files; the paths and what differs at them are found by the values, but a tool that goes by the inode numbers alone is misled.
