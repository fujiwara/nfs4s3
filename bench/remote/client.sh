#!/bin/bash
# One phase of one target, as root on the client: mount, run the workloads,
# unmount, upload what they wrote down. For a target that the server mounts
# itself through FUSE it runs on the server, and mounts nothing.
#
#   client.sh TARGET PHASE [last]
#
# PHASE is one of workloads.sh. With "last", what the target left on a file
# system that outlives the run is removed.
set -uo pipefail
target=$1 phase=$2 last=${3:-}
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

# mounted is yes for what this script mounts and unmounts, server for what
# the server mounted, and empty for a directory of a local volume.
mounted=yes
case $mount in
gp3)
    dir=/mnt/gp3/$RUN_ID
    mounted=
    ;;
fuse)
    mounted=server
    mountpoint -q $mnt
    ;;
nfs4)
    mount -t nfs4 -o "$mount_opts" "$SERVER_IP:/" $mnt
    ;;
helper)
    # /sbin/mount.nfs4s3, see install.sh. The certificate of the server is
    # its own, see server.sh.
    mount -t nfs4s3 -o "$mount_opts,tlsinsecure" "$SERVER_IP:/" $mnt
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
        # Every phase starts with nothing in the cache.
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
if [ -n "$mounted" ]; then
    grep " $mnt " /proc/mounts | tee "$out/mount-$phase.txt"
fi
# With another version the client copies by reading and writing, and says
# nothing.
if [ "$phase" = v42 ] && ! grep -q 'vers=4\.2' "$out/mount-$phase.txt" 2>/dev/null; then
    echo "the phase v42 needs a mount with vers=4.2, which $target is not" >&2
    umount $mnt
    exit 1
fi

# Where every change waits for S3 a file takes as long whatever their
# number, so fewer are enough.
if [ -n "$waits" ] && [ -n "${SMALL_FILES_WHERE_WAITS:-}" ]; then
    export SMALL_FILES=$SMALL_FILES_WHERE_WAITS
fi
BENCH_WAITS=$waits remote/workloads.sh "$phase" "$dir" "$out" "$can"
status=$?

if [ "$mounted" = yes ]; then
    case $mount in
    nfs4 | nfs3 | efs | helper) cp /proc/self/mountstats "$out/mountstats-$phase.txt" ;;
    esac
    # What the process of the mount helper cost the client in this phase: its
    # CPU time and its memory (KiB).
    if [ "$mount" = helper ]; then
        ps -o cputime=,rss= -C mount.nfs4s3 | tee "$out/helper-$phase.txt"
    fi
    # What the comparison left on a file system that is kept is removed.
    if [ -n "$last" ] && [ "$mount" = efs ]; then
        rm -rf "$dir"
    fi
    umount $mnt || status=1
elif [ -z "$mounted" ] && [ -n "$last" ]; then
    rm -rf "$dir"
fi
aws s3 sync --only-show-errors "$out" "s3://$BUCKET/results/$RUN_ID/$target/client/"
if [ -f "results/$RUN_ID/versions-client.txt" ]; then
    aws s3 cp --only-show-errors "results/$RUN_ID/versions-client.txt" "s3://$BUCKET/results/$RUN_ID/"
fi
exit $status
