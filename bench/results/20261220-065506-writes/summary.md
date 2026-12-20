# 20261220-065506-writes

- server os: Ubuntu 26.04.1 LTS
- server kernel: 7.0.0-1021-aws
- server instance type: m7gd.xlarge
- server nfs4s3: nfs4s3 v0.0.0
- server zerofs: zerofs 2.3.7
- client os: Ubuntu 26.04.1 LTS
- client kernel: 7.0.0-1021-aws
- client instance type: c7g.xlarge
- client fio: fio-3.41
- client mount-s3: mount-s3 1.26.0
- client 9p: available

## What an acknowledged change means

Targets are comparable only where this is the same. S3 keeps an object in several zones.

| Target | When fsync returns | When a create, remove or rename returns |
|---|---|---|
| nfs4s3-async-all-merge | in S3 | in S3 |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3-async-all-merge | 10.7 | 2750 | 0.36 | 0.31 | 0.35 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-merge | 12.5 | 3192 | 0.31 | 0.31 | 0.35 | 3 |
| rand-write-buffered | nfs4s3-async-all-merge | 259.5 | 66435 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all-merge | 9.0 | 2298 | 0.43 | 0.34 | 0.82 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all-merge | 15.9 | 4080 | 3.85 | 1.06 | 5.54 | 3 |
| seq-read-j1-cold | nfs4s3-async-all-merge | 286.4 | 286 | 3.49 | 1.70 | 34.34 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-merge | 591.2 | 591 | 1.69 | 1.68 | 1.76 | 3 |
| seq-write-j1 | nfs4s3-async-all-merge | 326.8 | 327 | 0.07 | 0.07 | 0.11 | 3 |

## Timed, in seconds

| Step | nfs4s3-async-all-merge |
|---|---:|
| small-j1-create | 1.931 |
| small-j1-list | 0.505 |
| small-j1-remove | 0.773 |
| number of small files | 1000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all-merge | new | 0.549 |
| nfs4s3-async-all-merge | after the writes | 28.253 |

## Kills and takeovers, in seconds

| Target | What | Seconds |
|---|---|---|
| nfs4s3-async-all-merge | start after a kill | 34.095, 27.172, 27.307 |
| nfs4s3-async-all-merge | standby has its copy | 25.774, 28.493, 26.781 |
| nfs4s3-async-all-merge | standby takes over | 0.545, 0.548, 0.438 |

## Checks

- fsck of nfs4s3-async-all-merge: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 3.4%, largest 7.8%
