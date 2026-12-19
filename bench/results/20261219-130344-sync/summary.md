# 20261219-130344-sync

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
| nfs4s3 | in S3 | in S3 |
| nfs4s3-async-namespace | in S3 | may not be in S3 yet |
| nfs4s3-flush10 | in S3 | in S3 |
| nfs4s3-flush2 | in S3 | in S3 |
| nfs4s3-pipeline8 | in S3 | in S3 |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3 | 13.1 | 3343 | 0.30 | 0.30 | 0.34 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-namespace | 13.5 | 3452 | 0.29 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-flush10 | 13.1 | 3343 | 0.30 | 0.30 | 0.34 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-flush2 | 13.2 | 3380 | 0.30 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-pipeline8 | 13.5 | 3450 | 0.29 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-warm | nfs4s3 | 13.0 | 3316 | 0.30 | 0.30 | 0.34 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-namespace | 13.4 | 3421 | 0.29 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-flush10 | 12.9 | 3308 | 0.30 | 0.30 | 0.34 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-flush2 | 13.4 | 3419 | 0.29 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-pipeline8 | 13.6 | 3481 | 0.29 | 0.28 | 0.32 | 1 |
| rand-read-4k-qd16-cold | nfs4s3 | 36.0 | 9217 | 1.74 | 1.38 | 5.80 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-namespace | 39.8 | 10183 | 1.57 | 1.25 | 5.28 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-flush10 | 38.5 | 9854 | 1.62 | 1.30 | 5.41 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-flush2 | 40.7 | 10414 | 1.54 | 1.22 | 5.21 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-pipeline8 | 40.9 | 10463 | 1.53 | 1.19 | 5.28 | 1 |
| rand-read-4k-qd16-warm | nfs4s3 | 35.3 | 9040 | 1.77 | 1.40 | 6.00 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-namespace | 42.4 | 10853 | 1.47 | 1.16 | 4.95 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-flush10 | 35.2 | 9021 | 1.77 | 1.40 | 5.93 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-flush2 | 40.1 | 10267 | 1.56 | 1.24 | 5.21 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-pipeline8 | 42.2 | 10809 | 1.48 | 1.14 | 5.14 | 1 |
| rand-read-64k-qd1-cold | nfs4s3 | 151.5 | 2424 | 0.41 | 0.41 | 0.47 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-namespace | 153.6 | 2458 | 0.41 | 0.40 | 0.47 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-flush10 | 152.0 | 2433 | 0.41 | 0.41 | 0.47 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-flush2 | 151.8 | 2430 | 0.41 | 0.41 | 0.48 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-pipeline8 | 157.8 | 2525 | 0.40 | 0.40 | 0.47 | 1 |
| rand-read-64k-qd1-warm | nfs4s3 | 150.1 | 2401 | 0.42 | 0.42 | 0.48 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-namespace | 153.4 | 2455 | 0.41 | 0.40 | 0.48 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-flush10 | 148.9 | 2382 | 0.42 | 0.42 | 0.49 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-flush2 | 154.2 | 2467 | 0.40 | 0.40 | 0.47 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-pipeline8 | 156.4 | 2502 | 0.40 | 0.40 | 0.46 | 1 |
| rand-read-64k-qd16-cold | nfs4s3 | 550.7 | 8811 | 1.82 | 1.45 | 6.00 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-namespace | 549.1 | 8784 | 1.82 | 1.47 | 6.06 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-flush10 | 509.2 | 8147 | 1.96 | 1.60 | 6.46 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-flush2 | 545.7 | 8731 | 1.83 | 1.47 | 6.13 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-pipeline8 | 571.6 | 9146 | 1.75 | 1.50 | 5.73 | 1 |
| rand-read-64k-qd16-warm | nfs4s3 | 498.5 | 7975 | 2.01 | 1.61 | 6.65 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-namespace | 573.9 | 9182 | 1.74 | 1.53 | 5.60 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-flush10 | 491.6 | 7865 | 2.03 | 1.63 | 6.72 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-flush2 | 549.5 | 8791 | 1.82 | 1.47 | 6.00 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-pipeline8 | 573.1 | 9168 | 1.74 | 1.52 | 5.67 | 1 |
| rand-write-buffered | nfs4s3 | 39.9 | 10223 | 0.10 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-async-namespace | 41.1 | 10519 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-flush10 | 41.6 | 10662 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-flush2 | 41.1 | 10512 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-pipeline8 | 41.5 | 10615 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-fsync-j1 | nfs4s3 | 0.1 | 24 | 41.19 | 40.11 | 84.41 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-namespace | 0.1 | 24 | 41.41 | 40.11 | 81.26 | 1 |
| rand-write-fsync-j1 | nfs4s3-flush10 | 0.1 | 24 | 41.07 | 40.11 | 77.07 | 1 |
| rand-write-fsync-j1 | nfs4s3-flush2 | 0.1 | 24 | 41.03 | 39.58 | 86.51 | 1 |
| rand-write-fsync-j1 | nfs4s3-pipeline8 | 0.1 | 25 | 40.72 | 39.58 | 83.36 | 1 |
| rand-write-fsync-j16 | nfs4s3 | 0.6 | 162 | 98.78 | 94.90 | 162.53 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-namespace | 0.6 | 160 | 100.12 | 95.94 | 162.53 | 1 |
| rand-write-fsync-j16 | nfs4s3-flush10 | 0.6 | 163 | 98.36 | 93.85 | 162.53 | 1 |
| rand-write-fsync-j16 | nfs4s3-flush2 | 0.6 | 160 | 99.81 | 93.85 | 166.72 | 1 |
| rand-write-fsync-j16 | nfs4s3-pipeline8 | 1.0 | 259 | 61.79 | 61.60 | 99.09 | 1 |
| seq-read-j1-cold | nfs4s3 | 152.2 | 152 | 6.56 | 1.70 | 54.79 | 1 |
| seq-read-j1-cold | nfs4s3-async-namespace | 177.3 | 177 | 5.63 | 1.70 | 65.27 | 1 |
| seq-read-j1-cold | nfs4s3-flush10 | 165.8 | 166 | 6.02 | 1.70 | 106.43 | 1 |
| seq-read-j1-cold | nfs4s3-flush2 | 188.5 | 189 | 5.29 | 1.70 | 57.93 | 1 |
| seq-read-j1-cold | nfs4s3-pipeline8 | 168.9 | 169 | 5.91 | 1.71 | 70.78 | 1 |
| seq-read-j1-warm | nfs4s3 | 584.5 | 584 | 1.70 | 1.68 | 2.61 | 1 |
| seq-read-j1-warm | nfs4s3-async-namespace | 587.2 | 587 | 1.69 | 1.68 | 1.81 | 1 |
| seq-read-j1-warm | nfs4s3-flush10 | 589.9 | 590 | 1.69 | 1.68 | 1.74 | 1 |
| seq-read-j1-warm | nfs4s3-flush2 | 581.8 | 582 | 1.71 | 1.68 | 2.28 | 1 |
| seq-read-j1-warm | nfs4s3-pipeline8 | 589.9 | 590 | 1.69 | 1.68 | 1.79 | 1 |
| seq-read-j4-cold | nfs4s3 | 271.2 | 271 | 13.12 | 3.39 | 137.36 | 1 |
| seq-read-j4-cold | nfs4s3-async-namespace | 254.0 | 254 | 13.42 | 1.73 | 154.14 | 1 |
| seq-read-j4-cold | nfs4s3-flush10 | 265.6 | 266 | 12.52 | 3.39 | 127.40 | 1 |
| seq-read-j4-cold | nfs4s3-flush2 | 267.2 | 267 | 12.94 | 3.39 | 128.45 | 1 |
| seq-read-j4-cold | nfs4s3-pipeline8 | 266.7 | 267 | 13.14 | 4.95 | 147.85 | 1 |
| seq-read-j4-warm | nfs4s3 | 589.9 | 590 | 6.64 | 5.21 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-async-namespace | 589.9 | 590 | 6.66 | 5.34 | 13.57 | 1 |
| seq-read-j4-warm | nfs4s3-flush10 | 584.5 | 584 | 6.71 | 5.87 | 13.57 | 1 |
| seq-read-j4-warm | nfs4s3-flush2 | 581.8 | 582 | 6.72 | 6.72 | 13.57 | 1 |
| seq-read-j4-warm | nfs4s3-pipeline8 | 589.9 | 590 | 6.66 | 5.73 | 13.57 | 1 |
| seq-write-j1 | nfs4s3 | 155.0 | 155 | 0.07 | 0.07 | 0.10 | 1 |
| seq-write-j1 | nfs4s3-async-namespace | 168.2 | 168 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j1 | nfs4s3-flush10 | 155.2 | 155 | 0.07 | 0.07 | 0.10 | 1 |
| seq-write-j1 | nfs4s3-flush2 | 157.8 | 158 | 0.07 | 0.07 | 0.13 | 1 |
| seq-write-j1 | nfs4s3-pipeline8 | 160.4 | 160 | 0.07 | 0.07 | 0.10 | 1 |
| seq-write-j4 | nfs4s3 | 180.5 | 181 | 0.08 | 0.07 | 0.16 | 1 |
| seq-write-j4 | nfs4s3-async-namespace | 196.9 | 197 | 0.09 | 0.08 | 0.16 | 1 |
| seq-write-j4 | nfs4s3-flush10 | 188.0 | 188 | 0.09 | 0.08 | 0.19 | 1 |
| seq-write-j4 | nfs4s3-flush2 | 199.7 | 200 | 0.09 | 0.08 | 0.19 | 1 |
| seq-write-j4 | nfs4s3-pipeline8 | 207.5 | 207 | 0.08 | 0.07 | 0.15 | 1 |

