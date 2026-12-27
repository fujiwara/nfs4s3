#!/bin/bash
# The server with a FUSE mount inside a container: it mounts where the
# container has the device /dev/fuse and the capability to mount, programs
# of the container use the mount, also those of another user, and the mount
# goes with the server. A snapshot is made while the mount is in use, is
# mounted beside it, read-only, and the file system is put back to it. Then
# it is told to count what is used, and a user is held to a quota.
# Without the capability the server ends with an error.
#
# Needs docker, and the network for the package of fusermount3.
#
#   IMAGE  the image of the container, by default ubuntu:24.04
set -euo pipefail
cd "$(dirname "$0")/.."
root=$PWD
cache=$root/.cache/fuse-container
mkdir -p "$cache"
work=$(mktemp -d "$cache/run.XXXXXX")
image=${IMAGE:-ubuntu:24.04}
s3_container=
c=
containers=()
cleanup() {
    for c in "${containers[@]}"; do
        docker rm --force "$c" >/dev/null 2>&1 || true
    done
    if [ -n "$s3_container" ]; then
        docker rm --force "$s3_container" >/dev/null 2>&1 || true
    fi
    rm -rf "$work"
}
trap cleanup EXIT
. "$root/scripts/lib-test-server.sh"

# The container need not have the libraries of this host.
CGO_ENABLED=0 go build -o "$work/nfs4s3" ./cmd/nfs4s3
start_s3
"$work/nfs4s3" --bucket "$s3_bucket" --fs-id "$s3_fs_id" "${s3_args[@]}" init --root-mode 1777

# container ARGS... starts a container that reaches the S3 server of the
# test as its own host, with fusermount3 in it, and leaves its name in c.
container() {
    c=$(docker run --detach --rm --network "container:$s3_container" "$@" \
        --env AWS_ACCESS_KEY_ID --env AWS_SECRET_ACCESS_KEY --env AWS_REGION \
        --volume "$work/nfs4s3:/usr/local/bin/nfs4s3:ro" "$image" sleep 3600)
    containers+=("$c")
    docker exec "$c" bash -c 'apt-get update -qq >/dev/null && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq fuse3 >/dev/null'
}
cli="nfs4s3 --bucket $s3_bucket --fs-id $s3_fs_id --endpoint http://127.0.0.1:7070 --path-style --dir /var/lib/nfs4s3 --log-format text"
serve="$cli serve --fuse-mount /mnt/fs"

echo "--- with the device and the capability ---"
# Where AppArmor confines containers, its profile for them forbids mounting.
container --device /dev/fuse --cap-add SYS_ADMIN --security-opt apparmor=unconfined
docker exec --env SERVE="$serve" --env CLI="$cli" "$c" bash -euxc '
mkdir -p /mnt/fs
$SERVE >/tmp/server.log 2>&1 &
pid=$!
for _ in $(seq 300); do
    grep -q " /mnt/fs fuse" /proc/mounts && break
    kill -0 $pid
    sleep 0.1
done
grep " /mnt/fs fuse" /proc/mounts || { cat /tmp/server.log; exit 1; }

echo hello >/mnt/fs/file
mkdir /mnt/fs/dir
mv /mnt/fs/file /mnt/fs/dir/moved
test "$(cat /mnt/fs/dir/moved)" = hello
head -c 5000000 /dev/urandom >/tmp/big
cp /tmp/big /mnt/fs/big
cmp /tmp/big /mnt/fs/big
# Another user of the container: the server is root there, and lets others in.
setpriv --reuid 1000 --regid 1000 --clear-groups bash -euxc "
    echo mine >/mnt/fs/mine
    test \"\$(cat /mnt/fs/dir/moved)\" = hello
    test \"\$(stat -c %u:%g /mnt/fs/mine)\" = 1000:1000
    if echo x >/mnt/fs/dir/moved; then exit 1; fi
"

# The mount goes with the server, and what was written is there again.
kill $pid
wait $pid
if grep " /mnt/fs " /proc/mounts; then exit 1; fi
test -z "$(ls -A /mnt/fs)"
$SERVE >>/tmp/server.log 2>&1 &
pid=$!
for _ in $(seq 300); do
    grep -q " /mnt/fs fuse" /proc/mounts && break
    kill -0 $pid
    sleep 0.1
done
cmp /tmp/big /mnt/fs/big
test "$(cat /mnt/fs/mine)" = mine
kill $pid
wait $pid

