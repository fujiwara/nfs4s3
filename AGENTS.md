# AGENTS.md

## Constraints

- S3 is the only durable store, and the server must run on S3-compatible storage. Do not depend on features only AWS has (S3 Express One Zone, directory buckets).
- By default a change that was acknowledged is in S3. Anything that weakens this must be an option that is off by default (see `--async`).
- The S3 server for tests is versitygw. Do not use MinIO.
- The SlateDB metadata store is not built or tested by default. Leave it alone unless asked.

## Recording decisions

- A change that makes a design decision adds an ADR to `docs/ADR/` in the same commit: the next number, the format of the existing ones, with what was measured and what was not verified.
- Limits and things left undone go into `docs/known-issues.md`.
- A change to how commits reach S3, to takeover or fencing, or to the garbage collection is modelled in `tla/` first; `make test-tla` must pass.
- `docs/design.md` is the original design, in Japanese. Everything else in the repository is in English.

## Checking a change

- `make test` before every commit. It needs docker for the S3 server; without docker those tests are skipped, not passed.
- A test for a guarantee must fail when the code that gives the guarantee is removed. Check that once.
- The tests with a client (`make test-linux-client`, `test-pjdfstest`, `test-pynfs`, `test-soak`) need KVM and take long. Run the ones a change touches; all of them run weekly in the `long test` workflow.
- To see the latency of a real S3 locally, put the proxy in front: `S3FAULT_ARGS="-delay-reply 50ms"`.

## Do not

- Do not run `terraform apply` in `bench/terraform/`, or anything else that creates AWS resources, without being asked.
- Do not run tests against a real AWS account unless asked. `S3_BUCKET` does that.
