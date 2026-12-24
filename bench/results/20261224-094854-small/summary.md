# 20261224-094854-small

- server os: Ubuntu 26.04.1 LTS
- server kernel: 7.0.0-1021-aws
- server instance type: m7gd.xlarge
- server nfs4s3: nfs4s3 v0.0.0
- server nfs4s3-old: commit 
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
| nfs4s3-async-all-inline900 | may not be in S3 yet | may not be in S3 yet |
| nfs4s3-async-all-merge | may not be in S3 yet | may not be in S3 yet |
| nfs4s3-async-all-nomerge | may not be in S3 yet | may not be in S3 yet |
| nfs4s3-inline900 | in S3 | in S3 |
| nfs4s3-merge | in S3 | in S3 |
| nfs4s3-nomerge | in S3 | in S3 |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3-async-all-inline900 | 14.7 | 3776 | 0.26 | 0.26 | 0.30 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all-merge | 14.0 | 3586 | 0.28 | 0.28 | 0.31 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all-nomerge | 14.2 | 3624 | 0.28 | 0.27 | 0.31 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-inline900 | 14.7 | 3751 | 0.27 | 0.26 | 0.31 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-merge | 14.1 | 3599 | 0.28 | 0.28 | 0.31 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-nomerge | 13.5 | 3454 | 0.29 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-inline900 | 14.8 | 3792 | 0.26 | 0.26 | 0.30 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-merge | 14.0 | 3571 | 0.28 | 0.28 | 0.31 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-nomerge | 14.2 | 3635 | 0.27 | 0.27 | 0.31 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-inline900 | 14.8 | 3796 | 0.26 | 0.26 | 0.31 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-merge | 13.9 | 3563 | 0.28 | 0.28 | 0.32 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-nomerge | 13.7 | 3507 | 0.28 | 0.28 | 0.33 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all-inline900 | 132.1 | 33826 | 0.47 | 0.43 | 1.22 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all-merge | 124.0 | 31740 | 0.50 | 0.46 | 1.27 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all-nomerge | 127.8 | 32711 | 0.49 | 0.44 | 1.27 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-inline900 | 130.8 | 33496 | 0.48 | 0.44 | 1.22 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-merge | 122.1 | 31263 | 0.51 | 0.48 | 1.22 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-nomerge | 119.1 | 30487 | 0.52 | 0.49 | 1.25 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all-inline900 | 131.0 | 33527 | 0.48 | 0.44 | 1.22 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all-merge | 123.3 | 31558 | 0.51 | 0.48 | 1.19 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all-nomerge | 125.1 | 32030 | 0.50 | 0.45 | 1.27 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-inline900 | 130.5 | 33409 | 0.48 | 0.43 | 1.22 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-merge | 124.0 | 31733 | 0.50 | 0.46 | 1.24 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-nomerge | 122.0 | 31227 | 0.51 | 0.48 | 1.20 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all-inline900 | 166.1 | 2658 | 0.38 | 0.37 | 0.44 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all-merge | 159.0 | 2545 | 0.39 | 0.39 | 0.45 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all-nomerge | 158.4 | 2535 | 0.39 | 0.40 | 0.46 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-inline900 | 163.1 | 2609 | 0.38 | 0.38 | 0.44 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-merge | 159.2 | 2547 | 0.39 | 0.39 | 0.45 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-nomerge | 154.3 | 2469 | 0.40 | 0.40 | 0.47 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all-inline900 | 167.3 | 2677 | 0.37 | 0.37 | 0.44 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all-merge | 158.4 | 2534 | 0.39 | 0.40 | 0.46 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all-nomerge | 158.6 | 2537 | 0.39 | 0.40 | 0.46 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-inline900 | 164.1 | 2626 | 0.38 | 0.38 | 0.44 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-merge | 158.4 | 2534 | 0.39 | 0.40 | 0.45 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-nomerge | 151.3 | 2421 | 0.41 | 0.41 | 0.48 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all-inline900 | 590.4 | 9446 | 1.69 | 1.68 | 1.81 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all-merge | 590.4 | 9446 | 1.69 | 1.68 | 1.83 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all-nomerge | 590.4 | 9446 | 1.69 | 1.68 | 1.84 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-inline900 | 590.4 | 9445 | 1.69 | 1.68 | 1.83 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-merge | 590.4 | 9446 | 1.69 | 1.68 | 1.86 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-nomerge | 590.3 | 9444 | 1.69 | 1.68 | 1.91 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all-inline900 | 590.4 | 9446 | 1.69 | 1.68 | 1.81 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all-merge | 590.4 | 9445 | 1.69 | 1.68 | 1.83 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all-nomerge | 590.4 | 9446 | 1.69 | 1.68 | 1.83 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-inline900 | 590.4 | 9445 | 1.69 | 1.68 | 1.81 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-merge | 590.4 | 9446 | 1.69 | 1.68 | 1.86 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-nomerge | 590.4 | 9446 | 1.69 | 1.68 | 1.91 | 1 |
| rand-write-buffered | nfs4s3-async-all-inline900 | 409.7 | 104890 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-async-all-merge | 410.0 | 104963 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-async-all-nomerge | 411.9 | 105437 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-inline900 | 40.7 | 10427 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-merge | 41.4 | 10592 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-nomerge | 41.5 | 10621 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-all-inline900 | 15.5 | 3969 | 0.25 | 0.24 | 0.29 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-all-merge | 15.4 | 3948 | 0.25 | 0.24 | 0.29 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-all-nomerge | 15.2 | 3888 | 0.25 | 0.25 | 0.30 | 1 |
| rand-write-fsync-j1 | nfs4s3-inline900 | 0.1 | 14 | 73.16 | 71.83 | 116.92 | 1 |
| rand-write-fsync-j1 | nfs4s3-merge | 0.1 | 25 | 40.68 | 39.58 | 79.17 | 1 |
| rand-write-fsync-j1 | nfs4s3-nomerge | 0.1 | 24 | 40.84 | 39.58 | 83.36 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-all-inline900 | 95.8 | 24517 | 0.64 | 0.41 | 1.86 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-all-merge | 96.6 | 24724 | 0.63 | 0.42 | 1.86 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-all-nomerge | 96.2 | 24621 | 0.64 | 0.42 | 1.86 | 1 |
| rand-write-fsync-j16 | nfs4s3-inline900 | 0.6 | 162 | 98.50 | 87.56 | 170.92 | 1 |
| rand-write-fsync-j16 | nfs4s3-merge | 0.6 | 158 | 101.25 | 93.85 | 198.18 | 1 |
| rand-write-fsync-j16 | nfs4s3-nomerge | 0.6 | 165 | 96.94 | 89.65 | 179.31 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-inline900 | 181.8 | 182 | 5.49 | 1.70 | 41.16 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-merge | 191.3 | 191 | 5.22 | 1.70 | 64.23 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-nomerge | 191.9 | 192 | 5.20 | 1.70 | 72.88 | 1 |
| seq-read-j1-cold | nfs4s3-inline900 | 179.0 | 179 | 5.57 | 1.70 | 52.17 | 1 |
| seq-read-j1-cold | nfs4s3-merge | 179.0 | 179 | 5.58 | 1.70 | 64.23 | 1 |
| seq-read-j1-cold | nfs4s3-nomerge | 151.7 | 152 | 6.58 | 1.71 | 116.92 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-inline900 | 589.9 | 590 | 1.69 | 1.68 | 1.79 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-merge | 581.8 | 582 | 1.71 | 1.68 | 2.38 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-nomerge | 589.9 | 590 | 1.68 | 1.68 | 1.74 | 1 |
| seq-read-j1-warm | nfs4s3-inline900 | 589.9 | 590 | 1.69 | 1.70 | 1.74 | 1 |
| seq-read-j1-warm | nfs4s3-merge | 589.9 | 590 | 1.68 | 1.68 | 1.76 | 1 |
| seq-read-j1-warm | nfs4s3-nomerge | 589.9 | 590 | 1.69 | 1.68 | 1.76 | 1 |
| seq-read-j4-cold | nfs4s3-async-all-inline900 | 290.2 | 290 | 12.79 | 5.08 | 121.11 | 1 |
| seq-read-j4-cold | nfs4s3-async-all-merge | 288.9 | 289 | 12.42 | 5.08 | 122.16 | 1 |
| seq-read-j4-cold | nfs4s3-async-all-nomerge | 269.5 | 269 | 12.70 | 3.42 | 122.16 | 1 |
| seq-read-j4-cold | nfs4s3-inline900 | 275.9 | 276 | 12.92 | 5.08 | 141.56 | 1 |
| seq-read-j4-cold | nfs4s3-merge | 276.5 | 276 | 13.28 | 4.49 | 131.60 | 1 |
| seq-read-j4-cold | nfs4s3-nomerge | 257.5 | 258 | 13.18 | 3.42 | 137.36 | 1 |
| seq-read-j4-warm | nfs4s3-async-all-inline900 | 587.2 | 587 | 6.68 | 6.00 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-async-all-merge | 584.5 | 584 | 6.70 | 6.72 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-async-all-nomerge | 589.9 | 590 | 6.67 | 5.67 | 13.57 | 1 |
| seq-read-j4-warm | nfs4s3-inline900 | 589.9 | 590 | 6.67 | 5.54 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-merge | 589.9 | 590 | 6.68 | 5.93 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-nomerge | 589.9 | 590 | 6.66 | 5.41 | 11.86 | 1 |
| seq-write-j1 | nfs4s3-async-all-inline900 | 453.9 | 454 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j1 | nfs4s3-async-all-merge | 458.8 | 459 | 0.07 | 0.07 | 0.11 | 1 |
| seq-write-j1 | nfs4s3-async-all-nomerge | 457.1 | 457 | 0.07 | 0.07 | 0.10 | 1 |
| seq-write-j1 | nfs4s3-inline900 | 162.2 | 162 | 0.07 | 0.07 | 0.12 | 1 |
| seq-write-j1 | nfs4s3-merge | 160.2 | 160 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j1 | nfs4s3-nomerge | 160.2 | 160 | 0.07 | 0.07 | 0.12 | 1 |
| seq-write-j4 | nfs4s3-async-all-inline900 | 490.4 | 490 | 0.09 | 0.08 | 0.15 | 1 |
| seq-write-j4 | nfs4s3-async-all-merge | 498.1 | 498 | 0.09 | 0.08 | 0.16 | 1 |
| seq-write-j4 | nfs4s3-async-all-nomerge | 516.1 | 516 | 0.09 | 0.07 | 0.14 | 1 |
| seq-write-j4 | nfs4s3-inline900 | 182.3 | 182 | 0.08 | 0.07 | 0.16 | 1 |
| seq-write-j4 | nfs4s3-merge | 197.5 | 198 | 0.09 | 0.08 | 0.19 | 1 |
| seq-write-j4 | nfs4s3-nomerge | 195.4 | 195 | 0.07 | 0.07 | 0.14 | 1 |

