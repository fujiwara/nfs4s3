# A dashboard to watch a run while it goes on. The file server's own metrics
# and those of its machine come over OTLP and are queried with PromQL; the
# client, the bucket and EFS are seen through the metrics AWS keeps itself.
#
# The metrics of the file server are there only while nfs4s3 is the target;
# the machine's are there for every target.

locals {
  dashboard_host = "\"@resource.host.id\"=\"${aws_instance.server.id}\""

  # title, unit of the left axis, queries as [label, PromQL]
  dashboard_promql = [
    ["NFS operations per second", "ops/s", [
      ["", "sum by (op) (rate({\"nfs4s3.nfs.operations\"}[1m])) > 0"],
    ]],
    ["NFS operations, 99th percentile", "s", [
      ["", "histogram_quantile(0.99, sum by (op) (rate({\"nfs4s3.nfs.operation.duration\", op=~\"READ|WRITE|COMMIT|OPEN|CLOSE|CREATE|REMOVE|RENAME|SETATTR|LOOKUP|READDIR\"}[1m])))"],
    ]],
    ["NFS operations that failed, per second", "ops/s", [
      ["", "sum by (op, status) (rate({\"nfs4s3.nfs.operations\", status!=\"0\"}[1m])) > 0"],
    ]],
    ["S3 requests per second", "req/s", [
      ["", "sum by (op, result) (rate({\"nfs4s3.s3.requests\"}[1m]))"],
    ]],
    ["S3 requests, median and 99th percentile", "s", [
      ["p50", "histogram_quantile(0.5, sum by (op) (rate({\"nfs4s3.s3.request.duration\"}[1m])))"],
      ["p99", "histogram_quantile(0.99, sum by (op) (rate({\"nfs4s3.s3.request.duration\"}[1m])))"],
    ]],
    ["S3 uploads and downloads by size, median", "s", [
      ["", "histogram_quantile(0.5, sum by (op, size) (rate({\"nfs4s3.s3.request.duration\", size!=\"\"}[1m])))"],
    ]],
    ["Metadata commits", "s", [
      ["p50", "histogram_quantile(0.5, sum(rate({\"nfs4s3.meta.commit.duration\"}[1m])))"],
      ["p99", "histogram_quantile(0.99, sum(rate({\"nfs4s3.meta.commit.duration\"}[1m])))"],
    ]],
    ["Metadata commits per second, and changes waiting", "", [
      ["commits/s", "sum(rate({\"nfs4s3.meta.commits\"}[1m]))"],
      ["batches/s", "sum(rate({\"nfs4s3.meta.batches\"}[1m]))"],
      ["pending", "{\"nfs4s3.meta.commit.pending\"}"],
    ]],
    ["Write buffer and segments waiting for S3", "", [
      ["buffer bytes", "{\"nfs4s3.write_buffer.size\"}"],
      ["buffer limit", "{\"nfs4s3.write_buffer.limit\"}"],
      ["segments waiting", "{\"nfs4s3.segments.waiting\"}"],
      ["writes refused/s", "sum(rate({\"nfs4s3.write.refused\"}[1m]))"],
    ]],
    ["Cache: blocks read per second, by source", "blocks/s", [
      ["", "sum by (source) (rate({\"nfs4s3.cache.blocks\"}[1m]))"],
    ]],
    ["Server machine: CPU in use, by state", "cores", [
      ["", "sum by (state) (rate({\"system.cpu.time\", state!=\"idle\", ${local.dashboard_host}}[1m]))"],
    ]],
    ["Server machine: network", "bytes/s", [
      ["", "sum by (direction) (rate({\"system.network.io\", device!=\"lo\", ${local.dashboard_host}}[1m]))"],
    ]],
    ["Server machine: disk", "bytes/s", [
      ["", "sum by (device, direction) (rate({\"system.disk.io\", device=~\"nvme[0-9]+n1\", ${local.dashboard_host}}[1m]))"],
    ]],
    ["Server machine: memory", "bytes", [
      ["", "sum by (state) ({\"system.memory.usage\", state=~\"used|cached|buffered\", ${local.dashboard_host}})"],
      ["nfs4s3 resident", "process_resident_memory_bytes"],
    ]],
  ]

  # title, statistic, period, metrics
  dashboard_classic = concat(
    [
      ["Instances: CPU (every 5 minutes)", "Average", 300, [
        ["AWS/EC2", "CPUUtilization", "InstanceId", aws_instance.server.id, { label = "server" }],
        ["AWS/EC2", "CPUUtilization", "InstanceId", aws_instance.client.id, { label = "client" }],
      ]],
      ["Instances: network bytes (every 5 minutes)", "Sum", 300, [
        ["AWS/EC2", "NetworkIn", "InstanceId", aws_instance.server.id, { label = "server in" }],
        ["AWS/EC2", "NetworkOut", "InstanceId", aws_instance.server.id, { label = "server out" }],
        ["AWS/EC2", "NetworkIn", "InstanceId", aws_instance.client.id, { label = "client in" }],
        ["AWS/EC2", "NetworkOut", "InstanceId", aws_instance.client.id, { label = "client out" }],
      ]],
      ["S3: requests per minute, by prefix", "Sum", 60, [
        for p in var.prefixes :
        ["AWS/S3", "AllRequests", "BucketName", aws_s3_bucket.this.id, "FilterId", p, { label = p }]
      ]],
      ["S3: PUT and GET per minute, by prefix", "Sum", 60, concat(
        [for p in var.prefixes : ["AWS/S3", "PutRequests", "BucketName", aws_s3_bucket.this.id, "FilterId", p, { label = "${p} PUT" }]],
        [for p in var.prefixes : ["AWS/S3", "GetRequests", "BucketName", aws_s3_bucket.this.id, "FilterId", p, { label = "${p} GET" }]],
      )],
      ["S3: bytes per minute, by prefix", "Sum", 60, concat(
        [for p in var.prefixes : ["AWS/S3", "BytesUploaded", "BucketName", aws_s3_bucket.this.id, "FilterId", p, { label = "${p} up" }]],
        [for p in var.prefixes : ["AWS/S3", "BytesDownloaded", "BucketName", aws_s3_bucket.this.id, "FilterId", p, { label = "${p} down" }]],
      )],
      ["S3: errors per minute, by prefix", "Sum", 60, concat(
        [for p in var.prefixes : ["AWS/S3", "4xxErrors", "BucketName", aws_s3_bucket.this.id, "FilterId", p, { label = "${p} 4xx" }]],
        [for p in var.prefixes : ["AWS/S3", "5xxErrors", "BucketName", aws_s3_bucket.this.id, "FilterId", p, { label = "${p} 5xx" }]],
      )],
    ],
    var.enable_efs ? [
      ["EFS: bytes per minute", "Sum", 60, [
        ["AWS/EFS", "DataWriteIOBytes", "FileSystemId", aws_efs_file_system.this[0].id, { label = "write" }],
        ["AWS/EFS", "DataReadIOBytes", "FileSystemId", aws_efs_file_system.this[0].id, { label = "read" }],
        ["AWS/EFS", "MetadataIOBytes", "FileSystemId", aws_efs_file_system.this[0].id, { label = "metadata" }],
      ]],
    ] : [],
  )

  dashboard_widgets = concat(
    [for i, w in local.dashboard_promql : {
      type   = "chart"
      x      = (i % 3) * 8
      y      = floor(i / 3) * 6
      width  = 8
      height = 6
      properties = {
        view   = "line"
        title  = w[0]
        region = var.region
        data = {
          queries = [for j, q in w[2] : merge({
            id       = "q${j}"
            type     = "cloudwatch-metrics"
            language = "PromQL"
            query    = q[1]
          }, q[0] == "" ? {} : { label = q[0] })]
        }
      }
    }],
    [for i, w in local.dashboard_classic : {
      type   = "metric"
      x      = (i % 3) * 8
      y      = 100 + floor(i / 3) * 6
      width  = 8
      height = 6
      properties = {
        view    = "timeSeries"
        stacked = false
        title   = w[0]
        region  = var.region
        stat    = w[1]
        period  = w[2]
        metrics = w[3]
      }
    }],
  )
}

resource "aws_cloudwatch_dashboard" "this" {
  dashboard_name = var.name
  dashboard_body = jsonencode({
    start          = "-PT1H"
    periodOverride = "inherit"
    widgets        = local.dashboard_widgets
  })
}
