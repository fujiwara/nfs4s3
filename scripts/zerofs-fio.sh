#!/bin/bash
# Runs the fio jobs of linux-client-fio.sh against ZeroFS, for a comparison
# under the conditions of the client tests: the same S3 server (versitygw in
# a container, through the s3fault proxy when S3FAULT_ARGS is set), the same
# virtual machine as the client.
#
#   scripts/zerofs-fio.sh nfs    over NFSv3, mounted as its README says
#   scripts/zerofs-fio.sh 9p     over 9P, with the 9p client of the kernel
#
# ZeroFS runs in a container (ZEROFS_IMAGE) on the network of the host.
# ZEROFS_CONFIG is added to its configuration.
# Needs what linux-client-test.sh needs.
set -euo pipefail
cd "$(dirname "$0")/.."
root=$PWD
protocol=${1:-nfs}
zerofs_image=${ZEROFS_IMAGE:-ghcr.io/barre/zerofs:latest}
cache=$root/.cache/linux-client
image_url=${IMAGE_URL:-https://cloud-images.ubuntu.com/minimal/releases/noble/release/ubuntu-24.04-minimal-cloudimg-amd64.img}
image=$cache/$(basename "$image_url")
timeout=${TIMEOUT:-900}

mkdir -p "$cache"
if [ ! -f "$image" ]; then
    echo "downloading $image_url"
    curl --fail --location --silent --show-error --output "$image.tmp" "$image_url"
    mv "$image.tmp" "$image"
fi

work=$(mktemp -d "$cache/run.XXXXXX")
s3_container=
zerofs_container=
pids=()
cleanup() {
    for pid in "${pids[@]}"; do
        kill "$pid" 2>/dev/null || true
    done
    wait 2>/dev/null || true
    for c in "$zerofs_container" "$s3_container"; do
        if [ -n "$c" ]; then
            docker rm --force "$c" >/dev/null 2>&1 || true
        fi
    done
    if [ -z "${KEEP:-}" ]; then
        rm -rf "$work"
    else
        echo "kept $work"
    fi
}
trap cleanup EXIT

. "$root/scripts/lib-test-server.sh"
start_s3

nfs_port=$(free_port)
ninep_port=$(free_port)
# s3_args is (--endpoint URL --path-style).
cat >"$work/zerofs.toml" <<TOML
[cache]
dir = "/cache"
disk_size_gb = ${ZEROFS_DISK_GB:-10.0}
memory_size_gb = ${ZEROFS_MEMORY_GB:-1.0}

[storage]
url = "s3://$s3_bucket/zerofs"
encryption_password = "benchmark"

[servers.nfs]
addresses = ["127.0.0.1:$nfs_port"]

[servers.ninep]
addresses = ["127.0.0.1:$ninep_port"]

[aws]
access_key_id = "$AWS_ACCESS_KEY_ID"
secret_access_key = "$AWS_SECRET_ACCESS_KEY"
endpoint = "${s3_args[1]}"
default_region = "$AWS_REGION"
allow_http = "true"
TOML
# More configuration, such as ZEROFS_CONFIG=$'[lsm]\nsync_writes = true'.
printf '%s\n' "${ZEROFS_CONFIG:-}" >>"$work/zerofs.toml"
mkdir "$work/zerofs-cache"
# As the user of the test, so that the cache can be removed afterwards.
zerofs_container=$(docker run --detach --network host --user "$(id -u):$(id -g)" \
    --volume "$work/zerofs.toml:/zerofs.toml:ro" --volume "$work/zerofs-cache:/cache" \
    "$zerofs_image" run -c /zerofs.toml)
docker run --rm "$zerofs_image" --version
for _ in $(seq 300); do
    if python3 -c 'import socket, sys; socket.create_connection(("127.0.0.1", int(sys.argv[1])), 1)' "$nfs_port" 2>/dev/null; then
        break
    fi
    if [ -z "$(docker ps --quiet --filter "id=$zerofs_container")" ]; then
        docker logs "$zerofs_container" >&2
        exit 1
    fi
    sleep 0.1
done

case $protocol in
nfs)
    guest_env="MOUNT_TYPE=nfs MOUNT_OPTIONS=async,nolock,rsize=1048576,wsize=1048576,tcp,port=$nfs_port,mountport=$nfs_port,hard"
    ;;
9p)
    guest_env="MOUNT_TYPE=9p MOUNT_SOURCE=10.0.2.2 MOUNT_OPTIONS=trans=tcp,port=$ninep_port,version=9p2000.L,cache=mmap,access=user,msize=1048576 MOUNT_PACKAGES=linux-modules-extra-%r"
    ;;
*)
    echo "usage: $0 nfs|9p" >&2
    exit 2
    ;;
esac

# The guest writes to the console as it goes, so that a run that takes too
# long still shows how far it got. It opens the console for each line: the
# login prompt hangs up what was open before it.
seed=$work/seed
mkdir "$seed"
http_port=$(free_port)
echo "instance-id: zerofs-$(date +%s)" >"$seed/meta-data"
cat >"$seed/user-data" <<YAML
#cloud-config
write_files:
  - path: /root/guest.sh
    permissions: "0755"
    encoding: b64
    content: $(base64 --wrap=0 "$root/scripts/linux-client-fio.sh")
runcmd:
  - [bash, -c, "NFS_PORT=$nfs_port $guest_env ${GUEST_ENV:-} /root/guest.sh >/root/guest.log 2>&1 & pid=\$!; tail --pid=\$pid -n +1 -f /root/guest.log | while IFS= read -r line; do echo \"\$line\" >/dev/ttyS0; done; wait \$pid; echo NFS4S3-TEST-EXIT=\$? >/dev/ttyS0; poweroff -f"]
YAML
touch "$seed/vendor-data"
python3 "$root/scripts/test-httpd.py" "$http_port" "$seed" "$work" >"$work/http.log" 2>&1 &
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
docker stop --time 30 "$zerofs_container" >/dev/null
echo "--- zerofs ---"
docker logs "$zerofs_container" 2>&1 | tail -n 5
stop_s3fault
grep -q 'NFS4S3-TEST-EXIT=0' "$work/console.log"
