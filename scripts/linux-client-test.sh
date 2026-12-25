#!/bin/bash
# Mounts the server from a Linux virtual machine and runs file operations
# and a git clone on the mount.
#
# Needs docker (for the S3 server), qemu-system-x86_64 with KVM, curl and
# python3. Nothing needs root: the virtual machine reaches the server through
# QEMU's user-mode network.
#
# Environment:
#   CLIENT        the distribution of the virtual machine: ubuntu-24.04 (the
#                 default), ubuntu-26.04, alma-9, alma-10 or al2023
#   IMAGE_URL     a cloud image to boot instead of that of CLIENT
#   GUEST_SCRIPT  script to run in the guest (default: scripts/linux-client-guest.sh)
#   NFS_VERS      the version the guest mounts with: 4.1 (the default) or 4.2
#   SERVE_ARGS    more arguments for the serve command
#   EXPORT_SERVER set to start a second server, for the test of exports: NFS
#                 behind TLS, where the certificate of a client says what it
#                 gets (internal/testutil/exportserver). The guest finds its
#                 port in EXPORT_PORT and the certificates under /certs of
#                 the HTTP server.
#   GUEST_ENV     variable assignments for the guest script, such as "SOAK_SECONDS=600"
#   S3_BUCKET     use this bucket of a real S3 instead of an S3 server in a container
#   S3FAULT_ARGS  arguments for the s3fault proxy between the server and S3,
#                 such as "-delay-reply 50ms -fault SlowDown:1%"
#   VM_MEMORY     memory of the virtual machine in MiB (default 2048), and
#   VM_CPUS       its processors (default 2), for a script that runs a server in it
#   KEEP          set to keep the work directory for inspection
set -euo pipefail

cd "$(dirname "$0")/.."
root=$PWD
cache=$root/.cache/linux-client
client=${CLIENT:-ubuntu-24.04}
case $client in
ubuntu-24.04) image_url=https://cloud-images.ubuntu.com/minimal/releases/noble/release/ubuntu-24.04-minimal-cloudimg-amd64.img ;;
ubuntu-26.04) image_url=https://cloud-images.ubuntu.com/minimal/releases/resolute/release/ubuntu-26.04-minimal-cloudimg-amd64.img ;;
alma-9) image_url=https://repo.almalinux.org/almalinux/9/cloud/x86_64/images/AlmaLinux-9-GenericCloud-latest.x86_64.qcow2 ;;
alma-10) image_url=https://repo.almalinux.org/almalinux/10/cloud/x86_64/images/AlmaLinux-10-GenericCloud-latest.x86_64.qcow2 ;;
al2023) image_url=https://cdn.amazonlinux.com/al2023/os-images/2023.12.20261219.0/kvm/al2023-kvm-2023.12.20261219.0-kernel-6.1-x86_64.xfs.gpt.qcow2 ;;
*)
    echo "unknown CLIENT $client" >&2
    exit 1
    ;;
esac
image_url=${IMAGE_URL:-$image_url}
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
admin_port=$(free_port)
# shellcheck disable=SC2086
start_nfs --no-root-squash --admin-listen "127.0.0.1:$admin_port" ${SERVE_ARGS:-}

# Where a server in the guest finds the S3 of the test, through the proxy
# when there is one.
s3_guest_port=
for arg in "${s3_args[@]}"; do
    case $arg in http://127.0.0.1:*) s3_guest_port=${arg##*:} ;; esac
done

# The seed that cloud-init fetches: it runs the guest script and powers off.
seed=$work/seed
mkdir "$seed"
http_port=$(free_port)
echo "instance-id: nfs4s3-$(date +%s)" >"$seed/meta-data"
export_port=
if [ -n "${EXPORT_SERVER:-}" ]; then
    go build -o "$work/exportserver" "$root/internal/testutil/exportserver"
    export_port=$(free_port)
    mkdir "$seed/certs"
    "$work/exportserver" --cert-dir "$seed/certs" --listen "127.0.0.1:$export_port" >"$work/exportserver.log" 2>&1 &
    pids+=($!)
    for _ in $(seq 100); do
        if grep -q "msg=serving\|INFO serving" "$work/exportserver.log"; then
            break
        fi
        sleep 0.1
    done
    if ! grep -q "msg=serving\|INFO serving" "$work/exportserver.log"; then
        echo "the server of the exports did not start" >&2
        cat "$work/exportserver.log" >&2
        exit 1
    fi
