# 20261219-163511-writes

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
| rand-read-4k-qd1-cold | nfs4s3-async-all-inline900 | 12.3 | 3160 | 0.32 | 0.28 | 0.35 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all-merge | 10.1 | 2587 | 0.39 | 0.32 | 0.37 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-inline900 | 14.0 | 3594 | 0.28 | 0.28 | 0.32 | 3 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-merge | 12.4 | 3172 | 0.31 | 0.31 | 0.35 | 3 |
| rand-write-buffered | nfs4s3-async-all-inline900 | 214.5 | 54911 | 0.02 | 0.00 | 0.00 | 3 |
| rand-write-buffered | nfs4s3-async-all-merge | 247.7 | 63417 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all-inline900 | 11.1 | 2852 | 0.34 | 0.31 | 0.75 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all-merge | 8.8 | 2250 | 0.44 | 0.34 | 0.77 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all-inline900 | 40.5 | 10361 | 1.53 | 0.64 | 5.21 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all-merge | 17.1 | 4371 | 3.49 | 1.11 | 5.08 | 3 |
| seq-read-j1-cold | nfs4s3-async-all-inline900 | 252.5 | 253 | 3.96 | 1.70 | 34.87 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-merge | 266.2 | 266 | 3.75 | 1.70 | 36.96 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-inline900 | 591.2 | 591 | 1.69 | 1.70 | 1.74 | 3 |
| seq-read-j1-warm | nfs4s3-async-all-merge | 591.2 | 591 | 1.69 | 1.68 | 1.76 | 3 |
| seq-write-j1 | nfs4s3-async-all-inline900 | 282.7 | 283 | 0.08 | 0.07 | 0.11 | 3 |
| seq-write-j1 | nfs4s3-async-all-merge | 251.7 | 252 | 0.08 | 0.07 | 0.12 | 3 |

## Timed, in seconds

| Step | nfs4s3-async-all-inline900 | nfs4s3-async-all-merge |
|---|---:|---:|
| small-j1-create | 2.381 | 2.541 |
| small-j1-list | 0.249 | 0.360 |
| small-j1-remove | 2.965 | 3.999 |
| number of small files | 1000 | 1000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all-inline900 | new | 0.655 |
| nfs4s3-async-all-inline900 | after the writes | 3.346 |
| nfs4s3-async-all-merge | new | 0.658 |
| nfs4s3-async-all-merge | after the writes | 51.442 |

## Checks

- fsck of nfs4s3-async-all-inline900: 0 problems
- fsck of nfs4s3-async-all-merge: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 4.0%, largest 9.1%