## Timed, in seconds

| Step | nfs4s3 | nfs4s3-async-namespace | nfs4s3-flush10 | nfs4s3-flush2 | nfs4s3-pipeline8 |
|---|---:|---:|---:|---:|---:|
| small-j1-create | 17.209 | 8.957 | 17.207 | 18.208 | 18.456 |
| small-j1-list | 0.043 | 0.042 | 0.044 | 0.044 | 0.043 |
| small-j1-remove | 8.481 | 0.179 | 8.549 | 9.879 | 9.307 |
| small-j8-create | 4.936 | 2.933 | 4.934 | 6.435 | 3.182 |
| small-j8-list | 0.051 | 0.049 | 0.051 | 0.050 | 0.051 |
| small-j8-remove | 8.560 | 0.176 | 8.753 | 11.461 | 8.846 |
| number of small files | 200 | 200 | 200 | 200 | 200 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3 | new | 0.659 |
| nfs4s3 | after the writes | 2.270 |
| nfs4s3-async-namespace | new | 0.655 |
| nfs4s3-async-namespace | after the writes | 2.045 |
| nfs4s3-flush10 | new | 0.653 |
| nfs4s3-flush10 | after the writes | 2.276 |
| nfs4s3-flush2 | new | 0.762 |
| nfs4s3-flush2 | after the writes | 2.267 |
| nfs4s3-pipeline8 | new | 0.659 |
| nfs4s3-pipeline8 | after the writes | 3.338 |

## Checks

- fsck of nfs4s3: 0 problems
- fsck of nfs4s3-async-namespace: 0 problems
- fsck of nfs4s3-flush10: 0 problems
- fsck of nfs4s3-flush2: 0 problems
- fsck of nfs4s3-pipeline8: 0 problems
- no job failed
