#!/bin/bash
# First boot of the benchmark server: the local NVMe disk becomes /data.
set -euo pipefail

export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y sysstat unzip
snap install aws-cli --classic

# The instance store is the NVMe disk that is not the root volume.
root=$(lsblk -no PKNAME "$(findmnt -no SOURCE /)")
disk=$(lsblk -dno NAME,TYPE | awk -v root="$root" '$2 == "disk" && $1 != root && $1 ~ /^nvme/ { print $1; exit }')
mkfs.ext4 -q "/dev/$disk"
mkdir -p /data
mount -o noatime "/dev/$disk" /data
