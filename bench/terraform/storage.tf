resource "random_id" "bucket" {
  byte_length = 4
}

# Holds what the file systems store, and under tools/ and results/ what goes
# to the instances and comes back from them.
resource "aws_s3_bucket" "this" {
  bucket        = "${var.name}-${random_id.bucket.hex}"
  force_destroy = true
}

resource "aws_s3_bucket_public_access_block" "this" {
  bucket = aws_s3_bucket.this.id

  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

# What a run that broke off leaves behind does not stay.
resource "aws_s3_bucket_lifecycle_configuration" "this" {
  bucket = aws_s3_bucket.this.id

  rule {
    id     = "expire"
    status = "Enabled"

    filter {}

    expiration {
      days = 1
    }

    abort_incomplete_multipart_upload {
      days_after_initiation = 1
    }
  }
}

# Requests counted by S3 itself, per target, so that the targets are counted
# the same way.
resource "aws_s3_bucket_metric" "prefix" {
  for_each = toset(var.prefixes)

  bucket = aws_s3_bucket.this.id
  name   = each.value

  filter {
    prefix = "${each.value}/"
  }
}

# Regional and not One Zone, as the bucket keeps its data in several zones
# too. Elastic throughput is what a new file system gets by default.
resource "aws_efs_file_system" "this" {
  count = var.enable_efs ? 1 : 0

  performance_mode = "generalPurpose"
  throughput_mode  = "elastic"
  encrypted        = true

  tags = { Name = var.name }
}

resource "aws_efs_mount_target" "this" {
  count = var.enable_efs ? 1 : 0

  file_system_id  = aws_efs_file_system.this[0].id
  subnet_id       = aws_subnet.this.id
  security_groups = [aws_security_group.efs[0].id]
}
