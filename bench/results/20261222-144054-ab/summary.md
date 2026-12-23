# 20261222-144054-ab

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
| rand-read-4k-qd1-cold | nfs4s3-async-all | 0.1 | 18 | 54.83 | 62.13 | 129.50 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all | 9.8 | 2513 | 0.40 | 0.40 | 0.44 | 3 |
| rand-read-4k-qd16-cold | nfs4s3-async-all | 40.2 | 10292 | 1.55 | 1.29 | 4.75 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all | 40.7 | 10407 | 1.54 | 1.27 | 4.69 | 3 |
| rand-read-64k-qd1-cold | nfs4s3-async-all | 1.6 | 25 | 40.18 | 37.49 | 116.92 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all | 122.1 | 1954 | 0.51 | 0.51 | 0.58 | 3 |
| rand-read-64k-qd16-cold | nfs4s3-async-all | 539.7 | 8635 | 1.85 | 1.53 | 5.67 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all | 559.7 | 8955 | 1.79 | 1.48 | 5.47 | 3 |
| rand-write-buffered | nfs4s3-async-all | 274.9 | 70375 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all | 8.2 | 2099 | 0.47 | 0.39 | 0.69 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all | 19.7 | 5045 | 3.09 | 1.35 | 5.73 | 3 |
| seq-read-j1-cold | nfs4s3-async-all | 244.5 | 244 | 4.09 | 1.70 | 40.63 | 1 |
| seq-read-j1-warm | nfs4s3-async-all | 591.4 | 591 | 1.69 | 1.68 | 1.74 | 3 |
| seq-read-j4-cold | nfs4s3-async-all | 484.7 | 485 | 7.68 | 4.82 | 71.83 | 1 |
| seq-read-j4-warm | nfs4s3-async-all | 591.6 | 592 | 6.75 | 6.78 | 11.86 | 3 |
| seq-write-j1 | nfs4s3-async-all | 292.6 | 293 | 1.41 | 0.08 | 20.58 | 3 |
| seq-write-j4 | nfs4s3-async-all | 277.5 | 278 | 7.41 | 0.09 | 66.85 | 3 |

## Timed, in seconds

| Step | nfs4s3-async-all |
|---|---:|
| small-j1-create | 4.044 |
| small-j1-list | 0.902 |
| small-j1-remove | 1.688 |
| small-j8-create | 2.536 |
| small-j8-list | 0.152 |
| small-j8-remove | 1.717 |
| tree-unpack | 2.206 |
| tree-git-add | 5.811 |
| tree-git-status | 0.447 |
| tree-remove | 1.768 |
| number of small files | 2000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all | new | 0.725 |
| nfs4s3-async-all | after the writes | 24.644 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all |
|---|---:|
| rand-read-4k-qd1-cold | 2181 |
| rand-read-4k-qd1-warm | 2203 |
| rand-read-4k-qd16-cold | 2211 |
| rand-read-4k-qd16-warm | 2203 |
| rand-read-64k-qd1-cold | 1822 |
| rand-read-64k-qd1-warm | 2203 |
| rand-read-64k-qd16-cold | 2179 |
| rand-read-64k-qd16-warm | 2203 |
| rand-write-buffered | 2959 |
| rand-write-fsync-j1 | 1335 |
| rand-write-fsync-j16 | 1799 |
| seq-read-j1-cold | 4184 |
| seq-read-j1-warm | 4184 |
| seq-read-j4-cold | 2188 |
| seq-read-j4-warm | 2218 |
| seq-write-j1 | 1315 |
| seq-write-j4 | 1480 |
| the run | 4184 |

## Checks

- fsck of nfs4s3-async-all: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 0.9%, largest 7.7%
