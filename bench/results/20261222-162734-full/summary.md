# 20261222-162734-full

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
| knfsd-gp3-async | may not be on the volume yet | may not be on the volume yet |
| mountpoint | in S3 when the file is closed | in S3 |
| mountpoint-cache | in S3 when the file is closed | in S3 |
| zerofs-9p | may not be in S3 yet | may not be in S3 yet |
| zerofs-nfs | may not be in S3 yet | may not be in S3 yet |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | efs | 1.3 | 336 | 2.98 | 2.87 | 5.47 | 1 |
| rand-read-4k-qd1-cold | knfsd-gp3-async | 5.2 | 1341 | 0.74 | 0.73 | 0.95 | 1 |
| rand-read-4k-qd1-cold | mountpoint | 0.0 | 10 | 98.28 | 92.80 | 198.18 | 1 |
| rand-read-4k-qd1-cold | mountpoint-cache | 0.0 | 9 | 106.48 | 104.33 | 223.35 | 1 |
| rand-read-4k-qd1-cold | zerofs-9p | 0.0 | 12 | 83.65 | 86.51 | 137.36 | 1 |
| rand-read-4k-qd1-cold | zerofs-nfs | 0.0 | 10 | 99.59 | 99.09 | 158.33 | 1 |
| rand-read-4k-qd1-warm | efs | 1.7 | 441 | 2.27 | 2.77 | 4.23 | 1 |
| rand-read-4k-qd1-warm | knfsd-gp3-async | 21.4 | 5483 | 0.18 | 0.18 | 0.21 | 3 |
| rand-read-4k-qd1-warm | mountpoint | 0.0 | 12 | 86.46 | 85.46 | 179.31 | 3 |
| rand-read-4k-qd1-warm | mountpoint-cache | 0.8 | 209 | 4.79 | 0.24 | 23.72 | 3 |
| rand-read-4k-qd1-warm | zerofs-9p | 2.9 | 738 | 1.35 | 0.49 | 30.28 | 3 |
| rand-read-4k-qd1-warm | zerofs-nfs | 1.2 | 295 | 3.39 | 1.11 | 35.91 | 3 |
| rand-read-4k-qd16-cold | efs | 21.1 | 5398 | 2.96 | 2.87 | 5.08 | 1 |
| rand-read-4k-qd16-cold | knfsd-gp3-async | 11.7 | 3000 | 5.33 | 5.34 | 7.70 | 1 |
| rand-read-4k-qd16-cold | mountpoint | 0.0 | 10 | 1508.03 | 1518.34 | 1803.55 | 1 |
| rand-read-4k-qd16-cold | mountpoint-cache | 0.0 | 10 | 1629.24 | 1652.56 | 2122.32 | 1 |
| rand-read-4k-qd16-cold | zerofs-9p | 0.0 | 12 | 1280.68 | 1283.46 | 1484.78 | 1 |
| rand-read-4k-qd16-cold | zerofs-nfs | 3.6 | 925 | 17.30 | 24.25 | 44.30 | 1 |
| rand-read-4k-qd16-warm | efs | 129.3 | 33113 | 0.48 | 0.47 | 0.69 | 1 |
| rand-read-4k-qd16-warm | knfsd-gp3-async | 227.9 | 58346 | 0.27 | 0.27 | 0.38 | 3 |
| rand-read-4k-qd16-warm | mountpoint | 0.0 | 11 | 1410.91 | 1434.45 | 1736.44 | 3 |
| rand-read-4k-qd16-warm | mountpoint-cache | 0.8 | 212 | 75.58 | 55.84 | 231.74 | 3 |
| rand-read-4k-qd16-warm | zerofs-9p | 3.1 | 799 | 20.02 | 7.63 | 221.25 | 3 |
| rand-read-4k-qd16-warm | zerofs-nfs | 7.6 | 1954 | 8.19 | 6.39 | 41.68 | 3 |
| rand-read-64k-qd1-cold | efs | 19.2 | 307 | 3.26 | 3.19 | 5.08 | 1 |
| rand-read-64k-qd1-cold | knfsd-gp3-async | 61.6 | 985 | 1.01 | 1.04 | 1.61 | 1 |
| rand-read-64k-qd1-cold | mountpoint | 0.6 | 10 | 100.14 | 94.90 | 208.67 | 1 |
| rand-read-64k-qd1-cold | mountpoint-cache | 0.6 | 10 | 100.93 | 99.09 | 202.38 | 1 |
| rand-read-64k-qd1-cold | zerofs-9p | 0.8 | 12 | 80.88 | 82.31 | 152.04 | 1 |
| rand-read-64k-qd1-cold | zerofs-nfs | 2.2 | 35 | 28.87 | 28.18 | 54.26 | 1 |
| rand-read-64k-qd1-warm | efs | 22.1 | 354 | 2.82 | 3.00 | 4.49 | 1 |
| rand-read-64k-qd1-warm | knfsd-gp3-async | 245.9 | 3934 | 0.25 | 0.25 | 0.30 | 3 |
| rand-read-64k-qd1-warm | mountpoint | 0.7 | 11 | 90.55 | 88.60 | 185.60 | 3 |
| rand-read-64k-qd1-warm | mountpoint-cache | 13.5 | 216 | 4.63 | 0.24 | 16.91 | 3 |
| rand-read-64k-qd1-warm | zerofs-9p | 45.9 | 734 | 1.36 | 0.77 | 24.51 | 3 |
| rand-read-64k-qd1-warm | zerofs-nfs | 20.0 | 320 | 3.13 | 1.24 | 32.90 | 3 |
| rand-read-64k-qd16-cold | efs | 351.3 | 5621 | 2.84 | 3.00 | 4.69 | 1 |
| rand-read-64k-qd16-cold | knfsd-gp3-async | 168.3 | 2693 | 5.94 | 1.74 | 16.71 | 1 |
| rand-read-64k-qd16-cold | mountpoint | 0.7 | 10 | 1544.75 | 1551.89 | 1820.33 | 1 |
| rand-read-64k-qd16-cold | mountpoint-cache | 0.6 | 10 | 1579.66 | 1602.22 | 1937.77 | 1 |
| rand-read-64k-qd16-cold | zerofs-9p | 0.8 | 12 | 1267.16 | 1283.46 | 1484.78 | 1 |
| rand-read-64k-qd16-cold | zerofs-nfs | 55.5 | 888 | 18.01 | 25.03 | 46.92 | 1 |
| rand-read-64k-qd16-warm | efs | 356.9 | 5711 | 2.80 | 3.00 | 4.18 | 1 |
| rand-read-64k-qd16-warm | knfsd-gp3-async | 590.4 | 9447 | 1.69 | 1.68 | 1.76 | 3 |
| rand-read-64k-qd16-warm | mountpoint | 0.7 | 11 | 1405.20 | 1417.67 | 1686.11 | 3 |
| rand-read-64k-qd16-warm | mountpoint-cache | 13.6 | 217 | 73.75 | 55.84 | 225.44 | 3 |
| rand-read-64k-qd16-warm | zerofs-9p | 46.3 | 740 | 21.60 | 12.39 | 198.18 | 3 |
| rand-read-64k-qd16-warm | zerofs-nfs | 114.5 | 1832 | 8.73 | 6.19 | 42.21 | 3 |
| rand-write-buffered | efs | 8.0 | 2059 | 0.00 | 0.00 | 0.01 | 1 |
| rand-write-buffered | knfsd-gp3-async | 410.1 | 104983 | 0.00 | 0.00 | 0.00 | 3 |
| rand-write-buffered | zerofs-9p | 9.3 | 2371 | 0.27 | 0.17 | 1.42 | 3 |
| rand-write-buffered | zerofs-nfs | 135.8 | 34771 | 0.03 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | efs | 0.4 | 115 | 8.72 | 8.59 | 12.26 | 1 |
| rand-write-fsync-j1 | knfsd-gp3-async | 21.3 | 5457 | 0.18 | 0.18 | 0.21 | 3 |
| rand-write-fsync-j1 | zerofs-9p | 0.0 | 4 | 232.43 | 113.77 | 6945.77 | 3 |
| rand-write-fsync-j1 | zerofs-nfs | 1.7 | 431 | 2.31 | 1.16 | 30.80 | 3 |
| rand-write-fsync-j16 | efs | 7.2 | 1839 | 8.69 | 8.59 | 12.12 | 1 |
| rand-write-fsync-j16 | knfsd-gp3-async | 188.0 | 48122 | 0.31 | 0.31 | 0.49 | 3 |
| rand-write-fsync-j16 | zerofs-9p | 0.1 | 17 | 952.02 | 240.12 | 10133.44 | 3 |
| rand-write-fsync-j16 | zerofs-nfs | 7.3 | 1880 | 8.50 | 7.77 | 15.66 | 3 |
| seq-read-j1-cold | efs | 152.5 | 152 | 6.56 | 6.00 | 17.69 | 1 |
| seq-read-j1-cold | knfsd-gp3-async | 127.0 | 127 | 7.87 | 7.24 | 14.75 | 1 |
| seq-read-j1-cold | mountpoint | 1171.3 | 1171 | 0.85 | 0.43 | 1.88 | 1 |
| seq-read-j1-cold | mountpoint-cache | 146.7 | 147 | 6.82 | 0.40 | 2.21 | 1 |
| seq-read-j1-cold | zerofs-9p | 149.8 | 150 | 6.67 | 5.54 | 51.12 | 1 |
| seq-read-j1-cold | zerofs-nfs | 131.8 | 132 | 7.59 | 2.38 | 93.85 | 1 |
| seq-read-j1-warm | efs | 162.9 | 163 | 6.14 | 6.00 | 14.88 | 1 |
| seq-read-j1-warm | knfsd-gp3-async | 591.7 | 592 | 1.69 | 1.68 | 1.76 | 3 |
| seq-read-j1-warm | mountpoint | 1320.9 | 1321 | 0.75 | 0.45 | 1.48 | 3 |
| seq-read-j1-warm | mountpoint-cache | 126.5 | 126 | 7.91 | 8.03 | 9.11 | 3 |
| seq-read-j1-warm | zerofs-9p | 131.0 | 131 | 7.63 | 6.52 | 80.22 | 3 |
| seq-read-j1-warm | zerofs-nfs | 116.2 | 116 | 8.60 | 2.38 | 95.94 | 3 |
| seq-read-j4-cold | efs | 549.9 | 550 | 7.09 | 6.78 | 15.27 | 1 |
| seq-read-j4-cold | knfsd-gp3-async | 127.0 | 127 | 31.46 | 30.80 | 73.92 | 1 |
| seq-read-j4-cold | mountpoint | 1084.7 | 1085 | 2.88 | 0.50 | 90.70 | 1 |
| seq-read-j4-cold | mountpoint-cache | 144.3 | 144 | 19.90 | 0.41 | 244.32 | 1 |
| seq-read-j4-cold | zerofs-9p | 94.4 | 94 | 42.01 | 5.67 | 206.57 | 1 |
| seq-read-j4-cold | zerofs-nfs | 129.1 | 129 | 30.72 | 25.03 | 132.64 | 1 |
| seq-read-j4-warm | efs | 561.1 | 561 | 6.97 | 6.78 | 14.61 | 1 |
| seq-read-j4-warm | knfsd-gp3-async | 591.7 | 592 | 6.75 | 6.72 | 15.14 | 3 |
| seq-read-j4-warm | mountpoint | 1276.0 | 1276 | 2.41 | 0.54 | 34.87 | 3 |
| seq-read-j4-warm | mountpoint-cache | 126.5 | 126 | 19.60 | 8.03 | 8.98 | 3 |
| seq-read-j4-warm | zerofs-9p | 160.3 | 160 | 22.23 | 8.16 | 175.11 | 3 |
| seq-read-j4-warm | zerofs-nfs | 312.1 | 312 | 10.89 | 5.08 | 91.75 | 3 |
| seq-write-j1 | efs | 557.4 | 557 | 0.78 | 0.07 | 9.63 | 1 |
| seq-write-j1 | knfsd-gp3-async | 123.8 | 124 | 7.15 | 8.85 | 25.56 | 3 |
| seq-write-j1 | mountpoint | 1045.2 | 1045 | 0.74 | 0.63 | 2.97 | 3 |
| seq-write-j1 | mountpoint-cache | 1037.6 | 1038 | 0.74 | 0.64 | 3.10 | 3 |
| seq-write-j1 | zerofs-9p | 26.9 | 27 | 30.93 | 35.91 | 60.03 | 3 |
| seq-write-j1 | zerofs-nfs | 193.0 | 193 | 4.44 | 0.07 | 35.91 | 3 |
| seq-write-j4 | efs | 567.6 | 568 | 2.97 | 0.08 | 21.36 | 1 |
| seq-write-j4 | knfsd-gp3-async | 125.4 | 125 | 27.13 | 23.72 | 206.57 | 3 |
| seq-write-j4 | mountpoint | 998.8 | 999 | 3.00 | 0.95 | 60.56 | 3 |
| seq-write-j4 | mountpoint-cache | 984.4 | 984 | 3.10 | 0.93 | 57.93 | 3 |
| seq-write-j4 | zerofs-9p | 28.7 | 29 | 128.96 | 149.95 | 244.32 | 3 |
| seq-write-j4 | zerofs-nfs | 247.9 | 248 | 14.12 | 0.09 | 47.45 | 3 |

