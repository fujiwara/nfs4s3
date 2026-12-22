# 20261222-055523-smoke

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
| nfs4s3 | in S3 | in S3 |
| nfs4s3-async-all | may not be in S3 yet | may not be in S3 yet |
| nfs4s3-async-all-memlimit | may not be in S3 yet | may not be in S3 yet |

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | knfsd-gp3 | 5.3 | 1363 | 0.73 | 0.73 | 0.97 | 1 |
| rand-read-4k-qd1-cold | nfs4s3 | 8.9 | 2282 | 0.44 | 0.36 | 0.42 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all | 8.7 | 2237 | 0.45 | 0.37 | 0.44 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all-memlimit | 8.9 | 2269 | 0.44 | 0.37 | 0.43 | 1 |
| rand-read-4k-qd1-warm | knfsd-gp3 | 22.0 | 5638 | 0.18 | 0.18 | 0.20 | 1 |
| rand-read-4k-qd1-warm | nfs4s3 | 10.7 | 2751 | 0.36 | 0.36 | 0.40 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all | 10.5 | 2678 | 0.37 | 0.37 | 0.42 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-memlimit | 10.4 | 2659 | 0.38 | 0.37 | 0.42 | 1 |
| rand-read-4k-qd16-cold | knfsd-gp3 | 13.3 | 3414 | 4.68 | 5.01 | 19.79 | 1 |
| rand-read-4k-qd16-cold | nfs4s3 | 40.0 | 10236 | 1.56 | 1.25 | 5.14 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all | 35.3 | 9032 | 1.77 | 1.45 | 5.67 | 1 |
| rand-read-4k-qd16-cold | nfs4s3-async-all-memlimit | 37.0 | 9469 | 1.69 | 1.38 | 5.41 | 1 |
| rand-read-4k-qd16-warm | knfsd-gp3 | 234.3 | 59974 | 0.27 | 0.26 | 0.37 | 1 |
| rand-read-4k-qd16-warm | nfs4s3 | 39.8 | 10190 | 1.57 | 1.25 | 5.14 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all | 37.2 | 9509 | 1.68 | 1.37 | 5.47 | 1 |
| rand-read-4k-qd16-warm | nfs4s3-async-all-memlimit | 37.2 | 9520 | 1.68 | 1.37 | 5.34 | 1 |
| rand-read-64k-qd1-cold | knfsd-gp3 | 248.0 | 3968 | 0.25 | 0.23 | 0.91 | 1 |
| rand-read-64k-qd1-cold | nfs4s3 | 125.3 | 2004 | 0.50 | 0.48 | 0.60 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all | 125.6 | 2010 | 0.50 | 0.48 | 0.59 | 1 |
| rand-read-64k-qd1-cold | nfs4s3-async-all-memlimit | 122.1 | 1954 | 0.51 | 0.50 | 0.62 | 1 |
| rand-read-64k-qd1-warm | knfsd-gp3 | 273.1 | 4370 | 0.23 | 0.22 | 0.28 | 1 |
| rand-read-64k-qd1-warm | nfs4s3 | 128.7 | 2060 | 0.48 | 0.49 | 0.54 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all | 129.1 | 2065 | 0.48 | 0.49 | 0.54 | 1 |
| rand-read-64k-qd1-warm | nfs4s3-async-all-memlimit | 130.2 | 2084 | 0.48 | 0.48 | 0.55 | 1 |
| rand-read-64k-qd16-cold | knfsd-gp3 | 590.4 | 9444 | 1.69 | 1.68 | 1.76 | 1 |
| rand-read-64k-qd16-cold | nfs4s3 | 535.6 | 8566 | 1.87 | 1.50 | 6.19 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all | 498.4 | 7971 | 2.01 | 1.66 | 6.32 | 1 |
| rand-read-64k-qd16-cold | nfs4s3-async-all-memlimit | 507.1 | 8111 | 1.97 | 1.61 | 6.26 | 1 |
| rand-read-64k-qd16-warm | knfsd-gp3 | 590.4 | 9443 | 1.69 | 1.70 | 1.74 | 1 |
| rand-read-64k-qd16-warm | nfs4s3 | 542.5 | 8678 | 1.84 | 1.50 | 6.06 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all | 507.1 | 8111 | 1.97 | 1.61 | 6.32 | 1 |
| rand-read-64k-qd16-warm | nfs4s3-async-all-memlimit | 509.5 | 8149 | 1.96 | 1.60 | 6.19 | 1 |
| rand-write-buffered | knfsd-gp3 | 124.9 | 31985 | 0.03 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3 | 38.8 | 9922 | 0.10 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-async-all | 407.2 | 104252 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-buffered | nfs4s3-async-all-memlimit | 405.8 | 103874 | 0.01 | 0.00 | 0.00 | 1 |
| rand-write-fsync-j1 | knfsd-gp3 | 1.3 | 336 | 2.97 | 2.97 | 3.13 | 1 |
| rand-write-fsync-j1 | nfs4s3 | 0.1 | 26 | 37.99 | 37.49 | 63.70 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-all | 11.5 | 2946 | 0.33 | 0.33 | 0.40 | 1 |
| rand-write-fsync-j1 | nfs4s3-async-all-memlimit | 11.8 | 3009 | 0.33 | 0.32 | 0.39 | 1 |
| rand-write-fsync-j16 | knfsd-gp3 | 11.9 | 3054 | 5.22 | 4.75 | 7.63 | 1 |
| rand-write-fsync-j16 | nfs4s3 | 0.7 | 177 | 90.22 | 83.36 | 223.35 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-all | 39.3 | 10052 | 1.57 | 0.95 | 5.01 | 1 |
| rand-write-fsync-j16 | nfs4s3-async-all-memlimit | 37.7 | 9650 | 1.64 | 0.91 | 4.82 | 1 |
| seq-read-j1-cold | knfsd-gp3 | 283.2 | 283 | 3.52 | 3.42 | 5.87 | 1 |
| seq-read-j1-cold | nfs4s3 | 163.1 | 163 | 6.12 | 1.70 | 89.65 | 1 |
| seq-read-j1-cold | nfs4s3-async-all | 175.1 | 175 | 5.70 | 1.70 | 50.07 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-memlimit | 175.6 | 176 | 5.68 | 1.70 | 74.97 | 1 |
| seq-read-j1-warm | knfsd-gp3 | 589.9 | 590 | 1.68 | 1.68 | 1.79 | 1 |
| seq-read-j1-warm | nfs4s3 | 587.2 | 587 | 1.69 | 1.70 | 1.97 | 1 |
| seq-read-j1-warm | nfs4s3-async-all | 587.2 | 587 | 1.69 | 1.68 | 1.79 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-memlimit | 584.5 | 584 | 1.70 | 1.68 | 2.06 | 1 |
| seq-read-j4-cold | knfsd-gp3 | 571.4 | 571 | 6.78 | 6.72 | 15.27 | 1 |
| seq-read-j4-cold | nfs4s3 | 249.0 | 249 | 13.97 | 5.08 | 152.04 | 1 |
| seq-read-j4-cold | nfs4s3-async-all | 232.7 | 233 | 13.72 | 4.49 | 135.27 | 1 |
| seq-read-j4-cold | nfs4s3-async-all-memlimit | 258.1 | 258 | 14.09 | 3.42 | 131.60 | 1 |
| seq-read-j4-warm | knfsd-gp3 | 589.9 | 590 | 6.55 | 6.72 | 15.27 | 1 |
| seq-read-j4-warm | nfs4s3 | 584.5 | 584 | 6.72 | 6.72 | 11.86 | 1 |
| seq-read-j4-warm | nfs4s3-async-all | 587.2 | 587 | 6.67 | 6.78 | 13.43 | 1 |
| seq-read-j4-warm | nfs4s3-async-all-memlimit | 587.2 | 587 | 6.66 | 5.67 | 11.86 | 1 |
| seq-write-j1 | knfsd-gp3 | 339.5 | 340 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j1 | nfs4s3 | 148.3 | 148 | 0.07 | 0.07 | 0.10 | 1 |
| seq-write-j1 | nfs4s3-async-all | 460.4 | 460 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j1 | nfs4s3-async-all-memlimit | 447.6 | 448 | 0.07 | 0.07 | 0.09 | 1 |
| seq-write-j4 | knfsd-gp3 | 335.1 | 335 | 0.09 | 0.08 | 0.16 | 1 |
| seq-write-j4 | nfs4s3 | 199.4 | 199 | 0.09 | 0.08 | 0.19 | 1 |
| seq-write-j4 | nfs4s3-async-all | 537.8 | 538 | 0.09 | 0.07 | 0.19 | 1 |
| seq-write-j4 | nfs4s3-async-all-memlimit | 514.1 | 514 | 0.09 | 0.08 | 0.19 | 1 |

