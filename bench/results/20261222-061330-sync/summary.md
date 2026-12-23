# 20261222-061330-sync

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
| knfsd-gp3-async | may not be on the volume yet | may not be on the volume yet |
| nfs4s3 | in S3 | in S3 |
| nfs4s3-async-namespace | in S3 | may not be in S3 yet |
| nfs4s3-flush10 | in S3 | in S3 |
| nfs4s3-flush2 | in S3 | in S3 |
| nfs4s3-pipeline8 | in S3 | in S3 |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | knfsd-gp3 | 18.4 | 4719 | 0.21 | 0.17 | 0.80 | 1 |
| rand-read-4k-qd1-cold | knfsd-gp3-async | 18.8 | 4812 | 0.21 | 0.17 | 0.79 | 1 |
| rand-read-4k-qd1-cold | nfs4s3 | 11.0 | 2806 | 0.36 | 0.35 | 0.39 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-namespace | 10.9 | 2787 | 0.36 | 0.36 | 0.40 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-flush10 | 10.9 | 2787 | 0.36 | 0.36 | 0.40 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-flush2 | 10.7 | 2742 | 0.36 | 0.36 | 0.40 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-pipeline8 | 11.1 | 2836 | 0.35 | 0.35 | 0.39 | 1 |
| rand-read-4k-qd1-warm | knfsd-gp3 | 22.8 | 5847 | 0.17 | 0.17 | 0.20 | 1 |
| rand-read-4k-qd1-warm | knfsd-gp3-async | 21.8 | 5592 | 0.18 | 0.18 | 0.20 | 1 |
| rand-read-4k-qd1-warm | nfs4s3 | 11.1 | 2840 | 0.35 | 0.35 | 0.39 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-namespace | 10.9 | 2785 | 0.36 | 0.36 | 0.40 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-flush10 | 11.0 | 2819 | 0.35 | 0.35 | 0.39 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-flush2 | 10.9 | 2781 | 0.36 | 0.36 | 0.40 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-pipeline8 | 11.0 | 2809 | 0.36 | 0.35 | 0.40 | 1 |
| rand-read-4k-qd16-cold | knfsd-gp3 | 221.6 | 56742 | 0.28 | 0.27 | 0.37 | 1 |
| rand-read-4k-qd16-cold | knfsd-gp3-async | 220.8 | 56537 | 0.28 | 0.26 | 0.39 | 1 |
| rand-read-4k-qd16-cold | nfs4s3 | 40.7 | 10430 | 1.53 | 1.22 | 5.08 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-namespace | 40.1 | 10263 | 1.56 | 1.24 | 5.14 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-flush10 | 39.9 | 10222 | 1.56 | 1.25 | 5.14 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-flush2 | 39.0 | 9971 | 1.60 | 1.29 | 5.21 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-pipeline8 | 41.0 | 10506 | 1.52 | 1.20 | 5.08 | 1 |
| rand-read-4k-qd16-warm | knfsd-gp3 | 237.0 | 60674 | 0.26 | 0.26 | 0.38 | 1 |
| rand-read-4k-qd16-warm | knfsd-gp3-async | 231.4 | 59232 | 0.27 | 0.26 | 0.37 | 1 |
| rand-read-4k-qd16-warm | nfs4s3 | 40.7 | 10413 | 1.54 | 1.22 | 5.08 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-namespace | 38.8 | 9934 | 1.61 | 1.29 | 5.28 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-flush10 | 40.5 | 10358 | 1.54 | 1.22 | 5.08 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-flush2 | 36.6 | 9375 | 1.71 | 1.37 | 5.54 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-pipeline8 | 39.5 | 10111 | 1.58 | 1.24 | 5.28 | 1 |
| rand-read-64k-qd1-cold | knfsd-gp3 | 256.0 | 4096 | 0.24 | 0.24 | 0.30 | 1 |
| rand-read-64k-qd1-cold | knfsd-gp3-async | 268.3 | 4293 | 0.23 | 0.23 | 0.28 | 1 |
| rand-read-64k-qd1-cold | nfs4s3 | 131.7 | 2108 | 0.47 | 0.47 | 0.54 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-namespace | 135.2 | 2163 | 0.46 | 0.46 | 0.53 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-flush10 | 132.6 | 2122 | 0.47 | 0.47 | 0.54 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-flush2 | 132.4 | 2119 | 0.47 | 0.47 | 0.54 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-pipeline8 | 135.0 | 2160 | 0.46 | 0.46 | 0.53 | 1 |
| rand-read-64k-qd1-warm | knfsd-gp3 | 275.7 | 4411 | 0.23 | 0.22 | 0.28 | 1 |
| rand-read-64k-qd1-warm | knfsd-gp3-async | 268.4 | 4294 | 0.23 | 0.23 | 0.29 | 1 |
| rand-read-64k-qd1-warm | nfs4s3 | 136.3 | 2181 | 0.46 | 0.46 | 0.53 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-namespace | 134.9 | 2158 | 0.46 | 0.46 | 0.54 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-flush10 | 133.5 | 2136 | 0.47 | 0.46 | 0.54 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-flush2 | 134.9 | 2159 | 0.46 | 0.46 | 0.53 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-pipeline8 | 132.2 | 2115 | 0.47 | 0.47 | 0.54 | 1 |
| rand-read-64k-qd16-cold | knfsd-gp3 | 590.6 | 9448 | 1.69 | 1.68 | 1.74 | 1 |
| rand-read-64k-qd16-cold | knfsd-gp3-async | 590.6 | 9449 | 1.69 | 1.68 | 1.74 | 1 |
| rand-read-64k-qd16-cold | nfs4s3 | 519.9 | 8317 | 1.92 | 1.53 | 6.32 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-namespace | 533.1 | 8529 | 1.88 | 1.50 | 6.13 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-flush10 | 558.6 | 8938 | 1.79 | 1.47 | 5.80 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-flush2 | 538.7 | 8619 | 1.86 | 1.50 | 6.00 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-pipeline8 | 537.2 | 8595 | 1.86 | 1.48 | 6.19 | 1 |
| rand-read-64k-qd16-warm | knfsd-gp3 | 590.4 | 9447 | 1.69 | 1.70 | 1.74 | 1 |
| rand-read-64k-qd16-warm | knfsd-gp3-async | 590.4 | 9447 | 1.69 | 1.70 | 1.74 | 1 |
| rand-read-64k-qd16-warm | nfs4s3 | 561.8 | 8988 | 1.78 | 1.48 | 5.73 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-namespace | 539.0 | 8624 | 1.85 | 1.50 | 6.00 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-flush10 | 552.0 | 8831 | 1.81 | 1.47 | 5.87 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-flush2 | 511.4 | 8182 | 1.95 | 1.58 | 6.39 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-pipeline8 | 550.0 | 8800 | 1.82 | 1.47 | 5.93 | 1 |
| rand-write-buffered | knfsd-gp3 | 125.0 | 31991 | 0.03 | 0.00 | 0.00 | 1 |
| rand-write-buffered | knfsd-gp3-async | 418.1 | 107035 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3 | 41.6 | 10643 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-async-namespace | 42.9 | 10973 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-flush10 | 42.0 | 10756 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-flush2 | 43.4 | 11121 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-pipeline8 | 38.3 | 9816 | 0.10 | 0.00 | 0.00 | 1 |
| rand-write-fsync-j1 | knfsd-gp3 | 1.4 | 349 | 2.86 | 2.87 | 3.13 | 1 |
| rand-write-fsync-j1 | knfsd-gp3-async | 20.7 | 5301 | 0.18 | 0.18 | 0.21 | 1 |
| rand-write-fsync-j1 | nfs4s3 | 0.1 | 24 | 40.97 | 39.58 | 82.31 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-namespace | 0.1 | 25 | 40.41 | 39.58 | 79.17 | 1 |
| rand-write-fsync-j1 | nfs4s3-flush10 | 0.1 | 26 | 38.78 | 38.01 | 78.12 | 1 |
| rand-write-fsync-j1 | nfs4s3-flush2 | 0.1 | 25 | 40.30 | 39.06 | 80.22 | 1 |
| rand-write-fsync-j1 | nfs4s3-pipeline8 | 0.1 | 25 | 40.73 | 39.58 | 81.26 | 1 |
| rand-write-fsync-j16 | knfsd-gp3 | 10.0 | 2569 | 6.21 | 6.06 | 8.85 | 1 |
| rand-write-fsync-j16 | knfsd-gp3-async | 190.4 | 48742 | 0.31 | 0.31 | 0.45 | 1 |
| rand-write-fsync-j16 | nfs4s3 | 0.6 | 166 | 96.47 | 90.70 | 183.50 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-namespace | 0.6 | 162 | 98.53 | 91.75 | 189.79 | 1 |
| rand-write-fsync-j16 | nfs4s3-flush10 | 0.7 | 167 | 95.41 | 88.60 | 183.50 | 1 |
| rand-write-fsync-j16 | nfs4s3-flush2 | 0.7 | 167 | 95.94 | 89.65 | 179.31 | 1 |
| rand-write-fsync-j16 | nfs4s3-pipeline8 | 1.0 | 269 | 59.52 | 59.51 | 96.99 | 1 |
| seq-read-j1-cold | knfsd-gp3 | 281.9 | 282 | 3.53 | 3.42 | 6.46 | 1 |
| seq-read-j1-cold | knfsd-gp3-async | 270.0 | 270 | 3.69 | 3.29 | 11.21 | 1 |
| seq-read-j1-cold | nfs4s3 | 160.4 | 160 | 6.22 | 1.70 | 104.33 | 1 |
| seq-read-j1-cold | nfs4s3-async-namespace | 177.5 | 178 | 5.62 | 1.70 | 78.12 | 1 |
| seq-read-j1-cold | nfs4s3-flush10 | 181.6 | 182 | 5.50 | 1.70 | 92.80 | 1 |
| seq-read-j1-cold | nfs4s3-flush2 | 148.3 | 148 | 6.73 | 1.70 | 78.12 | 1 |
| seq-read-j1-cold | nfs4s3-pipeline8 | 167.5 | 168 | 5.96 | 1.71 | 64.23 | 1 |
| seq-read-j1-warm | knfsd-gp3 | 589.9 | 590 | 1.69 | 1.68 | 1.76 | 1 |
| seq-read-j1-warm | knfsd-gp3-async | 592.6 | 593 | 1.68 | 1.68 | 1.74 | 1 |
| seq-read-j1-warm | nfs4s3 | 589.9 | 590 | 1.69 | 1.68 | 1.74 | 1 |
| seq-read-j1-warm | nfs4s3-async-namespace | 581.8 | 582 | 1.71 | 1.68 | 2.18 | 1 |
| seq-read-j1-warm | nfs4s3-flush10 | 581.8 | 582 | 1.71 | 1.68 | 2.70 | 1 |
| seq-read-j1-warm | nfs4s3-flush2 | 589.9 | 590 | 1.69 | 1.68 | 1.78 | 1 |
| seq-read-j1-warm | nfs4s3-pipeline8 | 587.2 | 587 | 1.69 | 1.68 | 1.74 | 1 |
| seq-read-j4-cold | knfsd-gp3 | 571.4 | 571 | 6.77 | 6.78 | 11.99 | 1 |
| seq-read-j4-cold | knfsd-gp3-async | 571.4 | 571 | 6.69 | 6.65 | 17.69 | 1 |
| seq-read-j4-cold | nfs4s3 | 259.1 | 259 | 12.41 | 1.73 | 123.21 | 1 |
| seq-read-j4-cold | nfs4s3-async-namespace | 259.6 | 260 | 13.65 | 3.42 | 129.50 | 1 |
| seq-read-j4-cold | nfs4s3-flush10 | 294.3 | 294 | 11.50 | 3.39 | 141.56 | 1 |
| seq-read-j4-cold | nfs4s3-flush2 | 261.2 | 261 | 12.78 | 3.39 | 129.50 | 1 |
| seq-read-j4-cold | nfs4s3-pipeline8 | 224.6 | 225 | 14.82 | 1.76 | 149.95 | 1 |
| seq-read-j4-warm | knfsd-gp3 | 589.9 | 590 | 6.54 | 5.08 | 15.14 | 1 |
| seq-read-j4-warm | knfsd-gp3-async | 589.9 | 590 | 6.66 | 6.72 | 15.14 | 1 |
| seq-read-j4-warm | nfs4s3 | 589.9 | 590 | 6.66 | 5.21 | 13.57 | 1 |
| seq-read-j4-warm | nfs4s3-async-namespace | 589.9 | 590 | 6.66 | 5.60 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-flush10 | 587.2 | 587 | 6.67 | 5.93 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-flush2 | 589.9 | 590 | 6.66 | 5.41 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-pipeline8 | 589.9 | 590 | 6.66 | 5.41 | 13.57 | 1 |
| seq-write-j1 | knfsd-gp3 | 323.2 | 323 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j1 | knfsd-gp3-async | 533.3 | 533 | 0.07 | 0.07 | 0.10 | 1 |
| seq-write-j1 | nfs4s3 | 161.6 | 162 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j1 | nfs4s3-async-namespace | 172.7 | 173 | 0.07 | 0.07 | 0.11 | 1 |
| seq-write-j1 | nfs4s3-flush10 | 152.2 | 152 | 0.07 | 0.07 | 0.11 | 1 |
| seq-write-j1 | nfs4s3-flush2 | 158.2 | 158 | 0.07 | 0.07 | 0.10 | 1 |
| seq-write-j1 | nfs4s3-pipeline8 | 162.4 | 162 | 0.07 | 0.07 | 0.10 | 1 |
| seq-write-j4 | knfsd-gp3 | 337.7 | 338 | 0.09 | 0.08 | 0.21 | 1 |
| seq-write-j4 | knfsd-gp3-async | 574.0 | 574 | 0.09 | 0.07 | 0.15 | 1 |
| seq-write-j4 | nfs4s3 | 204.8 | 205 | 0.08 | 0.08 | 0.17 | 1 |
| seq-write-j4 | nfs4s3-async-namespace | 186.3 | 186 | 0.09 | 0.08 | 0.14 | 1 |
| seq-write-j4 | nfs4s3-flush10 | 193.4 | 193 | 0.08 | 0.07 | 0.16 | 1 |
| seq-write-j4 | nfs4s3-flush2 | 205.5 | 205 | 0.08 | 0.08 | 0.18 | 1 |
| seq-write-j4 | nfs4s3-pipeline8 | 188.0 | 188 | 0.08 | 0.07 | 0.16 | 1 |

