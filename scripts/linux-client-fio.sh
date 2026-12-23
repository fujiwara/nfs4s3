#!/bin/bash
# Runs inside the virtual machine of linux-client-test.sh, as root: a few
# fio jobs that write, each for FIO_SECONDS, to tell where the time of a
# WRITE goes. With MARK_URL set, it fetches $MARK_URL?name=<job> after every
# job, for a receiver of the metrics that notes what a job added.
#
# It mounts the server of the test over NFSv4.1. For another server, set
# MOUNT_TYPE and MOUNT_OPTIONS (and MOUNT_SOURCE, by default 10.0.2.2:/, and
# MOUNT_PACKAGES for what the mount needs installed, with %r for the release
# of the kernel).
set -euo pipefail
echo NFS4S3-TEST-BEGIN
uname -r

export DEBIAN_FRONTEND=noninteractive
packages=${MOUNT_PACKAGES:-}
# A mirror that is being updated fails for a moment.
for try in 1 2 3 4 5; do
    # shellcheck disable=SC2086
    if apt-get update -qq && apt-get install -y -qq nfs-common fio curl ${packages//%r/$(uname -r)} >/dev/null; then
        break
    fi
    test $try != 5
    sleep 20
done

mnt=/mnt/nfs
mkdir -p $mnt
mount -t "${MOUNT_TYPE:-nfs4}" -o "${MOUNT_OPTIONS:-vers=4.1,port=$NFS_PORT,hard,timeo=600}" "${MOUNT_SOURCE:-10.0.2.2:/}" $mnt
grep " $mnt " /proc/mounts

seconds=${FIO_SECONDS:-30}

mark() {
    # Let the server send the last of its metrics first.
    sleep "${MARK_WAIT:-3}"
    if [ -n "${MARK_URL:-}" ]; then
        curl --fail --silent --show-error "$MARK_URL?name=$1"
    fi
}

job() {
    local name=$1
    shift
    echo "--- $name ---"
    # What comes before the first --name holds for every job of the run.
    # A job names its file relative to the directory: fio puts the two
    # together, and with a full path would make a new file under $mnt/mnt.
    fio --directory=$mnt --refill_buffers --group_reporting --name="$name" "$@" |
        grep -E '^ +(read|write): | +(clat|lat) .*avg=|^ +sync .*avg=' || true
    mark "$name"
}

mark setup
# Sequential, buffered: the client sends UNSTABLE writes and a COMMIT.
job seq-write --rw=write --bs=1M --size=256M --end_fsync=1
# The file just written, read back by a client that has none of it. The
# server was not restarted, so what it kept of the file helps it.
echo 3 >/proc/sys/vm/drop_caches
job seq-read --filename=seq-write.0.0 --rw=read --bs=1M --size=256M
echo 3 >/proc/sys/vm/drop_caches
job rand-read --filename=seq-write.0.0 --rw=randread --bs=4k --size=256M --direct=1 --time_based --runtime="$seconds"
job rand-read-16 --filename=seq-write.0.0 --rw=randread --bs=4k --size=256M --direct=1 --time_based --runtime="$seconds" --numjobs=16
# Random, buffered: UNSTABLE writes while the server flushes in the background.
job rand-buffered --rw=randwrite --bs=4k --size=64M --time_based --runtime="$seconds" --end_fsync=1
# Random with an fsync after every write: each waits for the object store.
job rand-fsync-1 --rw=randwrite --bs=4k --size=64M --time_based --runtime="$seconds" --fsync=1
job rand-fsync-16 --rw=randwrite --bs=4k --size=16M --time_based --runtime="$seconds" --fsync=1 --numjobs=16
# Opened with O_SYNC: the client sends FILE_SYNC writes.
job rand-osync --rw=randwrite --bs=4k --size=64M --time_based --runtime="$seconds" --sync=1
# Two files, one written with fsync and one buffered: do they wait for each other?
job mixed --rw=randwrite --bs=4k --size=64M --time_based --runtime="$seconds" \
    --name=mixed-fsync --rw=randwrite --bs=4k --size=64M --time_based --runtime="$seconds" --fsync=1

# Small files: 1,000 of 4 KiB in one directory, created and synced, then
# listed with their attributes by a client that knows none, then removed.
echo "--- small files ---"
mkdir $mnt/small
TIMEFORMAT='%R s'
echo -n "create and sync: "
time (fio --name=small --directory=$mnt/small --rw=write --bs=4k --filesize=4k --nrfiles=1000 --openfiles=16 >/dev/null && sync -f $mnt/small)
echo 3 >/proc/sys/vm/drop_caches
echo -n "list with attributes: "
time (ls -l $mnt/small >/dev/null)
echo -n "remove and sync: "
time (rm -r $mnt/small && sync -f $mnt)
mark small-files

# Every job must have used the files that were laid out for it.
if [ -e $mnt/mnt ]; then
    echo "a fio job made its own file under $mnt/mnt"
    exit 1
fi
umount $mnt
echo "fio test passed"
