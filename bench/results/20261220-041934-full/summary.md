# 20261220-041934-full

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
| rand-read-4k-qd1-cold | nfs4s3-async-all | 0.1 | 14 | 69.69 | 74.97 | 119.01 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all | 11.7 | 2999 | 0.33 | 0.33 | 0.37 | 3 |
| rand-read-4k-qd16-cold | nfs4s3-async-all | 25.4 | 6500 | 2.46 | 1.12 | 35.91 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all | 39.5 | 10103 | 1.58 | 1.30 | 5.01 | 3 |
| rand-read-64k-qd1-cold | nfs4s3-async-all | 1.5 | 24 | 40.89 | 37.49 | 95.94 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all | 137.5 | 2200 | 0.45 | 0.45 | 0.52 | 3 |
| rand-read-64k-qd16-cold | nfs4s3-async-all | 377.5 | 6040 | 2.65 | 1.30 | 36.44 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all | 551.3 | 8820 | 1.81 | 1.48 | 5.80 | 3 |
| rand-write-buffered | nfs4s3-async-all | 266.6 | 68252 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all | 9.3 | 2372 | 0.42 | 0.34 | 0.63 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all | 17.3 | 4432 | 3.36 | 1.03 | 5.47 | 3 |
| seq-read-j1-cold | nfs4s3-async-all | 282.6 | 283 | 3.54 | 1.70 | 32.90 | 1 |
| seq-read-j1-warm | nfs4s3-async-all | 584.1 | 584 | 1.71 | 1.68 | 1.76 | 3 |
| seq-read-j4-cold | nfs4s3-async-all | 545.3 | 545 | 7.11 | 5.08 | 57.41 | 1 |
| seq-read-j4-warm | nfs4s3-async-all | 591.7 | 592 | 6.75 | 6.78 | 11.86 | 3 |
| seq-write-j1 | nfs4s3-async-all | 268.8 | 269 | 3.16 | 0.08 | 27.39 | 3 |
| seq-write-j4 | nfs4s3-async-all | 272.0 | 272 | 12.29 | 0.09 | 87.56 | 3 |

## Timed, in seconds

| Step | nfs4s3-async-all |
|---|---:|
| small-j1-create | 16.820 |
| small-j1-list | 4.004 |
| small-j1-remove | 7.281 |
| small-j8-create | 9.137 |
| small-j8-list | 3.224 |
| small-j8-remove | 7.200 |
| tree-unpack | 223.803 |
| tree-git-add | 514.969 |
| tree-git-status | 17.497 |
| tree-remove | 147.923 |
| number of small files | 10000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all | new | 0.658 |
| nfs4s3-async-all | after the writes | 37.219 |

## Checks

- fsck of nfs4s3-async-all: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 3.0%, largest 63.7%
