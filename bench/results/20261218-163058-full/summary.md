# 20261218-163058-full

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
| efs | in EFS, in several zones | in EFS, in several zones |
| gp3 | on the volume, in one zone | on the volume, in one zone |
| mountpoint | in S3 when the file is closed | in S3 |
| mountpoint-cache | in S3 when the file is closed | in S3 |
| nfs4s3-async-all | may not be in S3 yet | may not be in S3 yet |
| zerofs-9p | may not be in S3 yet | may not be in S3 yet |
| zerofs-nfs | may not be in S3 yet | may not be in S3 yet |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | efs | 1.4 | 347 | 2.88 | 2.83 | 4.69 | 1 |
| rand-read-4k-qd1-cold | gp3 | 6.9 | 1766 | 0.57 | 0.54 | 0.86 | 3 |
| rand-read-4k-qd1-cold | mountpoint | 0.0 | 9 | 106.28 | 101.19 | 219.15 | 3 |
| rand-read-4k-qd1-cold | mountpoint-cache | 0.1 | 28 | 35.55 | 7.96 | 235.93 | 3 |
| rand-read-4k-qd1-cold | nfs4s3-async-all | 3.4 | 859 | 1.16 | 1.29 | 1.52 | 3 |
| rand-read-4k-qd1-cold | zerofs-9p | 0.0 | 13 | 78.44 | 88.60 | 160.43 | 3 |
| rand-read-4k-qd1-cold | zerofs-nfs | 0.4 | 102 | 9.80 | 1.12 | 38.54 | 3 |
| rand-read-4k-qd1-warm | efs | 12.4 | 3171 | 0.31 | 0.31 | 0.41 | 1 |
| rand-read-4k-qd1-warm | gp3 | 6.9 | 1765 | 0.57 | 0.55 | 0.91 | 3 |
| rand-read-4k-qd1-warm | mountpoint | 0.0 | 13 | 79.96 | 79.17 | 179.31 | 3 |
| rand-read-4k-qd1-warm | mountpoint-cache | 0.8 | 206 | 4.86 | 0.27 | 23.72 | 3 |
| rand-read-4k-qd1-warm | nfs4s3-async-all | 3.3 | 838 | 1.19 | 1.30 | 1.42 | 3 |
| rand-read-4k-qd1-warm | zerofs-9p | 0.0 | 13 | 79.44 | 88.60 | 154.14 | 3 |
| rand-read-4k-qd1-warm | zerofs-nfs | 0.3 | 73 | 13.68 | 1.32 | 36.96 | 3 |
| rand-read-4k-qd16-cold | efs | 27.8 | 7128 | 2.24 | 2.70 | 4.69 | 1 |
| rand-read-4k-qd16-cold | gp3 | 11.7 | 3000 | 5.33 | 5.34 | 5.80 | 3 |
| rand-read-4k-qd16-cold | mountpoint | 0.0 | 10 | 1646.78 | 1669.33 | 1937.77 | 3 |
| rand-read-4k-qd16-cold | mountpoint-cache | 0.2 | 39 | 412.33 | 105.38 | 1971.32 | 3 |
| rand-read-4k-qd16-cold | nfs4s3-async-all | 13.9 | 3562 | 4.49 | 3.88 | 14.48 | 3 |
| rand-read-4k-qd16-cold | zerofs-9p | 0.1 | 15 | 1049.06 | 1052.77 | 1384.12 | 3 |
| rand-read-4k-qd16-cold | zerofs-nfs | 8.0 | 2045 | 7.82 | 5.01 | 40.11 | 3 |
| rand-read-4k-qd16-warm | efs | 129.3 | 33113 | 0.48 | 0.48 | 0.68 | 1 |
| rand-read-4k-qd16-warm | gp3 | 11.7 | 3000 | 5.33 | 5.34 | 5.60 | 3 |
| rand-read-4k-qd16-warm | mountpoint | 0.0 | 12 | 1278.87 | 1283.46 | 1635.78 | 3 |
| rand-read-4k-qd16-warm | mountpoint-cache | 0.8 | 205 | 78.02 | 56.36 | 231.74 | 3 |
| rand-read-4k-qd16-warm | nfs4s3-async-all | 13.7 | 3507 | 4.56 | 3.92 | 14.88 | 3 |
| rand-read-4k-qd16-warm | zerofs-9p | 0.1 | 13 | 1261.71 | 1266.68 | 1686.11 | 3 |
| rand-read-4k-qd16-warm | zerofs-nfs | 4.9 | 1259 | 12.71 | 4.42 | 40.11 | 3 |
| rand-read-64k-qd1-cold | efs | 22.4 | 358 | 2.79 | 2.97 | 4.62 | 1 |
| rand-read-64k-qd1-cold | gp3 | 81.0 | 1297 | 0.77 | 0.72 | 1.84 | 3 |
| rand-read-64k-qd1-cold | mountpoint | 0.6 | 10 | 105.18 | 100.14 | 225.44 | 3 |
| rand-read-64k-qd1-cold | mountpoint-cache | 3.1 | 50 | 20.06 | 7.70 | 193.99 | 3 |
| rand-read-64k-qd1-cold | nfs4s3-async-all | 46.8 | 749 | 1.33 | 1.43 | 1.60 | 3 |
| rand-read-64k-qd1-cold | zerofs-9p | 2.1 | 34 | 29.20 | 0.82 | 133.69 | 3 |
| rand-read-64k-qd1-cold | zerofs-nfs | 24.3 | 388 | 2.57 | 1.04 | 32.11 | 3 |
| rand-read-64k-qd1-warm | efs | 139.0 | 2224 | 0.45 | 0.44 | 0.54 | 1 |
| rand-read-64k-qd1-warm | gp3 | 80.7 | 1291 | 0.77 | 0.76 | 1.30 | 3 |
| rand-read-64k-qd1-warm | mountpoint | 0.7 | 12 | 84.34 | 81.26 | 200.28 | 3 |
| rand-read-64k-qd1-warm | mountpoint-cache | 13.2 | 211 | 4.75 | 0.26 | 17.96 | 3 |
| rand-read-64k-qd1-warm | nfs4s3-async-all | 47.5 | 760 | 1.31 | 1.42 | 1.55 | 3 |
| rand-read-64k-qd1-warm | zerofs-9p | 1.9 | 30 | 33.41 | 0.83 | 149.95 | 3 |
| rand-read-64k-qd1-warm | zerofs-nfs | 18.4 | 295 | 3.39 | 1.30 | 33.42 | 3 |
| rand-read-64k-qd16-cold | efs | 357.0 | 5713 | 2.80 | 2.97 | 4.82 | 1 |
| rand-read-64k-qd16-cold | gp3 | 125.1 | 2001 | 8.00 | 7.96 | 9.11 | 3 |
| rand-read-64k-qd16-cold | mountpoint | 0.6 | 10 | 1651.99 | 1652.56 | 1988.10 | 3 |
| rand-read-64k-qd16-cold | mountpoint-cache | 3.9 | 62 | 256.52 | 95.94 | 1317.01 | 3 |
| rand-read-64k-qd16-cold | nfs4s3-async-all | 210.9 | 3374 | 4.74 | 4.11 | 15.01 | 3 |
| rand-read-64k-qd16-cold | zerofs-9p | 1.1 | 17 | 930.61 | 926.94 | 1384.12 | 3 |
| rand-read-64k-qd16-cold | zerofs-nfs | 115.5 | 1848 | 8.66 | 5.60 | 40.11 | 3 |
| rand-read-64k-qd16-warm | efs | 588.2 | 9412 | 1.70 | 1.71 | 1.79 | 1 |
| rand-read-64k-qd16-warm | gp3 | 125.1 | 2001 | 8.00 | 7.96 | 8.85 | 3 |
| rand-read-64k-qd16-warm | mountpoint | 0.8 | 12 | 1323.90 | 1333.79 | 1770.00 | 3 |
| rand-read-64k-qd16-warm | mountpoint-cache | 13.1 | 209 | 76.49 | 56.36 | 225.44 | 3 |
| rand-read-64k-qd16-warm | nfs4s3-async-all | 207.1 | 3313 | 4.83 | 4.18 | 15.27 | 3 |
| rand-read-64k-qd16-warm | zerofs-9p | 0.8 | 12 | 1314.58 | 1317.01 | 1686.11 | 3 |
| rand-read-64k-qd16-warm | zerofs-nfs | 109.7 | 1754 | 9.12 | 4.88 | 40.11 | 3 |
| rand-write-buffered | efs | 8.6 | 2202 | 0.00 | 0.00 | 0.01 | 1 |
| rand-write-buffered | gp3 | 125.0 | 32004 | 0.00 | 0.00 | 0.01 | 3 |
| rand-write-buffered | nfs4s3-async-all | 229.5 | 58758 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-buffered | zerofs-9p | 8.9 | 2279 | 0.27 | 0.17 | 1.30 | 3 |
| rand-write-buffered | zerofs-nfs | 142.3 | 36438 | 0.02 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | efs | 0.5 | 116 | 8.64 | 8.59 | 11.99 | 1 |
| rand-write-fsync-j1 | gp3 | 1.5 | 376 | 2.65 | 2.64 | 2.83 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all | 1.0 | 245 | 4.08 | 0.37 | 0.45 | 3 |
| rand-write-fsync-j1 | zerofs-9p | 0.0 | 4 | 270.23 | 116.92 | 11072.96 | 3 |
| rand-write-fsync-j1 | zerofs-nfs | 1.9 | 489 | 2.04 | 1.12 | 28.97 | 3 |
| rand-write-fsync-j16 | efs | 7.3 | 1865 | 8.57 | 8.45 | 12.12 | 1 |
| rand-write-fsync-j16 | gp3 | 10.3 | 2647 | 5.96 | 6.00 | 7.37 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all | 6.6 | 1689 | 8.09 | 0.48 | 3.42 | 3 |
| rand-write-fsync-j16 | zerofs-9p | 0.1 | 19 | 838.64 | 244.32 | 9193.91 | 3 |
| rand-write-fsync-j16 | zerofs-nfs | 6.9 | 1768 | 9.03 | 8.16 | 15.79 | 3 |
| seq-read-j1-cold | efs | 169.3 | 169 | 5.90 | 5.93 | 14.35 | 1 |
| seq-read-j1-cold | gp3 | 126.7 | 127 | 7.89 | 7.96 | 9.63 | 1 |
| seq-read-j1-cold | mountpoint | 1114.3 | 1114 | 0.89 | 0.47 | 2.02 | 1 |
| seq-read-j1-cold | mountpoint-cache | 134.8 | 135 | 7.41 | 0.39 | 1.79 | 1 |
| seq-read-j1-cold | nfs4s3-async-all | 589.1 | 589 | 1.70 | 1.68 | 1.86 | 1 |
| seq-read-j1-cold | zerofs-9p | 147.6 | 148 | 6.77 | 5.80 | 48.50 | 1 |
| seq-read-j1-cold | zerofs-nfs | 106.3 | 106 | 9.41 | 2.97 | 61.08 | 1 |
| seq-read-j1-warm | efs | 173.6 | 174 | 5.76 | 5.93 | 13.43 | 1 |
| seq-read-j1-warm | gp3 | 126.6 | 127 | 7.90 | 7.96 | 9.50 | 3 |
| seq-read-j1-warm | mountpoint | 1167.8 | 1168 | 0.85 | 0.49 | 2.97 | 3 |
| seq-read-j1-warm | mountpoint-cache | 126.5 | 126 | 7.90 | 8.03 | 9.11 | 3 |
| seq-read-j1-warm | nfs4s3-async-all | 77.5 | 78 | 12.89 | 1.70 | 102.24 | 3 |
| seq-read-j1-warm | zerofs-9p | 134.4 | 134 | 7.44 | 5.47 | 84.41 | 3 |
| seq-read-j1-warm | zerofs-nfs | 149.5 | 150 | 6.69 | 2.93 | 89.65 | 3 |
| seq-read-j4-cold | efs | 541.5 | 542 | 7.08 | 6.78 | 15.40 | 1 |
| seq-read-j4-cold | gp3 | 126.8 | 127 | 31.36 | 31.85 | 38.01 | 1 |
| seq-read-j4-cold | mountpoint | 1117.0 | 1117 | 2.76 | 0.56 | 94.90 | 1 |
| seq-read-j4-cold | mountpoint-cache | 141.6 | 142 | 20.12 | 0.43 | 221.25 | 1 |
| seq-read-j4-cold | nfs4s3-async-all | 194.2 | 194 | 20.33 | 5.08 | 119.01 | 1 |
| seq-read-j4-cold | zerofs-9p | 91.8 | 92 | 43.10 | 6.78 | 206.57 | 1 |
| seq-read-j4-cold | zerofs-nfs | 137.8 | 138 | 28.36 | 23.72 | 113.77 | 1 |
| seq-read-j4-warm | efs | 553.4 | 553 | 7.00 | 6.78 | 15.27 | 1 |
| seq-read-j4-warm | gp3 | 126.5 | 127 | 31.37 | 31.85 | 36.44 | 3 |
| seq-read-j4-warm | mountpoint | 1258.4 | 1258 | 2.49 | 0.63 | 58.98 | 3 |
| seq-read-j4-warm | mountpoint-cache | 126.5 | 126 | 21.60 | 8.72 | 17.96 | 3 |
| seq-read-j4-warm | nfs4s3-async-all | 199.7 | 200 | 19.55 | 5.08 | 111.67 | 3 |
| seq-read-j4-warm | zerofs-9p | 95.1 | 95 | 41.62 | 6.06 | 200.28 | 3 |
| seq-read-j4-warm | zerofs-nfs | 124.8 | 125 | 31.24 | 25.82 | 137.36 | 3 |
| seq-write-j1 | efs | 461.6 | 462 | 1.14 | 0.07 | 12.91 | 1 |
| seq-write-j1 | gp3 | 125.9 | 126 | 6.66 | 0.14 | 23.46 | 3 |
| seq-write-j1 | mountpoint | 977.1 | 977 | 0.74 | 0.65 | 1.63 | 3 |
| seq-write-j1 | mountpoint-cache | 963.1 | 963 | 0.78 | 0.65 | 2.15 | 3 |
| seq-write-j1 | nfs4s3-async-all | 245.9 | 246 | 3.48 | 0.08 | 24.77 | 3 |
| seq-write-j1 | zerofs-9p | 24.4 | 24 | 34.71 | 39.58 | 60.03 | 3 |
| seq-write-j1 | zerofs-nfs | 203.4 | 203 | 4.18 | 0.09 | 21.36 | 3 |
| seq-write-j4 | efs | 569.4 | 569 | 2.98 | 0.09 | 21.36 | 1 |
| seq-write-j4 | gp3 | 125.9 | 126 | 26.54 | 31.85 | 51.64 | 3 |
| seq-write-j4 | mountpoint | 933.0 | 933 | 3.14 | 0.92 | 54.26 | 3 |
| seq-write-j4 | mountpoint-cache | 937.5 | 938 | 3.11 | 0.86 | 49.55 | 3 |
| seq-write-j4 | nfs4s3-async-all | 261.2 | 261 | 13.42 | 0.10 | 88.60 | 3 |
| seq-write-j4 | zerofs-9p | 29.3 | 29 | 126.86 | 143.65 | 256.90 | 3 |
| seq-write-j4 | zerofs-nfs | 228.5 | 228 | 14.90 | 0.10 | 50.59 | 3 |

