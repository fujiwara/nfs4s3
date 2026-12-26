# ADR 0058: The server sets the read-ahead of its FUSE mount

Date: 2026-12-26

## Context

A large file that is read a second time, from the cache of the server, was read at 360 MiB/s through a FUSE mount on EC2 and at 592 MiB/s over NFS ([#60](https://github.com/fujiwara/nfs4s3/issues/60)).

- The 592 MiB/s are the network of the instance: every target that is read over NFS has that number. The two are not the same measurement.
- The kernel reads ahead 128 KiB on a FUSE mount, whatever the file system asks for when the mount is made: it takes the smaller of the two. A megabyte that a program reads is eight requests, and each wakes a thread of the server and then the program.
- The server was not busy: reading 512 MiB locally took a fifth of one processor.

The setting of a mount is a file under `/sys/class/bdi`, which root can write.

## Decision

After mounting, the server sets the read-ahead of the mount to 1 MiB, which is the most that one request holds. When it may not, because it is not root, the mount is as it was and the server says so in its log.

There is no flag: whoever wants another value writes the file after the mount.

## Considered

- **More than 1 MiB.** With 4 MiB the same read was slower, 300 to 450 MiB/s: more requests are under way than the server has data ready for.
- **Allowing the mount more pages that wait to be written** (`max_ratio`), for writes that are not synced. No effect was measured ([ADR 0056](0056-a-write-does-not-wait-for-the-inode.md)).

## Not modelled

Nothing is stored differently.

## Measured

In a virtual machine with 2 processors, a file of 1 GiB read in order from the cache of the server after the page cache was dropped, three reads at a setting, the settings in turn:

| read-ahead | MiB/s |
|---|---|
| 128 KiB | 830 to 1,270, once 590 |
| 1 MiB | 1,150 to 1,640, once 820, once 410 |
| 4 MiB | 300 to 450 |

The runs differ much from one to the next; the medians are 960 and 1,300.

## Not verified

- On EC2. The measurement there was not repeated.
- What made single runs slow at every setting.
- Reads from S3: there the requests to S3 take the time.
