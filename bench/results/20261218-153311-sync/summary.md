# 20261218-153311-sync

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
| zerofs-nfs-sync | in S3 | in S3 |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3 | 10.8 | 2759 | 0.36 | 0.36 | 0.40 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-namespace | 10.8 | 2761 | 0.36 | 0.36 | 0.40 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-flush10 | 10.3 | 2647 | 0.38 | 0.37 | 0.42 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-flush2 | 10.5 | 2676 | 0.37 | 0.37 | 0.41 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-pipeline8 | 10.5 | 2692 | 0.37 | 0.37 | 0.42 | 1 |
| rand-read-4k-qd1-cold | zerofs-nfs-sync | 3.0 | 773 | 1.29 | 0.44 | 30.02 | 1 |
| rand-read-4k-qd1-warm | nfs4s3 | 10.5 | 2700 | 0.37 | 0.37 | 0.41 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-namespace | 10.5 | 2680 | 0.37 | 0.37 | 0.42 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-flush10 | 10.4 | 2661 | 0.38 | 0.37 | 0.42 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-flush2 | 10.5 | 2697 | 0.37 | 0.37 | 0.41 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-pipeline8 | 10.4 | 2653 | 0.38 | 0.37 | 0.42 | 1 |
| rand-read-4k-qd1-warm | zerofs-nfs-sync | 4.6 | 1170 | 0.85 | 0.84 | 1.01 | 1 |
| rand-read-4k-qd16-cold | nfs4s3 | 40.7 | 10431 | 1.53 | 1.25 | 4.82 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-namespace | 43.5 | 11144 | 1.44 | 1.17 | 4.49 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-flush10 | 41.2 | 10539 | 1.52 | 1.24 | 4.75 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-flush2 | 43.6 | 11157 | 1.43 | 1.17 | 4.49 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-pipeline8 | 40.3 | 10308 | 1.55 | 1.29 | 4.82 | 1 |
| rand-read-4k-qd16-cold | zerofs-nfs-sync | 10.9 | 2778 | 5.76 | 5.34 | 13.17 | 1 |
| rand-read-4k-qd16-warm | nfs4s3 | 40.6 | 10388 | 1.54 | 1.25 | 4.82 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-namespace | 42.7 | 10927 | 1.46 | 1.19 | 4.62 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-flush10 | 41.1 | 10517 | 1.52 | 1.24 | 4.82 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-flush2 | 43.7 | 11178 | 1.43 | 1.17 | 4.49 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-pipeline8 | 40.3 | 10318 | 1.55 | 1.27 | 4.82 | 1 |
| rand-read-4k-qd16-warm | zerofs-nfs-sync | 8.6 | 2204 | 7.26 | 7.44 | 12.26 | 1 |
| rand-read-64k-qd1-cold | nfs4s3 | 133.5 | 2136 | 0.47 | 0.46 | 0.54 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-namespace | 131.7 | 2108 | 0.47 | 0.47 | 0.54 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-flush10 | 125.0 | 2000 | 0.50 | 0.50 | 0.57 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-flush2 | 130.7 | 2092 | 0.48 | 0.48 | 0.54 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-pipeline8 | 127.6 | 2041 | 0.49 | 0.49 | 0.55 | 1 |
| rand-read-64k-qd1-cold | zerofs-nfs-sync | 54.1 | 866 | 1.15 | 1.16 | 1.30 | 1 |
| rand-read-64k-qd1-warm | nfs4s3 | 128.8 | 2061 | 0.48 | 0.49 | 0.55 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-namespace | 128.6 | 2058 | 0.49 | 0.49 | 0.55 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-flush10 | 126.2 | 2019 | 0.49 | 0.49 | 0.56 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-flush2 | 131.4 | 2103 | 0.47 | 0.47 | 0.54 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-pipeline8 | 128.7 | 2059 | 0.49 | 0.49 | 0.55 | 1 |
| rand-read-64k-qd1-warm | zerofs-nfs-sync | 56.7 | 907 | 1.10 | 1.09 | 1.25 | 1 |
| rand-read-64k-qd16-cold | nfs4s3 | 559.9 | 8957 | 1.79 | 1.53 | 5.54 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-namespace | 572.1 | 9153 | 1.75 | 1.58 | 5.28 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-flush10 | 558.8 | 8941 | 1.79 | 1.52 | 5.54 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-flush2 | 576.6 | 9225 | 1.73 | 1.58 | 5.14 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-pipeline8 | 555.5 | 8887 | 1.80 | 1.53 | 5.47 | 1 |
| rand-read-64k-qd16-cold | zerofs-nfs-sync | 130.0 | 2079 | 7.69 | 7.57 | 12.65 | 1 |
| rand-read-64k-qd16-warm | nfs4s3 | 564.0 | 9023 | 1.77 | 1.56 | 5.41 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-namespace | 577.1 | 9233 | 1.73 | 1.58 | 5.14 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-flush10 | 569.8 | 9117 | 1.75 | 1.55 | 5.34 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-flush2 | 581.1 | 9297 | 1.72 | 1.61 | 4.88 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-pipeline8 | 562.0 | 8991 | 1.78 | 1.55 | 5.41 | 1 |
| rand-read-64k-qd16-warm | zerofs-nfs-sync | 129.9 | 2078 | 7.70 | 7.57 | 12.65 | 1 |
| rand-write-buffered | nfs4s3 | 42.8 | 10951 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-async-namespace | 41.7 | 10663 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-flush10 | 41.0 | 10497 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-flush2 | 40.9 | 10470 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-pipeline8 | 40.3 | 10319 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | zerofs-nfs-sync | 2.0 | 518 | 1.88 | 0.00 | 0.00 | 1 |
| rand-write-fsync-j1 | nfs4s3 | 0.1 | 24 | 41.29 | 40.11 | 77.07 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-namespace | 0.1 | 24 | 42.32 | 41.16 | 86.51 | 1 |
| rand-write-fsync-j1 | nfs4s3-flush10 | 0.1 | 24 | 42.28 | 41.68 | 78.12 | 1 |
| rand-write-fsync-j1 | nfs4s3-flush2 | 0.1 | 24 | 41.92 | 41.16 | 81.26 | 1 |
| rand-write-fsync-j1 | nfs4s3-pipeline8 | 0.1 | 24 | 41.71 | 41.16 | 64.75 | 1 |
| rand-write-fsync-j1 | zerofs-nfs-sync | 0.0 | 3 | 303.66 | 115.87 | 6006.24 | 1 |
| rand-write-fsync-j16 | nfs4s3 | 0.6 | 162 | 98.70 | 95.94 | 154.14 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-namespace | 0.6 | 161 | 99.31 | 93.85 | 168.82 | 1 |
| rand-write-fsync-j16 | nfs4s3-flush10 | 0.6 | 158 | 101.35 | 96.99 | 162.53 | 1 |
| rand-write-fsync-j16 | nfs4s3-flush2 | 0.7 | 167 | 95.81 | 91.75 | 143.65 | 1 |
| rand-write-fsync-j16 | nfs4s3-pipeline8 | 0.9 | 243 | 65.79 | 65.80 | 109.58 | 1 |
| rand-write-fsync-j16 | zerofs-nfs-sync | 0.0 | 12 | 1369.47 | 250.61 | 9193.91 | 1 |
| seq-read-j1-cold | nfs4s3 | 587.2 | 587 | 1.69 | 1.68 | 1.99 | 1 |
| seq-read-j1-cold | nfs4s3-async-namespace | 587.2 | 587 | 1.69 | 1.68 | 1.74 | 1 |
| seq-read-j1-cold | nfs4s3-flush10 | 587.2 | 587 | 1.69 | 1.68 | 1.76 | 1 |
| seq-read-j1-cold | nfs4s3-flush2 | 587.2 | 587 | 1.70 | 1.68 | 2.31 | 1 |
| seq-read-j1-cold | nfs4s3-pipeline8 | 584.5 | 584 | 1.70 | 1.68 | 2.24 | 1 |
| seq-read-j1-cold | zerofs-nfs-sync | 318.4 | 318 | 3.12 | 2.38 | 7.05 | 1 |
| seq-read-j1-warm | nfs4s3 | 589.9 | 590 | 1.69 | 1.68 | 1.78 | 1 |
| seq-read-j1-warm | nfs4s3-async-namespace | 587.2 | 587 | 1.69 | 1.68 | 1.81 | 1 |
| seq-read-j1-warm | nfs4s3-flush10 | 579.2 | 579 | 1.71 | 1.68 | 2.54 | 1 |
| seq-read-j1-warm | nfs4s3-flush2 | 589.9 | 590 | 1.68 | 1.68 | 1.74 | 1 |
| seq-read-j1-warm | nfs4s3-pipeline8 | 587.2 | 587 | 1.69 | 1.68 | 1.81 | 1 |
| seq-read-j1-warm | zerofs-nfs-sync | 345.0 | 345 | 2.87 | 1.97 | 7.63 | 1 |
| seq-read-j4-cold | nfs4s3 | 150.2 | 150 | 22.67 | 1.81 | 183.50 | 1 |
| seq-read-j4-cold | nfs4s3-async-namespace | 157.6 | 158 | 21.97 | 4.36 | 168.82 | 1 |
| seq-read-j4-cold | nfs4s3-flush10 | 144.6 | 145 | 23.55 | 3.23 | 181.40 | 1 |
| seq-read-j4-cold | nfs4s3-flush2 | 142.1 | 142 | 24.92 | 5.41 | 149.95 | 1 |
| seq-read-j4-cold | nfs4s3-pipeline8 | 154.0 | 154 | 22.33 | 5.01 | 156.24 | 1 |
| seq-read-j4-cold | zerofs-nfs-sync | 79.6 | 80 | 47.71 | 42.73 | 145.75 | 1 |
| seq-read-j4-warm | nfs4s3 | 589.9 | 590 | 6.66 | 5.60 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-async-namespace | 587.2 | 587 | 6.63 | 5.08 | 13.57 | 1 |
| seq-read-j4-warm | nfs4s3-flush10 | 584.5 | 584 | 6.68 | 5.60 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-flush2 | 587.2 | 587 | 6.68 | 6.06 | 13.57 | 1 |
| seq-read-j4-warm | nfs4s3-pipeline8 | 587.2 | 587 | 6.65 | 5.08 | 13.57 | 1 |
| seq-read-j4-warm | zerofs-nfs-sync | 444.4 | 444 | 8.52 | 7.05 | 28.44 | 1 |
| seq-write-j1 | nfs4s3 | 158.2 | 158 | 0.07 | 0.07 | 0.10 | 1 |
| seq-write-j1 | nfs4s3-async-namespace | 165.8 | 166 | 0.07 | 0.07 | 0.10 | 1 |
| seq-write-j1 | nfs4s3-flush10 | 151.1 | 151 | 0.08 | 0.08 | 0.10 | 1 |
| seq-write-j1 | nfs4s3-flush2 | 151.8 | 152 | 0.08 | 0.07 | 0.09 | 1 |
| seq-write-j1 | nfs4s3-pipeline8 | 156.5 | 156 | 0.07 | 0.07 | 0.10 | 1 |
| seq-write-j1 | zerofs-nfs-sync | 8.0 | 8 | 0.07 | 0.07 | 0.12 | 1 |
| seq-write-j4 | nfs4s3 | 177.0 | 177 | 0.08 | 0.07 | 0.14 | 1 |
| seq-write-j4 | nfs4s3-async-namespace | 195.4 | 195 | 0.09 | 0.08 | 0.25 | 1 |
| seq-write-j4 | nfs4s3-flush10 | 186.9 | 187 | 0.08 | 0.07 | 0.15 | 1 |
| seq-write-j4 | nfs4s3-flush2 | 134.0 | 134 | 0.09 | 0.08 | 0.19 | 1 |
| seq-write-j4 | nfs4s3-pipeline8 | 185.8 | 186 | 0.09 | 0.08 | 0.18 | 1 |
| seq-write-j4 | zerofs-nfs-sync | 13.7 | 14 | 0.08 | 0.07 | 0.15 | 1 |

