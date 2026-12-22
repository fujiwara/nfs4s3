# 20261222-115013-small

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
| nfs4s3-async-all-inline900 | may not be in S3 yet | may not be in S3 yet |
| nfs4s3-async-all-merge | may not be in S3 yet | may not be in S3 yet |
| nfs4s3-async-all-nomerge | may not be in S3 yet | may not be in S3 yet |
| nfs4s3-inline900 | in S3 | in S3 |
| nfs4s3-merge | in S3 | in S3 |
| nfs4s3-nomerge | in S3 | in S3 |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3-async-all-inline900 | 11.7 | 2985 | 0.33 | 0.33 | 0.37 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all-merge | 10.8 | 2769 | 0.36 | 0.36 | 0.40 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all-nomerge | 10.7 | 2732 | 0.37 | 0.36 | 0.41 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-inline900 | 11.8 | 3019 | 0.33 | 0.33 | 0.37 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-merge | 10.7 | 2738 | 0.36 | 0.36 | 0.40 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-nomerge | 10.7 | 2739 | 0.36 | 0.36 | 0.40 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-inline900 | 11.4 | 2907 | 0.34 | 0.34 | 0.38 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-merge | 10.5 | 2688 | 0.37 | 0.37 | 0.41 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-nomerge | 10.6 | 2710 | 0.37 | 0.37 | 0.41 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-inline900 | 11.5 | 2941 | 0.34 | 0.34 | 0.37 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-merge | 11.1 | 2843 | 0.35 | 0.35 | 0.39 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-nomerge | 10.9 | 2798 | 0.36 | 0.35 | 0.40 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all-inline900 | 44.3 | 11346 | 1.41 | 1.04 | 4.95 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all-merge | 38.7 | 9899 | 1.62 | 1.30 | 5.21 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all-nomerge | 38.1 | 9743 | 1.64 | 1.32 | 5.34 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-inline900 | 43.8 | 11200 | 1.43 | 1.04 | 5.08 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-merge | 41.0 | 10503 | 1.52 | 1.19 | 5.08 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-nomerge | 37.7 | 9663 | 1.66 | 1.29 | 5.60 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all-inline900 | 45.7 | 11695 | 1.37 | 1.00 | 4.82 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all-merge | 35.1 | 8990 | 1.78 | 1.45 | 5.73 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all-nomerge | 39.1 | 10020 | 1.60 | 1.27 | 5.21 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-inline900 | 44.7 | 11451 | 1.40 | 1.02 | 4.88 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-merge | 39.6 | 10136 | 1.58 | 1.24 | 5.28 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-nomerge | 40.7 | 10415 | 1.54 | 1.20 | 5.14 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all-inline900 | 137.6 | 2201 | 0.45 | 0.45 | 0.51 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all-merge | 133.5 | 2136 | 0.47 | 0.47 | 0.54 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all-nomerge | 132.7 | 2123 | 0.47 | 0.47 | 0.54 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-inline900 | 138.1 | 2209 | 0.45 | 0.45 | 0.51 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-merge | 130.5 | 2088 | 0.48 | 0.48 | 0.54 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-nomerge | 133.0 | 2128 | 0.47 | 0.47 | 0.54 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all-inline900 | 135.1 | 2162 | 0.46 | 0.46 | 0.52 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all-merge | 130.2 | 2084 | 0.48 | 0.48 | 0.54 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all-nomerge | 131.2 | 2100 | 0.48 | 0.48 | 0.54 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-inline900 | 138.1 | 2209 | 0.45 | 0.45 | 0.51 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-merge | 134.5 | 2151 | 0.46 | 0.46 | 0.53 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-nomerge | 135.6 | 2169 | 0.46 | 0.46 | 0.53 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all-inline900 | 586.4 | 9382 | 1.70 | 1.66 | 4.69 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all-merge | 501.5 | 8023 | 1.99 | 1.61 | 6.39 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all-nomerge | 534.9 | 8558 | 1.87 | 1.50 | 6.13 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-inline900 | 585.9 | 9374 | 1.71 | 1.66 | 4.62 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-merge | 532.3 | 8517 | 1.88 | 1.48 | 6.19 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-nomerge | 532.3 | 8517 | 1.88 | 1.48 | 6.19 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all-inline900 | 585.4 | 9365 | 1.71 | 1.66 | 4.75 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all-merge | 489.2 | 7826 | 2.04 | 1.66 | 6.59 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all-nomerge | 529.3 | 8468 | 1.89 | 1.52 | 6.13 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-inline900 | 585.7 | 9371 | 1.71 | 1.66 | 4.75 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-merge | 547.4 | 8757 | 1.83 | 1.47 | 6.00 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-nomerge | 558.7 | 8938 | 1.79 | 1.47 | 5.87 | 1 |
| rand-write-buffered | nfs4s3-async-all-inline900 | 408.4 | 104542 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-async-all-merge | 407.1 | 104211 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-async-all-nomerge | 406.1 | 103956 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-inline900 | 41.6 | 10644 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-merge | 41.6 | 10658 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-nomerge | 41.3 | 10572 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-all-inline900 | 11.6 | 2976 | 0.33 | 0.33 | 0.39 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-all-merge | 11.3 | 2896 | 0.34 | 0.33 | 0.40 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-all-nomerge | 11.9 | 3059 | 0.32 | 0.31 | 0.38 | 1 |
| rand-write-fsync-j1 | nfs4s3-inline900 | 0.1 | 14 | 72.55 | 71.83 | 106.43 | 1 |
| rand-write-fsync-j1 | nfs4s3-merge | 0.1 | 25 | 39.75 | 38.54 | 79.17 | 1 |
| rand-write-fsync-j1 | nfs4s3-nomerge | 0.1 | 24 | 42.33 | 41.16 | 86.51 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-all-inline900 | 52.1 | 13348 | 1.19 | 0.70 | 3.95 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-all-merge | 31.1 | 7961 | 1.99 | 0.99 | 5.08 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-all-nomerge | 33.3 | 8529 | 1.86 | 0.99 | 4.95 | 1 |
| rand-write-fsync-j16 | nfs4s3-inline900 | 0.6 | 154 | 103.76 | 90.70 | 193.99 | 1 |
| rand-write-fsync-j16 | nfs4s3-merge | 0.6 | 163 | 98.39 | 90.70 | 183.50 | 1 |
| rand-write-fsync-j16 | nfs4s3-nomerge | 0.6 | 158 | 101.19 | 93.85 | 198.18 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-inline900 | 189.6 | 190 | 5.26 | 1.70 | 55.31 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-merge | 187.1 | 187 | 5.34 | 1.70 | 64.23 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-nomerge | 179.5 | 180 | 5.56 | 1.71 | 55.31 | 1 |
| seq-read-j1-cold | nfs4s3-inline900 | 176.1 | 176 | 5.67 | 1.70 | 74.97 | 1 |
| seq-read-j1-cold | nfs4s3-merge | 164.5 | 165 | 6.07 | 1.70 | 100.14 | 1 |
| seq-read-j1-cold | nfs4s3-nomerge | 168.0 | 168 | 5.94 | 1.70 | 79.17 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-inline900 | 589.9 | 590 | 1.69 | 1.68 | 1.79 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-merge | 587.2 | 587 | 1.69 | 1.68 | 1.74 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-nomerge | 584.5 | 584 | 1.70 | 1.68 | 2.38 | 1 |
| seq-read-j1-warm | nfs4s3-inline900 | 587.2 | 587 | 1.69 | 1.68 | 1.76 | 1 |
| seq-read-j1-warm | nfs4s3-merge | 581.8 | 582 | 1.71 | 1.70 | 2.67 | 1 |
| seq-read-j1-warm | nfs4s3-nomerge | 579.2 | 579 | 1.71 | 1.68 | 2.83 | 1 |
| seq-read-j4-cold | nfs4s3-async-all-inline900 | 288.3 | 288 | 12.33 | 5.01 | 133.69 | 1 |
| seq-read-j4-cold | nfs4s3-async-all-merge | 281.9 | 282 | 12.90 | 3.65 | 135.27 | 1 |
| seq-read-j4-cold | nfs4s3-async-all-nomerge | 265.0 | 265 | 13.14 | 3.65 | 121.11 | 1 |
| seq-read-j4-cold | nfs4s3-inline900 | 236.6 | 237 | 13.30 | 3.39 | 154.14 | 1 |
| seq-read-j4-cold | nfs4s3-merge | 285.7 | 286 | 12.55 | 3.46 | 147.85 | 1 |
| seq-read-j4-cold | nfs4s3-nomerge | 262.3 | 262 | 12.89 | 5.01 | 137.36 | 1 |
| seq-read-j4-warm | nfs4s3-async-all-inline900 | 584.5 | 584 | 6.70 | 6.78 | 13.43 | 1 |
| seq-read-j4-warm | nfs4s3-async-all-merge | 587.2 | 587 | 6.67 | 6.06 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-async-all-nomerge | 589.9 | 590 | 6.65 | 5.80 | 13.57 | 1 |
| seq-read-j4-warm | nfs4s3-inline900 | 584.5 | 584 | 6.67 | 5.73 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-merge | 587.2 | 587 | 6.68 | 6.06 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-nomerge | 589.9 | 590 | 6.66 | 5.41 | 11.86 | 1 |
| seq-write-j1 | nfs4s3-async-all-inline900 | 458.8 | 459 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j1 | nfs4s3-async-all-merge | 462.1 | 462 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j1 | nfs4s3-async-all-nomerge | 450.7 | 451 | 0.07 | 0.07 | 0.10 | 1 |
| seq-write-j1 | nfs4s3-inline900 | 164.5 | 165 | 0.07 | 0.07 | 0.11 | 1 |
| seq-write-j1 | nfs4s3-merge | 162.4 | 162 | 0.07 | 0.07 | 0.11 | 1 |
| seq-write-j1 | nfs4s3-nomerge | 148.1 | 148 | 0.07 | 0.07 | 0.10 | 1 |
| seq-write-j4 | nfs4s3-async-all-inline900 | 435.4 | 435 | 0.09 | 0.08 | 0.17 | 1 |
| seq-write-j4 | nfs4s3-async-all-merge | 520.3 | 520 | 0.09 | 0.07 | 0.16 | 1 |
| seq-write-j4 | nfs4s3-async-all-nomerge | 494.2 | 494 | 0.09 | 0.07 | 0.19 | 1 |
| seq-write-j4 | nfs4s3-inline900 | 191.0 | 191 | 0.09 | 0.09 | 0.18 | 1 |
| seq-write-j4 | nfs4s3-merge | 183.1 | 183 | 0.08 | 0.08 | 0.17 | 1 |
| seq-write-j4 | nfs4s3-nomerge | 186.0 | 186 | 0.08 | 0.07 | 0.15 | 1 |

