# 20261223-015745-ab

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
| nfs4s3-async-all | may not be in S3 yet | may not be in S3 yet |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3-async-all | 0.0 | 12 | 80.07 | 93.85 | 166.72 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all | 9.8 | 2518 | 0.40 | 0.40 | 0.44 | 3 |
| rand-read-4k-qd16-cold | nfs4s3-async-all | 38.9 | 9959 | 1.61 | 1.34 | 4.88 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all | 38.9 | 9946 | 1.61 | 1.34 | 4.88 | 3 |
| rand-read-64k-qd1-cold | nfs4s3-async-all | 0.8 | 12 | 81.75 | 94.90 | 179.31 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all | 122.1 | 1953 | 0.51 | 0.51 | 0.58 | 3 |
| rand-read-64k-qd16-cold | nfs4s3-async-all | 543.9 | 8702 | 1.84 | 1.53 | 5.60 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all | 536.1 | 8577 | 1.86 | 1.55 | 5.67 | 3 |
| rand-write-buffered | nfs4s3-async-all | 227.8 | 58312 | 0.02 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all | 8.1 | 2068 | 0.48 | 0.40 | 0.67 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all | 20.5 | 5260 | 3.03 | 1.12 | 5.41 | 3 |
| seq-read-j1-cold | nfs4s3-async-all | 208.8 | 209 | 4.79 | 1.70 | 62.13 | 1 |
| seq-read-j1-warm | nfs4s3-async-all | 591.4 | 591 | 1.69 | 1.68 | 1.76 | 3 |
| seq-read-j4-cold | nfs4s3-async-all | 377.0 | 377 | 10.16 | 3.42 | 104.33 | 1 |
| seq-read-j4-warm | nfs4s3-async-all | 591.6 | 592 | 6.75 | 6.78 | 11.86 | 3 |
| seq-write-j1 | nfs4s3-async-all | 245.7 | 246 | 2.08 | 0.07 | 36.44 | 3 |
| seq-write-j4 | nfs4s3-async-all | 270.2 | 270 | 8.43 | 0.09 | 95.94 | 3 |

## Timed, in seconds

| Step | nfs4s3-async-all |
|---|---:|
| small-j1-create | 4.375 |
| small-j1-list | 0.793 |
| small-j1-remove | 1.819 |
| small-j8-create | 2.546 |
| small-j8-list | 0.139 |
| small-j8-remove | 1.603 |
| tree-unpack | 2.275 |
| tree-git-add | 5.411 |
| tree-git-status | 0.419 |
| tree-remove | 1.712 |
| number of small files | 2000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all | new | 0.732 |
| nfs4s3-async-all | after the writes | 24.789 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all |
|---|---:|
| rand-read-4k-qd1-cold | 2179 |
| rand-read-4k-qd1-warm | 2189 |
| rand-read-4k-qd16-cold | 2203 |
| rand-read-4k-qd16-warm | 2189 |
| rand-read-64k-qd1-cold | 2179 |
| rand-read-64k-qd1-warm | 2189 |
| rand-read-64k-qd16-cold | 2184 |
| rand-read-64k-qd16-warm | 2189 |
| rand-write-buffered | 2982 |
| rand-write-fsync-j1 | 1345 |
| rand-write-fsync-j16 | 2320 |
| seq-read-j1-cold | 2179 |
| seq-read-j1-warm | 2190 |
| seq-read-j4-cold | 2218 |
| seq-read-j4-warm | 2219 |
| seq-write-j1 | 1296 |
| seq-write-j4 | 1345 |
| the run | 2982 |

## Checks

- fsck of nfs4s3-async-all: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 0.4%, largest 7.4%