## Timed, in seconds

| Step | efs | gp3 | mountpoint | mountpoint-cache | nfs4s3-async-all | zerofs-9p | zerofs-nfs |
|---|---:|---:|---:|---:|---:|---:|---:|
| small-j1-create | 80.130 | 1.025 | 333.943 | 246.067 | 37.570 | 95.409 | 19.195 |
| small-j1-list | 6.525 | 0.127 | 0.286 | 0.224 | 6.782 | 20.584 | 12.392 |
| small-j1-remove | 33.887 | 0.136 | 76.705 | 35.412 | 11.281 | 8.289 | 15.001 |
| small-j8-create | 14.367 | 1.017 | 91.170 | 45.677 | 29.787 | 57.009 | 18.902 |
| small-j8-list | 5.567 | 0.125 | 0.345 | 0.331 | 3.413 | 20.620 | 5.166 |
| small-j8-remove | 33.835 | 0.134 | 76.248 | 35.907 | 13.020 | 8.469 | 16.283 |
| tree-unpack | 1568.844 | 0.094 |  |  | 463.895 | 298.507 | 496.723 |
| tree-git-add | 1485.873 | 0.374 |  |  | 1120.495 | 1332.304 | 875.402 |
| tree-git-status | 12.134 | 0.062 |  |  | 17.393 | 37.445 | 55.385 |
| tree-remove | 623.159 | 0.029 |  |  | 203.882 | 180.622 | 173.715 |
| number of small files | 10000 | 10000 | 1000 | 1000 | 10000 | 10000 | 10000 |

The numbers of small files differ, so compare the time per file.

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all | new | 0.655 |
| nfs4s3-async-all | after the writes | 40.472 |
| zerofs-9p | new | 1.198 |
| zerofs-9p | after the writes | 1.632 |
| zerofs-nfs | new | 1.404 |
| zerofs-nfs | after the writes | 1.634 |

## Checks

- fsck of nfs4s3-async-all: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 4.1%, largest 91.0%
