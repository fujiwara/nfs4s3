# 20261222-223705-variations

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
| nfs4s3-nconnect4 | in S3 | in S3 |
| nfs4s3-readahead0 | in S3 | in S3 |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3 | 0.0 | 11 | 88.44 | 92.80 | 149.95 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-nconnect4 | 0.0 | 11 | 92.06 | 95.94 | 149.95 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-readahead0 | 0.0 | 10 | 103.63 | 107.48 | 177.21 | 1 |
| rand-read-4k-qd1-warm | nfs4s3 | 8.9 | 2271 | 0.44 | 0.44 | 0.50 | 3 |
| rand-read-4k-qd1-warm | nfs4s3-nconnect4 | 10.0 | 2562 | 0.39 | 0.39 | 0.43 | 3 |
| rand-read-4k-qd1-warm | nfs4s3-readahead0 | 10.1 | 2593 | 0.38 | 0.38 | 0.42 | 3 |
| rand-read-4k-qd16-cold | nfs4s3 | 24.1 | 6174 | 2.59 | 1.11 | 36.96 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-nconnect4 | 26.9 | 6897 | 2.32 | 0.96 | 36.44 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-readahead0 | 25.3 | 6484 | 2.47 | 0.94 | 36.96 | 1 |
| rand-read-4k-qd16-warm | nfs4s3 | 40.1 | 10273 | 1.56 | 1.25 | 4.95 | 3 |
| rand-read-4k-qd16-warm | nfs4s3-nconnect4 | 44.5 | 11384 | 1.40 | 1.11 | 4.62 | 3 |
| rand-read-4k-qd16-warm | nfs4s3-readahead0 | 45.3 | 11595 | 1.38 | 1.09 | 4.42 | 3 |
| rand-read-64k-qd1-cold | nfs4s3 | 0.8 | 13 | 78.70 | 84.41 | 152.04 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-nconnect4 | 1.4 | 22 | 45.11 | 36.96 | 119.01 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-readahead0 | 0.9 | 14 | 73.26 | 78.12 | 143.65 | 1 |
| rand-read-64k-qd1-warm | nfs4s3 | 110.5 | 1767 | 0.57 | 0.56 | 0.70 | 3 |
| rand-read-64k-qd1-warm | nfs4s3-nconnect4 | 126.1 | 2018 | 0.49 | 0.49 | 0.56 | 3 |
| rand-read-64k-qd1-warm | nfs4s3-readahead0 | 124.9 | 1998 | 0.50 | 0.50 | 0.57 | 3 |
| rand-read-64k-qd16-cold | nfs4s3 | 362.2 | 5795 | 2.76 | 1.45 | 37.49 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-nconnect4 | 380.1 | 6082 | 2.63 | 1.22 | 36.44 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-readahead0 | 350.4 | 5606 | 2.86 | 1.56 | 38.01 | 1 |
| rand-read-64k-qd16-warm | nfs4s3 | 528.2 | 8451 | 1.89 | 1.53 | 6.06 | 3 |
| rand-read-64k-qd16-warm | nfs4s3-nconnect4 | 604.5 | 9672 | 1.65 | 1.30 | 5.47 | 3 |
| rand-read-64k-qd16-warm | nfs4s3-readahead0 | 586.6 | 9386 | 1.70 | 1.66 | 4.42 | 3 |
| rand-write-buffered | nfs4s3 | 189.1 | 48418 | 0.02 | 0.00 | 0.00 | 3 |
| rand-write-buffered | nfs4s3-nconnect4 | 205.6 | 52623 | 0.02 | 0.00 | 0.00 | 3 |
| rand-write-buffered | nfs4s3-readahead0 | 187.7 | 48058 | 0.02 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3 | 0.1 | 24 | 42.20 | 41.16 | 82.31 | 3 |
| rand-write-fsync-j1 | nfs4s3-nconnect4 | 0.1 | 23 | 42.91 | 41.68 | 81.26 | 3 |
| rand-write-fsync-j1 | nfs4s3-readahead0 | 0.1 | 23 | 43.67 | 42.21 | 86.51 | 3 |
| rand-write-fsync-j16 | nfs4s3 | 0.6 | 164 | 97.39 | 90.70 | 183.50 | 3 |
| rand-write-fsync-j16 | nfs4s3-nconnect4 | 0.6 | 159 | 100.68 | 92.80 | 181.40 | 3 |
| rand-write-fsync-j16 | nfs4s3-readahead0 | 0.6 | 161 | 99.43 | 91.75 | 183.50 | 3 |
| seq-read-j1-cold | nfs4s3 | 244.9 | 245 | 4.08 | 1.70 | 40.63 | 1 |
| seq-read-j1-cold | nfs4s3-nconnect4 | 240.6 | 241 | 4.15 | 1.45 | 55.84 | 1 |
| seq-read-j1-cold | nfs4s3-readahead0 | 33.8 | 34 | 29.60 | 21.89 | 141.56 | 1 |
| seq-read-j1-warm | nfs4s3 | 591.7 | 592 | 1.69 | 1.68 | 1.76 | 3 |
| seq-read-j1-warm | nfs4s3-nconnect4 | 1145.1 | 1145 | 0.87 | 0.84 | 1.81 | 3 |
| seq-read-j1-warm | nfs4s3-readahead0 | 591.7 | 592 | 1.69 | 1.68 | 1.76 | 3 |
| seq-read-j4-cold | nfs4s3 | 437.6 | 438 | 8.87 | 3.39 | 84.41 | 1 |
| seq-read-j4-cold | nfs4s3-nconnect4 | 348.1 | 348 | 11.24 | 1.68 | 95.94 | 1 |
| seq-read-j4-cold | nfs4s3-readahead0 | 133.8 | 134 | 29.56 | 21.63 | 143.65 | 1 |
| seq-read-j4-warm | nfs4s3 | 591.7 | 592 | 6.75 | 6.78 | 11.86 | 3 |
| seq-read-j4-warm | nfs4s3-nconnect4 | 1423.2 | 1423 | 2.77 | 2.51 | 10.94 | 3 |
| seq-read-j4-warm | nfs4s3-readahead0 | 591.7 | 592 | 6.75 | 6.78 | 11.86 | 3 |
| seq-write-j1 | nfs4s3 | 244.1 | 244 | 3.46 | 0.08 | 35.39 | 3 |
| seq-write-j1 | nfs4s3-nconnect4 | 252.5 | 252 | 3.42 | 0.09 | 23.46 | 3 |
| seq-write-j1 | nfs4s3-readahead0 | 235.1 | 235 | 3.72 | 0.09 | 26.35 | 3 |
| seq-write-j4 | nfs4s3 | 275.3 | 275 | 11.98 | 0.09 | 127.40 | 3 |
| seq-write-j4 | nfs4s3-nconnect4 | 276.7 | 277 | 12.64 | 0.11 | 127.40 | 3 |
| seq-write-j4 | nfs4s3-readahead0 | 272.7 | 273 | 11.45 | 0.10 | 77.07 | 3 |