## Timed, in seconds

| Step | nfs4s3 | nfs4s3-async-namespace | nfs4s3-flush10 | nfs4s3-flush2 | nfs4s3-pipeline8 | zerofs-nfs-sync |
|---|---:|---:|---:|---:|---:|---:|
| small-j1-create | 16.721 | 8.723 | 16.723 | 16.721 | 18.723 | 180.093 |
| small-j1-list | 0.044 | 0.045 | 0.043 | 0.045 | 0.046 | 0.047 |
| small-j1-remove | 8.460 | 0.198 | 8.352 | 7.971 | 9.147 | 113.858 |
| small-j8-create | 4.694 | 3.197 | 4.948 | 4.944 | 3.447 | 55.714 |
| small-j8-list | 0.055 | 0.054 | 0.057 | 0.054 | 0.056 | 0.068 |
| small-j8-remove | 8.223 | 0.199 | 8.524 | 8.731 | 8.983 | 114.872 |
| number of small files | 200 | 200 | 200 | 200 | 200 | 200 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3 | new | 0.658 |
| nfs4s3 | after the writes | 2.367 |
| nfs4s3-async-namespace | new | 0.652 |
| nfs4s3-async-namespace | after the writes | 2.151 |
| nfs4s3-flush10 | new | 0.651 |
| nfs4s3-flush10 | after the writes | 2.280 |
| nfs4s3-flush2 | new | 0.651 |
| nfs4s3-flush2 | after the writes | 2.999 |
| nfs4s3-pipeline8 | new | 0.764 |
| nfs4s3-pipeline8 | after the writes | 3.983 |
| zerofs-nfs-sync | new | 1.197 |
| zerofs-nfs-sync | after the writes | 3.666 |

## Checks

- fsck of nfs4s3: 0 problems
- fsck of nfs4s3-async-namespace: 0 problems
- fsck of nfs4s3-flush10: 0 problems
- fsck of nfs4s3-flush2: 0 problems
- fsck of nfs4s3-pipeline8: 0 problems
- no job failed
