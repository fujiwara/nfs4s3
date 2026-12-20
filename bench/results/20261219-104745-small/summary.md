# 20261219-104745-small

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
| nfs4s3-async-all-inline900 | in S3 | in S3 |
| nfs4s3-async-all-merge | in S3 | in S3 |
| nfs4s3-async-all-nomerge | in S3 | in S3 |
| nfs4s3-inline900 | in S3 | in S3 |
| nfs4s3-merge | in S3 | in S3 |
| nfs4s3-nomerge | in S3 | in S3 |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3-async-all-inline900 | 14.2 | 3645 | 0.27 | 0.27 | 0.31 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all-merge | 13.2 | 3391 | 0.29 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all-nomerge | 12.7 | 3258 | 0.31 | 0.31 | 0.35 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-inline900 | 14.2 | 3638 | 0.27 | 0.27 | 0.31 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-merge | 13.6 | 3477 | 0.29 | 0.28 | 0.32 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-nomerge | 13.5 | 3459 | 0.29 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-inline900 | 14.2 | 3635 | 0.27 | 0.27 | 0.31 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-merge | 13.3 | 3393 | 0.29 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-nomerge | 13.1 | 3362 | 0.30 | 0.30 | 0.33 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-inline900 | 14.2 | 3637 | 0.27 | 0.27 | 0.31 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-merge | 13.4 | 3441 | 0.29 | 0.29 | 0.33 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-nomerge | 13.6 | 3471 | 0.29 | 0.28 | 0.33 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all-inline900 | 44.4 | 11366 | 1.41 | 1.04 | 5.08 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all-merge | 40.1 | 10254 | 1.56 | 1.24 | 5.28 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all-nomerge | 37.9 | 9699 | 1.65 | 1.34 | 5.41 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-inline900 | 46.3 | 11852 | 1.35 | 0.99 | 4.88 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-merge | 38.3 | 9805 | 1.63 | 1.29 | 5.54 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-nomerge | 38.4 | 9820 | 1.63 | 1.27 | 5.54 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all-inline900 | 46.5 | 11903 | 1.34 | 0.99 | 4.82 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all-merge | 38.4 | 9828 | 1.63 | 1.30 | 5.41 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all-nomerge | 36.7 | 9392 | 1.70 | 1.38 | 5.60 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-inline900 | 45.1 | 11554 | 1.38 | 1.01 | 5.01 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-merge | 41.0 | 10498 | 1.52 | 1.19 | 5.28 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-nomerge | 41.4 | 10595 | 1.51 | 1.17 | 5.21 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all-inline900 | 164.2 | 2627 | 0.38 | 0.38 | 0.44 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all-merge | 153.0 | 2448 | 0.41 | 0.41 | 0.47 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all-nomerge | 149.0 | 2384 | 0.42 | 0.42 | 0.48 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-inline900 | 163.3 | 2614 | 0.38 | 0.38 | 0.44 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-merge | 156.0 | 2496 | 0.40 | 0.40 | 0.47 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-nomerge | 153.5 | 2457 | 0.41 | 0.40 | 0.47 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all-inline900 | 161.7 | 2587 | 0.39 | 0.39 | 0.45 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all-merge | 152.8 | 2444 | 0.41 | 0.40 | 0.48 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all-nomerge | 150.9 | 2414 | 0.41 | 0.41 | 0.48 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-inline900 | 162.4 | 2599 | 0.38 | 0.38 | 0.45 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-merge | 155.6 | 2490 | 0.40 | 0.40 | 0.46 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-nomerge | 152.8 | 2444 | 0.41 | 0.41 | 0.47 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all-inline900 | 588.7 | 9419 | 1.70 | 1.68 | 4.18 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all-merge | 533.0 | 8527 | 1.88 | 1.50 | 6.26 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all-nomerge | 520.6 | 8329 | 1.92 | 1.53 | 6.39 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-inline900 | 587.2 | 9394 | 1.70 | 1.66 | 4.55 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-merge | 564.7 | 9035 | 1.77 | 1.47 | 5.87 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-nomerge | 561.7 | 8986 | 1.78 | 1.48 | 6.00 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all-inline900 | 587.7 | 9402 | 1.70 | 1.66 | 4.55 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all-merge | 528.3 | 8453 | 1.89 | 1.53 | 6.26 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all-nomerge | 509.5 | 8152 | 1.96 | 1.60 | 6.39 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-inline900 | 586.3 | 9380 | 1.71 | 1.66 | 4.82 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-merge | 561.5 | 8984 | 1.78 | 1.47 | 5.93 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-nomerge | 557.3 | 8917 | 1.79 | 1.47 | 6.00 | 1 |
| rand-write-buffered | nfs4s3-async-all-inline900 | 404.8 | 103627 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-async-all-merge | 404.4 | 103539 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-async-all-nomerge | 403.6 | 103324 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-inline900 | 41.3 | 10580 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-merge | 41.3 | 10569 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-nomerge | 41.0 | 10507 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-all-inline900 | 14.6 | 3747 | 0.26 | 0.25 | 0.32 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-all-merge | 14.6 | 3750 | 0.26 | 0.25 | 0.32 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-all-nomerge | 14.6 | 3740 | 0.26 | 0.25 | 0.32 | 1 |
| rand-write-fsync-j1 | nfs4s3-inline900 | 0.1 | 13 | 74.70 | 72.88 | 113.77 | 1 |
| rand-write-fsync-j1 | nfs4s3-merge | 0.1 | 23 | 42.86 | 41.16 | 91.75 | 1 |
| rand-write-fsync-j1 | nfs4s3-nomerge | 0.1 | 24 | 41.44 | 40.11 | 82.31 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-all-inline900 | 49.0 | 12553 | 1.26 | 0.68 | 4.49 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-all-merge | 32.8 | 8399 | 1.89 | 0.90 | 4.75 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-all-nomerge | 32.6 | 8333 | 1.86 | 0.91 | 4.82 | 1 |
| rand-write-fsync-j16 | nfs4s3-inline900 | 0.6 | 160 | 99.59 | 87.56 | 164.63 | 1 |
| rand-write-fsync-j16 | nfs4s3-merge | 0.6 | 162 | 98.96 | 94.90 | 147.85 | 1 |
| rand-write-fsync-j16 | nfs4s3-nomerge | 0.6 | 165 | 96.84 | 92.80 | 158.33 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-inline900 | 186.9 | 187 | 5.34 | 1.70 | 49.02 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-merge | 172.5 | 173 | 5.79 | 1.70 | 81.26 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-nomerge | 194.2 | 194 | 5.14 | 1.70 | 60.56 | 1 |
| seq-read-j1-cold | nfs4s3-inline900 | 159.8 | 160 | 6.25 | 1.70 | 59.51 | 1 |
| seq-read-j1-cold | nfs4s3-merge | 182.6 | 183 | 5.46 | 1.70 | 78.12 | 1 |
| seq-read-j1-cold | nfs4s3-nomerge | 170.0 | 170 | 5.87 | 1.70 | 43.78 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-inline900 | 589.9 | 590 | 1.68 | 1.68 | 1.76 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-merge | 589.9 | 590 | 1.69 | 1.68 | 1.76 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-nomerge | 589.9 | 590 | 1.69 | 1.68 | 1.76 | 1 |
| seq-read-j1-warm | nfs4s3-inline900 | 584.5 | 584 | 1.70 | 1.68 | 2.31 | 1 |
| seq-read-j1-warm | nfs4s3-merge | 589.9 | 590 | 1.69 | 1.68 | 1.78 | 1 |
| seq-read-j1-warm | nfs4s3-nomerge | 589.9 | 590 | 1.68 | 1.68 | 1.84 | 1 |
| seq-read-j4-cold | nfs4s3-async-all-inline900 | 265.6 | 266 | 13.33 | 3.46 | 160.43 | 1 |
| seq-read-j4-cold | nfs4s3-async-all-merge | 281.9 | 282 | 12.25 | 1.73 | 129.50 | 1 |
| seq-read-j4-cold | nfs4s3-async-all-nomerge | 250.0 | 250 | 13.51 | 1.71 | 149.95 | 1 |
| seq-read-j4-cold | nfs4s3-inline900 | 231.9 | 232 | 14.59 | 3.33 | 162.53 | 1 |
| seq-read-j4-cold | nfs4s3-merge | 268.9 | 269 | 12.90 | 3.39 | 132.64 | 1 |
| seq-read-j4-cold | nfs4s3-nomerge | 293.6 | 294 | 12.38 | 4.95 | 170.92 | 1 |
| seq-read-j4-warm | nfs4s3-async-all-inline900 | 587.2 | 587 | 6.70 | 6.13 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-async-all-merge | 584.5 | 584 | 6.72 | 6.65 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-async-all-nomerge | 587.2 | 587 | 6.67 | 5.73 | 13.57 | 1 |
| seq-read-j4-warm | nfs4s3-inline900 | 589.9 | 590 | 6.67 | 5.87 | 13.57 | 1 |
| seq-read-j4-warm | nfs4s3-merge | 589.9 | 590 | 6.65 | 5.14 | 13.57 | 1 |
| seq-read-j4-warm | nfs4s3-nomerge | 584.5 | 584 | 6.71 | 6.78 | 11.86 | 1 |
| seq-write-j1 | nfs4s3-async-all-inline900 | 457.1 | 457 | 0.08 | 0.07 | 0.11 | 1 |
| seq-write-j1 | nfs4s3-async-all-merge | 457.1 | 457 | 0.08 | 0.07 | 0.10 | 1 |
| seq-write-j1 | nfs4s3-async-all-nomerge | 458.8 | 459 | 0.07 | 0.07 | 0.10 | 1 |
| seq-write-j1 | nfs4s3-inline900 | 159.0 | 159 | 0.07 | 0.07 | 0.11 | 1 |
| seq-write-j1 | nfs4s3-merge | 158.8 | 159 | 0.08 | 0.07 | 0.09 | 1 |
| seq-write-j1 | nfs4s3-nomerge | 141.6 | 142 | 0.07 | 0.07 | 0.14 | 1 |
| seq-write-j4 | nfs4s3-async-all-inline900 | 518.2 | 518 | 0.09 | 0.08 | 0.15 | 1 |
| seq-write-j4 | nfs4s3-async-all-merge | 490.4 | 490 | 0.09 | 0.08 | 0.16 | 1 |
| seq-write-j4 | nfs4s3-async-all-nomerge | 492.3 | 492 | 0.09 | 0.08 | 0.19 | 1 |
| seq-write-j4 | nfs4s3-inline900 | 198.1 | 198 | 0.09 | 0.07 | 0.18 | 1 |
| seq-write-j4 | nfs4s3-merge | 199.1 | 199 | 0.09 | 0.08 | 0.19 | 1 |
| seq-write-j4 | nfs4s3-nomerge | 179.0 | 179 | 0.09 | 0.09 | 0.21 | 1 |

