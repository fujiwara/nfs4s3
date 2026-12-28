#!/bin/bash
# Prepares an instance for a run, as root: what the first boot did not
# install, and a note of the versions.
#
#   install.sh server|client
set -euo pipefail
role=$1
cd "$(dirname "$0")/.."
. ./env
export DEBIAN_FRONTEND=noninteractive

# The first boot (the user data of Terraform) must be over.
cloud-init status --wait >/dev/null || true
arch=$(dpkg --print-architecture)
chmod +x remote/*.sh
mkdir -p "results/$RUN_ID"
versions=results/$RUN_ID/versions-$role.txt
{
    . /etc/os-release
    echo "os: $PRETTY_NAME"
    echo "kernel: $(uname -r)"
    echo "instance type: $(curl -s -H "X-aws-ec2-metadata-token: $(curl -s -X PUT -H 'X-aws-ec2-metadata-token-ttl-seconds: 60' http://169.254.169.254/latest/api/token)" http://169.254.169.254/latest/meta-data/instance-type)"
} >"$versions"

case $role in
server)
    chmod +x nfs4s3
    echo "nfs4s3: $(./nfs4s3 version 2>&1 | tail -n 1)" >>"$versions"
    if [ -f nfs4s3-old ]; then
        chmod +x nfs4s3-old
        echo "nfs4s3-old: commit $OLD_COMMIT" >>"$versions"
    fi
    chmod +x nfs4s3-tls
    # For the targets that the server mounts itself through FUSE, whose
    # workloads run here.
    if ! command -v fio >/dev/null || ! command -v fusermount3 >/dev/null; then
        apt-get install -y -qq fio fuse3 >/dev/null
    fi
    echo "fio: $(fio --version)" >>"$versions"
    if [ ! -x /usr/local/bin/zerofs ]; then
        # One archive holds the binaries of all platforms.
        case $arch in
        arm64) name=zerofs-linux-arm64-pgo ;;
        amd64) name=zerofs-linux-amd64-pgo ;;
        esac
        url=https://github.com/Barre/ZeroFS/releases/download/$ZEROFS_VERSION/zerofs-pgo-multiplatform.tar.gz
        curl --fail --silent --show-error --location --output /var/tmp/zerofs.tar.gz "$url"
        want=$(curl --fail --silent --show-error --location "$url.sha256" | awk '{ print $1 }')
        echo "$want  /var/tmp/zerofs.tar.gz" | sha256sum --check --quiet
        tar -xzf /var/tmp/zerofs.tar.gz -C /var/tmp "$name"
        install -m 0755 "/var/tmp/$name" /usr/local/bin/zerofs
    fi
    echo "zerofs: $(zerofs --version 2>&1 | tail -n 1)" >>"$versions"
    ;;
client)
    if ! command -v mount-s3 >/dev/null; then
        curl --fail --silent --show-error --location --output /var/tmp/mount-s3.deb \
            "https://s3.amazonaws.com/mountpoint-s3-release/$MOUNTPOINT_VERSION/$arch/mount-s3.deb"
        apt-get install -y -qq /var/tmp/mount-s3.deb >/dev/null
    fi
    # Where mount looks for the helper of the type nfs4s3.
    install -m 0755 mount.nfs4s3 /sbin/mount.nfs4s3
    # The 9p client of the kernel is not in the base modules.
    modprobe 9p 2>/dev/null || apt-get install -y -qq "linux-modules-extra-$(uname -r)" >/dev/null || true
    {
        echo "fio: $(fio --version)"
        echo "mount-s3: $(mount-s3 --version 2>&1 | tail -n 1)"
        echo "9p: $(modprobe 9p 2>&1 && echo available || echo missing)"
    } >>"$versions"
    ;;
esac
cat "$versions"
