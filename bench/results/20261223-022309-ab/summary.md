# 20261223-022309-ab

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
| rand-read-4k-qd1-cold | nfs4s3-async-all | 0.1 | 14 | 73.49 | 86.51 | 160.43 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all | 12.0 | 3066 | 0.33 | 0.33 | 0.37 | 3 |
| rand-read-4k-qd16-cold | nfs4s3-async-all | 105.6 | 27024 | 0.59 | 0.55 | 1.32 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all | 105.4 | 26977 | 0.59 | 0.56 | 1.30 | 3 |
| rand-read-64k-qd1-cold | nfs4s3-async-all | 0.9 | 14 | 73.18 | 87.56 | 154.14 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all | 141.4 | 2263 | 0.44 | 0.44 | 0.51 | 3 |
| rand-read-64k-qd16-cold | nfs4s3-async-all | 590.4 | 9446 | 1.69 | 1.68 | 1.84 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all | 590.4 | 9445 | 1.69 | 1.68 | 1.84 | 3 |
| rand-write-buffered | nfs4s3-async-all | 263.2 | 67384 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all | 9.2 | 2343 | 0.42 | 0.35 | 0.63 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all | 19.0 | 4868 | 3.11 | 0.72 | 3.75 | 3 |
| seq-read-j1-cold | nfs4s3-async-all | 220.7 | 221 | 4.53 | 1.70 | 52.69 | 1 |
| seq-read-j1-warm | nfs4s3-async-all | 591.4 | 591 | 1.69 | 1.68 | 1.76 | 3 |
| seq-read-j4-cold | nfs4s3-async-all | 390.4 | 390 | 9.05 | 3.39 | 88.60 | 1 |
| seq-read-j4-warm | nfs4s3-async-all | 591.6 | 592 | 6.75 | 6.78 | 11.86 | 3 |
| seq-write-j1 | nfs4s3-async-all | 239.2 | 239 | 2.17 | 0.07 | 28.70 | 3 |
| seq-write-j4 | nfs4s3-async-all | 267.2 | 267 | 7.58 | 0.08 | 74.97 | 3 |

## Timed, in seconds

| Step | nfs4s3-async-all |
|---|---:|
| small-j1-create | 3.725 |
| small-j1-list | 0.699 |
| small-j1-remove | 1.435 |
| small-j8-create | 1.969 |
| small-j8-list | 0.116 |
| small-j8-remove | 1.401 |
| tree-unpack | 1.945 |
| tree-git-add | 4.666 |
| tree-git-status | 0.348 |
| tree-remove | 1.448 |
| number of small files | 2000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all | new | 0.624 |
| nfs4s3-async-all | after the writes | 24.906 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all |
|---|---:|
| rand-read-4k-qd1-cold | 2177 |
| rand-read-4k-qd1-warm | 2197 |
| rand-read-4k-qd16-cold | 2209 |
| rand-read-4k-qd16-warm | 2197 |
| rand-read-64k-qd1-cold | 1822 |
| rand-read-64k-qd1-warm | 2197 |
| rand-read-64k-qd16-cold | 2180 |
| rand-read-64k-qd16-warm | 2197 |
| rand-write-buffered | 2745 |
| rand-write-fsync-j1 | 1135 |
| rand-write-fsync-j16 | 2429 |
| seq-read-j1-cold | 2174 |
| seq-read-j1-warm | 2195 |
| seq-read-j4-cold | 2205 |
| seq-read-j4-warm | 2206 |
| seq-write-j1 | 1271 |
| seq-write-j4 | 1275 |
| the run | 2990 |

## Checks

- fsck of nfs4s3-async-all: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 0.5%, largest 8.3%
