data "aws_availability_zones" "available" {
  state = "available"
}

locals {
  az = var.availability_zone != "" ? var.availability_zone : data.aws_availability_zones.available.names[0]
}

resource "aws_vpc" "this" {
  cidr_block           = var.vpc_cidr
  enable_dns_support   = true
  enable_dns_hostnames = true # EFS is mounted by name

  tags = { Name = var.name }
}

# The instances have public addresses and no inbound rules: they reach the
# package mirrors and Systems Manager through the internet gateway, which
# costs nothing, where a NAT gateway is charged by the hour.
resource "aws_internet_gateway" "this" {
  vpc_id = aws_vpc.this.id

  tags = { Name = var.name }
}

resource "aws_subnet" "this" {
  vpc_id                  = aws_vpc.this.id
  cidr_block              = cidrsubnet(var.vpc_cidr, 8, 0)
  availability_zone       = local.az
  map_public_ip_on_launch = true

  tags = { Name = var.name }
}

resource "aws_route_table" "this" {
  vpc_id = aws_vpc.this.id

  route {
    cidr_block = "0.0.0.0/0"
    gateway_id = aws_internet_gateway.this.id
  }

  tags = { Name = var.name }
}

resource "aws_route_table_association" "this" {
  subnet_id      = aws_subnet.this.id
  route_table_id = aws_route_table.this.id
}

# Requests to S3 stay inside of AWS and are not charged as transfer.
resource "aws_vpc_endpoint" "s3" {
  vpc_id            = aws_vpc.this.id
  service_name      = "com.amazonaws.${var.region}.s3"
  vpc_endpoint_type = "Gateway"
  route_table_ids   = [aws_route_table.this.id]

  tags = { Name = "${var.name}-s3" }
}

resource "aws_security_group" "client" {
  name        = "${var.name}-client"
  description = "Benchmark client: nothing comes in"
  vpc_id      = aws_vpc.this.id

  tags = { Name = "${var.name}-client" }
}

resource "aws_security_group" "server" {
  name        = "${var.name}-server"
  description = "Benchmark server: file protocols from the client"
  vpc_id      = aws_vpc.this.id

  tags = { Name = "${var.name}-server" }
}

resource "aws_security_group" "efs" {
  count = var.enable_efs ? 1 : 0

  name        = "${var.name}-efs"
  description = "EFS mount target: NFS from the client"
  vpc_id      = aws_vpc.this.id

  tags = { Name = "${var.name}-efs" }
}

resource "aws_vpc_security_group_egress_rule" "all" {
  for_each = {
    client = aws_security_group.client.id
    server = aws_security_group.server.id
  }

  security_group_id = each.value
  ip_protocol       = "-1"
  cidr_ipv4         = "0.0.0.0/0"
}

# 2049 is NFS (nfs4s3 and ZeroFS), 5564 is the 9P server of ZeroFS.
resource "aws_vpc_security_group_ingress_rule" "server" {
  for_each = toset(["2049", "5564"])

  security_group_id            = aws_security_group.server.id
  referenced_security_group_id = aws_security_group.client.id
  ip_protocol                  = "tcp"
  from_port                    = tonumber(each.value)
  to_port                      = tonumber(each.value)
}

resource "aws_vpc_security_group_ingress_rule" "efs" {
  count = var.enable_efs ? 1 : 0

  security_group_id            = aws_security_group.efs[0].id
  referenced_security_group_id = aws_security_group.client.id
  ip_protocol                  = "tcp"
  from_port                    = 2049
  to_port                      = 2049
}