## Timed, in seconds

| Step | nfs4s3-async-all-inline900 | nfs4s3-async-all-merge | nfs4s3-async-all-nomerge | nfs4s3-inline900 | nfs4s3-merge | nfs4s3-nomerge |
|---|---:|---:|---:|---:|---:|---:|
| small-j1-create | 0.717 | 0.723 | 0.720 | 23.717 | 16.470 | 16.969 |
| small-j1-list | 0.044 | 0.046 | 0.045 | 0.044 | 0.045 | 0.043 |
| small-j1-remove | 0.137 | 0.162 | 0.154 | 8.045 | 8.115 | 8.493 |
| small-j8-create | 0.716 | 0.721 | 0.717 | 5.211 | 4.967 | 5.084 |
| small-j8-list | 0.052 | 0.055 | 0.057 | 0.053 | 0.054 | 0.055 |
| small-j8-remove | 0.127 | 0.154 | 0.154 | 8.363 | 8.518 | 8.776 |
| kept-unpack | 13.573 | 13.844 | 13.030 | 1081.535 | 1012.308 | 1028.136 |
| kept-read-cold | 1.839 | 2.000 | 2.259 | 1.770 | 2.186 | 4.682 |
| kept-read-warm | 1.681 | 1.920 | 1.777 | 1.641 | 1.809 | 1.741 |
| number of small files | 200 | 200 | 200 | 200 | 200 | 200 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all-inline900 | new | 0.655 |
| nfs4s3-async-all-inline900 | after the writes | 0.769 |
| nfs4s3-async-all-merge | new | 0.663 |
| nfs4s3-async-all-merge | after the writes | 3.605 |
| nfs4s3-async-all-nomerge | new | 0.655 |
| nfs4s3-async-all-nomerge | after the writes | 4.052 |
| nfs4s3-inline900 | new | 0.662 |
| nfs4s3-inline900 | after the writes | 0.830 |
| nfs4s3-merge | new | 0.553 |
| nfs4s3-merge | after the writes | 1.261 |
| nfs4s3-nomerge | new | 0.553 |
| nfs4s3-nomerge | after the writes | 1.163 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all-inline900 | nfs4s3-async-all-merge | nfs4s3-async-all-nomerge | nfs4s3-inline900 | nfs4s3-merge | nfs4s3-nomerge |
|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | 303 | 308 | 297 | 301 | 300 | 298 |
| rand-read-4k-qd1-warm | 304 | 311 | 305 | 308 | 309 | 299 |
| rand-read-4k-qd16-cold | 301 | 322 | 301 | 303 | 302 | 301 |
| rand-read-4k-qd16-warm | 305 | 311 | 305 | 308 | 309 | 302 |
| rand-read-64k-qd1-cold | 302 | 322 | 297 | 301 | 298 | 295 |
| rand-read-64k-qd1-warm | 308 | 316 | 305 | 309 | 309 | 302 |
| rand-read-64k-qd16-cold | 319 | 322 | 317 | 316 | 313 | 318 |
| rand-read-64k-qd16-warm | 324 | 323 | 318 | 325 | 319 | 322 |
| rand-write-buffered | 463 | 556 | 601 | 251 | 241 | 182 |
| rand-write-fsync-j1 | 1079 | 1088 | 1059 | 904 | 1033 | 731 |
| rand-write-fsync-j16 | 925 | 742 | 706 | 107 | 61 | 63 |
| seq-read-j1-cold | 45 | 247 | 299 |  | 241 | 119 |
| seq-read-j1-warm | 304 | 247 | 299 | 256 | 241 | 119 |
| seq-read-j4-cold | 44 |  | 289 | 39 | 286 | 237 |
| seq-read-j4-warm | 309 | 311 | 311 | 291 | 286 | 237 |
| seq-write-j1 | 33 | 33 | 33 | 33 | 33 | 33 |
| seq-write-j4 |  | 1088 | 1059 | 904 | 1033 | 638 |
| the run | 1136 | 1248 | 1188 | 1067 | 1098 | 760 |

## Checks

- fsck of nfs4s3-async-all-inline900: 0 problems
- fsck of nfs4s3-async-all-merge: 0 problems
- fsck of nfs4s3-async-all-nomerge: 0 problems
- fsck of nfs4s3-inline900: 0 problems
- fsck of nfs4s3-merge: 0 problems
- fsck of nfs4s3-nomerge: 0 problems
- no job failed