# A snapshot has what programs wrote and synced before it, and the file
# system is put back to it.
$SERVE --admin-listen 127.0.0.1:9090 --gc-grace 0s >>/tmp/server.log 2>&1 &
pid=$!
for _ in $(seq 300); do
    grep -q " /mnt/fs fuse" /proc/mounts && break
    kill -0 $pid
    sleep 0.1
done
echo before >/mnt/fs/state
sync -f /mnt/fs
snapshot=$(nfs4s3 snapshot create --admin 127.0.0.1:9090 --name container)
echo after >/mnt/fs/state
rm /mnt/fs/big
echo new >/mnt/fs/new
sync -f /mnt/fs
$CLI snapshot list | tee /tmp/snapshots
grep -q "^$snapshot .* complete .* container\$" /tmp/snapshots
# The snapshot is mounted beside the file system, which goes on: it has the
# files as they were, takes no change, and a file is copied back from it.
mkdir -p /mnt/snap
$CLI serve --snapshot "$snapshot" --fuse-mount /mnt/snap >/tmp/snapshot.log 2>&1 &
snap_pid=$!
for _ in $(seq 300); do
    grep -q " /mnt/snap fuse" /proc/mounts && break
    kill -0 $snap_pid || { cat /tmp/snapshot.log; exit 1; }
    sleep 0.1
done
grep " /mnt/snap fuse[^ ]* ro," /proc/mounts
test "$(cat /mnt/snap/state)" = before
cmp /tmp/big /mnt/snap/big
test ! -e /mnt/snap/new
if echo x >/mnt/snap/state; then exit 1; fi
if touch /mnt/snap/made; then exit 1; fi
if rm /mnt/snap/big; then exit 1; fi
test "$(cat /mnt/fs/state)" = after
cp /mnt/snap/big /mnt/fs/big
cmp /tmp/big /mnt/fs/big
echo more >/mnt/fs/more
sync -f /mnt/fs
kill $snap_pid
wait $snap_pid
if grep " /mnt/snap " /proc/mounts; then exit 1; fi
# Served again, from what was loaded.
$CLI serve --snapshot "$snapshot" --fuse-mount /mnt/snap >>/tmp/snapshot.log 2>&1 &
snap_pid=$!
for _ in $(seq 300); do
    grep -q " /mnt/snap fuse" /proc/mounts && break
    kill -0 $snap_pid || { cat /tmp/snapshot.log; exit 1; }
    sleep 0.1
done
test "$(cat /mnt/snap/state)" = before
kill $snap_pid
wait $snap_pid
test "$(grep -c "loaded the metadata of the snapshot" /tmp/snapshot.log)" = 1

# A snapshot that is deleted while it is mounted: once the garbage
# collection has run, what only the snapshot had is still listed, reading it
# fails, and the rest of the mount goes on.
head -c 2000000 /dev/urandom >/tmp/doomed
cp /tmp/doomed /mnt/fs/doomed
sync -f /mnt/fs
doomed=$(nfs4s3 snapshot create --admin 127.0.0.1:9090 --name doomed)
rm /mnt/fs/doomed
sync -f /mnt/fs
mkdir -p /mnt/doomed
$CLI serve --snapshot "$doomed" --fuse-mount /mnt/doomed >/tmp/doomed.log 2>&1 &
snap_pid=$!
for _ in $(seq 300); do
    grep -q " /mnt/doomed fuse" /proc/mounts && break
    kill -0 $snap_pid || { cat /tmp/doomed.log; exit 1; }
    sleep 0.1
done
nfs4s3 snapshot delete --admin 127.0.0.1:9090 "$doomed"
for _ in 1 2 3; do
    exec 3<>/dev/tcp/127.0.0.1/9090
    printf "POST /gc HTTP/1.0\r\n\r\n" >&3
    cat <&3
    exec 3<&-
done
test "$(stat -c %s /mnt/doomed/doomed)" = 2000000
if timeout 60 cat /mnt/doomed/doomed >/dev/null 2>/tmp/read.err; then exit 1; fi
cat /tmp/read.err
grep -q "Input/output error" /tmp/read.err
cmp /tmp/big /mnt/doomed/big
test "$(cat /mnt/doomed/state)" = after
kill -0 $snap_pid
grep "operation failed.*object not found" /tmp/doomed.log | tail -n 1
kill $snap_pid
wait $snap_pid

