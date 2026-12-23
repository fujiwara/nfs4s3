# 20261223-010709-ab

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
| rand-read-4k-qd1-cold | nfs4s3-async-all | 0.0 | 12 | 80.44 | 92.80 | 166.72 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all | 10.0 | 2554 | 0.39 | 0.39 | 0.44 | 3 |
| rand-read-4k-qd16-cold | nfs4s3-async-all | 41.0 | 10502 | 1.52 | 1.25 | 4.69 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all | 39.8 | 10191 | 1.57 | 1.30 | 4.88 | 3 |
| rand-read-64k-qd1-cold | nfs4s3-async-all | 0.9 | 14 | 71.61 | 84.41 | 154.14 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all | 124.4 | 1991 | 0.50 | 0.50 | 0.57 | 3 |
| rand-read-64k-qd16-cold | nfs4s3-async-all | 561.4 | 8981 | 1.78 | 1.48 | 5.47 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all | 556.1 | 8897 | 1.80 | 1.50 | 5.54 | 3 |
| rand-write-buffered | nfs4s3-async-all | 229.8 | 58826 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all | 8.3 | 2116 | 0.47 | 0.39 | 0.69 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all | 19.5 | 5000 | 3.12 | 1.07 | 5.21 | 3 |
| seq-read-j1-cold | nfs4s3-async-all | 199.9 | 200 | 5.00 | 1.70 | 52.17 | 1 |
| seq-read-j1-warm | nfs4s3-async-all | 591.4 | 591 | 1.69 | 1.68 | 1.76 | 3 |
| seq-read-j4-cold | nfs4s3-async-all | 392.0 | 392 | 9.65 | 3.39 | 98.04 | 1 |
| seq-read-j4-warm | nfs4s3-async-all | 591.6 | 592 | 6.75 | 6.72 | 11.86 | 3 |
| seq-write-j1 | nfs4s3-async-all | 249.5 | 249 | 2.05 | 0.07 | 24.77 | 3 |
| seq-write-j4 | nfs4s3-async-all | 264.7 | 265 | 7.17 | 0.08 | 72.88 | 3 |

## Timed, in seconds

| Step | nfs4s3-async-all |
|---|---:|
| small-j1-create | 3.949 |
| small-j1-list | 0.743 |
| small-j1-remove | 1.568 |
| small-j8-create | 2.519 |
| small-j8-list | 0.133 |
| small-j8-remove | 1.550 |
| tree-unpack | 2.282 |
| tree-git-add | 4.297 |
| tree-git-status | 0.430 |
| tree-remove | 1.918 |
| number of small files | 2000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all | new | 1.088 |
| nfs4s3-async-all | after the writes | 23.837 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all |
|---|---:|
| rand-read-4k-qd1-cold | 2179 |
| rand-read-4k-qd1-warm | 2203 |
| rand-read-4k-qd16-cold | 2206 |
| rand-read-4k-qd16-warm | 2204 |
| rand-read-64k-qd1-cold | 2178 |
| rand-read-64k-qd1-warm | 2204 |
| rand-read-64k-qd16-cold | 2180 |
| rand-read-64k-qd16-warm | 2204 |
| rand-write-buffered | 2335 |
| rand-write-fsync-j1 | 1066 |
| rand-write-fsync-j16 | 1933 |
| seq-read-j1-cold | 2173 |
| seq-read-j1-warm | 2184 |
| seq-read-j4-cold | 2207 |
| seq-read-j4-warm | 2209 |
| seq-write-j1 | 1306 |
| seq-write-j4 | 1322 |
| the run | 2831 |

## Checks

- fsck of nfs4s3-async-all: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 0.4%, largest 6.9%
