# 20261222-072220-full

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
| knfsd-gp3 | on the volume, in one zone | on the volume, in one zone |
| nfs4s3-async-all | may not be in S3 yet | may not be in S3 yet |
| nfs4s3-async-all-memlimit | may not be in S3 yet | may not be in S3 yet |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | knfsd-gp3 | 5.2 | 1340 | 0.75 | 0.73 | 0.95 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all | 0.0 | 12 | 82.47 | 87.56 | 133.69 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all-memlimit | 0.0 | 13 | 79.18 | 83.36 | 132.64 | 1 |
| rand-read-4k-qd1-warm | knfsd-gp3 | 22.2 | 5688 | 0.18 | 0.18 | 0.20 | 3 |
| rand-read-4k-qd1-warm | nfs4s3-async-all | 9.2 | 2352 | 0.42 | 0.42 | 0.47 | 3 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-memlimit | 9.4 | 2409 | 0.41 | 0.41 | 0.46 | 3 |
| rand-read-4k-qd16-cold | knfsd-gp3 | 11.7 | 3000 | 5.33 | 5.34 | 7.70 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all | 24.2 | 6191 | 2.59 | 1.17 | 37.49 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all-memlimit | 25.1 | 6415 | 2.49 | 1.17 | 35.91 | 1 |
| rand-read-4k-qd16-warm | knfsd-gp3 | 230.8 | 59074 | 0.27 | 0.27 | 0.38 | 3 |
| rand-read-4k-qd16-warm | nfs4s3-async-all | 38.4 | 9836 | 1.63 | 1.35 | 5.01 | 3 |
| rand-read-4k-qd16-warm | nfs4s3-async-all-memlimit | 38.5 | 9848 | 1.62 | 1.35 | 5.01 | 3 |
| rand-read-64k-qd1-cold | knfsd-gp3 | 62.5 | 1000 | 1.00 | 1.03 | 1.65 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all | 0.9 | 15 | 68.05 | 73.92 | 121.11 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all-memlimit | 1.0 | 16 | 61.42 | 66.85 | 115.87 | 1 |
| rand-read-64k-qd1-warm | knfsd-gp3 | 271.4 | 4342 | 0.23 | 0.22 | 0.28 | 3 |
| rand-read-64k-qd1-warm | nfs4s3-async-all | 116.4 | 1863 | 0.54 | 0.54 | 0.60 | 3 |
| rand-read-64k-qd1-warm | nfs4s3-async-all-memlimit | 115.4 | 1846 | 0.54 | 0.54 | 0.68 | 3 |
| rand-read-64k-qd16-cold | knfsd-gp3 | 168.3 | 2693 | 5.94 | 1.76 | 16.91 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all | 340.7 | 5451 | 2.94 | 1.35 | 37.49 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all-memlimit | 348.2 | 5571 | 2.87 | 1.38 | 36.96 | 1 |
| rand-read-64k-qd16-warm | knfsd-gp3 | 590.4 | 9447 | 1.69 | 1.68 | 1.76 | 3 |
| rand-read-64k-qd16-warm | nfs4s3-async-all | 531.8 | 8509 | 1.88 | 1.55 | 5.80 | 3 |
| rand-read-64k-qd16-warm | nfs4s3-async-all-memlimit | 519.8 | 8317 | 1.92 | 1.58 | 6.00 | 3 |
| rand-write-buffered | knfsd-gp3 | 123.4 | 31594 | 0.03 | 0.00 | 0.00 | 3 |
| rand-write-buffered | nfs4s3-async-all | 229.5 | 58763 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-buffered | nfs4s3-async-all-memlimit | 231.6 | 59294 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | knfsd-gp3 | 1.4 | 351 | 2.84 | 2.83 | 3.06 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all | 8.0 | 2060 | 0.48 | 0.40 | 0.68 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all-memlimit | 7.9 | 2013 | 0.49 | 0.41 | 0.68 | 3 |
| rand-write-fsync-j16 | knfsd-gp3 | 10.3 | 2630 | 6.07 | 5.80 | 8.98 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all | 16.1 | 4126 | 3.87 | 1.43 | 6.06 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all-memlimit | 17.1 | 4374 | 3.65 | 1.17 | 5.67 | 3 |
| seq-read-j1-cold | knfsd-gp3 | 127.0 | 127 | 7.87 | 6.85 | 14.88 | 1 |
| seq-read-j1-cold | nfs4s3-async-all | 254.8 | 255 | 3.92 | 1.70 | 42.21 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-memlimit | 253.4 | 253 | 3.94 | 1.70 | 42.21 | 1 |
| seq-read-j1-warm | knfsd-gp3 | 591.7 | 592 | 1.69 | 1.68 | 1.76 | 3 |
| seq-read-j1-warm | nfs4s3-async-all | 591.7 | 592 | 1.69 | 1.68 | 1.76 | 3 |
| seq-read-j1-warm | nfs4s3-async-all-memlimit | 591.4 | 591 | 1.69 | 1.68 | 1.76 | 3 |
| seq-read-j4-cold | knfsd-gp3 | 127.0 | 127 | 31.41 | 30.54 | 73.92 | 1 |
| seq-read-j4-cold | nfs4s3-async-all | 463.8 | 464 | 8.47 | 3.42 | 82.31 | 1 |
| seq-read-j4-cold | nfs4s3-async-all-memlimit | 517.7 | 518 | 7.55 | 5.01 | 69.73 | 1 |
| seq-read-j4-warm | knfsd-gp3 | 591.7 | 592 | 6.75 | 6.78 | 15.14 | 3 |
| seq-read-j4-warm | nfs4s3-async-all | 591.7 | 592 | 6.76 | 6.78 | 11.86 | 3 |
| seq-read-j4-warm | nfs4s3-async-all-memlimit | 591.7 | 592 | 6.75 | 6.78 | 11.86 | 3 |
| seq-write-j1 | knfsd-gp3 | 125.9 | 126 | 6.75 | 0.09 | 53.74 | 3 |
| seq-write-j1 | nfs4s3-async-all | 245.7 | 246 | 3.45 | 0.08 | 24.77 | 3 |
| seq-write-j1 | nfs4s3-async-all-memlimit | 284.9 | 285 | 2.98 | 0.08 | 32.11 | 3 |
| seq-write-j4 | knfsd-gp3 | 125.7 | 126 | 27.87 | 17.96 | 208.67 | 3 |
| seq-write-j4 | nfs4s3-async-all | 256.8 | 257 | 13.17 | 0.10 | 103.28 | 3 |
| seq-write-j4 | nfs4s3-async-all-memlimit | 264.3 | 264 | 12.81 | 0.10 | 102.24 | 3 |

