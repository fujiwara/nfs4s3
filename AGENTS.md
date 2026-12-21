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
- A change also corrects what the other documents say about what it changes, in the same commit: `README.md`, `docs/known-issues.md`, `docs/sizing.md`, `tla/README.md`, `bench/README.md`. Look for the flag, the number or the behaviour in them. An entry of the known issues that the change resolves is removed; a measurement that it makes out of date is replaced, or marked as from before the change.
- ADRs and `docs/bench-results.md` are records of their day and are not rewritten. A later ADR says what it replaces.
- `docs/comparison.md` is for someone who chooses a file system: it names the commit it was measured at, and is brought up to date, with its charts (`bench/charts.py`), when `nfs4s3` is measured again.
- Logic that loses or corrupts data, or grants two clients the same thing, when its steps happen in the wrong order is modelled in `tla/` before it is written or changed; `make test-tla` must pass. That is: whatever depends on an order between concurrent actors or across a crash. How commits reach S3, takeover and fencing, the garbage collection, the records of clients across a restart, and what the server reports about its own health are modelled.
  - The model states what must hold as properties, and keeps the way that is wrong as a `<Module>.<name>.fails.cfg`.
  - A sequence that a model finds becomes a Go test of that sequence.
  - When such a mistake is found some other way, the model is extended until it finds it too.
- Everything in the repository is in English.

## Checking a change

- `make test` before every commit. It needs docker for the S3 server; without docker those tests are skipped, not passed.
- A test for a guarantee must fail when the code that gives the guarantee is removed. Check that once.
- The tests with a client (`make test-linux-client`, `test-freebsd-client`, `test-macos-client`, `test-pjdfstest`, `test-cthon`, `test-nfstest`, `test-xfstests`, `test-pynfs`, `test-soak`) need KVM, or a Mac for `test-macos-client`, and take long. Run the ones a change touches; all of them run weekly in the `long test` workflow.
- To see the latency of a real S3 locally, put the proxy in front: `S3FAULT_ARGS="-delay-reply 50ms"`.

## Do not

- Do not run `terraform apply` in `bench/terraform/`, or anything else that creates AWS resources, without being asked.
- Do not run tests against a real AWS account unless asked. `S3_BUCKET` does that.
