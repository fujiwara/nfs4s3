# Changelog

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
