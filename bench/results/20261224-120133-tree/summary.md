# 20261224-120133-tree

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
| nfs4s3-async-all-merge | may not be in S3 yet | may not be in S3 yet |
| nfs4s3-async-all-nomerge | may not be in S3 yet | may not be in S3 yet |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3-async-all-merge | 14.3 | 3657 | 0.27 | 0.27 | 0.31 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all-nomerge | 13.6 | 3492 | 0.29 | 0.28 | 0.33 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-merge | 14.3 | 3664 | 0.27 | 0.27 | 0.31 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-nomerge | 13.8 | 3545 | 0.28 | 0.28 | 0.32 | 1 |
| rand-write-buffered | nfs4s3-async-all-merge | 409.5 | 104837 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-async-all-nomerge | 410.9 | 105184 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-all-merge | 15.1 | 3876 | 0.25 | 0.25 | 0.31 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-all-nomerge | 15.4 | 3931 | 0.25 | 0.24 | 0.29 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-merge | 196.3 | 196 | 5.08 | 1.70 | 66.85 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-nomerge | 153.7 | 154 | 6.50 | 1.71 | 61.60 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-merge | 581.8 | 582 | 1.71 | 1.70 | 2.11 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-nomerge | 581.8 | 582 | 1.71 | 1.68 | 2.67 | 1 |
| seq-write-j1 | nfs4s3-async-all-merge | 452.3 | 452 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j1 | nfs4s3-async-all-nomerge | 453.9 | 454 | 0.07 | 0.07 | 0.09 | 1 |

## Timed, in seconds

| Step | nfs4s3-async-all-merge | nfs4s3-async-all-nomerge |
|---|---:|---:|
| small-j1-create | 0.706 | 0.706 |
| small-j1-list | 0.041 | 0.036 |
| small-j1-remove | 0.107 | 0.103 |
| kept-unpack | 273.315 | 214.994 |
| kept-read-cold | 15.456 | 33.181 |
| kept-read-warm | 12.385 | 13.887 |
| number of small files | 200 | 200 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all-merge | new | 0.666 |
| nfs4s3-async-all-merge | after the writes | 3.084 |
| nfs4s3-async-all-nomerge | new | 0.654 |
| nfs4s3-async-all-nomerge | after the writes | 2.900 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all-merge | nfs4s3-async-all-nomerge |
|---|---:|---:|
| rand-read-4k-qd1-cold | 315 | 298 |
| rand-read-4k-qd1-warm | 312 | 298 |
| rand-write-buffered | 142 | 115 |
| rand-write-fsync-j1 | 818 | 788 |
| seq-read-j1-cold | 169 | 182 |
| seq-read-j1-warm |  | 310 |
| seq-write-j1 | 664 | 260 |
| the run | 2558 | 3064 |

## Checks

- fsck of nfs4s3-async-all-merge: 0 problems
- fsck of nfs4s3-async-all-nomerge: 0 problems
- no job failed
