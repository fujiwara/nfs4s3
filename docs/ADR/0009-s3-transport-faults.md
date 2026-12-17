# ADR 0009: Faults below the AWS SDK, and conditional writes that are not sent twice

Date: 2026-12-17

## Context

The failure tests so far inject at the `objstore.Store` interface, above the AWS SDK. What the SDK does with a failure (its retries, its multipart uploads, its timeouts) was only ever run against a server that works. Libraries that inject faults into an `http.RoundTripper` exist, but those found were either a few months old without users, part of a larger test framework, or made for the server side; and none was seen to offer the fault that matters most here, a request that is carried out while its reply is lost. The transport is small enough to write.

## Decisions

### 1. `s3fault`, a transport that fails the requests of the S3 client

`internal/testutil/s3fault` is an `http.RoundTripper` that wraps the transport of the SDK's HTTP client (`S3Config.WrapTransport`). A hook sees every HTTP request, so every attempt of the SDK, as an S3 operation with its bucket, its key and whether it is conditional, and chooses a fault:

- pass,
- fail before sending,
- send and lose the reply,
- answer with a status and an S3 error code without sending (`503 SlowDown` and `500 InternalError` are predefined),
- send and cut the body of the response after some bytes,
- any of these after a delay.

Requests that pass go to the real server of the test (versitygw). The transport counts the requests per operation.

The package is written to be moved out of this repository, because other programs that reach S3 through the SDK need the same tests. It therefore imports the standard library only: it tells operations apart by method, query and headers, not through the SDK, so it does not tie its users to a version of the SDK. It reads path-style and virtual-hosted requests (the host names of AWS are recognized; another endpoint is named with `WithEndpointHost`), and names the operations beyond those this server uses: copies, batch deletes, listings of versions and uploads, and the sub-resources of buckets and objects. Its tests send the calls of a real SDK client through it, in each style of addressing, and check what they are taken for.

### 2. A conditional write is not sent again when its outcome is unknown

The tests showed what was suspected: when the reply to a `PutObject` with `If-None-Match` is lost, the SDK sends the request again, the server answers 412 because the object exists, and `Put` returns `ErrPreconditionFailed`. The caller is told that somebody else wrote the object, when it was its own write. For the metadata store that reads as "fenced".

`NewS3` now puts a transport of its own around the HTTP client. For a write that carries `If-None-Match` or `If-Match`, it wraps a failure of the connection in an error that the SDK's retryer does not retry. The caller gets the connection error and decides:

- The metadata store uploads the file again and, on 412, compares the content with its own (ADR 0002). `TestCommitWithLostReply` runs this through the SDK against a real server.
- A flush fails as unavailable, and the next attempt writes a new segment under a new ID. The first one is garbage.
- The head object of the metadata store is only written while opening, which fails; see the known issues.

Responses of the server, such as 503, are retried as before: they say that the write was not carried out. Writes without a condition are retried as before: repeating them is harmless. Parts of a multipart upload carry no condition and are retried; the completion carries it and is not.

The cost is that a conditional write whose connection could not even be made is not retried by the SDK either, because the transport cannot tell the two apart in general. The callers above retry anyway.

### 3. A timeout for the start of a response

The SDK's default HTTP client has no limit on how long a server may take to answer. A connection that died silently would hold a commit forever, without an error for the retry loop to act on. `NewS3` sets the transport's response header timeout (`S3Config.ResponseTimeout`, 30 seconds). The SDK treats a timeout like other connection failures and tries again. The time a server takes within a response body is not limited by this.

## What the tests pin down

Against versitygw, with the SDK's defaults (three attempts):

- A plain write is retried after a connection failure and after a lost reply.
- A conditional write with a lost reply makes one attempt, returns the connection error, and has stored the object; the caller's own second write gets `ErrPreconditionFailed`.
- Two 503 answers in a row are absorbed, three are an error, for writes and reads alike.
- A failing part of a multipart upload is sent again. A part that keeps failing fails the upload, and the upload is aborted.
- A download whose body breaks off is an error for the reader, for whole objects and for ranges.
- A server that never answers costs three attempts of the timeout each, not forever.

## Consequences

- `ErrPreconditionFailed` from `S3.Put` now means that a request of the caller was answered with 412, never that a hidden retry was.
- Tests of code above the store can inject at either level: `objstore.Inject` for speed and for exact control, `s3fault` when the behaviour of the SDK is part of the question.
