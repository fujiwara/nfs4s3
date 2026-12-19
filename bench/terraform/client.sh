#!/bin/bash
# First boot of the benchmark client: fio, the NFS client, and the gp3 volume
# of the comparison at /mnt/gp3.
set -euo pipefail

# A run that was forgotten does not cost for ever.
shutdown -h +${max_minutes}

export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y fio nfs-common git unzip
snap install aws-cli --classic

# The volume of the comparison is the disk that is not the root volume.
root=$(lsblk -no PKNAME "$(findmnt -no SOURCE /)")
disk=$(lsblk -dno NAME,TYPE | awk -v root="$root" '$2 == "disk" && $1 != root { print $1; exit }')
mkfs.ext4 -q "/dev/$disk"
mkdir -p /mnt/gp3 /mnt/nfs4s3 /mnt/zerofs /mnt/efs
mount -o noatime "/dev/$disk" /mnt/gp3