## Timed, in seconds

| Step | efs | knfsd-gp3-async | mountpoint | mountpoint-cache | zerofs-9p | zerofs-nfs |
|---|---:|---:|---:|---:|---:|---:|
| small-j1-create | 83.339 | 8.006 | 321.070 | 244.540 | 98.018 | 21.435 |
| small-j1-list | 7.679 | 1.751 | 0.219 | 0.198 | 20.928 | 12.269 |
| small-j1-remove | 35.532 | 1.815 | 74.626 | 34.922 | 9.068 | 13.756 |
| small-j8-create | 15.842 | 3.566 | 89.115 | 45.861 | 58.443 | 17.873 |
| small-j8-list | 6.586 | 1.395 | 0.346 | 0.335 | 20.944 | 4.919 |
| small-j8-remove | 35.642 | 1.801 | 74.971 | 35.894 | 9.021 | 15.373 |
| tree-unpack | 1622.280 | 114.799 |  |  | 305.558 | 462.025 |
| tree-git-add | 1548.473 | 182.961 |  |  | 1347.652 | 798.016 |
| tree-git-status | 12.453 | 3.676 |  |  | 38.704 | 53.544 |
| tree-remove | 649.032 | 35.869 |  |  | 184.597 | 169.543 |
| number of small files | 10000 | 10000 | 1000 | 1000 | 10000 | 10000 |

The numbers of small files differ, so compare the time per file.

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| knfsd-gp3-async | new | 0.272 |
| knfsd-gp3-async | after the writes | 0.274 |
| zerofs-9p | new | 1.193 |
| zerofs-9p | after the writes | 1.739 |
| zerofs-nfs | new | 1.411 |
| zerofs-nfs | after the writes | 1.617 |

## Checks

- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 4.5%, largest 86.4%
