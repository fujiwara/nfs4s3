# 20261224-124233-full

- server os: Ubuntu 26.04.1 LTS
- server kernel: 7.0.0-1021-aws
- server instance type: m7gd.xlarge
- server nfs4s3: nfs4s3 v0.0.0
- server nfs4s3-old: commit 
- server fio: fio-3.41
- server zerofs: zerofs 2.3.7

## What an acknowledged change means

Targets are comparable only where this is the same. S3 keeps an object in several zones.

| Target | When fsync returns | When a create, remove or rename returns |
|---|---|---|
| nfs4s3-fuse-async-all | may not be in S3 yet | may not be in S3 yet |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3-fuse-async-all | 0.1 | 13 | 74.50 | 79.17 | 132.64 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-fuse-async-all | 24.0 | 6135 | 0.16 | 0.19 | 0.30 | 3 |
| rand-read-4k-qd16-cold | nfs4s3-fuse-async-all | 61.9 | 15843 | 1.01 | 0.29 | 29.49 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-fuse-async-all | 112.1 | 28708 | 0.56 | 0.30 | 5.01 | 3 |
| rand-read-64k-qd1-cold | nfs4s3-fuse-async-all | 1.1 | 18 | 57.09 | 61.08 | 113.77 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-fuse-async-all | 356.4 | 5703 | 0.17 | 0.14 | 0.45 | 3 |
| rand-read-64k-qd16-cold | nfs4s3-fuse-async-all | 742.3 | 11876 | 1.35 | 0.41 | 34.34 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-fuse-async-all | 1126.1 | 18017 | 0.89 | 0.40 | 8.22 | 3 |
| rand-write-buffered | nfs4s3-fuse-async-all | 100.2 | 25652 | 0.04 | 0.00 | 0.01 | 3 |
| rand-write-fsync-j1 | nfs4s3-fuse-async-all | 53.9 | 13810 | 0.07 | 0.05 | 0.12 | 3 |
| rand-write-fsync-j16 | nfs4s3-fuse-async-all | 56.0 | 14327 | 1.10 | 0.09 | 9.11 | 3 |
| seq-read-j1-cold | nfs4s3-fuse-async-all | 269.4 | 269 | 3.71 | 0.74 | 45.88 | 1 |
| seq-read-j1-warm | nfs4s3-fuse-async-all | 358.3 | 358 | 2.79 | 3.29 | 3.82 | 3 |
| seq-read-j4-cold | nfs4s3-fuse-async-all | 448.8 | 449 | 8.56 | 1.66 | 76.02 | 1 |
| seq-read-j4-warm | nfs4s3-fuse-async-all | 367.3 | 367 | 10.63 | 12.78 | 16.06 | 3 |
| seq-write-j1 | nfs4s3-fuse-async-all | 277.1 | 277 | 3.37 | 0.33 | 107.48 | 3 |
| seq-write-j4 | nfs4s3-fuse-async-all | 275.0 | 275 | 14.07 | 0.35 | 221.25 | 3 |

## Timed, in seconds

| Step | nfs4s3-fuse-async-all |
|---|---:|
| small-j1-create | 8.537 |
| small-j1-list | 0.897 |
| small-j1-remove | 13.603 |
| small-j8-create | 5.991 |
| small-j8-list | 1.018 |
| small-j8-remove | 12.645 |
| tree-unpack | 172.960 |
| tree-git-add | 191.444 |
| tree-git-status | 8.650 |
| tree-remove | 233.973 |
| number of small files | 10000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-fuse-async-all | new | 0.677 |
| nfs4s3-fuse-async-all | after the writes | 8.665 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-fuse-async-all |
|---|---:|
| rand-read-4k-qd1-cold | 1104 |
| rand-read-4k-qd1-warm | 2312 |
| rand-read-4k-qd16-cold | 2289 |
| rand-read-4k-qd16-warm | 2312 |
| rand-read-64k-qd1-cold | 1567 |
| rand-read-64k-qd1-warm | 2312 |
| rand-read-64k-qd16-cold | 2287 |
| rand-read-64k-qd16-warm | 2360 |
| rand-write-buffered | 1152 |
| rand-write-fsync-j1 | 1290 |
| rand-write-fsync-j16 | 1378 |
| seq-read-j1-cold | 2277 |
| seq-read-j1-warm | 2280 |
| seq-read-j4-cold | 2286 |
| seq-read-j4-warm | 2305 |
| seq-write-j1 | 1544 |
| seq-write-j4 | 1454 |
| the run | 2360 |

## Checks

- fsck of nfs4s3-fuse-async-all: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 1.7%, largest 66.9%
