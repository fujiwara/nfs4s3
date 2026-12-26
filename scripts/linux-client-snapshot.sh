#!/bin/bash
# Runs inside the virtual machine of linux-client-test.sh, as root: a server
# of its own serves a file system through NFS, and a second one a snapshot
# of it. One client mounts both, reads the files as they were from the
# snapshot while it changes the file system, and copies a file back.
set -euxo pipefail
echo NFS4S3-TEST-BEGIN
uname -r

. /root/lib.sh
packages nfs curl

# listening PORT PID waits until the server with that process listens.
listening() {
    local _
    for _ in $(seq 300); do
        if (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; then
            return 0
        fi
        kill -0 "$2"
        sleep 0.1
    done
    return 1
}
# No caching of attributes and names: what changed shows at once.
mount_port() {
    mkdir -p "$2"
    mount -t nfs4 -o "vers=$NFS_VERS,port=$1,hard,timeo=600,actimeo=0,lookupcache=none" 127.0.0.1:/ "$2"
}

guest_server snap --listen 127.0.0.1:2050 --admin-listen 127.0.0.1:9090 --no-root-squash --gc-grace 0s
listening 2050 "$guest_server_pid"
mount_port 2050 /mnt/fs

head -c 3000000 /dev/urandom >/root/big
cp /root/big /mnt/fs/big
echo before >/mnt/fs/state
mkdir /mnt/fs/dir
echo kept >/mnt/fs/dir/kept
sync -f /mnt/fs
snapshot=$(/root/nfs4s3 snapshot create --admin 127.0.0.1:9090 --name client)
echo after >/mnt/fs/state
rm /mnt/fs/big /mnt/fs/dir/kept
echo new >/mnt/fs/new
sync -f /mnt/fs

# The snapshot, served beside the file system and mounted by the same
# client.
"${guest_server_common[@]}" serve --snapshot "$snapshot" --listen 127.0.0.1:2051 --no-root-squash >/root/server-view.log 2>&1 &
view_pid=$!
listening 2051 "$view_pid" || { cat /root/server-view.log; exit 1; }
mount_port 2051 /mnt/snap
grep nfs4 /proc/mounts

check_both() {
    test "$(cat /mnt/snap/state)" = before
    test "$(cat /mnt/fs/state)" = after
    cmp /root/big /mnt/snap/big
    test "$(cat /mnt/snap/dir/kept)" = kept
    test ! -e /mnt/snap/new
    test "$(cat /mnt/fs/new)" = new
    test ! -e /mnt/fs/dir/kept
    for change in "touch /mnt/snap/more" "rm /mnt/snap/state" "mkdir /mnt/snap/made" "truncate -s 0 /mnt/snap/big"; do
        if $change 2>/tmp/change.err; then
            echo "$change succeeded in a snapshot" >&2
            exit 1
        fi
        grep -q "Read-only file system" /tmp/change.err
    done
}
check_both
# Two file systems to the client.
test "$(stat -c %d /mnt/fs)" != "$(stat -c %d /mnt/snap)"

# A file comes back from the snapshot, and the file system goes on.
cp /mnt/snap/big /mnt/fs/big
cp /mnt/snap/dir/kept /mnt/fs/dir/kept
sync -f /mnt/fs
cmp /root/big /mnt/fs/big
test "$(cat /mnt/fs/dir/kept)" = kept
echo later >/mnt/fs/state
test "$(cat /mnt/snap/state)" = before

# Mounted in the other order.
umount /mnt/fs /mnt/snap
mount_port 2051 /mnt/snap
mount_port 2050 /mnt/fs
test "$(cat /mnt/fs/state)" = later
echo after >/mnt/fs/state
rm /mnt/fs/dir/kept
check_both
cmp /root/big /mnt/fs/big

# The server of the snapshot starts again while it is mounted: the client
# goes on, on what was loaded.
kill "$view_pid"
wait "$view_pid"
"${guest_server_common[@]}" serve --snapshot "$snapshot" --listen 127.0.0.1:2051 --no-root-squash >>/root/server-view.log 2>&1 &
view_pid=$!
listening 2051 "$view_pid" || { cat /root/server-view.log; exit 1; }
check_both
test "$(grep -c "loaded the metadata of the snapshot" /root/server-view.log)" = 1

umount /mnt/snap
kill "$view_pid"
wait "$view_pid"

# A snapshot that is deleted while it is mounted: once the garbage
# collection has run, what only the snapshot had is still listed, reading it
# fails, and the rest of the mount goes on.
head -c 2000000 /dev/urandom >/root/doomed
cp /root/doomed /mnt/fs/doomed
sync -f /mnt/fs
doomed=$(/root/nfs4s3 snapshot create --admin 127.0.0.1:9090 --name doomed)
rm /mnt/fs/doomed
sync -f /mnt/fs
"${guest_server_common[@]}" serve --snapshot "$doomed" --listen 127.0.0.1:2052 --no-root-squash >/root/server-doomed.log 2>&1 &
view_pid=$!
listening 2052 "$view_pid" || { cat /root/server-doomed.log; exit 1; }
mount_port 2052 /mnt/doomed
/root/nfs4s3 snapshot delete --admin 127.0.0.1:9090 "$doomed"
for _ in 1 2 3; do
    curl -fsS -X POST http://127.0.0.1:9090/gc
done
test "$(stat -c %s /mnt/doomed/doomed)" = 2000000
if timeout 120 cat /mnt/doomed/doomed >/dev/null 2>/tmp/read.err; then
    echo "the data of a deleted snapshot was read" >&2
    exit 1
fi
cat /tmp/read.err
grep -q "Input/output error" /tmp/read.err
cmp /root/big /mnt/doomed/big
test "$(cat /mnt/doomed/state)" = after
kill -0 "$view_pid"
grep "operation failed.*object not found" /root/server-doomed.log | tail -n 1
umount /mnt/doomed /mnt/fs
kill "$view_pid"
wait "$view_pid"
guest_server_stop
echo NFS4S3-TEST-DONE
