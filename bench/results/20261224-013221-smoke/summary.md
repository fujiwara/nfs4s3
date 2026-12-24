# 20261224-013221-smoke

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
| nfs4s3-fuse | in S3 | in S3 |
| nfs4s3-fuse-async-all | may not be in S3 yet | may not be in S3 yet |
| nfs4s3-fuse-async-all-memlimit | may not be in S3 yet | may not be in S3 yet |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3-async-all | 12.2 | 3113 | 0.32 | 0.27 | 0.32 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all-memlimit | 12.6 | 3224 | 0.31 | 0.27 | 0.31 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all-old | 11.8 | 3020 | 0.33 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-fuse | 40.8 | 10437 | 0.09 | 0.08 | 0.15 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-fuse-async-all | 48.5 | 12415 | 0.08 | 0.07 | 0.12 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-fuse-async-all-memlimit | 46.1 | 11791 | 0.08 | 0.07 | 0.12 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all | 14.6 | 3737 | 0.27 | 0.26 | 0.31 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-memlimit | 14.8 | 3789 | 0.26 | 0.26 | 0.30 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-old | 13.5 | 3463 | 0.29 | 0.28 | 0.33 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-fuse | 47.0 | 12031 | 0.08 | 0.08 | 0.14 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-fuse-async-all | 53.2 | 13615 | 0.07 | 0.07 | 0.12 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-fuse-async-all-memlimit | 54.2 | 13887 | 0.07 | 0.07 | 0.12 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all | 130.4 | 33388 | 0.48 | 0.44 | 1.20 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all-memlimit | 130.6 | 33418 | 0.48 | 0.44 | 1.22 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all-old | 117.5 | 30070 | 0.53 | 0.50 | 1.20 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-fuse | 46.5 | 11893 | 1.37 | 1.29 | 1.66 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-fuse-async-all | 53.0 | 13556 | 1.19 | 1.16 | 1.45 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-fuse-async-all-memlimit | 54.6 | 13969 | 1.15 | 1.12 | 1.43 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all | 130.3 | 33361 | 0.48 | 0.44 | 1.24 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all-memlimit | 130.5 | 33394 | 0.48 | 0.44 | 1.20 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all-old | 115.1 | 29472 | 0.54 | 0.51 | 1.22 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-fuse | 47.3 | 12106 | 1.32 | 1.32 | 1.60 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-fuse-async-all | 53.0 | 13558 | 1.18 | 1.17 | 1.45 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-fuse-async-all-memlimit | 54.6 | 13968 | 1.14 | 1.14 | 1.38 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all | 157.3 | 2517 | 0.40 | 0.38 | 0.48 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all-memlimit | 162.7 | 2604 | 0.38 | 0.37 | 0.46 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all-old | 148.1 | 2370 | 0.42 | 0.41 | 0.51 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-fuse | 575.8 | 9212 | 0.11 | 0.10 | 0.16 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-fuse-async-all | 636.3 | 10181 | 0.10 | 0.09 | 0.14 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-fuse-async-all-memlimit | 632.0 | 10112 | 0.10 | 0.09 | 0.15 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all | 164.2 | 2626 | 0.38 | 0.38 | 0.44 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all-memlimit | 168.3 | 2693 | 0.37 | 0.37 | 0.44 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all-old | 153.8 | 2460 | 0.41 | 0.41 | 0.46 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-fuse | 564.4 | 9030 | 0.11 | 0.11 | 0.16 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-fuse-async-all | 615.8 | 9853 | 0.10 | 0.10 | 0.15 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-fuse-async-all-memlimit | 628.8 | 10061 | 0.10 | 0.10 | 0.14 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all | 590.4 | 9443 | 1.69 | 1.68 | 1.83 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all-memlimit | 590.4 | 9443 | 1.69 | 1.68 | 1.83 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all-old | 590.3 | 9442 | 1.69 | 1.68 | 1.84 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-fuse | 565.5 | 9044 | 1.78 | 1.71 | 2.57 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-fuse-async-all | 611.3 | 9778 | 1.66 | 1.55 | 2.51 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-fuse-async-all-memlimit | 620.9 | 9932 | 1.63 | 1.53 | 2.44 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all | 590.4 | 9443 | 1.69 | 1.68 | 1.83 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all-memlimit | 590.4 | 9443 | 1.69 | 1.68 | 1.81 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all-old | 590.4 | 9443 | 1.69 | 1.68 | 1.91 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-fuse | 553.6 | 8854 | 1.81 | 1.79 | 2.64 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-fuse-async-all | 609.7 | 9751 | 1.64 | 1.63 | 2.51 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-fuse-async-all-memlimit | 625.4 | 10003 | 1.60 | 1.58 | 2.38 | 1 |
| rand-write-buffered | nfs4s3-async-all | 411.6 | 105369 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-async-all-memlimit | 411.6 | 105381 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-async-all-old | 409.0 | 104712 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-fuse | 1189.1 | 304408 | 0.00 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-fuse-async-all | 1228.4 | 314480 | 0.00 | 0.00 | 0.01 | 1 |
| rand-write-buffered | nfs4s3-fuse-async-all-memlimit | 1261.4 | 322931 | 0.00 | 0.00 | 0.01 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-all | 15.5 | 3957 | 0.25 | 0.24 | 0.29 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-all-memlimit | 15.3 | 3923 | 0.25 | 0.24 | 0.29 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-all-old | 14.1 | 3619 | 0.27 | 0.26 | 0.33 | 1 |
| rand-write-fsync-j1 | nfs4s3-fuse | 0.1 | 13 | 75.21 | 72.88 | 133.69 | 1 |
| rand-write-fsync-j1 | nfs4s3-fuse-async-all | 66.3 | 16980 | 0.05 | 0.04 | 0.16 | 1 |
| rand-write-fsync-j1 | nfs4s3-fuse-async-all-memlimit | 66.6 | 17045 | 0.05 | 0.04 | 0.16 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-all | 103.2 | 26414 | 0.59 | 0.42 | 1.70 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-all-memlimit | 102.0 | 26115 | 0.60 | 0.42 | 1.94 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-all-old | 63.6 | 16276 | 0.97 | 0.54 | 2.54 | 1 |
| rand-write-fsync-j16 | nfs4s3-fuse | 0.4 | 97 | 162.18 | 158.33 | 246.42 | 1 |
| rand-write-fsync-j16 | nfs4s3-fuse-async-all | 52.7 | 13483 | 1.17 | 0.30 | 3.75 | 1 |
| rand-write-fsync-j16 | nfs4s3-fuse-async-all-memlimit | 55.2 | 14136 | 1.12 | 0.28 | 3.78 | 1 |
| seq-read-j1-cold | nfs4s3-async-all | 157.2 | 157 | 6.35 | 1.70 | 64.23 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-memlimit | 176.8 | 177 | 5.65 | 1.70 | 73.92 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-old | 173.4 | 173 | 5.76 | 1.70 | 86.51 | 1 |
| seq-read-j1-cold | nfs4s3-fuse | 168.4 | 168 | 5.93 | 0.84 | 52.17 | 1 |
| seq-read-j1-cold | nfs4s3-fuse-async-all | 186.3 | 186 | 5.36 | 0.86 | 51.12 | 1 |
| seq-read-j1-cold | nfs4s3-fuse-async-all-memlimit | 194.8 | 195 | 5.13 | 0.85 | 50.59 | 1 |
| seq-read-j1-warm | nfs4s3-async-all | 581.8 | 582 | 1.71 | 1.68 | 2.41 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-memlimit | 589.9 | 590 | 1.69 | 1.68 | 1.74 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-old | 581.8 | 582 | 1.71 | 1.68 | 1.91 | 1 |
| seq-read-j1-warm | nfs4s3-fuse | 1505.9 | 1506 | 0.66 | 0.54 | 1.60 | 1 |
| seq-read-j1-warm | nfs4s3-fuse-async-all | 1620.3 | 1620 | 0.61 | 0.51 | 1.11 | 1 |
| seq-read-j1-warm | nfs4s3-fuse-async-all-memlimit | 1684.2 | 1684 | 0.59 | 0.49 | 1.34 | 1 |
| seq-read-j4-cold | nfs4s3-async-all | 260.2 | 260 | 13.42 | 3.42 | 164.63 | 1 |
| seq-read-j4-cold | nfs4s3-async-all-memlimit | 238.4 | 238 | 13.57 | 1.71 | 149.95 | 1 |
| seq-read-j4-cold | nfs4s3-async-all-old | 272.9 | 273 | 13.25 | 5.01 | 137.36 | 1 |
| seq-read-j4-cold | nfs4s3-fuse | 259.1 | 259 | 11.83 | 1.27 | 225.44 | 1 |
| seq-read-j4-cold | nfs4s3-fuse-async-all | 262.3 | 262 | 12.32 | 1.27 | 177.21 | 1 |
| seq-read-j4-cold | nfs4s3-fuse-async-all-memlimit | 255.0 | 255 | 12.48 | 1.11 | 200.28 | 1 |
| seq-read-j4-warm | nfs4s3-async-all | 589.9 | 590 | 6.66 | 5.47 | 13.57 | 1 |
| seq-read-j4-warm | nfs4s3-async-all-memlimit | 584.5 | 584 | 6.71 | 6.78 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-async-all-old | 587.2 | 587 | 6.67 | 5.34 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-fuse | 2509.8 | 2510 | 1.45 | 1.11 | 4.88 | 1 |
| seq-read-j4-warm | nfs4s3-fuse-async-all | 2560.0 | 2560 | 1.45 | 1.17 | 4.69 | 1 |
| seq-read-j4-warm | nfs4s3-fuse-async-all-memlimit | 2844.4 | 2844 | 1.37 | 1.11 | 4.08 | 1 |
| seq-write-j1 | nfs4s3-async-all | 460.4 | 460 | 0.07 | 0.07 | 0.10 | 1 |
| seq-write-j1 | nfs4s3-async-all-memlimit | 449.1 | 449 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j1 | nfs4s3-async-all-old | 460.4 | 460 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j1 | nfs4s3-fuse | 78.2 | 78 | 7.61 | 8.85 | 15.79 | 1 |
| seq-write-j1 | nfs4s3-fuse-async-all | 673.7 | 674 | 0.83 | 0.32 | 9.90 | 1 |
| seq-write-j1 | nfs4s3-fuse-async-all-memlimit | 699.5 | 699 | 0.82 | 0.32 | 8.22 | 1 |
| seq-write-j4 | nfs4s3-async-all | 535.6 | 536 | 0.08 | 0.07 | 0.15 | 1 |
| seq-write-j4 | nfs4s3-async-all-memlimit | 547.0 | 547 | 0.09 | 0.07 | 0.16 | 1 |
| seq-write-j4 | nfs4s3-async-all-old | 490.4 | 490 | 0.09 | 0.08 | 0.16 | 1 |
| seq-write-j4 | nfs4s3-fuse | 118.0 | 118 | 10.32 | 0.44 | 202.38 | 1 |
| seq-write-j4 | nfs4s3-fuse-async-all | 484.8 | 485 | 7.00 | 0.41 | 162.53 | 1 |
| seq-write-j4 | nfs4s3-fuse-async-all-memlimit | 606.6 | 607 | 5.15 | 0.34 | 108.53 | 1 |