## Timed, in seconds

| Step | nfs4s3 | nfs4s3-nconnect4 | nfs4s3-readahead0 |
|---|---:|---:|---:|
| small-j1-create | 82.581 | 82.455 | 85.580 |
| small-j1-list | 0.333 | 0.325 | 0.326 |
| small-j1-remove | 43.081 | 42.906 | 43.850 |
| small-j8-create | 23.211 | 23.703 | 24.165 |
| small-j8-list | 0.082 | 0.079 | 0.082 |
| small-j8-remove | 42.432 | 42.994 | 43.222 |
| number of small files | 1000 | 1000 | 1000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3 | new | 0.678 |
| nfs4s3 | after the writes | 2.867 |
| nfs4s3-nconnect4 | new | 1.175 |
| nfs4s3-nconnect4 | after the writes | 2.327 |
| nfs4s3-readahead0 | new | 1.289 |
| nfs4s3-readahead0 | after the writes | 2.011 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3 | nfs4s3-nconnect4 | nfs4s3-readahead0 |
|---|---:|---:|---:|
| rand-read-4k-qd1-cold | 987 | 956 | 697 |
| rand-read-4k-qd1-warm | 2332 | 2350 | 2245 |
| rand-read-4k-qd16-cold | 2285 | 2275 | 2277 |
| rand-read-4k-qd16-warm | 2317 | 2318 | 2245 |
| rand-read-64k-qd1-cold | 1225 | 1718 | 1117 |
| rand-read-64k-qd1-warm | 2317 | 2321 | 2245 |
| rand-read-64k-qd16-cold | 2273 | 2286 | 2269 |
| rand-read-64k-qd16-warm | 2317 | 2321 | 2245 |
| rand-write-buffered | 1444 | 1511 | 1393 |
| rand-write-fsync-j1 | 1170 | 1389 | 1320 |
| rand-write-fsync-j16 | 243 | 953 | 132 |
| seq-read-j1-cold | 2370 | 2362 | 2208 |
| seq-read-j1-warm | 2335 | 2369 | 2227 |
| seq-read-j4-cold | 2399 | 2405 | 2255 |
| seq-read-j4-warm | 2399 | 2449 | 2259 |
| seq-write-j1 | 1365 | 1538 | 1405 |
| seq-write-j4 | 1362 | 1459 | 1374 |
| the run | 2399 | 2457 | 2277 |

## Checks

- fsck of nfs4s3: 0 problems
- fsck of nfs4s3-nconnect4: 0 problems
- fsck of nfs4s3-readahead0: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 2.4%, largest 63.4%