## Timed, in seconds

| Step | knfsd-gp3 | nfs4s3-async-all | nfs4s3-async-all-memlimit |
|---|---:|---:|---:|
| small-j1-create | 54.301 | 20.617 | 21.199 |
| small-j1-list | 1.737 | 4.871 | 5.052 |
| small-j1-remove | 22.583 | 9.103 | 9.478 |
| small-j8-create | 13.536 | 10.536 | 10.670 |
| small-j8-list | 1.394 | 3.840 | 4.165 |
| small-j8-remove | 22.576 | 8.680 | 8.815 |
| tree-unpack | 1152.603 | 262.432 | 269.583 |
| tree-git-add | 1044.166 | 551.270 | 552.459 |
| tree-git-status | 3.641 | 18.919 | 19.179 |
| tree-remove | 431.641 | 178.190 | 177.754 |
| number of small files | 10000 | 10000 | 10000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| knfsd-gp3 | new | 0.276 |
| knfsd-gp3 | after the writes | 0.266 |
| nfs4s3-async-all | new | 0.553 |
| nfs4s3-async-all | after the writes | 39.313 |
| nfs4s3-async-all-memlimit | new | 1.132 |
| nfs4s3-async-all-memlimit | after the writes | 42.473 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all | nfs4s3-async-all-memlimit |
|---|---:|---:|
| rand-read-4k-qd1-cold | 2736 | 1817 |
| rand-read-4k-qd1-warm | 2343 | 1804 |
| rand-read-4k-qd16-cold | 3254 | 1815 |
| rand-read-4k-qd16-warm | 2308 | 1772 |
| rand-read-64k-qd1-cold | 2736 | 1818 |
| rand-read-64k-qd1-warm | 2308 | 1783 |
| rand-read-64k-qd16-cold | 2731 | 1814 |
| rand-read-64k-qd16-warm | 2309 | 1788 |
| rand-write-buffered | 4976 | 1856 |
| rand-write-fsync-j1 | 1295 | 1168 |
| rand-write-fsync-j16 | 5169 | 1946 |
| seq-read-j1-cold | 2730 | 1816 |
| seq-read-j1-warm | 2349 | 1775 |
| seq-read-j4-cold | 3257 | 2084 |
| seq-read-j4-warm | 2381 | 1778 |
| seq-write-j1 | 1453 | 1407 |
| seq-write-j4 | 1542 | 1433 |
| the run | 5272 | 3731 |

## Checks

- fsck of nfs4s3-async-all: 0 problems
- fsck of nfs4s3-async-all-memlimit: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 0.8%, largest 59.4%