# Not while the server has the file system.
if $CLI snapshot restore --replace "$snapshot"; then exit 1; fi
kill $pid
wait $pid
$CLI snapshot restore --replace "$snapshot"
$SERVE >>/tmp/server.log 2>&1 &
pid=$!
for _ in $(seq 300); do
    grep -q " /mnt/fs fuse" /proc/mounts && break
    kill -0 $pid
    sleep 0.1
done
test "$(cat /mnt/fs/state)" = before
cmp /tmp/big /mnt/fs/big
test ! -e /mnt/fs/new
echo again >/mnt/fs/state
kill $pid
wait $pid

# Quotas: the file system is told to count what is used, with no server on
# it, and a user of the container is limited from then on.
$CLI quota init
$SERVE --admin-listen 127.0.0.1:9090 >>/tmp/server.log 2>&1 &
pid=$!
for _ in $(seq 300); do
    grep -q " /mnt/fs fuse" /proc/mounts && break
    kill -0 $pid
    sleep 0.1
done
# The user has one file, of five bytes.
nfs4s3 quota set --admin 127.0.0.1:9090 user:1000 --bytes 1MiB --inodes 3
nfs4s3 quota list --admin 127.0.0.1:9090 | tee /tmp/quotas
grep -q "^user:1000  *5  *1048576  *1  *3 " /tmp/quotas
setpriv --reuid 1000 --regid 1000 --clear-groups bash -euxc "
    # What the quota leaves is the size of the file system to the user.
    test \"\$(stat -f -c \"%b %S %c\" /mnt/fs)\" = \"256 4096 3\"
    dd if=/dev/zero of=/mnt/fs/q1 bs=100k count=5 conv=fsync
    if dd if=/dev/zero of=/mnt/fs/q2 bs=100k count=8 conv=fsync 2>/tmp/q.err; then exit 1; fi
    cat /tmp/q.err
    grep -q \"Disk quota exceeded\" /tmp/q.err
    if touch /mnt/fs/q3 2>/tmp/q.err; then exit 1; fi
    grep -q \"Disk quota exceeded\" /tmp/q.err
    # What is removed can be written again.
    rm /mnt/fs/q2
    dd if=/dev/zero of=/mnt/fs/q3 bs=100k count=4 conv=fsync
"
# Others are not limited, and see the file system.
dd if=/dev/zero of=/mnt/fs/root bs=100k count=20 conv=fsync
test "$(stat -f -c "%b %S" /mnt/fs)" = "1125899906580480 4096"
df -h /mnt/fs
nfs4s3 quota delete --admin 127.0.0.1:9090 user:1000
setpriv --reuid 1000 --regid 1000 --clear-groups dd if=/dev/zero of=/mnt/fs/q4 bs=100k count=20 conv=fsync
# How fast the user may go: 20 operations in a second, and a second of them
# to begin with. 60 names that the kernel has not asked for before are 60
# operations at least, so they take two seconds, and are not refused.
nfs4s3 quota set --admin 127.0.0.1:9090 user:1000 --ops-rate 20
nfs4s3 quota list --admin 127.0.0.1:9090 | tee /tmp/quotas
grep -q "^user:1000 .* 20\$" /tmp/quotas
began=$(date +%s%N)
setpriv --reuid 1000 --regid 1000 --clear-groups bash -euc "for i in \$(seq 60); do test ! -e /mnt/fs/none\$i; done"
took=$(( ($(date +%s%N) - began) / 1000000 ))
echo "60 lookups at 20 operations in a second took $took ms"
test "$took" -ge 1500
nfs4s3 quota set --admin 127.0.0.1:9090 user:1000 --ops-rate 0
nfs4s3 quota list --admin 127.0.0.1:9090
kill $pid
wait $pid
'

echo "--- without the capability ---"
container --device /dev/fuse
docker exec --env SERVE="$serve" "$c" bash -euxc '
mkdir -p /mnt/fs
if timeout 60 $SERVE >/tmp/server.log 2>&1; then
    echo "the server mounted without the capability to mount" >&2
    exit 1
fi
rc=$?
tail -n 3 /tmp/server.log
# Ended by itself, and not by the time limit.
test $rc -ne 124
if grep " /mnt/fs " /proc/mounts; then exit 1; fi
'

"$work/nfs4s3" --bucket "$s3_bucket" --fs-id "$s3_fs_id" "${s3_args[@]}" fsck --verify-data | tee "$work/fsck.log"
grep -q '^0 problems' "$work/fsck.log"
# The counts of the quotas are among what was checked.
grep -q 'subjects of the quotas' "$work/fsck.log"
echo "FUSE container test passed"
