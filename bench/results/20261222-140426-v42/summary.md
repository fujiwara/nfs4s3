# 20261222-140426-v42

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
| nfs4s3-async-all-v42 | may not be in S3 yet | may not be in S3 yet |
| nfs4s3-v42 | in S3 | in S3 |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3-async-all-v42 | 0.0 | 12 | 82.15 | 82.31 | 114.82 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-v42 | 0.0 | 12 | 83.77 | 82.31 | 149.95 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-v42 | 10.7 | 2735 | 0.36 | 0.37 | 0.41 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-v42 | 10.3 | 2648 | 0.38 | 0.38 | 0.42 | 1 |
| rand-write-buffered | nfs4s3-async-all-v42 | 408.9 | 104670 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-v42 | 41.2 | 10555 | 0.09 | 0.00 | 0.00 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-all-v42 | 11.7 | 3005 | 0.33 | 0.32 | 0.40 | 1 |
| rand-write-fsync-j1 | nfs4s3-v42 | 0.1 | 26 | 37.87 | 36.96 | 71.83 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-v42 | 248.0 | 248 | 4.03 | 1.70 | 42.73 | 1 |
| seq-read-j1-cold | nfs4s3-v42 | 252.3 | 252 | 3.96 | 1.70 | 40.11 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-v42 | 591.7 | 592 | 1.69 | 1.70 | 1.74 | 1 |
| seq-read-j1-warm | nfs4s3-v42 | 591.5 | 591 | 1.69 | 1.68 | 1.74 | 1 |
| seq-write-j1 | nfs4s3-async-all-v42 | 291.1 | 291 | 2.45 | 0.08 | 21.36 | 1 |
| seq-write-j1 | nfs4s3-v42 | 170.5 | 171 | 4.92 | 0.07 | 22.41 | 1 |

## Timed, in seconds

| Step | nfs4s3-async-all-v42 | nfs4s3-v42 |
|---|---:|---:|
| small-j1-create | 0.714 | 15.721 |
| small-j1-list | 0.093 | 0.099 |
| small-j1-remove | 0.120 | 8.234 |
| v42-copy | 9.606 | 8.991 |
| v42-copy-compare | 20.522 | 21.354 |
| v42-clone | 0.341 | 0.554 |
| v42-clone-compare | 13.880 | 13.942 |
| v42-holes | 0.091 | 0.349 |
| v42-clone-compare-after-the-hole | 13.876 | 13.876 |
| v42-remove | 0.029 | 0.188 |
| number of small files | 200 | 200 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all-v42 | new | 0.874 |
| nfs4s3-async-all-v42 | after the writes | 0.556 |
| nfs4s3-v42 | new | 0.663 |
| nfs4s3-v42 | after the writes | 0.999 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all-v42 | nfs4s3-v42 |
|---|---:|---:|
| rand-read-4k-qd1-cold | 110 | 109 |
| rand-read-4k-qd1-warm | 2208 | 2213 |
| rand-write-buffered | 173 | 227 |
| rand-write-fsync-j1 | 1246 | 1200 |
| seq-read-j1-cold | 2201 | 2206 |
| seq-read-j1-warm | 2201 | 2222 |
| seq-write-j1 | 1276 | 1428 |
| the run | 2336 | 2326 |

## Checks

- fsck of nfs4s3-async-all-v42: 0 problems
- fsck of nfs4s3-v42: 0 problems
- no job failed
