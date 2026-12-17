#!/bin/bash
# Runs inside the virtual machine of linux-client-test.sh, as root: a few
# fio jobs that write, each for FIO_SECONDS, to tell where the time of a
# WRITE goes. With MARK_URL set, it fetches $MARK_URL?name=<job> after every
# job, for a receiver of the metrics that notes what a job added.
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
mount -t nfs4 -o "vers=4.1,port=$NFS_PORT,hard,timeo=600" 10.0.2.2:/ $mnt
grep nfs4 /proc/mounts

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
    fio --directory=$mnt --refill_buffers --group_reporting --name="$name" "$@" |
        grep -E '^ +(read|write): | +(clat|lat) .*avg=|^ +sync .*avg=' || true
    mark "$name"
}

mark setup
# Sequential, buffered: the client sends UNSTABLE writes and a COMMIT.
job seq-write --rw=write --bs=1M --size=256M --end_fsync=1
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

umount $mnt
echo "fio test passed"
