#!/bin/bash
# Runs inside the virtual machine of linux-client-test.sh, as root: fio jobs
# on a file that is larger than the memory cache of the server, as the files
# of the benchmark on EC2 are. It tells how fast data comes from S3 and from
# the cache, what random writes all over a large file cost, and how long
# the server takes to start after them. The server is restarted before the
# reads that are to come from S3, which empties its cache.
#
# To see what the benchmark on EC2 saw, give the server an S3 as slow as a
# real one:
#
#   GUEST_SCRIPT=scripts/linux-client-fio-large.sh \
#   S3FAULT_ARGS="-delay-reply 40ms" SERVE_ARGS="--async all --cache-disk 4GiB" \
#   RESTART_SIGNAL=TERM scripts/linux-client-test.sh
#
# With --async, RESTART_SIGNAL=TERM is needed: a server that is killed loses
# the end of the file that was just written.
#
# FILE_MB is the size of the file (default 1024), FIO_SECONDS the time of a
# job that runs for a time (default 20).
set -euo pipefail
echo NFS4S3-TEST-BEGIN
uname -r

export DEBIAN_FRONTEND=noninteractive
# A mirror that is being updated fails for a moment.
for try in 1 2 3 4 5; do
    if apt-get update -qq && apt-get install -y -qq nfs-common fio curl >/dev/null; then
        break
    fi
    test $try != 5
    sleep 20
done

mnt=/mnt/nfs
mkdir -p $mnt
mount -t nfs4 -o "vers=$NFS_VERS,port=$NFS_PORT,hard,timeo=600" 10.0.2.2:/ $mnt

size=${FILE_MB:-1024}
seconds=${FIO_SECONDS:-20}

job() {
    local name=$1
    shift
    echo "--- $name ---"
    echo 3 >/proc/sys/vm/drop_caches
    # A job names its file relative to the directory: fio puts the two
    # together, and with a full path would make a new file under $mnt/mnt.
    fio --directory=$mnt --group_reporting --name="$name" "$@" |
        grep -E '^ +(read|write): | +lat .*avg=|^ +sync .*avg=|^ +\| *99.00th' || true
}

# cold makes the next reads come from S3, and says how long the server took
# to come back.
cold() {
    sync -f $mnt
    local start
    start=$(date +%s.%N)
    curl --fail --silent --show-error "http://10.0.2.2:$HTTP_PORT/restart"
    echo "restart: $(echo "$(date +%s.%N) $start" | awk '{ printf "%.1f", $1 - $2 }') s"
}

echo "--- write ---"
fio --directory=$mnt --refill_buffers --name=one --rw=write --bs=1M --size="${size}M" --end_fsync=1 >/dev/null
fio --directory=$mnt --refill_buffers --name=four --rw=write --bs=1M --size="$((size / 4))M" --numjobs=4 --end_fsync=1 >/dev/null

one=one.0.0
cold
job seq-read-j1-s3 --filename=$one --rw=read --bs=1M --size="${size}M"
job seq-read-j1-cache --filename=$one --rw=read --bs=1M --size="${size}M"
random="--filename=$one --rw=randread --size=${size}M --direct=1 --ioengine=libaio --time_based --runtime=$seconds"
# shellcheck disable=SC2086
job rand-read-4k-qd16-cache $random --bs=4k --iodepth=16
# shellcheck disable=SC2086
job rand-read-64k-qd16-cache $random --bs=64k --iodepth=16
# shellcheck disable=SC2086
job rand-read-4k-qd1-cache $random --bs=4k --iodepth=1
cold
# The name of the job is that of the files written above.
job four --rw=read --bs=1M --size="$((size / 4))M" --numjobs=4
cold
# shellcheck disable=SC2086
job rand-read-4k-qd16-s3 $random --bs=4k --iodepth=16

# Random writes all over the file: every flush cuts extents in many places.
random="--filename=$one --rw=randwrite --bs=4k --size=${size}M --time_based --runtime=$seconds"
# shellcheck disable=SC2086
job rand-write-buffered $random --end_fsync=1
# shellcheck disable=SC2086
job rand-write-fsync-j1 $random --fsync=1
# shellcheck disable=SC2086
job rand-write-fsync-j16 $random --fsync=1 --numjobs=16
echo "--- after the writes ---"
cold
job seq-read-j1-after-writes --filename=$one --rw=read --bs=1M --size="${size}M"

# Every job must have used the files that were laid out for it.
if [ -e $mnt/mnt ]; then
    echo "a fio job made its own file under $mnt/mnt"
    exit 1
fi
umount $mnt
echo "fio test passed"