fi
{
    cat <<YAML
#cloud-config
write_files:
  - path: /root/guest.sh
    permissions: "0755"
    encoding: b64
    content: $(base64 --wrap=0 "$guest_script")
  - path: /root/lib.sh
    encoding: b64
    content: $(base64 --wrap=0 "$root/scripts/linux-client-lib.sh")
runcmd:
  - [bash, -c, "NFS_PORT=$nfs_port HTTP_PORT=$http_port S3_PORT=$s3_guest_port EXPORT_PORT=$export_port NFS_VERS=${NFS_VERS:-4.1} ${GUEST_ENV:-} /root/guest.sh >/root/guest.log 2>&1; rc=\$?; (cat /root/guest.log; dmesg | grep -i nfs | tail -n 20; echo NFS4S3-TEST-EXIT=\$rc) >/dev/ttyS0; poweroff -f"]
YAML
} >"$seed/user-data"
touch "$seed/vendor-data"
# Files that guest scripts fetch.
# The server itself, for the scripts that run one in the guest.
cp "$work/nfs4s3" "$seed/nfs4s3"
cp "$root"/scripts/linux-client-*.py "$root"/scripts/linux-fuse-*.py "$seed/"
python3 "$root/scripts/test-httpd.py" "$http_port" "$seed" "$work" >"$work/http.log" 2>&1 &
pids+=($!)
# The guest restarts the server by asking the HTTP server.
serve_restarts &
pids+=($!)

# A disk of 8 GiB, or of the size of the image when that is larger.
qemu-img create -q -f qcow2 -b "$image" -F qcow2 "$work/disk.qcow2"
if [ "$(qemu-img info --output=json "$work/disk.qcow2" | python3 -c 'import json, sys; print(json.load(sys.stdin)["virtual-size"])')" -lt $((8 << 30)) ]; then
    qemu-img resize -q "$work/disk.qcow2" 8G
fi
echo "booting the virtual machine (log: $work/console.log)"
timeout "$timeout" qemu-system-x86_64 -enable-kvm -cpu host -m "${VM_MEMORY:-2048}" -smp "${VM_CPUS:-2}" \
    -display none -serial "file:$work/console.log" \
    -drive "file=$work/disk.qcow2,if=virtio" \
    -netdev user,id=net0 -device virtio-net-pci,netdev=net0 \
    -smbios "type=1,serial=ds=nocloud-net;s=http://10.0.2.2:$http_port/" \
    || echo "qemu ended with status $?"

sed -n '/NFS4S3-TEST-BEGIN/,$p' "$work/console.log" | tr -d '\r'
# The default guest script holds a lock across a restart of the server. The
# client would not notice if the server forgot it, so ask the server.
reclaimed=ok
if [ -z "${GUEST_SCRIPT:-}" ] && ! grep -q 'grace period is over.*reclaimed_locks=[1-9]' "$work/server.log"; then
    echo "the server did not log that a lock was reclaimed"
    reclaimed=missing
fi

# Whatever the guest did, the file system must be consistent afterwards: as
# the server leaves it, and again after a garbage collection.
stop_nfs
while kill -0 "$(cat "$work/nfs.pid")" 2>/dev/null; do
    sleep 0.1
done
stop_s3fault
consistent=ok
check_fs() {
    echo "--- fsck $1 ---"
    if ! "$work/nfs4s3" "${nfs_direct[@]}" --log-level warn fsck --verify-data; then
        consistent=no
    fi
}
check_fs "after the server stopped"
echo "--- gc ---"
"$work/nfs4s3" "${nfs_direct[@]}" --log-level warn gc || consistent=no
check_fs "after the garbage collection"

# The server of the exports says whom it refused: the guest only sees that
# its mount failed.
if [ -n "${EXPORT_SERVER:-}" ]; then
    cp "$work/exportserver.log" "$cache/last-exportserver.log"
    if ! grep -q 'refusing connection.*no export for the client' "$work/exportserver.log"; then
        echo "the server of the exports did not log that it refused a client"
        tail -n 30 "$work/exportserver.log"
        consistent=no
    fi
fi

cp "$work/server.log" "$cache/last-server.log"
if grep -q 'NFS4S3-TEST-EXIT=0' "$work/console.log" && [ $reclaimed = ok ] && [ $consistent = ok ]; then
    echo "PASS"
else
    echo "--- server log ---"
    tail -n 50 "$work/server.log"
    echo "FAIL"
    cp "$work/console.log" "$cache/last-console.log"
    exit 1
fi
