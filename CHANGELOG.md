# Changelog

## [v0.0.1](https://github.com/fujiwara/nfs4s3/commits/v0.0.1) - 2026-12-19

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
