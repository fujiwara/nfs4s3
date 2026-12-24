# 20261224-134103-full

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
| nfs4s3-fuse-async-all-memlimit | may not be in S3 yet | may not be in S3 yet |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3-fuse-async-all-memlimit | 0.1 | 13 | 76.84 | 81.26 | 121.11 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-fuse-async-all-memlimit | 22.7 | 5819 | 0.17 | 0.20 | 0.33 | 3 |
| rand-read-4k-qd16-cold | nfs4s3-fuse-async-all-memlimit | 60.8 | 15575 | 1.03 | 0.29 | 30.28 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-fuse-async-all-memlimit | 114.3 | 29248 | 0.55 | 0.29 | 4.88 | 3 |
| rand-read-64k-qd1-cold | nfs4s3-fuse-async-all-memlimit | 1.2 | 19 | 51.41 | 50.07 | 113.77 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-fuse-async-all-memlimit | 337.3 | 5396 | 0.18 | 0.15 | 0.46 | 3 |
| rand-read-64k-qd16-cold | nfs4s3-fuse-async-all-memlimit | 743.5 | 11895 | 1.34 | 0.41 | 33.82 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-fuse-async-all-memlimit | 1044.1 | 16706 | 0.96 | 0.44 | 8.98 | 3 |
| rand-write-buffered | nfs4s3-fuse-async-all-memlimit | 100.9 | 25828 | 0.04 | 0.00 | 0.01 | 3 |
| rand-write-fsync-j1 | nfs4s3-fuse-async-all-memlimit | 54.1 | 13841 | 0.07 | 0.05 | 0.11 | 3 |
| rand-write-fsync-j16 | nfs4s3-fuse-async-all-memlimit | 56.2 | 14392 | 1.08 | 0.09 | 10.03 | 3 |
| seq-read-j1-cold | nfs4s3-fuse-async-all-memlimit | 271.7 | 272 | 3.68 | 0.69 | 45.35 | 1 |
| seq-read-j1-warm | nfs4s3-fuse-async-all-memlimit | 361.3 | 361 | 2.76 | 3.33 | 3.85 | 3 |
| seq-read-j4-cold | nfs4s3-fuse-async-all-memlimit | 447.2 | 447 | 8.19 | 1.47 | 73.92 | 1 |
| seq-read-j4-warm | nfs4s3-fuse-async-all-memlimit | 368.1 | 368 | 10.33 | 12.78 | 15.79 | 3 |
| seq-write-j1 | nfs4s3-fuse-async-all-memlimit | 276.8 | 277 | 3.36 | 0.34 | 99.09 | 3 |
| seq-write-j4 | nfs4s3-fuse-async-all-memlimit | 276.5 | 276 | 14.10 | 0.34 | 217.06 | 3 |

## Timed, in seconds

| Step | nfs4s3-fuse-async-all-memlimit |
|---|---:|
| small-j1-create | 8.558 |
| small-j1-list | 0.856 |
| small-j1-remove | 14.663 |
| small-j8-create | 5.495 |
| small-j8-list | 0.899 |
| small-j8-remove | 14.762 |
| tree-unpack | 169.804 |
| tree-git-add | 194.877 |
| tree-git-status | 9.824 |
| tree-remove | 230.425 |
| number of small files | 10000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-fuse-async-all-memlimit | new | 1.506 |
| nfs4s3-fuse-async-all-memlimit | after the writes | 7.766 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-fuse-async-all-memlimit |
|---|---:|
| rand-read-4k-qd1-cold | 1087 |
| rand-read-4k-qd1-warm | 1831 |
| rand-read-4k-qd16-cold | 1774 |
| rand-read-4k-qd16-warm | 1832 |
| rand-read-64k-qd1-cold | 1754 |
| rand-read-64k-qd1-warm | 1848 |
| rand-read-64k-qd16-cold | 1784 |
| rand-read-64k-qd16-warm | 1864 |
| rand-write-buffered | 1141 |
| rand-write-fsync-j1 | 1424 |
| rand-write-fsync-j16 | 1348 |
| seq-read-j1-cold | 1760 |
| seq-read-j1-warm | 1776 |
| seq-read-j4-cold | 1762 |
| seq-read-j4-warm | 1777 |
| seq-write-j1 | 1596 |
| seq-write-j4 | 1440 |
| the run | 1880 |

## Checks

- fsck of nfs4s3-fuse-async-all-memlimit: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 3.0%, largest 66.0%
