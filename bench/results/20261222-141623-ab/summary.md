# 20261222-141623-ab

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
| rand-read-4k-qd1-cold | nfs4s3-async-all | 0.1 | 19 | 51.85 | 52.69 | 133.69 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all | 9.9 | 2541 | 0.39 | 0.39 | 0.44 | 3 |
| rand-read-4k-qd16-cold | nfs4s3-async-all | 40.7 | 10419 | 1.53 | 1.25 | 4.82 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all | 40.4 | 10352 | 1.54 | 1.27 | 4.82 | 3 |
| rand-read-64k-qd1-cold | nfs4s3-async-all | 1.5 | 24 | 42.54 | 37.49 | 113.77 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all | 123.4 | 1974 | 0.51 | 0.51 | 0.58 | 3 |
| rand-read-64k-qd16-cold | nfs4s3-async-all | 561.0 | 8975 | 1.78 | 1.50 | 5.47 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all | 566.7 | 9067 | 1.76 | 1.52 | 5.41 | 3 |
| rand-write-buffered | nfs4s3-async-all | 226.4 | 57955 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all | 8.0 | 2039 | 0.49 | 0.40 | 0.73 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all | 22.0 | 5622 | 2.83 | 1.27 | 5.60 | 3 |
| seq-read-j1-cold | nfs4s3-async-all | 247.5 | 248 | 4.04 | 1.70 | 37.49 | 1 |
| seq-read-j1-warm | nfs4s3-async-all | 591.4 | 591 | 1.69 | 1.70 | 1.73 | 3 |
| seq-read-j4-cold | nfs4s3-async-all | 464.5 | 465 | 7.77 | 3.39 | 73.92 | 1 |
| seq-read-j4-warm | nfs4s3-async-all | 591.6 | 592 | 6.75 | 6.72 | 11.86 | 3 |
| seq-write-j1 | nfs4s3-async-all | 289.1 | 289 | 1.69 | 0.07 | 22.68 | 3 |
| seq-write-j4 | nfs4s3-async-all | 272.3 | 272 | 7.55 | 0.08 | 59.51 | 3 |

## Timed, in seconds

| Step | nfs4s3-async-all |
|---|---:|
| small-j1-create | 3.911 |
| small-j1-list | 0.921 |
| small-j1-remove | 1.585 |
| small-j8-create | 2.532 |
| small-j8-list | 0.135 |
| small-j8-remove | 1.510 |
| tree-unpack | 2.146 |
| tree-git-add | 6.321 |
| tree-git-status | 0.397 |
| tree-remove | 1.521 |
| number of small files | 2000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all | new | 0.861 |
| nfs4s3-async-all | after the writes | 23.420 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all |
|---|---:|
| rand-read-4k-qd1-cold | 1809 |
| rand-read-4k-qd1-warm | 2264 |
| rand-read-4k-qd16-cold | 2177 |
| rand-read-4k-qd16-warm | 2264 |
| rand-read-64k-qd1-cold | 1808 |
| rand-read-64k-qd1-warm | 2264 |
| rand-read-64k-qd16-cold | 2185 |
| rand-read-64k-qd16-warm | 2264 |
| rand-write-buffered | 2503 |
| rand-write-fsync-j1 | 1383 |
| rand-write-fsync-j16 | 2310 |
| seq-read-j1-cold | 4059 |
| seq-read-j1-warm | 4059 |
| seq-read-j4-cold | 2272 |
| seq-read-j4-warm | 2284 |
| seq-write-j1 | 1272 |
| seq-write-j4 | 1286 |
| the run | 4256 |

## Checks

- fsck of nfs4s3-async-all: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 0.7%, largest 6.0%
