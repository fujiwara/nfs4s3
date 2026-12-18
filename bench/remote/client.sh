#!/bin/bash
# One phase of one target, as root on the client: mount, run the workloads,
# unmount, upload what they wrote down.
#
#   client.sh TARGET write|read
set -uo pipefail
target=$1 phase=$2
cd "$(dirname "$0")/.." || exit 2
set -a
. ./env
. ./profile.env
set +a
. remote/targets.sh
export PATH=$PATH:/snap/bin
target_config "$target" || exit 2

mnt=/mnt/bench
dir=$mnt
out=results/$RUN_ID/$target/client
cache=/mnt/gp3/mountpoint-cache
mkdir -p $mnt "$out"

case $mount in
gp3)
    dir=/mnt/gp3/$RUN_ID
    mounted=
    ;;
nfs4)
    mount -t nfs4 -o "$mount_opts" "$SERVER_IP:/" $mnt
    ;;
nfs3)
    mount -t nfs -o "$mount_opts" "$SERVER_IP:/" $mnt
    ;;
9p)
    modprobe 9p && mount -t 9p -o "$mount_opts" "$SERVER_IP" $mnt
    ;;
efs)
    mount -t nfs4 -o "$mount_opts" "$EFS_DNS:/" $mnt
    dir=$mnt/$RUN_ID
    # EFS charges for what is read and written: bounded by size, once.
    export SEQ_MB=$EFS_SEQ_MB MAX_IOS=$EFS_MAX_IOS REPEAT=1
    ;;
mountpoint)
    args=(--region "$REGION" --prefix "mountpoint/$RUN_ID-$target/" --allow-delete)
    if [ "$mount_opts" = cache ]; then
        # A read phase starts with nothing in the cache.
        rm -rf $cache
        mkdir -p $cache
        args+=(--cache $cache)
    fi
    mount-s3 "$BUCKET" $mnt "${args[@]}"
    ;;
esac
status=$?
if [ $status != 0 ]; then
    echo "mounting $target failed" >&2
    exit 1
fi
if [ "${mounted-yes}" = yes ]; then
    grep " $mnt " /proc/mounts | tee "$out/mount-$phase.txt"
fi

# ZeroFS with sync_writes wrote 8 MiB/s in the smoke run: a smaller file.
if [ "$target" = zerofs-nfs-sync ] && [ -n "${ZEROFS_SYNC_SEQ_MB:-}" ]; then
    export SEQ_MB=$ZEROFS_SYNC_SEQ_MB
fi
# Where every change waits for S3 a file takes as long whatever their
# number, so fewer are enough.
if [ -n "$waits" ] && [ -n "${SMALL_FILES_WHERE_WAITS:-}" ]; then
    export SMALL_FILES=$SMALL_FILES_WHERE_WAITS
fi
BENCH_WAITS=$waits remote/workloads.sh "$phase" "$dir" "$out" "$can"
status=$?

if [ "${mounted-yes}" = yes ]; then
    case $mount in
    nfs4 | nfs3 | efs) cp /proc/self/mountstats "$out/mountstats-$phase.txt" ;;
    esac
    # What the comparison left on a file system that is kept is removed.
    if [ "$phase" = read ] && [ "$mount" = efs ]; then
        rm -rf "$dir"
    fi
    umount $mnt || status=1
elif [ "$phase" = read ]; then
    rm -rf "$dir"
fi
aws s3 sync --only-show-errors "$out" "s3://$BUCKET/results/$RUN_ID/$target/client/"
aws s3 cp --only-show-errors "results/$RUN_ID/versions-client.txt" "s3://$BUCKET/results/$RUN_ID/"
exit $status
