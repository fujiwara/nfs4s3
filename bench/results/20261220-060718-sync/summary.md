# 20261220-060718-sync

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
| rand-read-4k-qd1-cold | nfs4s3 | 13.4 | 3419 | 0.29 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-namespace | 13.3 | 3399 | 0.29 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-flush10 | 13.5 | 3444 | 0.29 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-flush2 | 13.2 | 3384 | 0.29 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-pipeline8 | 13.5 | 3459 | 0.29 | 0.29 | 0.32 | 1 |
| rand-read-4k-qd1-warm | nfs4s3 | 13.4 | 3426 | 0.29 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-namespace | 13.2 | 3380 | 0.30 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-flush10 | 13.4 | 3421 | 0.29 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-flush2 | 13.3 | 3399 | 0.29 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-pipeline8 | 13.4 | 3435 | 0.29 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd16-cold | nfs4s3 | 40.0 | 10246 | 1.56 | 1.24 | 5.28 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-namespace | 40.1 | 10273 | 1.56 | 1.24 | 5.21 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-flush10 | 39.8 | 10193 | 1.57 | 1.24 | 5.34 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-flush2 | 41.2 | 10551 | 1.52 | 1.20 | 5.14 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-pipeline8 | 40.4 | 10347 | 1.55 | 1.22 | 5.28 | 1 |
| rand-read-4k-qd16-warm | nfs4s3 | 40.2 | 10302 | 1.55 | 1.22 | 5.21 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-namespace | 37.0 | 9484 | 1.69 | 1.34 | 5.67 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-flush10 | 36.8 | 9416 | 1.70 | 1.34 | 5.67 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-flush2 | 40.3 | 10323 | 1.55 | 1.22 | 5.21 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-pipeline8 | 40.4 | 10349 | 1.55 | 1.22 | 5.21 | 1 |
| rand-read-64k-qd1-cold | nfs4s3 | 155.1 | 2481 | 0.40 | 0.40 | 0.46 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-namespace | 156.5 | 2505 | 0.40 | 0.40 | 0.46 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-flush10 | 154.6 | 2473 | 0.40 | 0.40 | 0.46 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-flush2 | 155.1 | 2482 | 0.40 | 0.40 | 0.47 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-pipeline8 | 154.7 | 2475 | 0.40 | 0.40 | 0.46 | 1 |
| rand-read-64k-qd1-warm | nfs4s3 | 157.2 | 2515 | 0.40 | 0.40 | 0.46 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-namespace | 151.9 | 2430 | 0.41 | 0.41 | 0.47 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-flush10 | 155.2 | 2483 | 0.40 | 0.40 | 0.46 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-flush2 | 155.4 | 2486 | 0.40 | 0.40 | 0.46 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-pipeline8 | 155.2 | 2483 | 0.40 | 0.40 | 0.46 | 1 |
| rand-read-64k-qd16-cold | nfs4s3 | 547.7 | 8762 | 1.83 | 1.47 | 6.06 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-namespace | 528.2 | 8450 | 1.89 | 1.52 | 6.32 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-flush10 | 562.3 | 8997 | 1.78 | 1.47 | 5.87 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-flush2 | 552.2 | 8834 | 1.81 | 1.47 | 6.06 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-pipeline8 | 559.3 | 8949 | 1.79 | 1.47 | 5.93 | 1 |
| rand-read-64k-qd16-warm | nfs4s3 | 548.4 | 8774 | 1.82 | 1.47 | 6.00 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-namespace | 515.7 | 8251 | 1.94 | 1.55 | 6.46 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-flush10 | 509.7 | 8154 | 1.96 | 1.56 | 6.52 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-flush2 | 548.2 | 8771 | 1.82 | 1.47 | 6.06 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-pipeline8 | 550.9 | 8813 | 1.81 | 1.45 | 6.06 | 1 |
| rand-write-buffered | nfs4s3 | 43.5 | 11126 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-async-namespace | 42.9 | 10991 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-flush10 | 43.3 | 11086 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-flush2 | 42.6 | 10912 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-pipeline8 | 42.5 | 10887 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-fsync-j1 | nfs4s3 | 0.1 | 25 | 39.34 | 38.54 | 78.12 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-namespace | 0.1 | 26 | 38.66 | 37.49 | 76.02 | 1 |
| rand-write-fsync-j1 | nfs4s3-flush10 | 0.1 | 26 | 39.19 | 38.01 | 74.97 | 1 |
| rand-write-fsync-j1 | nfs4s3-flush2 | 0.1 | 25 | 39.74 | 38.54 | 78.12 | 1 |
| rand-write-fsync-j1 | nfs4s3-pipeline8 | 0.1 | 25 | 39.44 | 38.54 | 74.97 | 1 |
| rand-write-fsync-j16 | nfs4s3 | 0.7 | 167 | 95.46 | 88.60 | 177.21 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-namespace | 0.7 | 173 | 92.64 | 86.51 | 170.92 | 1 |
| rand-write-fsync-j16 | nfs4s3-flush10 | 0.7 | 169 | 94.78 | 88.60 | 170.92 | 1 |
| rand-write-fsync-j16 | nfs4s3-flush2 | 0.6 | 165 | 96.83 | 90.70 | 191.89 | 1 |
| rand-write-fsync-j16 | nfs4s3-pipeline8 | 1.0 | 267 | 59.93 | 59.51 | 99.09 | 1 |
| seq-read-j1-cold | nfs4s3 | 192.8 | 193 | 5.18 | 1.70 | 69.73 | 1 |
| seq-read-j1-cold | nfs4s3-async-namespace | 210.5 | 211 | 4.74 | 1.70 | 47.97 | 1 |
| seq-read-j1-cold | nfs4s3-flush10 | 194.8 | 195 | 5.13 | 1.70 | 56.89 | 1 |
| seq-read-j1-cold | nfs4s3-flush2 | 199.4 | 199 | 5.00 | 1.70 | 53.74 | 1 |
| seq-read-j1-cold | nfs4s3-pipeline8 | 205.1 | 205 | 4.86 | 1.70 | 73.92 | 1 |
| seq-read-j1-warm | nfs4s3 | 589.9 | 590 | 1.69 | 1.68 | 1.71 | 1 |
| seq-read-j1-warm | nfs4s3-async-namespace | 587.2 | 587 | 1.69 | 1.68 | 1.79 | 1 |
| seq-read-j1-warm | nfs4s3-flush10 | 589.9 | 590 | 1.69 | 1.68 | 1.78 | 1 |
| seq-read-j1-warm | nfs4s3-flush2 | 581.8 | 582 | 1.71 | 1.68 | 2.70 | 1 |
| seq-read-j1-warm | nfs4s3-pipeline8 | 584.5 | 584 | 1.70 | 1.68 | 2.51 | 1 |
| seq-read-j4-cold | nfs4s3 | 289.6 | 290 | 12.35 | 4.55 | 110.62 | 1 |
| seq-read-j4-cold | nfs4s3-async-namespace | 298.4 | 298 | 11.98 | 3.39 | 119.01 | 1 |
| seq-read-j4-cold | nfs4s3-flush10 | 297.7 | 298 | 11.32 | 3.36 | 125.30 | 1 |
| seq-read-j4-cold | nfs4s3-flush2 | 297.0 | 297 | 12.29 | 5.08 | 107.48 | 1 |
| seq-read-j4-cold | nfs4s3-pipeline8 | 306.2 | 306 | 11.73 | 3.36 | 120.06 | 1 |
| seq-read-j4-warm | nfs4s3 | 587.2 | 587 | 6.67 | 6.72 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-async-namespace | 589.9 | 590 | 6.65 | 6.72 | 13.43 | 1 |
| seq-read-j4-warm | nfs4s3-flush10 | 587.2 | 587 | 6.70 | 6.78 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-flush2 | 584.5 | 584 | 6.73 | 6.78 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-pipeline8 | 589.9 | 590 | 6.61 | 5.14 | 12.65 | 1 |
| seq-write-j1 | nfs4s3 | 162.0 | 162 | 0.07 | 0.07 | 0.11 | 1 |
| seq-write-j1 | nfs4s3-async-namespace | 164.1 | 164 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j1 | nfs4s3-flush10 | 155.3 | 155 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j1 | nfs4s3-flush2 | 151.8 | 152 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j1 | nfs4s3-pipeline8 | 159.8 | 160 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j4 | nfs4s3 | 191.9 | 192 | 0.08 | 0.07 | 0.15 | 1 |
| seq-write-j4 | nfs4s3-async-namespace | 158.0 | 158 | 0.09 | 0.08 | 0.16 | 1 |
| seq-write-j4 | nfs4s3-flush10 | 200.9 | 201 | 0.09 | 0.08 | 0.19 | 1 |
| seq-write-j4 | nfs4s3-flush2 | 154.6 | 155 | 0.08 | 0.08 | 0.16 | 1 |
| seq-write-j4 | nfs4s3-pipeline8 | 210.5 | 211 | 0.08 | 0.07 | 0.14 | 1 |

