# 20261222-160806-sync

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
| zerofs-nfs-sync | in S3 | in S3 |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | zerofs-nfs-sync | 3.0 | 769 | 1.30 | 0.46 | 29.49 | 1 |
| rand-read-4k-qd1-warm | zerofs-nfs-sync | 7.0 | 1797 | 0.56 | 0.54 | 0.77 | 1 |
| rand-read-4k-qd16-cold | zerofs-nfs-sync | 11.8 | 3022 | 5.29 | 4.82 | 14.48 | 1 |
| rand-read-4k-qd16-warm | zerofs-nfs-sync | 8.7 | 2214 | 7.22 | 6.72 | 15.14 | 1 |
| rand-read-64k-qd1-cold | zerofs-nfs-sync | 48.8 | 781 | 1.28 | 0.72 | 26.87 | 1 |
| rand-read-64k-qd1-warm | zerofs-nfs-sync | 48.1 | 770 | 1.30 | 1.30 | 1.50 | 1 |
| rand-read-64k-qd16-cold | zerofs-nfs-sync | 193.8 | 3100 | 5.16 | 4.82 | 12.65 | 1 |
| rand-read-64k-qd16-warm | zerofs-nfs-sync | 112.6 | 1800 | 8.88 | 8.72 | 15.40 | 1 |
| rand-write-buffered | zerofs-nfs-sync | 2.8 | 721 | 1.23 | 0.00 | 0.00 | 1 |
| rand-write-fsync-j1 | zerofs-nfs-sync | 0.0 | 4 | 240.96 | 116.92 | 3909.09 | 1 |
| rand-write-fsync-j16 | zerofs-nfs-sync | 0.1 | 14 | 1140.52 | 244.32 | 13488.88 | 1 |
| seq-read-j1-cold | zerofs-nfs-sync | 21.7 | 22 | 46.08 | 33.82 | 147.85 | 1 |
| seq-read-j1-warm | zerofs-nfs-sync | 384.4 | 384 | 2.59 | 1.70 | 7.57 | 1 |
| seq-read-j4-cold | zerofs-nfs-sync | 84.9 | 85 | 45.34 | 38.54 | 156.24 | 1 |
| seq-read-j4-warm | zerofs-nfs-sync | 510.0 | 510 | 7.38 | 5.28 | 22.94 | 1 |
| seq-write-j1 | zerofs-nfs-sync | 7.3 | 7 | 0.07 | 0.07 | 0.10 | 1 |
| seq-write-j4 | zerofs-nfs-sync | 14.3 | 14 | 0.07 | 0.07 | 0.14 | 1 |

## Timed, in seconds

| Step | zerofs-nfs-sync |
|---|---:|
| small-j1-create | 190.714 |
| small-j1-list | 0.048 |
| small-j1-remove | 103.283 |
| small-j8-create | 51.366 |
| small-j8-list | 0.073 |
| small-j8-remove | 102.687 |
| number of small files | 200 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| zerofs-nfs-sync | new | 1.416 |
| zerofs-nfs-sync | after the writes | 3.569 |

## Checks

- no job failed
