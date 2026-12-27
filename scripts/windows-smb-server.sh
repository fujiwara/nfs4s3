#!/bin/bash
# A share for a client of Windows, by hand: the server with a FUSE mount and
# Samba on the mount, both in a container, with the port of SMB of this host.
# There is no virtual machine of Windows in the tests, so the client is a
# machine that somebody has: scripts/windows-smb-check.ps1 runs there.
#
#   scripts/windows-smb-server.sh
#
# It prints the command for the client and waits for Enter. Then it stops
# Samba and the server, and the file system must be consistent, whatever the
# client did.
#
# The share takes one user with a password, and not guests: Windows refuses
# a share for guests by default. Whoever reaches the port and has the
# password is root on the file system of the test.
#
# Windows keeps its connection to a share that is gone, with the password of
# then, and refuses another with a new password to a server of the same name
# (system error 1219), though "net use" lists nothing. A share that is
# started again takes the client under another name of this host (its
# address, its name), or has the password of before (SMB_PASSWORD).
#
# Needs docker, and the network for the packages of Samba and fusermount3.
#
# Environment:
#   SMB_BIND      the address of this host to listen on (default 0.0.0.0)
#   SMB_PORT      the port of this host (default 445; Windows knows no other)
#   SMB_PASSWORD  the password of the user nfs4s3 (default: a new one)
#   FUSE_ARGS     more flags for the server, such as --async all
#   IMAGE         the image of the container (default ubuntu:24.04)
set -euo pipefail
cd "$(dirname "$0")/.."
root=$PWD
cache=$root/.cache/windows-smb
mkdir -p "$cache"
work=$(mktemp -d "$cache/run.XXXXXX")
image=${IMAGE:-ubuntu:24.04}
bind=${SMB_BIND:-0.0.0.0}
port=${SMB_PORT:-445}
user=nfs4s3
password=${SMB_PASSWORD:-$(head -c 9 /dev/urandom | base64 | tr '+/' 'xy')}
s3_container=
c=
pids=()
cleanup() {
    if [ -n "$c" ]; then
        docker cp "$c:/root/server.log" "$cache/server.log" >/dev/null 2>&1 || true
        docker cp "$c:/root/smbd.log" "$cache/smbd.log" >/dev/null 2>&1 || true
        docker rm --force "$c" >/dev/null 2>&1 || true
    fi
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
cli=("$work/nfs4s3" --bucket "$s3_bucket" --fs-id "$s3_fs_id" "${s3_args[@]}" --log-level warn)
"${cli[@]}" init --root-mode 1777

# The container of the server reaches the S3 server at its own address.
s3_address=$(docker inspect --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$s3_container")
# Where AppArmor confines containers, its profile for them forbids mounting.
# With --init what Samba leaves behind is reaped, so that it is seen to end.
c=$(docker run --detach --rm --init --publish "$bind:$port:445" \
    --device /dev/fuse --cap-add SYS_ADMIN --security-opt apparmor=unconfined \
    --env AWS_ACCESS_KEY_ID --env AWS_SECRET_ACCESS_KEY --env AWS_REGION \
    --volume "$work/nfs4s3:/usr/local/bin/nfs4s3:ro" "$image" sleep infinity)
serve="nfs4s3 --bucket $s3_bucket --fs-id $s3_fs_id --endpoint http://$s3_address:7070 --path-style --dir /var/lib/nfs4s3 --log-format text serve --fuse-mount /mnt/fs ${FUSE_ARGS:-}"
docker exec --env SERVE="$serve" --env SMB_USER="$user" --env SMB_PASSWORD="$password" "$c" bash -euc '
apt-get update -qq >/dev/null
DEBIAN_FRONTEND=noninteractive apt-get install -y -qq fuse3 samba smbclient attr >/dev/null
mkdir -p /mnt/fs
nohup $SERVE >/root/server.log 2>&1 &
pid=$!
for _ in $(seq 300); do
    grep -q " /mnt/fs fuse" /proc/mounts && break
    kill -0 $pid || break
    sleep 0.1
done
grep -q " /mnt/fs fuse" /proc/mounts || { cat /root/server.log >&2; exit 1; }

# One user with a password, who is root on the mount. The access control
# lists and the attributes of Windows are extended attributes of the files
# (as in linux-fuse-samba.sh), and so are the streams of a file.
cat >/root/smb.conf <<CONF
[global]
    workgroup = TEST
    server role = standalone server
    map to guest = Never
    load printers = no
    disable spoolss = yes
    log level = 1
    log file = /root/smbd.log
[fs]
    path = /mnt/fs
    read only = no
    valid users = $SMB_USER
    force user = root
    vfs objects = acl_xattr streams_xattr
    ea support = yes
    store dos attributes = yes
CONF
useradd --no-create-home --shell /usr/sbin/nologin "$SMB_USER"
printf "%s\n%s\n" "$SMB_PASSWORD" "$SMB_PASSWORD" | smbpasswd -c /root/smb.conf -s -a "$SMB_USER" >/dev/null
smbd --daemon --configfile=/root/smb.conf
for _ in $(seq 100); do
    if smbclient //127.0.0.1/fs --configfile=/root/smb.conf --user "$SMB_USER" --password "$SMB_PASSWORD" --command ls >/root/smbclient.log 2>&1; then
        exit 0
    fi
    sleep 0.1
done
cat /root/smbclient.log /root/smbd.log >&2
exit 1
'
docker exec "$c" smbd --version

cat <<MSG

The share is \\\\HOST\\fs on port $port of this host, whose addresses are:
  $(hostname -I 2>/dev/null || echo unknown)
On the client, in a directory with scripts/windows-smb-check.ps1:

  powershell -ExecutionPolicy Bypass -File windows-smb-check.ps1 -Server HOST -Password $password

*** Press Enter here when the client is done.
MSG
read -r _ || true

result=ok
# The server ends by itself, with its mount, when it is told to.
docker exec "$c" bash -c '
pkill -x smbd
while pgrep -x smbd >/dev/null; do sleep 0.1; done
pkill -TERM -x nfs4s3
for _ in $(seq 600); do
    pgrep -x nfs4s3 >/dev/null || break
    sleep 0.1
done
if pgrep -x nfs4s3 >/dev/null || grep -q " /mnt/fs " /proc/mounts; then
    echo "the server did not stop" >&2
    exit 1
fi
' || result=failed
# What Samba was refused by the mount, if anything.
docker exec "$c" grep -E 'level=(WARN|ERROR)' /root/server.log || true

# Whatever the client did, the file system must be consistent afterwards: as
# the server leaves it, and again after a garbage collection.
check_fs() {
    echo "--- fsck $1 ---"
    "${cli[@]}" fsck --verify-data | tee "$work/fsck.log" || result=failed
    grep -q '^0 problems' "$work/fsck.log" || result=failed
}
check_fs "after the server stopped"
echo "--- gc ---"
"${cli[@]}" gc || result=failed
check_fs "after the garbage collection"

if [ $result = ok ]; then
    echo "PASS"
else
    echo "--- server log ---"
    docker exec "$c" tail -n 50 /root/server.log || true
    echo "FAIL (logs in $cache)"
    exit 1
fi
