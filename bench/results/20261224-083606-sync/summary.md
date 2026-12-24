# 20261224-083606-sync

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
| nfs4s3 | in S3 | in S3 |
| nfs4s3-fuse | in S3 | in S3 |
| nfs4s3-old | in S3 | in S3 |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3 | 14.0 | 3580 | 0.28 | 0.28 | 0.31 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-fuse | 44.6 | 11423 | 0.09 | 0.08 | 0.15 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-old | 14.1 | 3613 | 0.28 | 0.28 | 0.31 | 1 |
| rand-read-4k-qd1-warm | nfs4s3 | 13.9 | 3561 | 0.28 | 0.28 | 0.32 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-fuse | 43.7 | 11182 | 0.09 | 0.08 | 0.15 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-old | 14.0 | 3577 | 0.28 | 0.28 | 0.31 | 1 |
| rand-read-4k-qd16-cold | nfs4s3 | 122.6 | 31389 | 0.51 | 0.47 | 1.25 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-fuse | 44.4 | 11356 | 1.41 | 1.40 | 1.74 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-old | 123.5 | 31613 | 0.51 | 0.48 | 1.19 | 1 |
| rand-read-4k-qd16-warm | nfs4s3 | 122.4 | 31327 | 0.51 | 0.48 | 1.22 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-fuse | 42.7 | 10928 | 1.46 | 1.47 | 1.79 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-old | 121.8 | 31190 | 0.51 | 0.48 | 1.22 | 1 |
| rand-read-64k-qd1-cold | nfs4s3 | 159.9 | 2558 | 0.39 | 0.39 | 0.45 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-fuse | 529.7 | 8474 | 0.12 | 0.11 | 0.17 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-old | 160.3 | 2565 | 0.39 | 0.39 | 0.45 | 1 |
| rand-read-64k-qd1-warm | nfs4s3 | 157.8 | 2525 | 0.40 | 0.40 | 0.46 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-fuse | 520.2 | 8322 | 0.12 | 0.12 | 0.18 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-old | 157.9 | 2527 | 0.40 | 0.40 | 0.46 | 1 |
| rand-read-64k-qd16-cold | nfs4s3 | 590.4 | 9446 | 1.69 | 1.68 | 1.86 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-fuse | 526.6 | 8425 | 1.90 | 1.88 | 2.70 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-old | 590.4 | 9446 | 1.69 | 1.68 | 1.84 | 1 |
| rand-read-64k-qd16-warm | nfs4s3 | 590.4 | 9446 | 1.69 | 1.68 | 1.84 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-fuse | 515.1 | 8241 | 1.94 | 1.93 | 2.77 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-old | 590.4 | 9446 | 1.69 | 1.68 | 1.83 | 1 |
| rand-write-buffered | nfs4s3 | 42.9 | 10984 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-fuse | 1248.3 | 319566 | 0.00 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-old | 42.8 | 10946 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-fsync-j1 | nfs4s3 | 0.1 | 24 | 41.65 | 40.11 | 87.56 | 1 |
| rand-write-fsync-j1 | nfs4s3-fuse | 0.0 | 12 | 81.14 | 78.12 | 141.56 | 1 |
| rand-write-fsync-j1 | nfs4s3-old | 0.1 | 25 | 40.75 | 39.58 | 80.22 | 1 |
| rand-write-fsync-j16 | nfs4s3 | 0.6 | 159 | 100.64 | 93.85 | 181.40 | 1 |
| rand-write-fsync-j16 | nfs4s3-fuse | 0.3 | 84 | 190.37 | 179.31 | 358.61 | 1 |
| rand-write-fsync-j16 | nfs4s3-old | 0.6 | 164 | 97.14 | 90.70 | 187.70 | 1 |
| seq-read-j1-cold | nfs4s3 | 198.8 | 199 | 5.02 | 1.68 | 83.36 | 1 |
| seq-read-j1-cold | nfs4s3-fuse | 193.4 | 193 | 5.17 | 0.93 | 50.59 | 1 |
| seq-read-j1-cold | nfs4s3-old | 173.2 | 173 | 5.76 | 1.70 | 85.46 | 1 |
| seq-read-j1-warm | nfs4s3 | 589.9 | 590 | 1.69 | 1.68 | 1.76 | 1 |
| seq-read-j1-warm | nfs4s3-fuse | 1488.4 | 1488 | 0.67 | 0.57 | 1.53 | 1 |
| seq-read-j1-warm | nfs4s3-old | 589.9 | 590 | 1.68 | 1.68 | 1.76 | 1 |
| seq-read-j4-cold | nfs4s3 | 265.6 | 266 | 13.07 | 4.23 | 131.60 | 1 |
| seq-read-j4-cold | nfs4s3-fuse | 303.3 | 303 | 11.05 | 1.81 | 183.50 | 1 |
| seq-read-j4-cold | nfs4s3-old | 266.1 | 266 | 12.70 | 3.36 | 139.46 | 1 |
| seq-read-j4-warm | nfs4s3 | 589.9 | 590 | 6.64 | 6.78 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-fuse | 2612.2 | 2612 | 1.45 | 1.16 | 3.69 | 1 |
| seq-read-j4-warm | nfs4s3-old | 589.9 | 590 | 6.67 | 5.67 | 11.86 | 1 |
| seq-write-j1 | nfs4s3 | 162.2 | 162 | 0.07 | 0.07 | 0.11 | 1 |
| seq-write-j1 | nfs4s3-fuse | 73.3 | 73 | 7.54 | 8.85 | 18.48 | 1 |
| seq-write-j1 | nfs4s3-old | 161.2 | 161 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j4 | nfs4s3 | 199.7 | 200 | 0.08 | 0.08 | 0.20 | 1 |
| seq-write-j4 | nfs4s3-fuse | 144.3 | 144 | 5.15 | 0.32 | 43.78 | 1 |
| seq-write-j4 | nfs4s3-old | 207.5 | 207 | 0.08 | 0.07 | 0.14 | 1 |

