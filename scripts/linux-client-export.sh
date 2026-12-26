#!/bin/bash
# Runs inside the virtual machine of linux-client-test.sh, as root, with
# EXPORT_SERVER: mounts NFS behind TLS, through stunnel, as clients whose
# certificates say what they get of one file system.
set -euxo pipefail
echo NFS4S3-TEST-BEGIN
uname -r

. /root/lib.sh
packages nfs curl python3 stunnel

mkdir -p /root/certs
for name in ca admin a a-ro b stranger; do
    curl --fail --silent --show-error --output /root/certs/$name.pem "http://10.0.2.2:$HTTP_PORT/certs/$name.pem"
done

# A tunnel for each client: the NFS client connects to a local port, and
# stunnel makes a TLS connection with the certificate of the client for
# each connection of it.
declare -A ports=([admin]=3001 [a]=3002 [a-ro]=3003 [b]=3004 [stranger]=3005)
for name in "${!ports[@]}"; do
    cat >/root/stunnel-$name.conf <<CONF
pid = /run/stunnel-$name.pid
[nfs]
client = yes
accept = 127.0.0.1:${ports[$name]}
connect = 10.0.2.2:$EXPORT_PORT
cert = /root/certs/$name.pem
CAfile = /root/certs/ca.pem
verifyChain = yes
CONF
    stunnel /root/stunnel-$name.conf
    mkdir -p /mnt/$name
done
# No caching of attributes and names: what another client did shows at once.
mount_as() {
    mount -t nfs4 -o "vers=$NFS_VERS,port=${ports[$1]},hard,timeo=600,actimeo=0,lookupcache=none" 127.0.0.1:/ /mnt/$1
}

# The client without limits sees the whole file system.
mount_as admin
test "$(ls -A /mnt/admin/tenants | sort | xargs)" = "a b"
echo secret >/mnt/admin/tenants/b/secret

# Two tenants at a time, from one host: each has its directory as the root,
# is its user whatever it says (root, here), and sees nothing of the other.
mount_as a
mount_as b
grep nfs4 /proc/mounts
test -z "$(ls -A /mnt/a)"
test "$(ls -A /mnt/b)" = secret
test "$(stat -c %i /mnt/a)" = "$(stat -c %i /mnt/admin/tenants/a)"
test "$(stat -c %i /mnt/b)" = "$(stat -c %i /mnt/admin/tenants/b)"
echo mine >/mnt/a/mine
echo theirs >/mnt/b/theirs
test "$(stat -c %u:%g /mnt/a/mine)" = 2001:2001
test "$(stat -c %u:%g /mnt/b/theirs)" = 2002:2002
test ! -e /mnt/a/secret
test ! -e /mnt/a/theirs
test ! -e /mnt/b/mine
# The file of root is not theirs to change.
if sh -c 'echo more >>/mnt/b/secret' 2>/dev/null; then
    echo "a tenant wrote to a file of root" >&2
    exit 1
fi
test "$(cat /mnt/admin/tenants/a/mine)" = mine
test "$(stat -c %u:%g /mnt/admin/tenants/b/theirs)" = 2002:2002

# The user of the tenant b has a quota of 8 MiB, which the server has from
# a limiter of its own. The tenant sees it as the size of its file system,
# and is told when it is used up; the others are not held to it.
test "$(df --output=size -B1 /mnt/b | tail -n 1 | xargs)" = 8388608
# Without a limit the size is 4 EiB less a gibibyte, which is no size.
test "$(df --output=size -B1 /mnt/a | tail -n 1 | xargs)" = 4611686017353646080
df -h /mnt/a /mnt/b
dd if=/dev/zero of=/mnt/b/fill bs=1M count=6 conv=fsync
if dd if=/dev/zero of=/mnt/b/over bs=1M count=4 conv=fsync 2>/tmp/quota.err; then
    echo "a tenant wrote more than its quota" >&2
    exit 1
fi
cat /tmp/quota.err
grep -q "Disk quota exceeded" /tmp/quota.err
df -B1 /mnt/b
rm /mnt/b/over
dd if=/dev/zero of=/mnt/b/fits bs=1M count=1 conv=fsync
rm /mnt/b/fill /mnt/b/fits
dd if=/dev/zero of=/mnt/a/large bs=1M count=12 conv=fsync
rm /mnt/a/large

# A client with a certificate that the server has no export for: its
# connection is closed, and the mount fails.
if timeout 120 mount -t nfs4 -o "vers=$NFS_VERS,port=${ports[stranger]},soft,timeo=50,retrans=1,retry=0" 127.0.0.1:/ /mnt/stranger; then
    echo "a client without an export has mounted" >&2
    exit 1
fi
if grep -q /mnt/stranger /proc/mounts; then
    echo "a client without an export has a mount" >&2
    exit 1
fi

