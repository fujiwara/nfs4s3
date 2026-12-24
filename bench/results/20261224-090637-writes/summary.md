# 20261224-090637-writes

- server os: Ubuntu 26.04.1 LTS
- server kernel: 7.0.0-1021-aws
- server instance type: m7gd.xlarge
- server nfs4s3: nfs4s3 v0.0.0
- server nfs4s3-old: commit 
- server fio: fio-3.41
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
| nfs4s3-async-all-inline900 | may not be in S3 yet | may not be in S3 yet |
| nfs4s3-async-all-merge | may not be in S3 yet | may not be in S3 yet |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3-async-all-inline900 | 13.0 | 3337 | 0.30 | 0.26 | 0.31 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all-merge | 12.0 | 3063 | 0.33 | 0.27 | 0.33 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-inline900 | 14.8 | 3784 | 0.26 | 0.26 | 0.31 | 3 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-merge | 14.7 | 3755 | 0.27 | 0.26 | 0.31 | 3 |
| rand-write-buffered | nfs4s3-async-all-inline900 | 222.1 | 56858 | 0.02 | 0.00 | 0.00 | 3 |
| rand-write-buffered | nfs4s3-async-all-merge | 222.0 | 56834 | 0.02 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all-inline900 | 13.7 | 3511 | 0.28 | 0.25 | 0.32 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all-merge | 13.4 | 3422 | 0.29 | 0.26 | 0.35 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all-inline900 | 60.1 | 15373 | 1.02 | 0.44 | 2.28 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all-merge | 58.7 | 15016 | 1.05 | 0.44 | 2.47 | 3 |
| seq-read-j1-cold | nfs4s3-async-all-inline900 | 253.6 | 254 | 3.94 | 1.70 | 40.11 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-merge | 252.7 | 253 | 3.95 | 1.70 | 41.16 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-inline900 | 591.2 | 591 | 1.69 | 1.68 | 1.74 | 3 |
| seq-read-j1-warm | nfs4s3-async-all-merge | 591.2 | 591 | 1.69 | 1.68 | 1.76 | 3 |
| seq-write-j1 | nfs4s3-async-all-inline900 | 271.9 | 272 | 0.07 | 0.07 | 0.10 | 3 |
| seq-write-j1 | nfs4s3-async-all-merge | 255.9 | 256 | 0.07 | 0.07 | 0.09 | 3 |

## Timed, in seconds

| Step | nfs4s3-async-all-inline900 | nfs4s3-async-all-merge |
|---|---:|---:|
| small-j1-create | 1.695 | 1.750 |
| small-j1-list | 0.235 | 0.296 |
| small-j1-remove | 0.488 | 0.666 |
| number of small files | 1000 | 1000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all-inline900 | new | 0.656 |
| nfs4s3-async-all-inline900 | after the writes | 1.843 |
| nfs4s3-async-all-merge | new | 0.671 |
| nfs4s3-async-all-merge | after the writes | 1.973 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all-inline900 | nfs4s3-async-all-merge |
|---|---:|---:|
| rand-read-4k-qd1-cold | 2131 | 2142 |
| rand-read-4k-qd1-warm | 2137 | 2136 |
| rand-write-buffered | 1544 | 1536 |
| rand-write-fsync-j1 | 1440 | 1228 |
| rand-write-fsync-j16 | 1253 | 1247 |
| seq-read-j1-cold | 1345 | 1475 |
| seq-read-j1-warm | 2134 | 2126 |
| seq-write-j1 | 1160 | 1090 |
| the run | 2137 | 2142 |

## Kills and takeovers, in seconds

| Target | What | Seconds |
|---|---|---|
| nfs4s3-async-all-inline900 | start after a kill | 2.820, 1.950, 1.949 |
| nfs4s3-async-all-inline900 | standby has its copy | 1.722, 1.732, 1.737 |
| nfs4s3-async-all-inline900 | standby takes over | 0.545, 0.543, 0.544 |
| nfs4s3-async-all-merge | start after a kill | 2.954, 1.976, 1.973 |
| nfs4s3-async-all-merge | standby has its copy | 1.732, 1.747, 1.745 |
| nfs4s3-async-all-merge | standby takes over | 0.552, 0.551, 0.552 |

## Checks

- fsck of nfs4s3-async-all-inline900: 0 problems
- fsck of nfs4s3-async-all-merge: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 1.5%, largest 8.0%