## Timed, in seconds

| Step | knfsd-gp3 | nfs4s3 | nfs4s3-async-all | nfs4s3-async-all-memlimit |
|---|---:|---:|---:|---:|
| small-j1-create | 0.801 | 16.724 | 0.726 | 0.723 |
| small-j1-list | 0.033 | 0.044 | 0.042 | 0.041 |
| small-j1-remove | 0.268 | 8.382 | 0.166 | 0.161 |
| small-j8-create | 0.912 | 5.197 | 0.706 | 0.702 |
| small-j8-list | 0.042 | 0.054 | 0.054 | 0.053 |
| small-j8-remove | 0.481 | 8.618 | 0.170 | 0.165 |
| tree-unpack | 9.118 |  | 2.097 | 2.063 |
| tree-git-add | 9.021 |  | 5.453 | 4.915 |
| tree-git-status | 0.208 |  | 0.439 | 0.407 |
| tree-remove | 3.852 |  | 1.750 | 1.612 |
| number of small files | 200 | 200 | 200 | 200 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| knfsd-gp3 | new | 0.231 |
| knfsd-gp3 | after the writes | 0.230 |
| nfs4s3 | new | 0.661 |
| nfs4s3 | after the writes | 1.446 |
| nfs4s3-async-all | new | 0.662 |
| nfs4s3-async-all | after the writes | 2.755 |
| nfs4s3-async-all-memlimit | new | 0.662 |
| nfs4s3-async-all-memlimit | after the writes | 2.983 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3 | nfs4s3-async-all | nfs4s3-async-all-memlimit |
|---|---:|---:|---:|
| rand-read-4k-qd1-cold | 295 | 294 | 335 |
| rand-read-4k-qd1-warm | 298 | 298 | 301 |
| rand-read-4k-qd16-cold | 298 | 331 | 298 |
| rand-read-4k-qd16-warm | 299 | 299 | 302 |
| rand-read-64k-qd1-cold | 293 | 293 | 293 |
| rand-read-64k-qd1-warm | 300 | 301 | 302 |
| rand-read-64k-qd16-cold | 311 | 307 | 322 |
| rand-read-64k-qd16-warm | 311 | 313 | 315 |
| rand-write-buffered | 179 | 444 | 387 |
| rand-write-fsync-j1 | 662 | 1160 | 959 |
| rand-write-fsync-j16 | 694 | 558 | 740 |
| seq-read-j1-cold | 267 | 267 | 253 |
| seq-read-j1-warm | 267 | 267 | 253 |
| seq-read-j4-cold | 286 | 287 | 292 |
| seq-read-j4-warm | 286 | 287 | 292 |
| seq-write-j1 | 31 | 30 | 30 |
| seq-write-j4 | 607 |  | 30 |
| the run | 806 | 1268 | 1223 |

## Checks

- fsck of nfs4s3: 0 problems
- fsck of nfs4s3-async-all: 0 problems
- fsck of nfs4s3-async-all-memlimit: 0 problems
- no job failed