# A directory that the client without limits moves out of the root of a
# tenant. A process of the tenant that is in it stays in it, and writes
# there; what it finds above is its own root, not that of the other tenant.
mkdir -p /mnt/a/stay/deep /mnt/a/proj/deep
(
    cd /mnt/a/proj/deep
    mv /mnt/admin/tenants/a/proj /mnt/admin/tenants/b/proj
    echo still >still
    test "$(ls -A ..)" = deep
    test "$(stat -c %i ../..)" = "$(stat -c %i /mnt/a)"
    test ! -e ../../secret
    test -e ../../mine
)
test ! -e /mnt/a/proj
test "$(cat /mnt/b/proj/deep/still)" = still

# File handles across a new mount, where the client knows no names and asks
# the server for the parents (LOOKUPP). A directory in the root leads to the
# root. One that was in the root when the handle was made, and is not now,
# cannot be opened: the client finds no way from it to the root of its mount.
# It fails the same way when the server does give it the parents, so this
# shows what the client does, not that the server refuses; the tests of the
# NFS server show that.
cat >/root/handle.py <<'PY'
import ctypes, os, sys

libc = ctypes.CDLL(None, use_errno=True)


class FileHandle(ctypes.Structure):
    _fields_ = [("handle_bytes", ctypes.c_uint), ("handle_type", ctypes.c_int), ("f_handle", ctypes.c_ubyte * 128)]


def save(path, to):
    fh = FileHandle(handle_bytes=128)
    mount_id = ctypes.c_int()
    if libc.name_to_handle_at(-100, path.encode(), ctypes.byref(fh), ctypes.byref(mount_id), 0) != 0:
        raise OSError(ctypes.get_errno(), "name_to_handle_at")
    with open(to, "wb") as f:
        f.write(bytes(fh))


def open_handle(mount, saved):
    with open(saved, "rb") as f:
        fh = FileHandle.from_buffer_copy(f.read())
    mount_fd = os.open(mount, os.O_RDONLY | os.O_DIRECTORY)
    fd = libc.open_by_handle_at(mount_fd, ctypes.byref(fh), os.O_RDONLY | os.O_DIRECTORY)
    if fd < 0:
        raise OSError(ctypes.get_errno(), "open_by_handle_at")
    return fd


if sys.argv[1] == "save":
    save(sys.argv[2], sys.argv[3])
else:
    try:
        fd = open_handle(sys.argv[2], sys.argv[3])
    except OSError as e:
        print("error", e.errno, os.strerror(e.errno))
        sys.exit(0)
    print("path", os.readlink("/proc/self/fd/%d" % fd), "entries", sorted(os.listdir(fd)))
PY
mkdir -p /mnt/a/gone/deep
touch /mnt/a/stay/deep/here /mnt/a/gone/deep/here
python3 /root/handle.py save /mnt/a/stay/deep /root/handle-stay
python3 /root/handle.py save /mnt/a/gone/deep /root/handle-gone
mv /mnt/admin/tenants/a/gone /mnt/admin/tenants/b/gone
umount /mnt/a
mount_as a
python3 /root/handle.py open /mnt/a /root/handle-stay | tee /tmp/handle-stay.out
grep -q "^path /mnt/a/stay/deep entries \['here'\]$" /tmp/handle-stay.out
python3 /root/handle.py open /mnt/a /root/handle-gone | tee /tmp/handle-gone.out
grep -q "^error " /tmp/handle-gone.out
# The handles of one tenant are nothing to another, nor to the whole.
python3 /root/handle.py open /mnt/b /root/handle-stay | tee /tmp/handle-other.out
grep -q "^error " /tmp/handle-other.out
python3 /root/handle.py open /mnt/admin /root/handle-stay | tee /tmp/handle-whole.out
grep -q "^error " /tmp/handle-whole.out

# The root of the tenant a, read-only, by another certificate, while the
# tenant itself is mounted: each mount is what its certificate was given.
mount_as a-ro
test "$(cat /mnt/a-ro/mine)" = mine
echo both >/mnt/a/both
test "$(cat /mnt/a-ro/both)" = both
for change in "touch /mnt/a-ro/more" "rm /mnt/a-ro/mine" "mkdir /mnt/a-ro/dir"; do
    if $change 2>/tmp/change.err; then
        echo "$change succeeded through a read-only export" >&2
        exit 1
    fi
    grep -q "Read-only file system" /tmp/change.err
done
rm /mnt/a/both
# And in the other order.
umount /mnt/a /mnt/a-ro
mount_as a-ro
mount_as a
echo again >/mnt/a/again
if touch /mnt/a-ro/more 2>/tmp/change.err; then
    echo "a change succeeded through a read-only export" >&2
    exit 1
fi
grep -q "Read-only file system" /tmp/change.err
rm /mnt/a/again
umount /mnt/a /mnt/a-ro

umount /mnt/b
test "$(cat /mnt/admin/tenants/a/mine)" = mine
test "$(ls -A /mnt/admin/tenants/b | sort | xargs)" = "gone proj secret theirs"
umount /mnt/admin
echo NFS4S3-TEST-DONE
