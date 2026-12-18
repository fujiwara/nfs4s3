output "ami_id" {
  description = "The AMI that was used; set var.ami_id to it to repeat a run on the same image."
  value       = local.ami_id
}

output "availability_zone" {
  value = local.az
}

output "bucket" {
  value = aws_s3_bucket.this.bucket
}

output "server_instance_id" {
  value = aws_instance.server.id
}

output "client_instance_id" {
  value = aws_instance.client.id
}

output "server_private_ip" {
  description = "What the client mounts nfs4s3 and ZeroFS from."
  value       = aws_instance.server.private_ip
}

output "efs_dns_name" {
  description = "What the client mounts EFS from."
  value       = var.enable_efs ? aws_efs_file_system.this[0].dns_name : null
}

output "region" {
  value = var.region
}

output "dashboard_url" {
  value = "https://${var.region}.console.aws.amazon.com/cloudwatch/home?region=${var.region}#dashboards/dashboard/${aws_cloudwatch_dashboard.this.dashboard_name}"
}
