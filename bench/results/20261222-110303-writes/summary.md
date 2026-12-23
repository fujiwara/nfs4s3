# 20261222-110303-writes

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

## fio

| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |
|---|---|---:|---:|---:|---:|---:|---:|
| rand-read-4k-qd1-cold | nfs4s3-async-all-inline900 | 10.3 | 2631 | 0.38 | 0.34 | 0.39 | 1 |
| rand-read-4k-qd1-cold | nfs4s3-async-all-merge | 8.3 | 2127 | 0.47 | 0.38 | 0.43 | 1 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-inline900 | 11.1 | 2841 | 0.35 | 0.35 | 0.39 | 3 |
| rand-read-4k-qd1-warm | nfs4s3-async-all-merge | 10.1 | 2596 | 0.38 | 0.38 | 0.42 | 3 |
| rand-write-buffered | nfs4s3-async-all-inline900 | 214.8 | 55000 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-buffered | nfs4s3-async-all-merge | 242.5 | 62073 | 0.01 | 0.00 | 0.00 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all-inline900 | 9.6 | 2447 | 0.40 | 0.37 | 0.72 | 3 |
| rand-write-fsync-j1 | nfs4s3-async-all-merge | 7.5 | 1924 | 0.51 | 0.40 | 0.95 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all-inline900 | 39.6 | 10146 | 1.56 | 0.75 | 5.14 | 3 |
| rand-write-fsync-j16 | nfs4s3-async-all-merge | 16.7 | 4265 | 3.74 | 1.12 | 5.21 | 3 |
| seq-read-j1-cold | nfs4s3-async-all-inline900 | 270.1 | 270 | 3.70 | 1.70 | 34.34 | 1 |
| seq-read-j1-cold | nfs4s3-async-all-merge | 228.4 | 228 | 4.38 | 1.71 | 36.44 | 1 |
| seq-read-j1-warm | nfs4s3-async-all-inline900 | 591.2 | 591 | 1.69 | 1.68 | 1.74 | 3 |
| seq-read-j1-warm | nfs4s3-async-all-merge | 591.2 | 591 | 1.69 | 1.70 | 1.74 | 3 |
| seq-write-j1 | nfs4s3-async-all-inline900 | 312.3 | 312 | 0.07 | 0.07 | 0.09 | 3 |
| seq-write-j1 | nfs4s3-async-all-merge | 314.7 | 315 | 0.07 | 0.07 | 0.09 | 3 |

## Timed, in seconds

| Step | nfs4s3-async-all-inline900 | nfs4s3-async-all-merge |
|---|---:|---:|
| small-j1-create | 1.960 | 2.264 |
| small-j1-list | 0.322 | 0.384 |
| small-j1-remove | 2.224 | 0.822 |
| number of small files | 1000 | 1000 |

## Start of the server, in seconds

| Target | When | Seconds |
|---|---|---:|
| nfs4s3-async-all-inline900 | new | 0.662 |
| nfs4s3-async-all-inline900 | after the writes | 1.633 |
| nfs4s3-async-all-merge | new | 1.156 |
| nfs4s3-async-all-merge | after the writes | 33.174 |

## Memory of the server (RSS), in MiB

The most it had during the job, of all repetitions; the last row is the whole run of the target.

| Job | nfs4s3-async-all-inline900 | nfs4s3-async-all-merge |
|---|---:|---:|
| rand-read-4k-qd1-cold | 2135 | 2836 |
| rand-read-4k-qd1-warm | 2136 | 4210 |
| rand-write-buffered | 1493 | 5251 |
| rand-write-fsync-j1 | 1306 | 1664 |
| rand-write-fsync-j16 | 938 | 3156 |
| seq-read-j1-cold | 1487 | 3208 |
| seq-read-j1-warm | 2137 | 3799 |
| seq-write-j1 | 1335 | 1191 |
| the run | 2137 | 5809 |

## Kills and takeovers, in seconds

| Target | What | Seconds |
|---|---|---|
| nfs4s3-async-all-inline900 | start after a kill | 2.066, 1.636, 1.634 |
| nfs4s3-async-all-inline900 | standby has its copy | 1.510, 1.307, 1.521 |
| nfs4s3-async-all-inline900 | standby takes over | 0.438, 0.545, 0.547 |
| nfs4s3-async-all-merge | start after a kill | 40.088, 29.857, 28.987 |
| nfs4s3-async-all-merge | standby has its copy | 28.065, 28.272, 28.492 |
| nfs4s3-async-all-merge | standby takes over | 0.444, 0.444, 0.546 |

## Checks

- fsck of nfs4s3-async-all-inline900: 0 problems
- fsck of nfs4s3-async-all-merge: 0 problems
- no job failed
- spread of the repetitions (standard deviation over mean of the throughput): median 2.9%, largest 13.4%
