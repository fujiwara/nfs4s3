variable "name" {
  description = "Prefix of the names of all resources, and the value of their Project tag."
  type        = string
  default     = "nfs4s3-bench"
}

variable "region" {
  type    = string
  default = "ap-northeast-1"
}

variable "availability_zone" {
  description = "The one zone that holds both instances. Empty picks the first that is available."
  type        = string
  default     = ""
}

variable "vpc_cidr" {
  type    = string
  default = "10.99.0.0/16"
}

variable "server_instance_type" {
  description = "Needs a local NVMe disk, which becomes /data."
  type        = string
  default     = "m7gd.xlarge"
}

variable "client_instance_type" {
  type    = string
  default = "c7g.xlarge"
}

variable "ami_id" {
  description = "AMI of both instances (arm64). Empty takes the current Ubuntu 26.04; the one that was used is an output, to pin a repetition to it."
  type        = string
  default     = ""
}

variable "server_volume_size" {
  type        = number
  description = "Size in GiB of the gp3 volume that the NFS server of the kernel exports, which nfs4s3 is compared with."
  default     = 50
}

variable "client_volume_size" {
  description = "Size in GiB of the gp3 volume that is the local target of the comparison."
  type        = number
  default     = 50
}

variable "otelcol_version" {
  description = "Release of the OpenTelemetry Collector (contrib) on the server."
  type        = string
  default     = "0.167.0"
}

variable "enable_efs" {
  description = "Create the EFS file system of the comparison."
  type        = bool
  default     = true
}

variable "prefixes" {
  description = "Prefixes in the bucket that get request metrics of their own, one per target that stores in S3."
  type        = list(string)
  default     = ["nfs4s3", "zerofs", "mountpoint"]
}

variable "max_hours" {
  description = "Hours after their first boot at which the instances shut themselves down, so that a run that was forgotten stops costing. The volumes, the bucket and EFS stay until terraform destroy."
  type        = number
  default     = 12
}
