# Changelog

## [v0.0.4](https://github.com/fujiwara/nfs4s3/compare/v0.0.3...v0.0.4) - 2027-01-02

- Show Litestream the directory of the writer alone by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/118
- Write the models in Quint and check them with goint by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/120
- Quiet log of a server that is well, and metadata snapshots that are not all at 00:00 UTC by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/123
- Check the models with goint 0.4.0 by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/127
- Bump the aws-sdk-go-v2 group with 4 updates by @dependabot[bot] in https://github.com/fujiwara/nfs4s3/pull/125
- Test the server against the runs of the model of the client records by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/128
- Give up an idle connection to S3 before the server closes it by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/129
- Keep the Go cache of CI for the test workflow by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/130
- Bump github.com/aws/smithy-go from 1.33.0 to 1.33.1 by @dependabot[bot] in https://github.com/fujiwara/nfs4s3/pull/126
- Bump Songmu/tagpr from 1.22.0 to 1.22.1 by @dependabot[bot] in https://github.com/fujiwara/nfs4s3/pull/124

## [v0.0.3](https://github.com/fujiwara/nfs4s3/compare/v0.0.2...v0.0.3) - 2026-12-29

- Make the packages public and serve on stores that the caller opens by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/71
- Add an example on other stores: Pebble and a local directory by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/72
- Make the front end of the server an interface by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/74
- NFS: let the caller say what each connection gets by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/79
- Test Samba on a FUSE mount in the Linux virtual machine by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/80
- Flush a file before a rename puts it in the place of another by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/81
- Rename without replacing on a FUSE mount by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/82
- Store the times that the kernel shows on a FUSE mount by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/83
- An option to mount through FUSE without the write-back cache by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/85
- Keep the access control list of Samba on a FUSE mount by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/86
- Soak, container and direct I/O tests of a FUSE mount by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/87
- Fewer requests and waits for a small file on a FUSE mount by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/89
- A write does not wait for the commit of a flush of its file by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/88
- Answer a call that arrives alone in the reader of its connection by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/90
- Set the read-ahead of a FUSE mount to a megabyte by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/91
- Add snapshots, and their restore and pruning in a copy of the bucket by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/92
- Check the TLA+ models where they change, in a job per large module by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/95
- Serve a snapshot read-only beside the file system by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/94
- Add quotas of the file system, users and groups by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/96
- Fix two mistakes of the test of crashes with --async by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/97
- Try the first sync of a start again when the object store fails by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/98
- Add a security policy by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/99
- Add limits of how fast the file system, a user or a group may go by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/100
- Add a check of a Samba share with a client of Windows, by hand by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/101
- Record the Windows check with git, and how to connect to a share started again by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/102
- Say why a FUSE mount on macOS is still untried by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/103
- Wait in the xfstests on FUSE until the server says that it has mounted by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/104
- Record in the xfstests on FUSE why a mounted file system was mounted again by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/105
- Let an export say what waits for S3 by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/106
- Add an example of a mount helper and its server by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/107
- Add the mount helper to the benchmark on EC2 by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/108
- Fix a wrong failure of the crash test with --async by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/110
- List what differs between two snapshots, from their metadata by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/111
- Make the ID of a snapshot a UUID of version 7 by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/112
- Do not wait for S3 under a lock in the flush of a removed file by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/113
- Record the benchmark of 2026-12-29 by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/114
- Record the removal of the tree on EC2 after ADR 0066 by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/115
- Read ahead what a segment has of the window with one request by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/117

## [v0.0.2](https://github.com/fujiwara/nfs4s3/compare/v0.0.1...v0.0.2) - 2026-12-25

- Do not build for Windows by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/69

## [v0.0.1](https://github.com/fujiwara/nfs4s3/commits/v0.0.1) - 2026-12-25

- Update dependencies and fix flaky tests by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/8
- Do not hold a request open for every file of a restore by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/10
- Make pynfs in the long test reliable by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/9
- Lower the default of --s3-max-connections to 128 by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/11
- Add the scripts of the benchmark on EC2 by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/12
- Keep the duration of S3 requests by size by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/13
- Fix three unstable tests and what the store reports as pending by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/15
- Start every read phase of the benchmark on a server that kept nothing by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/16
- Have the garbage collection wait until what it read is in S3 by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/17
- Delete the record of a client before anyone hears what it held is theirs by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/18
- Faster reads from S3 and from the disk cache, cheaper flushes by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/14
- Merge small segments in the garbage collection by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/19
- Commit the files of a merge together; the second run on EC2 by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/20
- Add a standby that follows the metadata and takes over when told to by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/21
- Standby: read the writer's files ahead by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/22
- A new generation continues the directory before it by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/23
- Rewrite the design as it is now, in English by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/24
- Bench: a standby that takes over, and the results of 2026-12-20 by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/25
- Remove the SlateDB metadata store by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/26
- Release archives hold the licenses of the dependencies by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/27
- Test with more clients and suites by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/31
- NFSv4.2 for sparse files: SEEK, DEALLOCATE, ALLOCATE, READ_PLUS by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/34
- Add COPY of NFSv4.2, made by S3 for whole segments by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/35
- Add CLONE of NFSv4.2, by sharing the bytes of segments by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/36
- Add the extended attributes of NFSv4.2 by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/37
- Add the named attributes of NFSv4 by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/38
- Fix the tests that fail on a slow runner, and look for them weekly by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/39
- List the sealed directory again when a restore finds a file gone by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/41
- Say NFSv4.1 and NFSv4.2 where the server is described by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/42
- Keep the connections and statements of metadata reads by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/44
- Benchmark against the NFS server of Linux: the scripts and the runs of 2026-12-22 and 23 by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/43
- Store small writes inline only where that saves a wait by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/45
- Make the fio scripts use the file they laid out by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/46
- Do not walk the whole write buffer of a file for every write by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/48
- Let the lease of a client run from the answer to its request by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/49
- Mount the file system through FUSE instead of serving NFS by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/47
- Leave a server that has not stopped alone at a start by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/50
- Run the xfstests quick group on FUSE mounts by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/52
- Benchmark an earlier commit and a FUSE mount beside the others by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/51
- Do not fail a sync after files were removed from a FUSE mount by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/53
- Say how performance is measured locally before a run on EC2 by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/56
- Commit the time of a write with the write on a FUSE mount by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/55
- Send asynchronous direct I/O of a FUSE mount together by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/57
- Record the benchmark of 2026-12-24 by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/58
- Fix the three failures of the long test by @fujiwara in https://github.com/fujiwara/nfs4s3/pull/68
