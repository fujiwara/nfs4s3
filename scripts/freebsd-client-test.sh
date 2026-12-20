#!/bin/bash
# Mounts the server from a FreeBSD virtual machine and runs file operations
# and a git clone on the mount: linux-client-test.sh with another client.
#
# Needs docker (for the S3 server), qemu-system-x86_64 with KVM, curl, xz and
# python3. Nothing needs root.
#
# Environment:
#   SERVE_ARGS    more arguments for the serve command
#   S3FAULT_ARGS  arguments for the s3fault proxy between the server and S3
#   KEEP          set to keep the work directory for inspection
set -euo pipefail

cd "$(dirname "$0")/.."
root=$PWD
cache=$root/.cache/linux-client
release=15.2-RELEASE
image_name=FreeBSD-$release-amd64-BASIC-CLOUDINIT-ufs.qcow2
image_url=https://download.freebsd.org/releases/VM-IMAGES/$release/amd64/Latest/$image_name.xz
image_sha256=e07479cac65f61f44623b3251aeae53223887e0fc2347d84ed190f01e9d1425b
image=$cache/$image_name
timeout=${TIMEOUT:-1200}

mkdir -p "$cache"
if [ ! -f "$image" ]; then
    echo "downloading $image_url"
    curl --fail --location --silent --show-error --output "$image.xz.tmp" "$image_url"
    echo "$image_sha256  $image.xz.tmp" | sha256sum --check --quiet
    xz --decompress --stdout "$image.xz.tmp" >"$image.tmp"
    rm "$image.xz.tmp"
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

# FreeBSD takes its first configuration from a disk with the label cidata.
# QEMU makes one of a directory; FreeBSD mounts it for writing, so it is
# writable. The user data is a script: it runs the guest script, sends what
# it printed to a port of the host, and powers off. The serial port is too
# slow for that much text, and loses what is left when the machine powers off.
seed=$work/seed
mkdir "$seed"
http_port=$(free_port)
log_port=$(free_port)
python3 -c '
import socket, sys
s = socket.create_server(("127.0.0.1", int(sys.argv[1])))
c, _ = s.accept()
with open(sys.argv[2], "wb") as f:
    while b := c.recv(65536):
        f.write(b)
' "$log_port" "$work/guest.log" &
pids+=($!)
echo "instance-id: nfs4s3-$(date +%s)" >"$seed/meta-data"
{
    echo '#!/bin/sh'
    echo "cat >/root/guest.sh <<'GUEST'"
    echo "NFS_PORT=$nfs_port"
    echo "HTTP_PORT=$http_port"
    cat "$root/scripts/freebsd-client-guest.sh"
    echo 'GUEST'
    echo 'sh /root/guest.sh >/root/guest.log 2>&1; rc=$?'
    echo "(cat /root/guest.log; echo NFS4S3-TEST-EXIT=\$rc) | nc -N 10.0.2.2 $log_port"
    echo 'echo "the guest script ended with status $rc" >/dev/ttyu0'
    echo 'shutdown -p now'
} >"$seed/user-data"
python3 "$root/scripts/test-httpd.py" "$http_port" "$seed" "$work" >"$work/http.log" 2>&1 &
pids+=($!)
# The guest restarts the server by asking the HTTP server.
serve_restarts &
pids+=($!)

qemu-img create -q -f qcow2 -b "$image" -F qcow2 "$work/disk.qcow2"
qemu-img resize -q "$work/disk.qcow2" 12G
echo "booting the virtual machine (log: $work/console.log)"
timeout "$timeout" qemu-system-x86_64 -enable-kvm -cpu host -m 2048 -smp 2 \
    -display none -serial "file:$work/console.log" \
    -drive "file=$work/disk.qcow2,if=virtio" \
    -drive "file.driver=vvfat,file.dir=$seed,file.label=cidata,file.rw=on,format=raw,if=virtio" \
    -netdev user,id=net0 -device virtio-net-pci,netdev=net0 \
    || echo "qemu ended with status $?"

touch "$work/guest.log"
cat "$work/guest.log"
# The guest script holds a lock across a restart of the server. The client
# would not notice if the server forgot it, so ask the server.
reclaimed=ok
if ! grep -q 'grace period is over.*reclaimed_locks=[1-9]' "$work/server.log"; then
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

cp "$work/server.log" "$cache/last-server.log"
if grep -q 'NFS4S3-TEST-EXIT=0' "$work/guest.log" && [ $reclaimed = ok ] && [ $consistent = ok ]; then
    echo "PASS"
else
    echo "--- server log ---"
    tail -n 50 "$work/server.log"
    echo "FAIL"
    cp "$work/console.log" "$cache/last-console.log"
    cp "$work/guest.log" "$cache/last-guest.log"
    exit 1
fi
