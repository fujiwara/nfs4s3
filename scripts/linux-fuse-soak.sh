#!/bin/bash
# The long-running test of a FUSE mount: the server runs in the virtual
# machine of linux-client-test.sh with --fuse-mount, and the workload
# linux-fuse-soak.py works on the mount for SOAK_SECONDS while the server is
# killed every CRASH_SECONDS. Afterwards fsck must find nothing.
#
#   GUEST_SCRIPT=scripts/linux-fuse-soak.sh scripts/linux-client-test.sh
set -euo pipefail
echo NFS4S3-TEST-BEGIN
uname -r

. /root/lib.sh
packages fuse3 python3 curl

# Small segments and an eager garbage collection, so that the server is
# killed while it uploads, compacts and collects. FUSE_ARGS are more flags
# for the server, such as --fuse-no-writeback-cache.
args="--flush-interval 2s --segment-size 4MiB --gc-interval 15s --gc-grace 20s --gc-stray-age 30s ${FUSE_ARGS:-}"
# shellcheck disable=SC2086
fuse_mount soak $args
grep ' /mnt/soak fuse' /proc/mounts

curl --fail --silent --show-error --output /root/soak.py "http://10.0.2.2:$HTTP_PORT/linux-fuse-soak.py"
# shellcheck disable=SC2086
python3 /root/soak.py /mnt/soak "${SOAK_SECONDS:-600}" "${CRASH_SECONDS:-60}" "$guest_server_pid" /root/meta-soak /root/server-soak.log \
    "${guest_server_common[@]}" serve --fuse-mount /mnt/soak $args || {
    tail -n 40 /root/server-soak.log
    exit 1
}
# The workload has stopped the server.
"${guest_server_common[@]}" fsck --verify-data | tee /root/fsck.log
grep -q '^0 problems' /root/fsck.log
echo "FUSE soak test passed"
