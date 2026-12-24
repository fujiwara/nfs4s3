# 20261224-050525-full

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
| nfs4s3-fuse-async-all | may not be in S3 yet | may not be in S3 yet |
| nfs4s3-fuse-async-all-memlimit | may not be in S3 yet | may not be in S3 yet |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3-fuse | 0.0 | 12 | 80.98 | 85.46 | 131.60 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-fuse-async-all | 0.0 | 12 | 82.32 | 86.51 | 141.56 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-fuse-async-all-memlimit | 0.0 | 12 | 83.65 | 88.60 | 137.36 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-fuse | 22.7 | 5806 | 0.17 | 0.20 | 0.33 | 3 |
| rand-read-4k-qd1-warm | nfs4s3-fuse-async-all | 25.5 | 6537 | 0.15 | 0.12 | 0.29 | 3 |
| rand-read-4k-qd1-warm | nfs4s3-fuse-async-all-memlimit | 25.2 | 6446 | 0.15 | 0.13 | 0.29 | 3 |
| rand-read-4k-qd16-cold | nfs4s3-fuse | 0.0 | 12 | 1291.36 | 1317.01 | 1501.56 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-fuse-async-all | 0.0 | 12 | 1310.48 | 1333.79 | 1551.89 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-fuse-async-all-memlimit | 0.0 | 12 | 1283.49 | 1300.23 | 1551.89 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-fuse | 23.1 | 5912 | 2.71 | 2.70 | 3.62 | 3 |
| rand-read-4k-qd16-warm | nfs4s3-fuse-async-all | 25.5 | 6522 | 2.45 | 2.44 | 3.42 | 3 |
| rand-read-4k-qd16-warm | nfs4s3-fuse-async-all-memlimit | 25.1 | 6422 | 2.49 | 2.47 | 3.46 | 3 |
| rand-read-64k-qd1-cold | nfs4s3-fuse | 0.8 | 12 | 82.82 | 87.56 | 139.46 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-fuse-async-all | 0.7 | 12 | 83.51 | 87.56 | 137.36 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-fuse-async-all-memlimit | 0.8 | 12 | 83.16 | 87.56 | 147.85 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-fuse | 345.7 | 5532 | 0.18 | 0.14 | 0.46 | 3 |
| rand-read-64k-qd1-warm | nfs4s3-fuse-async-all | 375.8 | 6013 | 0.17 | 0.13 | 0.44 | 3 |
| rand-read-64k-qd1-warm | nfs4s3-fuse-async-all-memlimit | 362.2 | 5796 | 0.17 | 0.14 | 0.44 | 3 |
| rand-read-64k-qd16-cold | nfs4s3-fuse | 0.8 | 12 | 1272.19 | 1300.23 | 1585.45 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-fuse-async-all | 0.8 | 12 | 1292.84 | 1300.23 | 1518.34 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-fuse-async-all-memlimit | 0.8 | 12 | 1291.33 | 1300.23 | 1602.22 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-fuse | 338.6 | 5417 | 2.95 | 2.38 | 5.73 | 3 |
| rand-read-64k-qd16-warm | nfs4s3-fuse-async-all | 373.9 | 5982 | 2.67 | 2.15 | 5.41 | 3 |
| rand-read-64k-qd16-warm | nfs4s3-fuse-async-all-memlimit | 357.0 | 5711 | 2.80 | 2.24 | 5.54 | 3 |
| rand-write-buffered | nfs4s3-fuse | 26.1 | 6676 | 0.14 | 0.00 | 0.01 | 3 |
| rand-write-buffered | nfs4s3-fuse-async-all | 69.7 | 17853 | 0.05 | 0.00 | 0.01 | 3 |
| rand-write-buffered | nfs4s3-fuse-async-all-memlimit | 69.7 | 17837 | 0.05 | 0.00 | 0.01 | 3 |
| rand-write-fsync-j1 | nfs4s3-fuse | 0.0 | 12 | 85.09 | 83.36 | 130.55 | 3 |
| rand-write-fsync-j1 | nfs4s3-fuse-async-all | 37.5 | 9590 | 0.10 | 0.05 | 0.23 | 3 |
| rand-write-fsync-j1 | nfs4s3-fuse-async-all-memlimit | 36.5 | 9339 | 0.10 | 0.05 | 0.23 | 3 |
| rand-write-fsync-j16 | nfs4s3-fuse | 0.3 | 86 | 186.58 | 175.11 | 291.50 | 3 |
| rand-write-fsync-j16 | nfs4s3-fuse-async-all | 33.3 | 8532 | 1.86 | 0.72 | 3.95 | 3 |
| rand-write-fsync-j16 | nfs4s3-fuse-async-all-memlimit | 34.6 | 8865 | 1.79 | 0.27 | 4.49 | 3 |
| seq-read-j1-cold | nfs4s3-fuse | 247.9 | 248 | 4.03 | 0.70 | 53.22 | 1 |
| seq-read-j1-cold | nfs4s3-fuse-async-all | 247.3 | 247 | 4.04 | 0.77 | 51.64 | 1 |
| seq-read-j1-cold | nfs4s3-fuse-async-all-memlimit | 259.6 | 260 | 3.85 | 0.73 | 49.55 | 1 |
| seq-read-j1-warm | nfs4s3-fuse | 368.0 | 368 | 2.71 | 3.33 | 3.92 | 3 |
| seq-read-j1-warm | nfs4s3-fuse-async-all | 360.2 | 360 | 2.77 | 2.83 | 18.22 | 3 |
| seq-read-j1-warm | nfs4s3-fuse-async-all-memlimit | 362.4 | 362 | 2.75 | 3.29 | 3.85 | 3 |
| seq-read-j4-cold | nfs4s3-fuse | 432.1 | 432 | 8.69 | 1.65 | 86.51 | 1 |
| seq-read-j4-cold | nfs4s3-fuse-async-all | 422.6 | 423 | 9.05 | 1.60 | 88.60 | 1 |
| seq-read-j4-cold | nfs4s3-fuse-async-all-memlimit | 441.6 | 442 | 8.76 | 1.58 | 85.46 | 1 |
| seq-read-j4-warm | nfs4s3-fuse | 365.7 | 366 | 10.43 | 12.78 | 16.06 | 3 |
| seq-read-j4-warm | nfs4s3-fuse-async-all | 360.6 | 361 | 10.96 | 12.91 | 16.19 | 3 |
| seq-read-j4-warm | nfs4s3-fuse-async-all-memlimit | 370.0 | 370 | 10.52 | 12.91 | 16.19 | 3 |
| seq-write-j1 | nfs4s3-fuse | 137.6 | 138 | 7.03 | 0.32 | 156.24 | 3 |
| seq-write-j1 | nfs4s3-fuse-async-all | 172.0 | 172 | 5.61 | 0.32 | 139.46 | 3 |
| seq-write-j1 | nfs4s3-fuse-async-all-memlimit | 174.9 | 175 | 5.53 | 0.32 | 129.50 | 3 |
| seq-write-j4 | nfs4s3-fuse | 113.5 | 114 | 34.12 | 0.36 | 316.67 | 3 |
| seq-write-j4 | nfs4s3-fuse-async-all | 189.7 | 190 | 20.29 | 0.38 | 308.28 | 3 |
| seq-write-j4 | nfs4s3-fuse-async-all-memlimit | 190.5 | 191 | 20.56 | 0.35 | 291.50 | 3 |

