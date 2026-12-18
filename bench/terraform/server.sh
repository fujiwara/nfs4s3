#!/bin/bash
# First boot of the benchmark server: the local NVMe disk becomes /data, and
# a collector takes the metrics. Terraform fills in the values in braces.
set -euo pipefail

# A run that was forgotten does not cost for ever.
shutdown -h +${max_minutes}

export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y curl sysstat unzip
snap install aws-cli --classic

# The instance store is the NVMe disk that is not the root volume.
root=$(lsblk -no PKNAME "$(findmnt -no SOURCE /)")
disk=$(lsblk -dno NAME,TYPE | awk -v root="$root" '$2 == "disk" && $1 != root && $1 ~ /^nvme/ { print $1; exit }')
mkfs.ext4 -q "/dev/$disk"
mkdir -p /data
mount -o noatime "/dev/$disk" /data

# The collector that relays the metrics to CloudWatch, see otelcol.yaml.
arch=$(dpkg --print-architecture)
curl -fsSL -o /tmp/otelcol.deb "https://github.com/open-telemetry/opentelemetry-collector-releases/releases/download/v${otelcol_version}/otelcol-contrib_${otelcol_version}_linux_$arch.deb"
dpkg -i /tmp/otelcol.deb
mkdir -p /data/metrics
chown otelcol-contrib: /data/metrics
echo '${otelcol_config}' | base64 -d >/etc/otelcol-contrib/config.yaml
echo 'AWS_REGION=${region}' >>/etc/otelcol-contrib/otelcol-contrib.conf
systemctl restart otelcol-contrib
