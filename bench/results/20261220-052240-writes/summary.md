# 20261220-052240-writes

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
| nfs4s3-async-all-inline900 | in S3 | in S3 |
| nfs4s3-async-all-merge | in S3 | in S3 |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3-async-all-inline900 | 12.8 | 3266 | 0.31 | 0.28 | 0.34 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all-merge | 10.6 | 2705 | 0.37 | 0.31 | 0.37 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-inline900 | 14.2 | 3638 | 0.27 | 0.27 | 0.32 | 3 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-merge | 12.3 | 3137 | 0.32 | 0.32 | 0.35 | 3 |
| rand-write-buffered | nfs4s3-async-all-inline900 | 228.0 | 58362 | 0.02 | 0.00 | 0.00 | 3 |
| rand-write-buffered | nfs4s3-async-all-merge | 245.1 | 62734 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all-inline900 | 11.2 | 2872 | 0.34 | 0.31 | 0.71 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all-merge | 9.0 | 2303 | 0.43 | 0.34 | 0.82 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all-inline900 | 41.8 | 10709 | 1.48 | 0.69 | 5.14 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all-merge | 17.4 | 4467 | 3.57 | 1.27 | 5.80 | 3 |
| seq-read-j1-cold | nfs4s3-async-all-inline900 | 300.9 | 301 | 3.32 | 1.70 | 21.36 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-merge | 283.7 | 284 | 3.52 | 1.70 | 29.75 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-inline900 | 591.2 | 591 | 1.69 | 1.68 | 1.74 | 3 |
| seq-read-j1-warm | nfs4s3-async-all-merge | 591.2 | 591 | 1.69 | 1.68 | 1.74 | 3 |
| seq-write-j1 | nfs4s3-async-all-inline900 | 318.2 | 318 | 0.07 | 0.07 | 0.09 | 3 |
| seq-write-j1 | nfs4s3-async-all-merge | 280.1 | 280 | 0.07 | 0.07 | 0.11 | 3 |

## Timed, in seconds

| Step | nfs4s3-async-all-inline900 | nfs4s3-async-all-merge |
|---|---:|---:|
| small-j1-create | 1.643 | 2.050 |
| small-j1-list | 0.244 | 0.354 |
| small-j1-remove | 0.573 | 0.756 |
| number of small files | 1000 | 1000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all-inline900 | new | 0.550 |
| nfs4s3-async-all-inline900 | after the writes | 1.633 |
| nfs4s3-async-all-merge | new | 1.122 |
| nfs4s3-async-all-merge | after the writes | 29.666 |

## Kills and takeovers, in seconds

| Target | What | Seconds |
|---|---|---|
| nfs4s3-async-all-inline900 | start after a kill | 2.605, 1.633, 1.632 |
| nfs4s3-async-all-inline900 | standby has its copy | 1.686, 1.518, 1.519 |
| nfs4s3-async-all-inline900 | standby takes over | 0.438, 0.544, 0.437 |
| nfs4s3-async-all-merge | start after a kill | 37.522, 28.271, 27.959 |
| nfs4s3-async-all-merge | standby has its copy | 26.405 |
| nfs4s3-async-all-merge | standby takes over | 0.547 |

## Checks

- fsck of nfs4s3-async-all-inline900: 0 problems
- fsck of nfs4s3-async-all-merge: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 3.3%, largest 7.2%
