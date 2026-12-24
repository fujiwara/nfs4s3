# 20261224-015845-full

- server os: Ubuntu 26.04.1 LTS
- server kernel: 7.0.0-1021-aws
- server instance type: m7gd.xlarge
- server nfs4s3: nfs4s3 v0.0.0
- server nfs4s3-old: commit 60e9c76c415f39b6e0d7f6f1d24cf3b696f36644
- server fio: fio-3.41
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
| nfs4s3-async-all-memlimit | may not be in S3 yet | may not be in S3 yet |
| nfs4s3-async-all-old | may not be in S3 yet | may not be in S3 yet |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3-async-all | 0.0 | 10 | 104.43 | 106.43 | 179.31 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all-memlimit | 0.0 | 12 | 82.48 | 85.46 | 139.46 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all-old | 0.0 | 12 | 84.51 | 87.56 | 137.36 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all | 13.5 | 3446 | 0.29 | 0.29 | 0.33 | 3 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-memlimit | 13.4 | 3423 | 0.29 | 0.29 | 0.33 | 3 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-old | 12.4 | 3165 | 0.32 | 0.31 | 0.35 | 3 |
| rand-read-4k-qd16-cold | nfs4s3-async-all | 64.4 | 16488 | 0.97 | 0.46 | 31.85 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all-memlimit | 65.5 | 16777 | 0.95 | 0.47 | 31.85 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all-old | 55.4 | 14176 | 1.13 | 0.57 | 33.16 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all | 121.1 | 31008 | 0.52 | 0.47 | 1.30 | 3 |
| rand-read-4k-qd16-warm | nfs4s3-async-all-memlimit | 119.7 | 30653 | 0.52 | 0.49 | 1.29 | 3 |
| rand-read-4k-qd16-warm | nfs4s3-async-all-old | 103.5 | 26503 | 0.60 | 0.58 | 1.30 | 3 |
| rand-read-64k-qd1-cold | nfs4s3-async-all | 0.9 | 14 | 72.37 | 78.12 | 141.56 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all-memlimit | 1.2 | 19 | 52.05 | 48.50 | 113.77 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all-old | 1.0 | 16 | 62.97 | 67.63 | 117.96 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all | 150.5 | 2409 | 0.41 | 0.42 | 0.47 | 3 |
| rand-read-64k-qd1-warm | nfs4s3-async-all-memlimit | 146.6 | 2345 | 0.43 | 0.42 | 0.55 | 3 |
| rand-read-64k-qd1-warm | nfs4s3-async-all-old | 142.8 | 2284 | 0.44 | 0.44 | 0.49 | 3 |
| rand-read-64k-qd16-cold | nfs4s3-async-all | 372.0 | 5951 | 2.69 | 1.68 | 37.49 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all-memlimit | 393.5 | 6296 | 2.54 | 1.68 | 36.44 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all-old | 385.0 | 6160 | 2.60 | 1.68 | 36.96 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all | 590.3 | 9445 | 1.69 | 1.68 | 1.83 | 3 |
| rand-read-64k-qd16-warm | nfs4s3-async-all-memlimit | 590.2 | 9443 | 1.69 | 1.68 | 1.91 | 3 |
| rand-read-64k-qd16-warm | nfs4s3-async-all-old | 590.3 | 9444 | 1.69 | 1.68 | 1.91 | 3 |
| rand-write-buffered | nfs4s3-async-all | 225.3 | 57688 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-buffered | nfs4s3-async-all-memlimit | 223.9 | 57324 | 0.02 | 0.00 | 0.00 | 3 |
| rand-write-buffered | nfs4s3-async-all-old | 252.3 | 64588 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all | 13.9 | 3556 | 0.28 | 0.25 | 0.31 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all-memlimit | 13.7 | 3514 | 0.28 | 0.26 | 0.33 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all-old | 8.3 | 2126 | 0.46 | 0.38 | 0.74 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all | 58.0 | 14851 | 1.06 | 0.46 | 2.44 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all-memlimit | 59.7 | 15280 | 1.03 | 0.44 | 2.18 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all-old | 16.3 | 4176 | 3.74 | 0.77 | 3.85 | 3 |
| seq-read-j1-cold | nfs4s3-async-all | 226.3 | 226 | 4.42 | 1.70 | 50.07 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-memlimit | 253.4 | 253 | 3.94 | 1.70 | 39.58 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-old | 241.8 | 242 | 4.13 | 1.70 | 46.40 | 1 |
| seq-read-j1-warm | nfs4s3-async-all | 591.7 | 592 | 1.69 | 1.68 | 1.76 | 3 |
| seq-read-j1-warm | nfs4s3-async-all-memlimit | 591.6 | 592 | 1.69 | 1.68 | 1.74 | 3 |
| seq-read-j1-warm | nfs4s3-async-all-old | 591.7 | 592 | 1.69 | 1.68 | 1.74 | 3 |
| seq-read-j4-cold | nfs4s3-async-all | 413.6 | 414 | 9.21 | 3.39 | 92.80 | 1 |
| seq-read-j4-cold | nfs4s3-async-all-memlimit | 490.1 | 490 | 7.92 | 3.42 | 70.78 | 1 |
| seq-read-j4-cold | nfs4s3-async-all-old | 479.1 | 479 | 8.17 | 3.42 | 71.83 | 1 |
| seq-read-j4-warm | nfs4s3-async-all | 591.7 | 592 | 6.76 | 6.78 | 11.86 | 3 |
| seq-read-j4-warm | nfs4s3-async-all-memlimit | 591.7 | 592 | 6.76 | 6.78 | 11.86 | 3 |
| seq-read-j4-warm | nfs4s3-async-all-old | 591.7 | 592 | 6.75 | 6.78 | 11.86 | 3 |
| seq-write-j1 | nfs4s3-async-all | 238.5 | 238 | 3.50 | 0.08 | 26.35 | 3 |
| seq-write-j1 | nfs4s3-async-all-memlimit | 238.7 | 239 | 3.53 | 0.08 | 25.56 | 3 |
| seq-write-j1 | nfs4s3-async-all-old | 284.6 | 285 | 2.96 | 0.08 | 22.15 | 3 |
| seq-write-j4 | nfs4s3-async-all | 261.7 | 262 | 13.28 | 0.10 | 111.67 | 3 |
| seq-write-j4 | nfs4s3-async-all-memlimit | 262.9 | 263 | 13.00 | 0.09 | 79.17 | 3 |
| seq-write-j4 | nfs4s3-async-all-old | 263.7 | 264 | 12.84 | 0.10 | 106.43 | 3 |

