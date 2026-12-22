# 20261222-150514-ab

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
| rand-read-4k-qd1-cold | nfs4s3-async-all | 0.1 | 15 | 66.14 | 79.17 | 139.46 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all | 9.8 | 2519 | 0.40 | 0.40 | 0.44 | 3 |
| rand-read-4k-qd16-cold | nfs4s3-async-all | 36.0 | 9219 | 1.73 | 1.45 | 5.34 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all | 39.2 | 10032 | 1.59 | 1.34 | 4.88 | 3 |
| rand-read-64k-qd1-cold | nfs4s3-async-all | 1.1 | 17 | 57.97 | 67.63 | 137.36 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all | 122.5 | 1961 | 0.51 | 0.51 | 0.58 | 3 |
| rand-read-64k-qd16-cold | nfs4s3-async-all | 551.1 | 8817 | 1.81 | 1.52 | 5.54 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all | 543.0 | 8687 | 1.84 | 1.53 | 5.67 | 3 |
| rand-write-buffered | nfs4s3-async-all | 264.1 | 67621 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all | 8.1 | 2065 | 0.48 | 0.39 | 0.64 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all | 21.1 | 5391 | 2.96 | 1.32 | 5.73 | 3 |
| seq-read-j1-cold | nfs4s3-async-all | 223.3 | 223 | 4.48 | 1.70 | 57.41 | 1 |
| seq-read-j1-warm | nfs4s3-async-all | 591.4 | 591 | 1.69 | 1.68 | 1.74 | 3 |
| seq-read-j4-cold | nfs4s3-async-all | 440.7 | 441 | 8.65 | 3.39 | 89.65 | 1 |
| seq-read-j4-warm | nfs4s3-async-all | 591.6 | 592 | 6.75 | 6.78 | 11.86 | 3 |
| seq-write-j1 | nfs4s3-async-all | 283.3 | 283 | 1.57 | 0.08 | 24.77 | 3 |
| seq-write-j4 | nfs4s3-async-all | 273.9 | 274 | 7.09 | 0.09 | 53.74 | 3 |

## Timed, in seconds

| Step | nfs4s3-async-all |
|---|---:|
| small-j1-create | 4.000 |
| small-j1-list | 0.910 |
| small-j1-remove | 1.668 |
| small-j8-create | 2.535 |
| small-j8-list | 0.160 |
| small-j8-remove | 1.586 |
| tree-unpack | 2.189 |
| tree-git-add | 6.391 |
| tree-git-status | 0.408 |
| tree-remove | 1.609 |
| number of small files | 2000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all | new | 0.731 |
| nfs4s3-async-all | after the writes | 24.809 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all |
|---|---:|
| rand-read-4k-qd1-cold | 2176 |
| rand-read-4k-qd1-warm | 2265 |
| rand-read-4k-qd16-cold | 2187 |
| rand-read-4k-qd16-warm | 2265 |
| rand-read-64k-qd1-cold | 1860 |
| rand-read-64k-qd1-warm | 2265 |
| rand-read-64k-qd16-cold | 2191 |
| rand-read-64k-qd16-warm | 2265 |
| rand-write-buffered | 2521 |
| rand-write-fsync-j1 | 2702 |
| rand-write-fsync-j16 | 2009 |
| seq-read-j1-cold | 2955 |
| seq-read-j1-warm | 4506 |
| seq-read-j4-cold | 2304 |
| seq-read-j4-warm | 2307 |
| seq-write-j1 | 1520 |
| seq-write-j4 | 1366 |
| the run | 4606 |

## Checks

- fsck of nfs4s3-async-all: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 2.6%, largest 9.7%