## Timed, in seconds

| Step | nfs4s3-async-all-inline900 | nfs4s3-async-all-merge | nfs4s3-async-all-nomerge | nfs4s3-inline900 | nfs4s3-merge | nfs4s3-nomerge |
|---|---:|---:|---:|---:|---:|---:|
| small-j1-create | 0.706 | 1.212 | 0.713 | 23.704 | 17.458 | 16.458 |
| small-j1-list | 0.042 | 0.043 | 0.045 | 0.042 | 0.044 | 0.042 |
| small-j1-remove | 0.613 | 0.166 | 0.230 | 8.100 | 8.624 | 8.311 |
| small-j8-create | 0.684 | 0.690 | 0.691 | 5.432 | 5.184 | 5.437 |
| small-j8-list | 0.050 | 0.053 | 0.051 | 0.048 | 0.050 | 0.052 |
| small-j8-remove | 0.184 | 0.160 | 0.180 | 8.399 | 8.696 | 8.866 |
| kept-unpack | 21.524 | 22.286 | 24.528 | 1176.896 | 1105.946 | 1037.171 |
| kept-read-cold | 1.562 | 1.808 | 2.388 | 1.713 | 1.828 | 4.698 |
| kept-read-warm | 1.465 | 1.691 | 1.807 | 1.510 | 1.706 | 1.565 |
| number of small files | 200 | 200 | 200 | 200 | 200 | 200 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all-inline900 | new | 0.654 |
| nfs4s3-async-all-inline900 | after the writes | 1.189 |
| nfs4s3-async-all-merge | new | 0.658 |
| nfs4s3-async-all-merge | after the writes | 4.295 |
| nfs4s3-async-all-nomerge | new | 0.654 |
| nfs4s3-async-all-nomerge | after the writes | 4.641 |
| nfs4s3-inline900 | new | 0.656 |
| nfs4s3-inline900 | after the writes | 0.985 |
| nfs4s3-merge | new | 0.659 |
| nfs4s3-merge | after the writes | 1.516 |
| nfs4s3-nomerge | new | 0.656 |
| nfs4s3-nomerge | after the writes | 1.517 |

## Checks

- fsck of nfs4s3-async-all-inline900: 0 problems
- fsck of nfs4s3-async-all-merge: 0 problems
- fsck of nfs4s3-async-all-nomerge: 0 problems
- fsck of nfs4s3-inline900: 0 problems
- fsck of nfs4s3-merge: 0 problems
- fsck of nfs4s3-nomerge: 0 problems
- no job failed
