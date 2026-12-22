# 20261222-153015-ab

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
| rand-read-4k-qd1-cold | nfs4s3-async-all | 0.1 | 15 | 67.00 | 77.07 | 141.56 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all | 9.7 | 2485 | 0.40 | 0.40 | 0.45 | 3 |
| rand-read-4k-qd16-cold | nfs4s3-async-all | 39.4 | 10088 | 1.59 | 1.32 | 4.88 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all | 38.3 | 9805 | 1.63 | 1.37 | 4.95 | 3 |
| rand-read-64k-qd1-cold | nfs4s3-async-all | 1.2 | 20 | 51.06 | 53.22 | 128.45 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all | 120.1 | 1921 | 0.52 | 0.52 | 0.59 | 3 |
| rand-read-64k-qd16-cold | nfs4s3-async-all | 536.4 | 8582 | 1.86 | 1.55 | 5.73 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all | 538.4 | 8614 | 1.86 | 1.55 | 5.67 | 3 |
| rand-write-buffered | nfs4s3-async-all | 229.2 | 58671 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all | 7.9 | 2035 | 0.49 | 0.41 | 0.65 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all | 19.1 | 4895 | 3.12 | 1.25 | 5.73 | 3 |
| seq-read-j1-cold | nfs4s3-async-all | 234.2 | 234 | 4.27 | 1.70 | 48.50 | 1 |
| seq-read-j1-warm | nfs4s3-async-all | 591.4 | 591 | 1.69 | 1.68 | 1.74 | 3 |
| seq-read-j4-cold | nfs4s3-async-all | 482.8 | 483 | 7.78 | 3.42 | 77.07 | 1 |
| seq-read-j4-warm | nfs4s3-async-all | 591.6 | 592 | 6.75 | 6.78 | 11.86 | 3 |
| seq-write-j1 | nfs4s3-async-all | 246.4 | 246 | 2.12 | 0.07 | 24.77 | 3 |
| seq-write-j4 | nfs4s3-async-all | 271.5 | 272 | 6.90 | 0.09 | 71.83 | 3 |

## Timed, in seconds

| Step | nfs4s3-async-all |
|---|---:|
| small-j1-create | 4.318 |
| small-j1-list | 0.788 |
| small-j1-remove | 1.733 |
| small-j8-create | 2.561 |
| small-j8-list | 0.129 |
| small-j8-remove | 1.585 |
| tree-unpack | 2.315 |
| tree-git-add | 5.009 |
| tree-git-status | 0.417 |
| tree-remove | 1.636 |
| number of small files | 2000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all | new | 0.737 |
| nfs4s3-async-all | after the writes | 24.244 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all |
|---|---:|
| rand-read-4k-qd1-cold | 1801 |
| rand-read-4k-qd1-warm | 2200 |
| rand-read-4k-qd16-cold | 2209 |
| rand-read-4k-qd16-warm | 2200 |
| rand-read-64k-qd1-cold | 2179 |
| rand-read-64k-qd1-warm | 2200 |
| rand-read-64k-qd16-cold | 2178 |
| rand-read-64k-qd16-warm | 2201 |
| rand-write-buffered | 2584 |
| rand-write-fsync-j1 | 2823 |
| rand-write-fsync-j16 | 2136 |
| seq-read-j1-cold | 4267 |
| seq-read-j1-warm | 4267 |
| seq-read-j4-cold | 2160 |
| seq-read-j4-warm | 2214 |
| seq-write-j1 | 1333 |
| seq-write-j4 | 1323 |
| the run | 4427 |

## Checks

- fsck of nfs4s3-async-all: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 0.4%, largest 9.7%
