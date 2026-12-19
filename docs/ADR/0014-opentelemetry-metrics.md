# ADR 0014: Metrics with OpenTelemetry

Date: 2026-12-17

## Context

ADR 0012 served the metrics on `/metrics` for Prometheus to scrape. The metrics are to go through OpenTelemetry instead.

## Decisions

### 1. Instruments of the OpenTelemetry API, exported with OTLP

The root package creates its instruments with the OpenTelemetry metrics API and exports them with OTLP over HTTP. What ADR 0012 decided about the internal packages stands: they report through callbacks and `Stats()` and know neither library. The values that are read from the parts of the server are observable instruments behind one callback, which takes one snapshot of each part per collection.

`/metrics` is gone. Who wants to scrape puts a collector in between.

### 2. The environment configures and enables it

The exporter is configured by the variables that OpenTelemetry defines (`OTEL_EXPORTER_OTLP_ENDPOINT`, `..._HEADERS`, `OTEL_METRIC_EXPORT_INTERVAL`, `OTEL_RESOURCE_ATTRIBUTES`, ...), which the SDK reads by itself. There are no flags that repeat them: whoever runs a collector has these variables already, and they are the same for every program.

Metrics are measured and sent when an OTLP endpoint is set, and not otherwise; `OTEL_SDK_DISABLED=true` and `OTEL_METRICS_EXPORTER=none` turn them off. This replaces "when `--admin-listen` is given": the admin endpoint now only has the health check and the GC trigger, and each can be had without the other.

### 3. HTTP only

OTLP over gRPC would link gRPC into the server for the sake of one request a minute. Every collector accepts `http/protobuf`. A protocol or exporter that is asked for and not supported is an error at start, not a silent fallback.

### 4. Names follow OpenTelemetry

`nfs4s3.nfs.operations`, `nfs4s3.s3.request.duration`, and so on: dots, no `_total` and no unit in the name, units as metadata (`s`, `By`, `{request}`). A Prometheus that receives them through a collector sees about the names of ADR 0012. Durations keep the buckets of ADR 0012, a millisecond to eight seconds, because the default buckets of the SDK are meant for milliseconds.

The attributes stay short (`op`, `status`, `result`, `source`, `ratio`). The resource names the instance: `service.name` (`nfs4s3`), `nfs4s3.bucket`, `nfs4s3.fs_id`, `host.name`; the environment wins over these.

### 5. Litestream and the runtime are bridged

Litestream registers its metrics with the default registry of the Prometheus client, as does the Go runtime collector. The Prometheus bridge of OpenTelemetry adds that registry to every export, so those metrics arrive too, under their Prometheus names.

### 6. The last values are sent at shutdown

A server that stops exports once more, with a limit of five seconds, so that the last interval is not lost. Failures to export are logged as warnings and never stop the server.

### 7. The attempts of the S3 client are counted too

`nfs4s3.s3.requests` counts the calls of the server, above the SDK, which tries a call up to three times. A bucket that throttles was invisible as long as a later attempt worked, and so was most of what the fault injection of ADR 0015 did.

`nfs4s3.s3.attempts{operation,status,retry}` and `nfs4s3.s3.attempt.duration{operation}` count the HTTP requests, in a transport of the HTTP client of the SDK (`objstore.S3Config.OnAttempt`). The operation is the name of the S3 API as the SDK has it in the context of the request, the number of the attempt comes from the `Amz-Sdk-Request` header. Both metrics stay beside those of the calls: the calls are what the server waits for, the attempts are what S3 sees and bills.

The SDK keeps its retries: they are cheaper than a retry further up, where a failed upload sends the client its whole WRITE again, and the work in the background (flushes, garbage collection, the metadata, a restore at the start) has no client to try again for it. A conditional write whose outcome is unknown is the exception (ADR 0009).

### 8. The duration of a request is kept by size

`nfs4s3.s3.request.duration` has, beside `op`, the attribute `size` for uploads and downloads: the bound the object or the range is under, one of `64KiB`, `1MiB`, `16MiB` and `more`. A `put` of a few kilobytes of metadata and one of a segment take different times, and in one histogram neither could be read; the latency of S3 that a local test imitates is set from these (`S3FAULT_ARGS`).

The size is that of the body as its reader tells it. The body is not wrapped to count the bytes, since the uploader of the SDK looks at what the body can do. A body that does not tell has no `size`; all that the server uploads tell it. For downloads the duration is still the time until the response began, so it says little about how long the bytes took.

## Consequences

- Without a collector there is nothing to look at: no endpoint shows the current values.
- Histograms that recorded nothing are absent, where Prometheus showed zeros.
- More dependencies: the OpenTelemetry SDK, the OTLP exporter and the bridge. The Prometheus client stays, through Litestream.
- Only metrics are sent. Traces of a COMPOUND down to its requests to S3 would be the natural next step.
