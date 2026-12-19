# 20261219-151751-full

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
| rand-read-4k-qd1-cold | nfs4s3-async-all | 0.0 | 11 | 93.27 | 95.94 | 149.95 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all | 11.6 | 2967 | 0.34 | 0.33 | 0.37 | 3 |
| rand-read-4k-qd16-cold | nfs4s3-async-all | 24.6 | 6302 | 2.54 | 1.12 | 36.96 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all | 36.8 | 9422 | 1.70 | 1.38 | 5.41 | 3 |
| rand-read-64k-qd1-cold | nfs4s3-async-all | 0.8 | 14 | 73.87 | 79.17 | 126.35 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all | 135.0 | 2160 | 0.46 | 0.46 | 0.54 | 3 |
| rand-read-64k-qd16-cold | nfs4s3-async-all | 335.1 | 5362 | 2.98 | 1.40 | 37.49 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all | 517.7 | 8283 | 1.93 | 1.58 | 6.13 | 3 |
| rand-write-buffered | nfs4s3-async-all | 228.9 | 58589 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all | 9.0 | 2300 | 0.43 | 0.34 | 0.63 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all | 16.3 | 4165 | 3.62 | 1.04 | 5.34 | 3 |
| seq-read-j1-cold | nfs4s3-async-all | 270.1 | 270 | 3.70 | 1.70 | 37.49 | 1 |
| seq-read-j1-warm | nfs4s3-async-all | 591.7 | 592 | 1.69 | 1.68 | 1.76 | 3 |
| seq-read-j4-cold | nfs4s3-async-all | 450.1 | 450 | 8.74 | 3.42 | 81.26 | 1 |
| seq-read-j4-warm | nfs4s3-async-all | 591.7 | 592 | 6.76 | 6.78 | 11.86 | 3 |
| seq-write-j1 | nfs4s3-async-all | 278.4 | 278 | 3.02 | 0.09 | 21.10 | 3 |
| seq-write-j4 | nfs4s3-async-all | 263.4 | 263 | 12.12 | 0.11 | 103.28 | 3 |

## Timed, in seconds

| Step | nfs4s3-async-all |
|---|---:|
| small-j1-create | 36.295 |
| small-j1-list | 10.918 |
| small-j1-remove | 11.262 |
| small-j8-create | 29.155 |
| small-j8-list | 8.454 |
| small-j8-remove | 11.828 |
| tree-unpack | 505.633 |
| tree-git-add | 714.323 |
| tree-git-status | 18.058 |
| tree-remove | 190.303 |
| number of small files | 10000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all | new | 0.659 |
| nfs4s3-async-all | after the writes | 62.408 |

## Checks

- fsck of nfs4s3-async-all: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 5.9%, largest 63.3%
