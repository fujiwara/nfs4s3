#!/bin/bash
# The client side of bench/takeover.sh, as root on the client.
#
#   takeover-client.sh TARGET mount               mounts, and writes the files
#                                                 that are read later
#   takeover-client.sh TARGET load MODE LABEL AT  see takeover_load.py
#   takeover-client.sh TARGET umount              unmounts and uploads
set -euo pipefail
target=$1 action=$2
cd "$(dirname "$0")/.."
. ./env
. remote/targets.sh
export PATH=$PATH:/snap/bin
target_config "$target"
mnt=/mnt/bench
out=results/$RUN_ID/$target/client
mkdir -p $mnt "$out"

case $action in
mount)
    mount -t nfs4 -o "$mount_opts" "$SERVER_IP:/" $mnt
    grep " $mnt " /proc/mounts | tee "$out/mount.txt"
    python3 remote/takeover_load.py prepare $mnt/takeover
    ;;
load)
    python3 remote/takeover_load.py "$3" $mnt/takeover "$5" "$4" "$out/$4.tsv"
    ;;
umount)
    cp /proc/self/mountstats "$out/mountstats.txt"
    dmesg | grep -i nfs | tail -n 50 >"$out/dmesg.txt" || true
    umount $mnt
    aws s3 sync --only-show-errors "$out" "s3://$BUCKET/results/$RUN_ID/$target/client/"
    ;;
*)
    echo "usage: $0 TARGET mount|load MODE LABEL AT|umount" >&2
    exit 2
    ;;
esac