## Timed, in seconds

| Step | nfs4s3-async-all-inline900 | nfs4s3-async-all-merge | nfs4s3-async-all-nomerge | nfs4s3-inline900 | nfs4s3-merge | nfs4s3-nomerge |
|---|---:|---:|---:|---:|---:|---:|
| small-j1-create | 0.704 | 0.707 | 0.705 | 22.955 | 16.820 | 16.460 |
| small-j1-list | 0.041 | 0.040 | 0.040 | 0.038 | 0.042 | 0.038 |
| small-j1-remove | 0.117 | 0.116 | 0.117 | 7.905 | 8.130 | 8.194 |
| small-j8-create | 0.697 | 0.693 | 0.693 | 5.192 | 4.946 | 4.698 |
| small-j8-list | 0.047 | 0.046 | 0.048 | 0.046 | 0.049 | 0.048 |
| small-j8-remove | 0.119 | 0.117 | 0.118 | 8.380 | 8.535 | 8.395 |
| kept-unpack | 11.598 | 10.404 | 10.517 | 1070.490 | 1022.170 | 1016.841 |
| kept-read-cold | 0.885 | 0.892 | 1.848 | 1.034 | 0.955 | 4.509 |
| kept-read-warm | 0.636 | 0.692 | 0.720 | 0.644 | 0.698 | 0.686 |
| number of small files | 200 | 200 | 200 | 200 | 200 | 200 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all-inline900 | new | 0.769 |
| nfs4s3-async-all-inline900 | after the writes | 0.873 |
| nfs4s3-async-all-merge | new | 0.771 |
| nfs4s3-async-all-merge | after the writes | 0.880 |
| nfs4s3-async-all-nomerge | new | 0.665 |
| nfs4s3-async-all-nomerge | after the writes | 0.877 |
| nfs4s3-inline900 | new | 0.654 |
| nfs4s3-inline900 | after the writes | 0.943 |
| nfs4s3-merge | new | 0.667 |
| nfs4s3-merge | after the writes | 1.252 |
| nfs4s3-nomerge | new | 0.762 |
| nfs4s3-nomerge | after the writes | 1.180 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all-inline900 | nfs4s3-async-all-merge | nfs4s3-async-all-nomerge | nfs4s3-inline900 | nfs4s3-merge | nfs4s3-nomerge |
|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | 302 | 305 | 298 | 301 | 301 | 297 |
| rand-read-4k-qd1-warm | 305 | 306 | 298 | 301 | 303 | 297 |
| rand-read-4k-qd16-cold | 322 | 323 | 308 | 332 | 316 | 305 |
| rand-read-4k-qd16-warm | 331 | 329 | 307 | 336 | 319 | 306 |
| rand-read-64k-qd1-cold | 301 | 303 | 295 | 300 | 299 | 296 |
| rand-read-64k-qd1-warm | 334 | 336 | 307 | 338 | 324 | 306 |
| rand-read-64k-qd16-cold | 323 | 327 | 315 | 330 | 320 | 314 |
| rand-read-64k-qd16-warm | 352 | 361 | 315 | 356 | 342 | 315 |
| rand-write-buffered | 1052 | 991 | 939 | 242 | 241 | 236 |
| rand-write-fsync-j1 | 1290 | 1014 | 1141 | 772 | 735 | 835 |
| rand-write-fsync-j16 | 1052 | 1016 | 1036 | 99 | 68 | 69 |
| seq-read-j1-cold | 46 | 52 | 49 | 272 | 244 | 66 |
| seq-read-j1-warm | 259 |  | 49 | 272 | 244 | 306 |
| seq-read-j4-cold | 124 | 285 | 52 | 37 | 76 | 81 |
| seq-read-j4-warm | 124 | 285 | 320 | 314 | 316 | 317 |
| seq-write-j1 |  |  |  | 615 | 34 | 34 |
| seq-write-j4 | 1290 | 1007 | 1141 | 615 | 735 | 835 |
| the run | 1303 | 1179 | 1214 | 772 | 827 | 999 |

## Checks

- fsck of nfs4s3-async-all-inline900: 0 problems
- fsck of nfs4s3-async-all-merge: 0 problems
- fsck of nfs4s3-async-all-nomerge: 0 problems
- fsck of nfs4s3-inline900: 0 problems
- fsck of nfs4s3-merge: 0 problems
- fsck of nfs4s3-nomerge: 0 problems
- no job failed
