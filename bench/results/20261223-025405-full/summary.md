# 20261223-025405-full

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
| rand-read-4k-qd1-cold | nfs4s3-async-all | 0.0 | 11 | 91.93 | 95.94 | 154.14 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all | 11.8 | 3018 | 0.33 | 0.33 | 0.37 | 3 |
| rand-read-4k-qd16-cold | nfs4s3-async-all | 52.4 | 13417 | 1.19 | 0.59 | 33.82 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all | 98.8 | 25283 | 0.63 | 0.60 | 1.35 | 3 |
| rand-read-64k-qd1-cold | nfs4s3-async-all | 0.8 | 13 | 75.76 | 82.31 | 139.46 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all | 139.8 | 2237 | 0.45 | 0.45 | 0.51 | 3 |
| rand-read-64k-qd16-cold | nfs4s3-async-all | 377.5 | 6039 | 2.65 | 1.68 | 36.96 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all | 590.3 | 9444 | 1.69 | 1.68 | 1.97 | 3 |
| rand-write-buffered | nfs4s3-async-all | 267.7 | 68536 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all | 9.0 | 2302 | 0.43 | 0.35 | 0.61 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all | 16.8 | 4289 | 3.72 | 0.72 | 2.93 | 3 |
| seq-read-j1-cold | nfs4s3-async-all | 225.5 | 225 | 4.43 | 1.70 | 52.17 | 1 |
| seq-read-j1-warm | nfs4s3-async-all | 591.6 | 592 | 1.69 | 1.68 | 1.76 | 3 |
| seq-read-j4-cold | nfs4s3-async-all | 443.3 | 443 | 8.44 | 3.39 | 81.26 | 1 |
| seq-read-j4-warm | nfs4s3-async-all | 591.7 | 592 | 6.75 | 6.78 | 11.86 | 3 |
| seq-write-j1 | nfs4s3-async-all | 240.4 | 240 | 3.51 | 0.09 | 26.35 | 3 |
| seq-write-j4 | nfs4s3-async-all | 266.3 | 266 | 12.43 | 0.11 | 112.72 | 3 |

## Timed, in seconds

| Step | nfs4s3-async-all |
|---|---:|
| small-j1-create | 17.308 |
| small-j1-list | 3.584 |
| small-j1-remove | 7.049 |
| small-j8-create | 8.066 |
| small-j8-list | 2.907 |
| small-j8-remove | 6.903 |
| tree-unpack | 228.492 |
| tree-git-add | 525.774 |
| tree-git-status | 8.255 |
| tree-remove | 146.529 |
| number of small files | 10000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all | new | 0.623 |
| nfs4s3-async-all | after the writes | 46.822 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all |
|---|---:|
| rand-read-4k-qd1-cold | 3252 |
| rand-read-4k-qd1-warm | 2342 |
| rand-read-4k-qd16-cold | 2958 |
| rand-read-4k-qd16-warm | 2321 |
| rand-read-64k-qd1-cold | 2974 |
| rand-read-64k-qd1-warm | 2321 |
| rand-read-64k-qd16-cold | 3463 |
| rand-read-64k-qd16-warm | 2321 |
| rand-write-buffered | 3717 |
| rand-write-fsync-j1 | 4552 |
| rand-write-fsync-j16 | 2930 |
| seq-read-j1-cold | 3539 |
| seq-read-j1-warm | 2332 |
| seq-read-j4-cold | 4679 |
| seq-read-j4-warm | 2388 |
| seq-write-j1 | 1371 |
| seq-write-j4 | 1494 |
| the run | 4854 |

## Checks

- fsck of nfs4s3-async-all: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 2.4%, largest 58.5%
