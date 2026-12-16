#!/bin/bash
# Mounts the server from a Linux virtual machine and runs file operations
# and a git clone on the mount.
#
# Needs docker (for the S3 server), qemu-system-x86_64 with KVM, curl and
# python3. Nothing needs root: the virtual machine reaches the server through
# QEMU's user-mode network.
#
# Environment:
#   GUEST_SCRIPT  script to run in the guest (default: scripts/linux-client-guest.sh)
#   SERVE_ARGS    more arguments for the serve command
#   KEEP          set to keep the work directory for inspection
set -euo pipefail

cd "$(dirname "$0")/.."
root=$PWD
cache=$root/.cache/linux-client
image_url=${IMAGE_URL:-https://cloud-images.ubuntu.com/minimal/releases/noble/release/ubuntu-24.04-minimal-cloudimg-amd64.img}
image=$cache/$(basename "$image_url")
guest_script=${GUEST_SCRIPT:-$root/scripts/linux-client-guest.sh}
timeout=${TIMEOUT:-900}

mkdir -p "$cache"
if [ ! -f "$image" ]; then
    echo "downloading $image_url"
    curl --fail --location --silent --show-error --output "$image.tmp" "$image_url"
    mv "$image.tmp" "$image"
fi

work=$(mktemp -d "$cache/run.XXXXXX")
s3_container=
pids=()
cleanup() {
    for pid in "${pids[@]}"; do
        kill "$pid" 2>/dev/null || true
    done
    stop_nfs
    wait 2>/dev/null || true
    if [ -n "$s3_container" ]; then
        docker rm --force "$s3_container" >/dev/null 2>&1 || true
    fi
    if [ -z "${KEEP:-}" ]; then
        rm -rf "$work"
    else
        echo "kept $work"
    fi
}
trap cleanup EXIT

. "$root/scripts/lib-test-server.sh"
start_s3
# shellcheck disable=SC2086
start_nfs --no-root-squash ${SERVE_ARGS:-}

# The seed that cloud-init fetches: it runs the guest script and powers off.
seed=$work/seed
mkdir "$seed"
http_port=$(free_port)
echo "instance-id: nfs4s3-$(date +%s)" >"$seed/meta-data"
{
    cat <<YAML
#cloud-config
write_files:
  - path: /root/guest.sh
    permissions: "0755"
    encoding: b64
    content: $(base64 --wrap=0 "$guest_script")
runcmd:
  - [bash, -c, "NFS_PORT=$nfs_port HTTP_PORT=$http_port /root/guest.sh >/root/guest.log 2>&1; rc=\$?; (cat /root/guest.log; dmesg | grep -i nfs | tail -n 20; echo NFS4S3-TEST-EXIT=\$rc) >/dev/ttyS0; poweroff -f"]
YAML
} >"$seed/user-data"
touch "$seed/vendor-data"
python3 "$root/scripts/test-httpd.py" "$http_port" "$seed" "$work" >"$work/http.log" 2>&1 &
pids+=($!)
# The guest restarts the server by asking the HTTP server.
serve_restarts &
pids+=($!)

qemu-img create -q -f qcow2 -b "$image" -F qcow2 "$work/disk.qcow2" 8G
echo "booting the virtual machine (log: $work/console.log)"
timeout "$timeout" qemu-system-x86_64 -enable-kvm -cpu host -m 2048 -smp 2 \
    -display none -serial "file:$work/console.log" \
    -drive "file=$work/disk.qcow2,if=virtio" \
    -netdev user,id=net0 -device virtio-net-pci,netdev=net0 \
    -smbios "type=1,serial=ds=nocloud;s=http://10.0.2.2:$http_port/" \
    || echo "qemu ended with status $?"

sed -n '/NFS4S3-TEST-BEGIN/,$p' "$work/console.log" | tr -d '\r'
# The default guest script holds a lock across a restart of the server. The
# client would not notice if the server forgot it, so ask the server.
reclaimed=ok
if [ -z "${GUEST_SCRIPT:-}" ] && ! grep -q 'grace period is over.*reclaimed_locks=[1-9]' "$work/server.log"; then
    echo "the server did not log that a lock was reclaimed"
    reclaimed=missing
fi
if grep -q 'NFS4S3-TEST-EXIT=0' "$work/console.log" && [ $reclaimed = ok ]; then
    echo "PASS"
else
    echo "--- server log ---"
    tail -n 50 "$work/server.log"
    echo "FAIL"
    cp "$work/console.log" "$cache/last-console.log"
    cp "$work/server.log" "$cache/last-server.log"
    exit 1
fi
cp "$work/server.log" "$cache/last-server.log"
