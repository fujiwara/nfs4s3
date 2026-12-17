# ADR 0012: Metrics, health check and admin endpoint

Date: 2026-12-17

Partly superseded by [ADR 0014](0014-opentelemetry-metrics.md): the metrics are sent with OpenTelemetry instead of being served for Prometheus, and are no longer tied to the admin endpoint. Decisions 2 to 6 stand, with other names for the metrics.

## Context

M6 asks for metrics in the Prometheus format and a health check. The design lists what to watch: NFS operations with their latency and errors, the state held for clients, requests to S3, the data path (buffer, cache, segments, extents per file), and the metrics of the metadata store. Two earlier notes waited for this: a commit that waits for S3 without limit was only visible in the log (ADR 0007), and a running server could not be asked for a GC run (ADR 0011).

## Decisions

### 1. One HTTP endpoint, off by default

`serve --admin-listen <address>` serves `/metrics`, `/healthz` and `POST /gc`. Without the flag nothing listens and nothing is measured. The endpoint has no authentication, so it is not opened unasked, and the address is for the operator to choose.

### 2. The packages do not know Prometheus

The internal packages expose what they know in two plain forms: a callback per event (`nfs4.Config.Observe`, `objstore.Observed`, `sqlitestore.Options.OnCommit`) and a `Stats()` snapshot (`vfs.FS`, `nfs4.Server`, `sqlitestore.Store`, `blockcache.Cache`). The root package turns the callbacks into counters and histograms and reads the snapshots when it is scraped. The tests of the packages check those numbers without an HTTP server.

The client library, `prometheus/client_golang`, was already in the module graph through Litestream. Litestream and the Go runtime register with the default registry, which is served together with ours.

### 3. Requests to S3 are counted where the server makes them

The object store is wrapped at the `objstore.Store` interface, so every request of the data path, the metadata store and the GC is counted, by operation and result. That is the number to watch for cost. It is not the number of HTTP requests: a retry inside the SDK and the parts of a multipart upload do not show. Counting below the SDK is possible with a transport like the one of the fault tests (ADR 0009), and is left out until the difference matters.

### 4. Health means: changes can be persisted

The one state in which the server is up and useless is S3 being out of reach: reads from the cache still work, everything else waits. The metadata store reports when its commit in progress began; `/healthz` answers 503 when that is longer ago than `--health-stall` (30 seconds), and `nfs4s3_meta_commit_pending_seconds` shows the same as a number.

A health check that fails does not make the server do anything. Whether to restart or to wait for S3 is for whoever watches.

A server that has been fenced exits; it has no unhealthy state of its own.

### 5. Metrics about what is stored come from the GC

How many segments there are, how much of them is in use, and how many extents the most fragmented file has are known after a scan of all extents, which the GC makes anyway (ADR 0011). Those gauges show what the last run saw and are as old as that run.

### 6. Configuration stays on flags and environment variables

Every setting of the design's table that the server has is a flag with an environment variable. This commit adds the segment size and the inline threshold. There is no configuration file: one more format and one more precedence rule, for nothing a service manager's environment file does not do. The sizes of READ and WRITE stay fixed at 1 MiB.

## Consequences

- The label `status` of the NFS metrics is the number of the NFS status, not its name.
- Nothing is measured without `--admin-listen`, so the cost of measuring is not paid by those who do not look.
