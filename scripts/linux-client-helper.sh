#!/bin/bash
# Runs inside the virtual machine of linux-client-test.sh, as root, with
# MOUNT_HELPER: mounts the server of examples/mount-helper with its mount
# helper, several times at once with what each mount asks for.
set -euxo pipefail
echo NFS4S3-TEST-BEGIN
uname -r

. /root/lib.sh
packages nfs curl

curl --fail --silent --show-error --output /sbin/mount.nfs4s3 "http://10.0.2.2:$HTTP_PORT/mount.nfs4s3"
chmod 755 /sbin/mount.nfs4s3
curl --fail --silent --show-error --output /root/ca.pem "http://10.0.2.2:$HTTP_PORT/helper-ca.pem"

# The server is reached by an address, and its certificate is for a name.
tls="tlsport=$HELPER_PORT,tlsname=nfs4s3.test,cafile=/root/ca.pem"
# No caching of attributes and names: what another mount did shows at once.
nfs="vers=$NFS_VERS,hard,timeo=600,actimeo=0,lookupcache=none"
mkdir -p /mnt/plain /mnt/user /mnt/ro /mnt/all /mnt/names "/mnt/with space" /mnt/refused

tunnels() {
    pgrep -c -x mount.nfs4s3 || true
}
# wait_tunnels N: the tunnel of a mount ends by itself when the file system
# is unmounted, at its next look at the table of mounts.
wait_tunnels() {
    for _ in $(seq 120); do
        if [ "$(tunnels)" = "$1" ]; then
            return
        fi
        sleep 1
    done
    echo "$(tunnels) tunnels are left, want $1" >&2
    ps -ef | grep mount.nfs4s3 >&2
    exit 1
}

# Without a user, a request acts as who the client says: root is nobody
# to the server, which was started without --no-root-squash.
mount -t nfs4s3 -o "$tls,$nfs" 10.0.2.2:/ /mnt/plain
echo plain >/mnt/plain/plain
test "$(stat -c %u:%g /mnt/plain/plain)" = 65534:65534
mkdir -m 755 /mnt/plain/sub
echo below >/mnt/plain/sub/below

# With a user, every request acts as it, whoever asks on the client.
mount -t nfs4s3 -o "$tls,$nfs,uid=1000,gid=1000,groups=7:8" 10.0.2.2:/ /mnt/user
echo user >/mnt/user/user
test "$(stat -c %u:%g /mnt/user/user)" = 1000:1000
test "$(cat /mnt/user/plain)" = plain
# The directory is of nobody and not writable for others.
if sh -c 'echo no >/mnt/user/sub/no' 2>/dev/null; then
    echo "the user of a mount wrote where it may not" >&2
    exit 1
fi

# Read-only for the client, which refuses a change itself, and for the
# server, which logs that it was asked.
mount -t nfs4s3 -o "$tls,$nfs,ro" 10.0.2.2:/ /mnt/ro
test "$(cat /mnt/ro/user)" = user
if touch /mnt/ro/no 2>/dev/null; then
    echo "a read-only mount wrote" >&2
    exit 1
fi

# What waits for S3 is the server's to do; here the mounts work, and the
# server logs what they asked for, which the test looks at afterwards.
mount -t nfs4s3 -o "$tls,$nfs,async=all,uid=1000,gid=1000" 10.0.2.2:/ /mnt/all
dd if=/dev/urandom of=/mnt/all/data bs=1M count=8 conv=fsync
mount -t nfs4s3 -o "$tls,$nfs,async=namespace" 10.0.2.2:/sub /mnt/names
test "$(cat /mnt/names/below)" = below
mkdir /mnt/names/tree
for i in $(seq 50); do echo "$i" >/mnt/names/tree/$i; done
cmp /mnt/all/data /mnt/plain/data
test "$(ls /mnt/plain/sub/tree | wc -l)" = 50

# As a line of fstab, at a directory with a space in its name.
echo "10.0.2.2:/ /mnt/with\\040space nfs4s3 $tls,$nfs,uid=1000,gid=1000,noauto 0 0" >>/etc/fstab
mount "/mnt/with space"
test "$(cat "/mnt/with space/user")" = user

# Two mounts that ask for the same are one client to the server, and the
# client of the kernel may use the connection of the first for both: the
# tunnel of the first stays while either is mounted.
mkdir -p /mnt/same1 /mnt/same2
mount -t nfs4s3 -o "$tls,$nfs,uid=2000,gid=2000" 10.0.2.2:/ /mnt/same1
mount -t nfs4s3 -o "$tls,$nfs,uid=2000,gid=2000" 10.0.2.2:/sub /mnt/same2
echo same >/mnt/same1/same
# Whether it does shows in the ports.
grep -o '^[^ ]* /mnt/same[12] \|port=[0-9]*' /proc/mounts | grep -A1 same
umount /mnt/same1
test "$(cat /mnt/same2/below)" = below
# Longer than the tunnels take to look at the table of mounts.
sleep 12
test "$(cat /mnt/same2/tree/7)" = 7
test "$(stat -c %u /mnt/plain/same)" = 2000
umount /mnt/same2

grep nfs4 /proc/mounts
test "$(grep -c ' nfs4 ' /proc/mounts)" = 6

# What the helper refuses itself, and what fails before anything is
# mounted: a server whose certificate is for another name, and one that is
# not there. Nothing is mounted and no tunnel is left.
for bad in "$tls,async=some" "$tls,uid=1000" "$tls,port=2049" \
    "tlsport=$HELPER_PORT,tlsname=other.test,cafile=/root/ca.pem" \
    "tlsport=$HELPER_PORT,tlsname=nfs4s3.test" \
    "tlsport=1,tlsname=nfs4s3.test,cafile=/root/ca.pem"; do
    if timeout 120 mount -t nfs4s3 -o "$bad" 10.0.2.2:/ /mnt/refused 2>/tmp/refused.err; then
        echo "mounted with $bad" >&2
        exit 1
    fi
    cat /tmp/refused.err
    grep -q "mount.nfs4s3:" /tmp/refused.err
done
if grep -q /mnt/refused /proc/mounts; then
    echo "a mount that was refused is there" >&2
    exit 1
fi

# Without checking the certificate, and with several connections, as the
# benchmark mounts (bench/remote/client.sh).
mount -t nfs4s3 -o "tlsport=$HELPER_PORT,tlsinsecure,$nfs,nconnect=4,uid=3000,gid=3000" 10.0.2.2:/ /mnt/refused
test "$(cat /mnt/refused/user)" = user
echo unchecked >/mnt/refused/unchecked
test "$(stat -c %u /mnt/plain/unchecked)" = 3000
umount /mnt/refused

# Unmounted as any file system, and the tunnels end by themselves: those
# of the mounts that are gone, and not the others.
umount /mnt/plain /mnt/ro /mnt/all
wait_tunnels 3
test "$(cat /mnt/user/user)" = user
echo more >/mnt/user/more
umount /mnt/user /mnt/names "/mnt/with space"
wait_tunnels 0
echo NFS4S3-TEST-DONE
