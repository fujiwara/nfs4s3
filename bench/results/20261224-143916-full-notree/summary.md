# 20261224-143916-full-notree

- server os: Ubuntu 26.04.1 LTS
- server kernel: 7.0.0-1021-aws
- server instance type: m7gd.xlarge
- server nfs4s3: nfs4s3 v0.0.0
- server nfs4s3-old: commit 
- server fio: fio-3.41
- server zerofs: zerofs 2.3.7

## What an acknowledged change means

Targets are comparable only where this is the same. S3 keeps an object in several zones.

| Target | When fsync returns | When a create, remove or rename returns |
|---|---|---|
| nfs4s3-fuse | in S3 | in S3 |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3-fuse | 0.0 | 12 | 86.68 | 91.75 | 139.46 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-fuse | 21.2 | 5430 | 0.18 | 0.22 | 0.33 | 3 |
| rand-read-4k-qd16-cold | nfs4s3-fuse | 60.4 | 15461 | 1.03 | 0.27 | 30.80 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-fuse | 105.4 | 26971 | 0.59 | 0.31 | 4.82 | 3 |
| rand-read-64k-qd1-cold | nfs4s3-fuse | 0.9 | 14 | 71.55 | 78.12 | 149.95 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-fuse | 314.1 | 5025 | 0.20 | 0.16 | 0.49 | 3 |
| rand-read-64k-qd16-cold | nfs4s3-fuse | 688.7 | 11019 | 1.45 | 0.40 | 35.39 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-fuse | 1056.9 | 16910 | 0.95 | 0.44 | 9.37 | 3 |
| rand-write-buffered | nfs4s3-fuse | 33.4 | 8546 | 0.11 | 0.00 | 0.01 | 3 |
| rand-write-fsync-j1 | nfs4s3-fuse | 0.1 | 24 | 41.84 | 40.63 | 82.31 | 3 |
| rand-write-fsync-j16 | nfs4s3-fuse | 0.6 | 163 | 97.75 | 88.60 | 204.47 | 3 |
| seq-read-j1-cold | nfs4s3-fuse | 276.0 | 276 | 3.62 | 0.66 | 41.16 | 1 |
| seq-read-j1-warm | nfs4s3-fuse | 367.0 | 367 | 2.72 | 3.33 | 3.88 | 3 |
| seq-read-j4-cold | nfs4s3-fuse | 456.9 | 457 | 8.34 | 1.16 | 83.36 | 1 |
| seq-read-j4-warm | nfs4s3-fuse | 366.4 | 366 | 10.26 | 12.78 | 15.93 | 3 |
| seq-write-j1 | nfs4s3-fuse | 270.3 | 270 | 3.41 | 0.34 | 99.09 | 3 |
| seq-write-j4 | nfs4s3-fuse | 263.8 | 264 | 14.41 | 0.34 | 217.06 | 3 |

## Timed, in seconds

| Step | nfs4s3-fuse |
|---|---:|
| small-j1-create | 80.434 |
| small-j1-list | 0.106 |
| small-j1-remove | 42.301 |
| small-j8-create | 22.440 |
| small-j8-list | 0.124 |
| small-j8-remove | 41.858 |
| number of small files | 1000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-fuse | new | 1.428 |
| nfs4s3-fuse | after the writes | 4.576 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-fuse |
|---|---:|
| rand-read-4k-qd1-cold | 1004 |
| rand-read-4k-qd1-warm | 2329 |
| rand-read-4k-qd16-cold | 2309 |
| rand-read-4k-qd16-warm | 2329 |
| rand-read-64k-qd1-cold | 1259 |
| rand-read-64k-qd1-warm | 2329 |
| rand-read-64k-qd16-cold | 2291 |
| rand-read-64k-qd16-warm | 2345 |
| rand-write-buffered | 1123 |
| rand-write-fsync-j1 | 1191 |
| rand-write-fsync-j16 | 208 |
| seq-read-j1-cold | 2268 |
| seq-read-j1-warm | 2277 |
| seq-read-j4-cold | 2278 |
| seq-read-j4-warm | 2287 |
| seq-write-j1 | 1507 |
| seq-write-j4 | 1683 |
| the run | 2350 |

## Checks

- fsck of nfs4s3-fuse: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 2.4%, largest 65.8%