## Timed, in seconds

| Step | nfs4s3 | nfs4s3-fuse | nfs4s3-old |
|---|---:|---:|---:|
| small-j1-create | 17.208 | 24.669 | 16.707 |
| small-j1-list | 0.042 | 0.054 | 0.041 |
| small-j1-remove | 8.546 | 8.557 | 8.337 |
| small-j8-create | 4.946 | 6.906 | 4.694 |
| small-j8-list | 0.049 | 0.058 | 0.049 |
| small-j8-remove | 9.458 | 8.789 | 8.491 |
| number of small files | 200 | 200 | 200 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3 | new | 1.380 |
| nfs4s3 | after the writes | 1.651 |
| nfs4s3-fuse | new | 0.771 |
| nfs4s3-fuse | after the writes | 1.983 |
| nfs4s3-old | new | 0.653 |
| nfs4s3-old | after the writes | 1.754 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3 | nfs4s3-fuse | nfs4s3-old |
|---|---:|---:|---:|
| rand-read-4k-qd1-cold | 298 | 311 | 297 |
| rand-read-4k-qd1-warm | 297 | 318 | 296 |
| rand-read-4k-qd16-cold | 307 | 310 | 305 |
| rand-read-4k-qd16-warm | 307 | 318 | 305 |
| rand-read-64k-qd1-cold | 295 | 309 | 295 |
| rand-read-64k-qd1-warm | 307 | 318 | 305 |
| rand-read-64k-qd16-cold | 312 | 308 | 312 |
| rand-read-64k-qd16-warm | 317 | 319 | 318 |
| rand-write-buffered | 202 | 283 | 235 |
| rand-write-fsync-j1 | 715 | 698 | 852 |
| rand-write-fsync-j16 | 134 | 82 | 61 |
| seq-read-j1-cold | 186 | 50 | 124 |
| seq-read-j1-warm | 325 |  | 315 |
| seq-read-j4-cold | 95 | 177 | 263 |
| seq-read-j4-warm | 328 | 177 | 263 |
| seq-write-j1 | 33 | 763 | 833 |
| seq-write-j4 | 714 | 763 | 833 |
| the run | 951 | 950 | 919 |

## Checks

- fsck of nfs4s3: 0 problems
- fsck of nfs4s3-fuse: 0 problems
- fsck of nfs4s3-old: 0 problems
- no job failed