## Timed, in seconds

| Step | knfsd-gp3 | knfsd-gp3-async | nfs4s3 | nfs4s3-async-namespace | nfs4s3-flush10 | nfs4s3-flush2 | nfs4s3-pipeline8 |
|---|---:|---:|---:|---:|---:|---:|---:|
| small-j1-create | 0.803 | 0.445 | 16.721 | 8.471 | 16.331 | 16.221 | 18.220 |
| small-j1-list | 0.035 | 0.036 | 0.044 | 0.042 | 0.041 | 0.043 | 0.041 |
| small-j1-remove | 0.193 | 0.048 | 8.307 | 0.164 | 8.304 | 8.025 | 8.599 |
| small-j8-create | 0.915 | 0.669 | 4.945 | 2.946 | 4.946 | 4.697 | 3.063 |
| small-j8-list | 0.042 | 0.041 | 0.054 | 0.054 | 0.052 | 0.052 | 0.053 |
| small-j8-remove | 0.485 | 0.051 | 8.606 | 0.166 | 8.266 | 8.135 | 8.909 |
| tree-unpack | 9.147 | 0.945 |  |  |  |  |  |
| tree-git-add | 9.009 | 1.535 |  |  |  |  |  |
| tree-git-status | 0.208 | 0.208 |  |  |  |  |  |
| tree-remove | 3.766 | 0.453 |  |  |  |  |  |
| number of small files | 200 | 200 | 200 | 200 | 200 | 200 | 200 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| knfsd-gp3 | new | 0.279 |
| knfsd-gp3 | after the writes | 0.270 |
| knfsd-gp3-async | new | 0.270 |
| knfsd-gp3-async | after the writes | 0.270 |
| nfs4s3 | new | 0.551 |
| nfs4s3 | after the writes | 1.546 |
| nfs4s3-async-namespace | new | 0.555 |
| nfs4s3-async-namespace | after the writes | 1.215 |
| nfs4s3-flush10 | new | 0.656 |
| nfs4s3-flush10 | after the writes | 1.539 |
| nfs4s3-flush2 | new | 0.656 |
| nfs4s3-flush2 | after the writes | 1.441 |
| nfs4s3-pipeline8 | new | 0.663 |
| nfs4s3-pipeline8 | after the writes | 2.412 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3 | nfs4s3-async-namespace | nfs4s3-flush10 | nfs4s3-flush2 | nfs4s3-pipeline8 |
|---|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | 297 | 295 | 296 | 296 | 295 |
| rand-read-4k-qd1-warm | 297 | 295 | 295 | 295 | 295 |
| rand-read-4k-qd16-cold | 302 | 300 | 300 | 299 | 301 |
| rand-read-4k-qd16-warm | 301 | 298 | 298 | 298 | 298 |
| rand-read-64k-qd1-cold | 295 | 294 | 294 | 294 | 293 |
| rand-read-64k-qd1-warm | 301 | 300 | 300 | 299 | 300 |
| rand-read-64k-qd16-cold | 319 | 316 | 316 | 316 | 314 |
| rand-read-64k-qd16-warm | 320 | 316 | 318 | 320 | 318 |
| rand-write-buffered | 232 | 234 | 179 | 229 | 233 |
| rand-write-fsync-j1 | 863 | 684 | 719 | 795 | 773 |
| rand-write-fsync-j16 | 141 | 52 | 69 | 62 | 56 |
| seq-read-j1-cold | 250 | 259 | 244 | 278 | 260 |
| seq-read-j1-warm | 250 | 259 |  | 278 | 260 |
| seq-read-j4-cold | 267 | 93 | 285 | 274 | 291 |
| seq-read-j4-warm | 267 | 259 | 285 | 274 | 291 |
| seq-write-j1 | 33 | 617 | 30 | 31 | 30 |
| seq-write-j4 | 863 | 617 | 718 | 793 | 667 |
| the run | 945 | 735 | 764 | 831 | 822 |

## Checks

- fsck of nfs4s3: 0 problems
- fsck of nfs4s3-async-namespace: 0 problems
- fsck of nfs4s3-flush10: 0 problems
- fsck of nfs4s3-flush2: 0 problems
- fsck of nfs4s3-pipeline8: 0 problems
- no job failed