## Timed, in seconds

| Step | nfs4s3-fuse | nfs4s3-fuse-async-all | nfs4s3-fuse-async-all-memlimit |
|---|---:|---:|---:|
| small-j1-create | 125.972 | 10.733 | 10.728 |
| small-j1-list | 0.104 | 0.894 | 0.925 |
| small-j1-remove | 44.820 | 14.773 | 13.022 |
| small-j8-create | 33.946 | 6.741 | 6.237 |
| small-j8-list | 0.113 | 0.951 | 0.807 |
| small-j8-remove | 43.284 | 14.256 | 14.172 |
| tree-unpack | failed | 183.718 | 186.573 |
| tree-git-add | 993.254 | 277.488 | 311.267 |
| tree-git-status | 0.707 | 18.630 | 18.280 |
| tree-remove | 305.904 | 167.008 | 144.715 |
| number of small files | 1000 | 10000 | 10000 |

The numbers of small files differ, so compare the time per file.

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-fuse | new | 1.513 |
| nfs4s3-fuse | after the writes | 3.943 |
| nfs4s3-fuse-async-all | new | 1.111 |
| nfs4s3-fuse-async-all | after the writes | 9.116 |
| nfs4s3-fuse-async-all-memlimit | new | 1.402 |
| nfs4s3-fuse-async-all-memlimit | after the writes | 9.203 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-fuse | nfs4s3-fuse-async-all | nfs4s3-fuse-async-all-memlimit |
|---|---:|---:|---:|
| rand-read-4k-qd1-cold | 1043 | 1033 | 1025 |
| rand-read-4k-qd1-warm | 2316 | 2350 | 1796 |
| rand-read-4k-qd16-cold | 1044 | 1039 | 1068 |
| rand-read-4k-qd16-warm | 2316 | 2350 | 1789 |
| rand-read-64k-qd1-cold | 1118 | 1114 | 1121 |
| rand-read-64k-qd1-warm | 2316 | 2350 | 1811 |
| rand-read-64k-qd16-cold | 1156 | 1130 | 1148 |
| rand-read-64k-qd16-warm | 2316 | 2350 | 1798 |
| rand-write-buffered | 932 | 1330 | 1374 |
| rand-write-fsync-j1 | 806 | 1220 | 1305 |
| rand-write-fsync-j16 | 103 | 1033 | 1027 |
| seq-read-j1-cold | 2273 | 2275 | 1750 |
| seq-read-j1-warm | 2274 | 2278 | 1794 |
| seq-read-j4-cold | 2278 | 2300 | 1760 |
| seq-read-j4-warm | 2283 | 2302 | 1771 |
| seq-write-j1 | 1281 | 1179 | 1203 |
| seq-write-j4 | 1150 | 1111 | 1177 |
| the run | 2316 | 2369 | 1849 |

## Checks

- fsck of nfs4s3-fuse: 0 problems
- fsck of nfs4s3-fuse-async-all: 0 problems
- fsck of nfs4s3-fuse-async-all-memlimit: 0 problems
- FAILED on nfs4s3-fuse: tree-unpack: 
- spread of the repetitions (standard deviation over mean of the throughput): median 2.6%, largest 67.2%
