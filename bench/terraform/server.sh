#!/bin/bash
# First boot of the benchmark server: the local NVMe disk becomes /data, the
# gp3 volume of the comparison /export/gp3, and a collector takes the
# metrics. Terraform fills in the values in braces.
set -euo pipefail

# A run that was forgotten does not cost for ever.
shutdown -h +${max_minutes}

export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y curl sysstat unzip nfs-kernel-server fio fuse3
# It serves only while it is the target: nfs4s3 and ZeroFS take its port.
systemctl disable --now nfs-server
snap install aws-cli --classic

# The instance store and the volume of the comparison are both NVMe disks
# that are not the root volume; the model tells which is which.
root=$(lsblk -no PKNAME "$(findmnt -no SOURCE /)")
disk_of() {
    lsblk -dno NAME,TYPE,MODEL | awk -v root="$root" -v model="$1" '$2 == "disk" && $1 != root && index($0, model) { print $1; exit }'
}
disk=$(disk_of "Instance Storage")
mkfs.ext4 -q "/dev/$disk"
mkdir -p /data
mount -o noatime "/dev/$disk" /data
volume=$(disk_of "Elastic Block Store")
mkfs.ext4 -q "/dev/$volume"
mkdir -p /export/gp3
mount -o noatime "/dev/$volume" /export/gp3

# The collector that relays the metrics to CloudWatch, see otelcol.yaml.
arch=$(dpkg --print-architecture)
curl -fsSL -o /tmp/otelcol.deb "https://github.com/open-telemetry/opentelemetry-collector-releases/releases/download/v${otelcol_version}/otelcol-contrib_${otelcol_version}_linux_$arch.deb"
dpkg -i /tmp/otelcol.deb
mkdir -p /data/metrics
chown otelcol-contrib: /data/metrics
echo '${otelcol_config}' | base64 -d >/etc/otelcol-contrib/config.yaml
echo 'AWS_REGION=${region}' >>/etc/otelcol-contrib/otelcol-contrib.conf
systemctl restart otelcol-contrib