## Timed, in seconds

| Step | nfs4s3-async-all | nfs4s3-async-all-memlimit | nfs4s3-async-all-old | nfs4s3-fuse | nfs4s3-fuse-async-all | nfs4s3-fuse-async-all-memlimit |
|---|---:|---:|---:|---:|---:|---:|
| small-j1-create | 0.703 | 0.705 | 0.711 | 26.305 | 0.665 | 0.665 |
| small-j1-list | 0.038 | 0.038 | 0.040 | 0.046 | 0.044 | 0.044 |
| small-j1-remove | 0.114 | 0.118 | 0.131 | failed | failed | failed |
| small-j8-create | 0.675 | 0.682 | 0.682 | 6.876 | 0.645 | 0.643 |
| small-j8-list | 0.047 | 0.046 | 0.048 | 0.050 | 0.049 | 0.048 |
| small-j8-remove | 0.112 | 0.139 | 0.138 | failed | failed | failed |
| tree-unpack | 1.545 | 1.648 | 1.891 |  | 0.868 | 1.123 |
| tree-git-add | 4.324 | 2.827 | 3.285 |  | 1.678 | 1.761 |
| tree-git-status | 0.285 | 0.297 | 0.334 |  | 0.103 | 0.108 |
| tree-remove | 1.082 | 2.185 | 1.683 |  | 0.863 | 0.850 |
| number of small files | 200 | 200 | 200 | 200 | 200 | 200 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all | new | 0.661 |
| nfs4s3-async-all | after the writes | 0.889 |
| nfs4s3-async-all-memlimit | new | 0.768 |
| nfs4s3-async-all-memlimit | after the writes | 0.773 |
| nfs4s3-async-all-old | new | 0.656 |
| nfs4s3-async-all-old | after the writes | 2.326 |
| nfs4s3-fuse | new | 0.670 |
| nfs4s3-fuse | after the writes | 1.652 |
| nfs4s3-fuse-async-all | new | 0.774 |
| nfs4s3-fuse-async-all | after the writes | 0.995 |
| nfs4s3-fuse-async-all-memlimit | new | 0.666 |
| nfs4s3-fuse-async-all-memlimit | after the writes | 0.779 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all | nfs4s3-async-all-memlimit | nfs4s3-async-all-old | nfs4s3-fuse | nfs4s3-fuse-async-all | nfs4s3-fuse-async-all-memlimit |
|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | 296 | 297 | 327 | 310 | 308 | 312 |
| rand-read-4k-qd1-warm | 296 | 293 | 302 | 312 | 316 | 312 |
| rand-read-4k-qd16-cold | 304 | 305 | 303 | 309 | 307 | 307 |
| rand-read-4k-qd16-warm | 304 | 305 | 304 | 314 | 316 | 312 |
| rand-read-64k-qd1-cold | 295 | 295 | 294 | 308 | 308 | 307 |
| rand-read-64k-qd1-warm | 306 | 305 | 304 | 314 | 318 | 313 |
| rand-read-64k-qd16-cold | 311 | 307 | 308 | 307 | 307 | 308 |
| rand-read-64k-qd16-warm | 316 | 311 | 313 | 314 | 319 | 313 |
| rand-write-buffered | 123 | 1015 | 741 | 158 | 753 | 905 |
| rand-write-fsync-j1 | 1219 | 1082 | 993 | 642 | 1042 | 1037 |
| rand-write-fsync-j16 | 970 | 883 | 915 | 621 | 1024 | 905 |
| seq-read-j1-cold | 45 | 39 | 248 | 228 | 229 | 42 |
| seq-read-j1-warm | 262 | 309 | 248 |  | 229 | 238 |
| seq-read-j4-cold | 44 | 43 | 317 | 252 | 53 | 223 |
| seq-read-j4-warm | 282 | 319 | 317 |  |  | 223 |
| seq-write-j1 | 34 | 34 | 33 | 811 | 35 | 34 |
| seq-write-j4 | 1142 | 1082 |  | 811 | 35 | 1037 |
| the run | 1249 | 1247 | 1326 | 839 | 1089 | 1045 |

## Checks

- fsck of nfs4s3-async-all: 0 problems
- fsck of nfs4s3-async-all-memlimit: 0 problems
- fsck of nfs4s3-async-all-old: 0 problems
- fsck of nfs4s3-fuse: 0 problems
- fsck of nfs4s3-fuse-async-all: 0 problems
- fsck of nfs4s3-fuse-async-all-memlimit: 0 problems
- FAILED on nfs4s3-fuse: small-j1-remove: sync: error syncing '/mnt/bench': Stale file handle 
- FAILED on nfs4s3-fuse: small-j8-remove: sync: error syncing '/mnt/bench': Stale file handle 
- FAILED on nfs4s3-fuse-async-all: small-j1-remove: sync: error syncing '/mnt/bench': Stale file handle 
- FAILED on nfs4s3-fuse-async-all: small-j8-remove: sync: error syncing '/mnt/bench': Stale file handle 
- FAILED on nfs4s3-fuse-async-all-memlimit: small-j1-remove: sync: error syncing '/mnt/bench': Stale file handle 
- FAILED on nfs4s3-fuse-async-all-memlimit: small-j8-remove: sync: error syncing '/mnt/bench': Stale file handle 
