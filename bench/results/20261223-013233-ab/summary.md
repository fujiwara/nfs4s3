# 20261223-013233-ab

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
| rand-read-4k-qd1-cold | nfs4s3-async-all | 0.1 | 13 | 76.07 | 90.70 | 158.33 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all | 11.9 | 3056 | 0.33 | 0.33 | 0.37 | 3 |
| rand-read-4k-qd16-cold | nfs4s3-async-all | 102.9 | 26332 | 0.61 | 0.58 | 1.34 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all | 103.8 | 26564 | 0.60 | 0.57 | 1.32 | 3 |
| rand-read-64k-qd1-cold | nfs4s3-async-all | 0.9 | 14 | 70.89 | 83.36 | 158.33 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all | 140.5 | 2248 | 0.44 | 0.44 | 0.51 | 3 |
| rand-read-64k-qd16-cold | nfs4s3-async-all | 590.4 | 9445 | 1.69 | 1.68 | 1.86 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all | 590.4 | 9445 | 1.69 | 1.68 | 1.91 | 3 |
| rand-write-buffered | nfs4s3-async-all | 269.1 | 68892 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all | 8.8 | 2262 | 0.44 | 0.36 | 0.63 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all | 19.6 | 5011 | 3.16 | 0.70 | 2.67 | 3 |
| seq-read-j1-cold | nfs4s3-async-all | 219.4 | 219 | 4.56 | 1.70 | 51.64 | 1 |
| seq-read-j1-warm | nfs4s3-async-all | 591.4 | 591 | 1.69 | 1.68 | 1.74 | 3 |
| seq-read-j4-cold | nfs4s3-async-all | 407.9 | 408 | 8.85 | 3.39 | 99.09 | 1 |
| seq-read-j4-warm | nfs4s3-async-all | 591.6 | 592 | 6.75 | 6.78 | 11.86 | 3 |
| seq-write-j1 | nfs4s3-async-all | 281.9 | 282 | 1.67 | 0.07 | 24.77 | 3 |
| seq-write-j4 | nfs4s3-async-all | 271.3 | 271 | 6.98 | 0.08 | 78.12 | 3 |

## Timed, in seconds

| Step | nfs4s3-async-all |
|---|---:|
| small-j1-create | 3.768 |
| small-j1-list | 0.680 |
| small-j1-remove | 1.430 |
| small-j8-create | 1.959 |
| small-j8-list | 0.112 |
| small-j8-remove | 1.378 |
| tree-unpack | 1.937 |
| tree-git-add | 5.195 |
| tree-git-status | 0.348 |
| tree-remove | 1.685 |
| number of small files | 2000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all | new | 0.734 |
| nfs4s3-async-all | after the writes | 26.829 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all |
|---|---:|
| rand-read-4k-qd1-cold | 1887 |
| rand-read-4k-qd1-warm | 2197 |
| rand-read-4k-qd16-cold | 2207 |
| rand-read-4k-qd16-warm | 2197 |
| rand-read-64k-qd1-cold | 1887 |
| rand-read-64k-qd1-warm | 2197 |
| rand-read-64k-qd16-cold | 2131 |
| rand-read-64k-qd16-warm | 2197 |
| rand-write-buffered | 2707 |
| rand-write-fsync-j1 | 1066 |
| rand-write-fsync-j16 | 2497 |
| seq-read-j1-cold | 3664 |
| seq-read-j1-warm | 3664 |
| seq-read-j4-cold | 2205 |
| seq-read-j4-warm | 2206 |
| seq-write-j1 | 1576 |
| seq-write-j4 | 1576 |
| the run | 3664 |

## Checks

- fsck of nfs4s3-async-all: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 0.2%, largest 9.1%