## Timed, in seconds

| Step | nfs4s3-async-all | nfs4s3-async-all-memlimit | nfs4s3-async-all-old |
|---|---:|---:|---:|
| small-j1-create | 15.141 | 15.516 | 17.981 |
| small-j1-list | 3.133 | 3.152 | 3.595 |
| small-j1-remove | 6.600 | 6.442 | 8.043 |
| small-j8-create | 7.180 | 6.684 | 8.006 |
| small-j8-list | 2.495 | 2.481 | 3.088 |
| small-j8-remove | 6.143 | 5.892 | 7.513 |
| tree-unpack | 229.847 | 221.449 | 240.558 |
| tree-git-add | 527.885 | 513.997 | 499.894 |
| tree-git-status | 7.680 | 7.829 | 8.596 |
| tree-remove | 140.872 | 140.301 | 159.395 |
| number of small files | 10000 | 10000 | 10000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all | new | 0.662 |
| nfs4s3-async-all | after the writes | 9.572 |
| nfs4s3-async-all-memlimit | new | 1.122 |
| nfs4s3-async-all-memlimit | after the writes | 9.402 |
| nfs4s3-async-all-old | new | 1.101 |
| nfs4s3-async-all-old | after the writes | 42.395 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all | nfs4s3-async-all-memlimit | nfs4s3-async-all-old |
|---|---:|---:|---:|
| rand-read-4k-qd1-cold | 818 | 1049 | 3256 |
| rand-read-4k-qd1-warm | 2352 | 1777 | 2358 |
| rand-read-4k-qd16-cold | 2290 | 1771 | 3255 |
| rand-read-4k-qd16-warm | 2308 | 1774 | 2330 |
| rand-read-64k-qd1-cold | 1280 | 1724 | 2733 |
| rand-read-64k-qd1-warm | 2308 | 1799 | 2330 |
| rand-read-64k-qd16-cold | 2283 | 1775 | 3255 |
| rand-read-64k-qd16-warm | 2308 | 1788 | 2330 |
| rand-write-buffered | 1525 | 1491 | 2690 |
| rand-write-fsync-j1 | 1134 | 1359 | 4512 |
| rand-write-fsync-j16 | 1138 | 1202 | 3225 |
| seq-read-j1-cold | 2334 | 1781 | 2777 |
| seq-read-j1-warm | 2308 | 1777 | 2300 |
| seq-read-j4-cold | 2374 | 1776 | 2752 |
| seq-read-j4-warm | 2378 | 1783 | 2363 |
| seq-write-j1 | 1279 | 1417 | 1364 |
| seq-write-j4 | 1555 | 1404 | 1475 |
| the run | 2595 | 1860 | 4515 |

## Checks

- fsck of nfs4s3-async-all: 0 problems
- fsck of nfs4s3-async-all-memlimit: 0 problems
- fsck of nfs4s3-async-all-old: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 2.3%, largest 64.2%
