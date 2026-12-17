# ADR 0015: The long-running test on Amazon S3

Date: 2026-12-17

## Context

Everything so far ran against versitygw on the same machine. The long-running test with the Linux client (ADR 0013) was run against a bucket in Amazon S3 (ap-northeast-1), from a machine outside AWS, for ten minutes. Longer runs on a real S3 are not planned.

## Decisions

### 1. The client tests take an existing bucket

With `S3_BUCKET` set, `scripts/lib-test-server.sh` starts no S3 server and uses that bucket with the credentials and region of the environment. Every run creates a file system of its own (`S3_FS_ID`, by default named after the time) and leaves it: the scripts delete nothing in a bucket they did not create. The bucket of the run had a lifecycle rule that expires objects and incomplete multipart uploads after a day.

### 2. The workload accepts a repeated rename, link or remove after a restart

Two runs failed: a `rename` returned `ENOENT` right after the server was killed (three times in all). The file system was consistent each time.

The server commits a rename and is killed before it answers; the client sends the request again to the next instance, which has forgotten the sessions and their replies, and finds no source. Against versitygw a commit takes a few milliseconds and the test did not hit that window in its ten minutes; on S3 a commit takes 75 ms, and four workers that mostly wait for commits hit it in about one of three kills.

The workload now accepts the error of a second execution (`ENOENT` for rename and remove, `EEXIST` for link) if the server was restarted during the call and the directory is as the operation leaves it. Anything else still fails. The third run passed that way, with one remove repeated.

Whether those renames had been done was not looked at: the workers stopped at the error. The counters of the server showed exactly as many `RENAME` with `NFS4ERR_NOENT` as workers failed.

The server is unchanged. A real application sees that error too, as it does with other NFS servers that keep their reply cache in memory. The remedy would be a persistent session: the reply of an operation stored in the commit of that operation. It is listed in the known issues.

## The run that passed

Ten minutes, four workers, the server killed three times, `--flush-interval 2s --segment-size 4MiB --gc-interval 15s --gc-grace 20s`.

| | |
|---|---|
| Work | 1,087 creates, 5,709 overwrites, 1,387 truncates, 1,203 renames, 864 links, 1,446 removes; 1.9 GB written, 4.0 GB read and compared |
| Result | all data as written, also after mounting again; fsck with data verification reports 0 problems before and after the final collection |
| Garbage collection | 40 runs deleted 7,172 segments |
| Metadata | 7,654 commits, 75 ms on average |
| Requests to S3 | 15,745 PUT (49 ms), 14,231 DELETE (36 ms), 7,717 HEAD (20 ms), 6,259 ranged GET (33 ms), 466 GET (137 ms), 245 LIST (400 ms); none failed |
| NFS operations | WRITE 121 ms, COMMIT 222 ms, RENAME 143 ms, READ 25 ms on average |
| Cost | about $0.08 for requests (16,000 PUT and LIST, 14,400 GET and HEAD); up to 6 GB of downloads, free within the monthly allowance, else about $0.70 |

The same test did 7.1 GB of writes in ten minutes against versitygw. The workers do one operation at a time and every change waits for a commit, so the test measures the latency of S3 and not what the server can carry; it is no benchmark.

## Consequences

- The conditional writes, multipart uploads, listing and deletion that the server relies on work on Amazon S3 as on versitygw, as far as ten minutes show. No request failed, so the retries were not exercised there.
- A WRITE takes 121 ms on average, which is long for an operation that fills a buffer. Not looked into yet.
- There is still no benchmark and no tuning of the defaults.
