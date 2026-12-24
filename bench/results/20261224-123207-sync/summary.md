# 20261224-123207-sync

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
| nfs4s3-fuse | in S3 | in S3 |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3-fuse | 40.5 | 10372 | 0.10 | 0.09 | 0.19 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-fuse | 38.9 | 9958 | 0.10 | 0.09 | 0.20 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-fuse | 117.3 | 30016 | 0.53 | 0.27 | 4.49 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-fuse | 118.4 | 30301 | 0.53 | 0.27 | 4.55 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-fuse | 488.9 | 7823 | 0.13 | 0.12 | 0.21 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-fuse | 478.9 | 7662 | 0.13 | 0.12 | 0.21 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-fuse | 1469.1 | 23504 | 0.68 | 0.34 | 6.72 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-fuse | 1438.7 | 23019 | 0.69 | 0.35 | 6.72 | 1 |
| rand-write-buffered | nfs4s3-fuse | 1239.2 | 317239 | 0.00 | 0.00 | 0.01 | 1 |
| rand-write-fsync-j1 | nfs4s3-fuse | 0.1 | 25 | 40.53 | 39.06 | 80.22 | 1 |
| rand-write-fsync-j16 | nfs4s3-fuse | 0.6 | 162 | 98.34 | 91.75 | 187.70 | 1 |
| seq-read-j1-cold | nfs4s3-fuse | 185.0 | 185 | 5.40 | 0.91 | 48.50 | 1 |
| seq-read-j1-warm | nfs4s3-fuse | 1488.4 | 1488 | 0.66 | 0.55 | 1.86 | 1 |
| seq-read-j4-cold | nfs4s3-fuse | 314.5 | 314 | 10.24 | 1.16 | 177.21 | 1 |
| seq-read-j4-warm | nfs4s3-fuse | 2327.3 | 2327 | 1.61 | 1.34 | 5.60 | 1 |
| seq-write-j1 | nfs4s3-fuse | 152.0 | 152 | 0.85 | 0.33 | 8.85 | 1 |
| seq-write-j4 | nfs4s3-fuse | 202.9 | 203 | 1.10 | 0.31 | 8.85 | 1 |

## Timed, in seconds

| Step | nfs4s3-fuse |
|---|---:|
| small-j1-create | 16.418 |
| small-j1-list | 0.052 |
| small-j1-remove | 8.561 |
| small-j8-create | 5.053 |
| small-j8-list | 0.056 |
| small-j8-remove | 8.470 |
| number of small files | 200 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-fuse | new | 0.671 |
| nfs4s3-fuse | after the writes | 1.557 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-fuse |
|---|---:|
| rand-read-4k-qd1-cold | 313 |
| rand-read-4k-qd1-warm | 314 |
| rand-read-4k-qd16-cold | 328 |
| rand-read-4k-qd16-warm | 325 |
| rand-read-64k-qd1-cold | 309 |
| rand-read-64k-qd1-warm | 325 |
| rand-read-64k-qd16-cold | 336 |
| rand-read-64k-qd16-warm | 343 |
| rand-write-buffered | 296 |
| rand-write-fsync-j1 | 1047 |
| rand-write-fsync-j16 | 88 |
| seq-read-j1-cold | 112 |
| seq-read-j1-warm |  |
| seq-read-j4-cold | 91 |
| seq-read-j4-warm | 325 |
| seq-write-j1 | 1009 |
| seq-write-j4 | 1009 |
| the run | 1069 |

## Checks

- fsck of nfs4s3-fuse: 0 problems
- no job failed
