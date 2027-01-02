# ADR 0072: A connection to S3 is given up before the server closes it

Date: 2027-01-02

## Context

In a long run on EC2 (a server on a t9g.small in Tokyo, a workload of git repositories, logs and an SQLite database) the log had this warning six times in two days, and nothing else at that level:

```
failed to persist a commit, retrying ... PutObject, https response error StatusCode: 0 ... request send failed ...
conditional write may or may not have been applied: EOF   wait=100ms
```

Each is an upload of metadata whose connection was closed after the request was written and before anything of a response came. The store tried again after 100 ms and went on; nothing was lost.

Measured, from the instance and from outside AWS: **S3 in Tokyo closes a connection 6.0 seconds after its last request** (twelve connections, 6.00 to 6.02 s), after a response of success or of an error, after one request or four. The client kept an idle connection for 90 seconds, the default of the SDK.

A connection that the server closed while it was idle is no problem: the HTTP client sees that and drops it. The problem is a request that is written at the moment the server closes. The HTTP client of Go sends such a request again by itself when it is a GET, and not when it is a PUT. The SDK would, but a conditional write is not tried again there, because the first attempt may have been carried out ([ADR 0009](0009-s3-transport-faults.md)). So the caller gets the error, and the commit loop warns.

## Decision

**The client gives up a connection that no request has used for five seconds** (`--s3-idle-timeout`, `5s`), a second before AWS S3 would close it.

- It costs nothing that was not paid before: a connection that was idle for more than six seconds was closed by S3 anyway. Only a request between five and six seconds after the one before makes a connection where it found one.
- It is an option because the time belongs to the server. A store that keeps idle connections longer loses nothing but a handshake for requests that are far apart; for one that closes sooner than five seconds the option is lowered.
- The retry of the commit loop stays as it is, and its warning: a connection can be closed for other reasons, and that a write had to be sent again is worth knowing.

## Checked

- `TestIdleConnectionIsClosed`: with an idle timeout of 20 ms, the server sees the connection of a request closed, and a second request makes a second connection. Without the setting the connection is kept and the test fails.
- `TestDefaultIdleTimeout`: a client that is told nothing keeps an idle connection for five seconds, less than the six of AWS S3. Without the setting it is 90 seconds.

## Not verified

- That the warnings are gone with it: that needs a run of days, or writes to a real bucket about six seconds apart many times over.
- That the six warnings were requests six seconds after the one before on their connection. They all came at 26 or 56 seconds past the minute, which fits something regular; the requests before them are not in the log.
- The time of other regions of AWS, and of other stores.
