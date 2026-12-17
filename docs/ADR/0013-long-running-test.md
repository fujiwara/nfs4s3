# ADR 0013: The long-running test

Date: 2026-12-17

## Context

M6 is complete when, after a long run, fsck reports nothing. The tests so far are short and aimed: each provokes one situation. A long run is for what nobody aimed at: the same operations in orders and at moments that no test wrote down, for long enough that the garbage collection, restarts and failures meet each other.

## Decisions

### 1. Two tests, with and without a client

**`TestSoak` (`internal/vfs`)** runs on the in-memory stores, so it does hundreds of thousands of operations a minute. In rounds, six workers create, write, commit, truncate, rename (also onto existing names), link, remove and read files, each in a directory of its own, and compare every read with what they wrote. Meanwhile about one request in thirty to the object store fails, half of the failed uploads arrive all the same, and the garbage collection runs back to back with no grace time. A round ends with everything persisted, four GC runs at rest, the consistency check with the data of every segment verified, and a restart without a clean shutdown; the directories and files are compared with the model before and after the restart. The cache with its disk tier and the read-ahead are on.

It runs for four seconds in the normal test run and for `NFS4S3_SOAK` when that is set.

**`scripts/linux-client-soak.sh`** runs the real server against the S3 server in a container, with a Linux client in a virtual machine. Four workers do the same kinds of operations through the mount, with files of up to a few megabytes, for `SOAK_SECONDS`. Every `RESTART_SECONDS` the server is killed with SIGKILL and started again. The server collects garbage every 15 seconds with a grace time of 20 seconds, so that deletions and repacking happen while clients read. At the end the client compares everything, mounts anew and compares again.

`make test-soak` runs both.

### 2. Every client test ends with fsck

`scripts/linux-client-test.sh` now ends, for whatever the guest did, with: stop the server, `fsck --verify-data`, `gc`, `fsck --verify-data` again. A problem fails the test. This also holds for the default client test and for pjdfstest.

The first check sees the file system as a server leaves it, with whatever garbage it had no time for. The second sees it after an offline collection, when nothing may be left: no unreferenced segment, no stray object, no byte unaccounted for.

### 3. What the model may assume

A model can only say what a file must contain if it knows which operations happened. Two things would blur that, and the tests avoid them rather than guess:

- An operation that is cut short may or may not have happened. `TestSoak` therefore lets every operation finish at the end of a round and restarts the file system at rest. Restarts in the middle of operations are the subject of `TestExplore` and `TestCrashDurability`.
- A write that fails because the object store fails is still in the buffer, and is expected to be there.

The client test has no such limit: the kernel client resends what a killed server lost, so to the workload a kill is only a pause.

## Results

The runs made for this ADR, on the S3 server in a container:

| Test | Length | Work | Result |
| --- | --- | --- | --- |
| `TestSoak`, with the race detector | 5 minutes, 15 rounds | 840,897 operations; 14,287 failures injected; 3,302 GC runs deleted 132,170 segments and 2,187 stray objects and repacked 85,471 | no problem in any round |
| Linux client | 10 minutes, the server killed 3 times | 4,288 creates, 21,102 overwrites, 5,133 truncates, 4,402 renames, 3,193 links, 5,648 removes; 7.1 GB written, 15.2 GB read and compared; 39 GC runs deleted 26,071 segments and repacked 559 | all data as written; fsck with data verification reports 0 problems before and after the final collection, which leaves 0 dead segments and 0 stray objects |

A first run with the Linux client was consistent as well, but found two things, which are fixed in the same commit:

### An exclusive create failed after a restart

One `open(O_CREAT|O_EXCL)` of 2,080 failed with `EEXIST`: the server created the file and was killed before it answered, and the client repeated the request to the next instance. The verifier that tells such a repetition from a second attempt was kept in memory only (ADR 0004).

The verifier now is part of the inode, written in the commit that creates the file (`vfs.CreateExclusive`). A request with the same verifier for the same name finds its file, on any session and after any restart; the table in memory is gone. The verifier stays with the file for good: it costs 8 bytes for files created this way, and there is no moment after which a repetition is known to be impossible. The field is optional at the end of the record, so existing inodes are read as before.

A repeated exclusive create also sets the attributes of the request again, because the first try may not have got that far.

### The garbage collection could not keep up

The workload overwrites much more than it keeps: about 200 MB of segments died per minute. The collection deleted one segment at a time, each with a request to the object store and a commit, about 20 per second, and fell behind: 1.5 GB were stored for 22 MB of data.

Deletions now run 16 at a time. Their commits share uploads of the metadata, as those of clients do, and the same workload is collected as fast as it produces garbage (2,672 segments in the run that follows a restart, where it took 65 seconds for 1,413 before).

## Consequences

- The tests that read while the GC runs use no grace time, so that deletions happen at all within seconds. Without it a read can find its segment repacked and deleted more often in a row than the two times it starts over by itself, which showed once the deletions became fast. The readers of those tests therefore try again when a segment is gone; a segment that is missing for good still fails them, and the check. With a grace time, which a server always has, the retries of the read are a reserve and not the mechanism.

- The long-running tests are not part of `go test ./...` beyond a few seconds, and not in CI.
- The client test needs KVM. How long "long" has to be is not settled: the runs above are minutes, not days, and not on a real S3.
- A restart forgets which segments were seen dead, so their grace time starts again (ADR 0011). With restarts every few minutes that shows as garbage that waits; it does not accumulate.
