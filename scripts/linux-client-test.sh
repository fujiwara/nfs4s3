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

free_port() {
    python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'
}

go build -o "$work/nfs4s3" ./cmd/nfs4s3

# The S3 server.
export AWS_ACCESS_KEY_ID=nfs4s3test AWS_SECRET_ACCESS_KEY=nfs4s3testsecret AWS_REGION=us-east-1
s3_container=$(docker run --detach --rm --publish 127.0.0.1::7070 \
    --env ROOT_ACCESS_KEY=$AWS_ACCESS_KEY_ID --env ROOT_SECRET_KEY=$AWS_SECRET_ACCESS_KEY \
    versity/versitygw:v1.12.0 posix /tmp)
s3_port=$(docker port "$s3_container" 7070/tcp | head -n 1 | sed 's/.*://')
endpoint=http://127.0.0.1:$s3_port
for _ in $(seq 100); do
    if curl --silent --output /dev/null "$endpoint"; then break; fi
    sleep 0.1
done
python3 - "$endpoint" <<'PY'
import sys, time, urllib.request, urllib.error
# Creating a bucket needs a signed request; let the server's own CLI-free
# path do it through the nfs4s3 test helper instead would need Go, so sign by
# hand with botocore-free SigV4.
import datetime, hashlib, hmac, os
endpoint = sys.argv[1]
access, secret, region = os.environ["AWS_ACCESS_KEY_ID"], os.environ["AWS_SECRET_ACCESS_KEY"], os.environ["AWS_REGION"]
def sign(key, msg): return hmac.new(key, msg.encode(), hashlib.sha256).digest()
def put_bucket(name):
    now = datetime.datetime.now(datetime.timezone.utc)
    amz, day = now.strftime("%Y%m%dT%H%M%SZ"), now.strftime("%Y%m%d")
    host = endpoint.split("//")[1]
    payload = hashlib.sha256(b"").hexdigest()
    headers = f"host:{host}\nx-amz-content-sha256:{payload}\nx-amz-date:{amz}\n"
    signed = "host;x-amz-content-sha256;x-amz-date"
    canonical = f"PUT\n/{name}\n\n{headers}\n{signed}\n{payload}"
    scope = f"{day}/{region}/s3/aws4_request"
    to_sign = f"AWS4-HMAC-SHA256\n{amz}\n{scope}\n{hashlib.sha256(canonical.encode()).hexdigest()}"
    key = sign(sign(sign(sign(("AWS4" + secret).encode(), day), region), "s3"), "aws4_request")
    sig = hmac.new(key, to_sign.encode(), hashlib.sha256).hexdigest()
    req = urllib.request.Request(f"{endpoint}/{name}", method="PUT", headers={
        "x-amz-date": amz, "x-amz-content-sha256": payload,
        "Authorization": f"AWS4-HMAC-SHA256 Credential={access}/{scope}, SignedHeaders={signed}, Signature={sig}"})
    urllib.request.urlopen(req).read()
for attempt in range(100):
    try:
        put_bucket("nfs4s3-test")
        break
    except (urllib.error.URLError, ConnectionError) as e:
        if attempt == 99: raise
        time.sleep(0.2)
PY

# The NFS server.
nfs_port=$(free_port)
common=(--bucket nfs4s3-test --fs-id fs1 --endpoint "$endpoint" --path-style --dir "$work/local")
"$work/nfs4s3" "${common[@]}" init --root-mode 1777
"$work/nfs4s3" "${common[@]}" --log-level "${LOG_LEVEL:-info}" serve --listen "127.0.0.1:$nfs_port" --no-root-squash \
    >"$work/server.log" 2>&1 &
pids+=($!)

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
  - [bash, -c, "NFS_PORT=$nfs_port /root/guest.sh >/root/guest.log 2>&1; rc=\$?; (cat /root/guest.log; dmesg | grep -i nfs | tail -n 20; echo NFS4S3-TEST-EXIT=\$rc) >/dev/ttyS0; poweroff -f"]
YAML
} >"$seed/user-data"
touch "$seed/vendor-data"
python3 -m http.server --bind 127.0.0.1 --directory "$seed" "$http_port" >"$work/http.log" 2>&1 &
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
if grep -q 'NFS4S3-TEST-EXIT=0' "$work/console.log"; then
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