## Timed, in seconds

| Step | nfs4s3 | nfs4s3-async-namespace | nfs4s3-flush10 | nfs4s3-flush2 | nfs4s3-pipeline8 |
|---|---:|---:|---:|---:|---:|
| small-j1-create | 16.454 | 8.706 | 16.207 | 16.316 | 17.456 |
| small-j1-list | 0.039 | 0.043 | 0.043 | 0.043 | 0.043 |
| small-j1-remove | 8.191 | 0.130 | 7.853 | 8.018 | 8.467 |
| small-j8-create | 4.938 | 2.685 | 4.939 | 4.936 | 3.188 |
| small-j8-list | 0.052 | 0.050 | 0.048 | 0.050 | 0.051 |
| small-j8-remove | 8.543 | 0.140 | 8.172 | 8.548 | 8.221 |
| number of small files | 200 | 200 | 200 | 200 | 200 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3 | new | 0.656 |
| nfs4s3 | after the writes | 1.651 |
| nfs4s3-async-namespace | new | 0.656 |
| nfs4s3-async-namespace | after the writes | 1.322 |
| nfs4s3-flush10 | new | 0.657 |
| nfs4s3-flush10 | after the writes | 1.659 |
| nfs4s3-flush2 | new | 0.550 |
| nfs4s3-flush2 | after the writes | 1.543 |
| nfs4s3-pipeline8 | new | 0.659 |
| nfs4s3-pipeline8 | after the writes | 2.308 |

## Checks

- fsck of nfs4s3: 0 problems
- fsck of nfs4s3-async-namespace: 0 problems
- fsck of nfs4s3-flush10: 0 problems
- fsck of nfs4s3-flush2: 0 problems
- fsck of nfs4s3-pipeline8: 0 problems
- no job failed
