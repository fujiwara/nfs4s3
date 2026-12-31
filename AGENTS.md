# AGENTS.md

## Constraints

- S3 is the only durable store, and the server must run on S3-compatible storage. Do not depend on features only AWS has (S3 Express One Zone, directory buckets).
- By default a change that was acknowledged is in S3. Anything that weakens this must be an option that is off by default (see `--async`).
- The S3 server for tests is versitygw. Do not use MinIO.

## Recording decisions

- `docs/design.md` is the design as it is now. An ADR says why something was decided and what was measured; the design says what the system is.
- A change that makes a design decision adds an ADR to `docs/ADR/` in the same commit: the next number, the format of the existing ones, with what was measured and what was not verified.
- The same commit changes `docs/design.md` to what the ADR decided, so that the design and the implementation do not drift apart. A change that makes the design say something untrue is not done until the design is corrected.
- The design has no details of the implementation: no names of functions, types or files, and no steps of the code. Those are read in the code. It has what the system promises, its parts, what is stored where, the orders that keep it safe, and its limits.
- Limits and things left undone go into `docs/known-issues.md`.
- A change also corrects what the other documents say about what it changes, in the same commit: `README.md`, `docs/known-issues.md`, `docs/sizing.md`, `models/README.md`, `bench/README.md`. Look for the flag, the number or the behaviour in them. An entry of the known issues that the change resolves is removed; a measurement that it makes out of date is replaced, or marked as from before the change.
- ADRs and `docs/bench-results.md` are records of their day and are not rewritten. A later ADR says what it replaces.
- `docs/comparison.md` is for someone who chooses a file system: it names the commit it was measured at, and is brought up to date, with its charts (`bench/charts.py`), when `nfs4s3` is measured again.
- Logic that loses or corrupts data, or grants two clients the same thing, when its steps happen in the wrong order is modelled in `models/` before it is written or changed; `make test-models` must pass. That is: whatever depends on an order between concurrent actors or across a crash. How commits reach S3, takeover and fencing, the garbage collection, the records of clients across a restart, and what the server reports about its own health are modelled.
  - The model states what must hold as properties, and keeps the way that is wrong as a configuration `<module>_<name>_fails`, or as a mutant where one line is the difference. Every property has one of them that breaks it.
  - A sequence that a model finds becomes a Go test of that sequence.
  - When such a mistake is found some other way, the model is extended until it finds it too.
- Everything in the repository is in English.

## Checking a change

- `make test` before every commit. It needs docker for the S3 server; without docker those tests are skipped, not passed.
- A test for a guarantee must fail when the code that gives the guarantee is removed. Check that once.
- The tests with a client (`make test-linux-client`, `test-linux-export`, `test-linux-mount-helper`, `test-linux-snapshot`, `test-freebsd-client`, `test-macos-client`, `test-pjdfstest`, `test-fuse-pjdfstest`, `test-fuse-samba`, `test-fuse-soak`, `test-cthon`, `test-nfstest`, `test-xfstests`, `test-fuse-xfstests`, `test-pynfs`, `test-soak`) need KVM, or a Mac for `test-macos-client`, and take long. Run the ones a change touches; all of them run weekly in the `long test` workflow.

## Measuring performance

A run on EC2 costs hours and money each time. It is there to confirm what was found locally and to show what only real machines show, not to find what a local run would have found. Before one is asked for, what can be looked for locally has been looked for:

- A local measurement has the latency of a real S3: the proxy in front, `S3FAULT_ARGS="-delay-reply 50ms"`. Without it a round trip to S3 costs a millisecond, and a request that waits for two commits where one would do looks like one that waits for one.
- It measures the default mode, where changes wait for S3, and `--async all`. One shows the round trips to S3, the other the way to the server; neither shows what the other does.
- It runs the jobs of the benchmark, those in `bench/fio/` and the workloads of `bench/remote/`, and not others that look alike: sixteen threads are not a queue of sixteen asynchronous requests.
- It covers every front end and target that the run on EC2 will have, at a small size: a target that fails or is ten times slower than its neighbour is found here.
- A change of what waits for S3, or of what a client or the kernel caches, makes earlier measurements of that path out of date. They are taken again, in both modes, and not quoted.
- Where a number is not what the design predicts (a rate half of another's, a depth of 16 that does what a depth of 1 does), the requests and the commits are counted before anything else is measured. A count that a test can hold becomes a test.

## Tests that fail now and then

A test that fails on a busy runner and passes when it runs again hides the failures that mean something. A test must give the same result however late its goroutines get the CPU:

- It waits for a condition, and does not sleep and then expect that something has happened. The deadline of a wait is there to end a test that hangs, so it is long; when it passes, the wait says what it found instead of what it waited for.
- It does not compare durations, and does not expect something to be done within a time. What a duration was to show is counted: the requests that are under way together, the round trips.
- It does not read what a goroutine in the background is about to change. The order is fixed first: by holding what the goroutine waits for, or by waiting until it is done.
- A writer, a server or a client that the test replaced and has no more use for is stopped before the test counts what is left. One that goes on does things whenever it likes.
- Work that runs on the clock (compaction, the garbage collection, flushes, checks for fencing) is off unless the test is about it, and then the test starts it itself or waits for it.
- Sleeping to see that something does *not* happen is fine: on a slow machine it sees less, and does not fail.
- A test that mounts through FUSE does not start a program, and does not map a file of the mount, while its own process has a file of that mount open. The process answers the kernel for the mount, and both hold it until the kernel is answered: with a garbage collection at that moment the test hangs, and cannot be killed. Another process holds the files.

`make test-stress` runs the tests of every package with the race detector, several copies at once on two CPUs, which makes such a test fail within minutes. Run it for the package of a test that is new or changed and has goroutines, waits or timeouts in it (`STRESS_PACKAGES=./vfs`, `RUN=TestName`, `COUNT=20`). All packages run weekly in the `long test` workflow. When a test fails there or on a runner, do not only run it again: make it fail with the script, find which of the above it does, and fix that.

## Running tests locally

Test runs have filled the memory and the disk of the machine more than once. Every local run of a test that starts a server, a container or a virtual machine is watched:

- Before it starts, say how long it should take and how much memory and disk it should need, from an earlier run or from what the test writes.
- While it runs, watch the memory of the server and of the machine, the free space of the disk, and the size of the bucket of the test S3 server. Stop the run when one of them is far beyond what was expected, long before the machine runs out, and keep the logs that say which test was running.
- When it has not finished in the expected time, look at it then: which test it is at, whether it makes progress, and what it has used. Do not wait for it to end by itself.
- Run it in its own process group, so that the run with its server, its container and its virtual machine can be stopped as one, and check afterwards that none of them is left.
- One test with a virtual machine at a time.
- A test suite that is new, or that a change makes run tests it skipped before, is run in a small part first.

## Do not

- Do not run `terraform apply` in `bench/terraform/`, or anything else that creates AWS resources, without being asked.
- Do not run tests against a real AWS account unless asked. `S3_BUCKET` does that.
