# ADR 0009: Faults below the AWS SDK, and conditional writes that are not sent twice

Date: 2026-12-17

## Context

The failure tests so far inject at the `objstore.Store` interface, above the AWS SDK. What the SDK does with a failure (its retries, its multipart uploads, its timeouts) was only ever run against a server that works. Libraries that inject faults into an `http.RoundTripper` exist, but those found were either a few months old without users, part of a larger test framework, or made for the server side; and none was seen to offer the fault that matters most here, a request that is carried out while its reply is lost. The transport is small enough to write.

## Decisions

### 1. `s3fault`, a transport that fails the requests of the S3 client

`s3fault` is an `http.RoundTripper` that wraps the transport of the SDK's HTTP client (`S3Config.WrapTransport`). A hook sees every HTTP request, so every attempt of the SDK, as an S3 operation with its bucket, its key and whether it is conditional, and chooses a fault:

- pass,
- fail before sending,
- send and lose the reply,
- answer with a status and an S3 error code without sending (`503 SlowDown` and `500 InternalError` are predefined),
- send and cut the body of the response after some bytes,
- any of these after a delay.

Requests that pass go to the real server of the test (versitygw). The transport counts the requests per operation.

The package started in this repository as `internal/testutil/s3fault` and now lives in [github.com/fujiwara/s3fault](https://github.com/fujiwara/s3fault), because other programs that reach S3 through the SDK need the same tests. It imports the standard library only: it tells operations apart by method, query and headers, not through the SDK, so it does not tie its users to a version of the SDK.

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

Added with s3fault v0.0.2, which can hang requests, hold replies back, cut uploads, answer 200 with an error, and tell the attempts of one call apart:

- The three requests of a throttled write are attempts 1, 2 and 3 of one call of the SDK.
- A request that hangs ends when its caller's context does, for every operation the store uses, and is not tried again for a caller that left.
- A conditional write whose reply comes after the caller's deadline has stored the object, was sent once, and returns the deadline: the same uncertainty as a lost reply, and the same answer to the caller's second write.
- An upload that breaks off in the middle stores nothing. A plain write is sent again; a conditional write is not, and the caller's own retry gets through.
- A part of a multipart upload that breaks off is sent again whole.
- A completion of a multipart upload that S3 answers with 200 and an error in the body is an error, not a success. It is tried again, also for a conditional write: unlike a lost reply, the answer says that nothing happened.

### The commands through a proxy

`s3fault` can also stand in front of the S3 server as a reverse proxy (`Transport.Handler`). `TestCommandsOnFailingS3` gives the address of such a proxy to the commands as their endpoint, so they run with their own client, unchanged, as a built binary would:

- `init` without S3 fails and leaves nothing; with the reply to its conditional write lost, it fails with the uncertainty, and doing it again creates the file system, which `fsck` finds whole.
- `fsck` fails when a download of the metadata breaks off, instead of checking half of it.
- A server that loses S3 keeps answering its admin endpoint, reports the garbage collection it could not do, and shuts down when asked.
- `gc` fails when it cannot delete, and the next `gc` does the work.

## Consequences

- `ErrPreconditionFailed` from `S3.Put` now means that a request of the caller was answered with 412, never that a hidden retry was.
- Tests of code above the store can inject at either level: `objstore.Inject` for speed and for exact control, `s3fault` when the behaviour of the SDK is part of the question.
