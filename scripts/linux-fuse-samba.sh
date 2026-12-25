#!/bin/bash
# Samba on a FUSE mount: the server runs in the virtual machine of
# linux-client-test.sh with --fuse-mount, Samba shares the mount, and
# smbclient uses the share.
#
#   GUEST_SCRIPT=scripts/linux-fuse-samba.sh scripts/linux-client-test.sh
#
# What is known not to work is named with known ("KNOWN ISSUE", with the
# number of the issue) and does not fail the test: such a line becomes a
# check when the issue is done.
set -euxo pipefail
echo NFS4S3-TEST-BEGIN
uname -r

. /root/lib.sh
packages fuse3 samba python3 attr
# The service of the package, with its own configuration.
systemctl stop smbd nmbd 2>/dev/null || true

# share NAME writes the configuration of a share of /mnt/NAME and starts
# Samba with it. Everyone is a guest, and the guest is root on the mount.
share() {
    cat >/root/smb.conf <<CONF
[global]
    workgroup = TEST
    server role = standalone server
    map to guest = Bad User
    load printers = no
    disable spoolss = yes
    log level = 1
    log file = /root/smbd.log
[fs]
    path = /mnt/$1
    read only = no
    guest ok = yes
    force user = root
    vfs objects = acl_xattr
    ea support = yes
    store dos attributes = yes
CONF
    smbd --daemon --configfile=/root/smb.conf
    local _
    for _ in $(seq 100); do
        if smb 'ls' >/dev/null 2>&1; then
            return 0
        fi
        sleep 0.1
    done
    cat /root/smbd.log >&2
    return 1
}
share_stop() {
    pkill -x smbd
    while pgrep -x smbd >/dev/null; do sleep 0.1; done
}
# smb COMMANDS runs the commands of smbclient on the share.
smb() {
    smbclient //127.0.0.1/fs --no-pass --command "$1"
}

# FUSE_ARGS are more flags for the server, such as --fuse-no-writeback-cache.
# shellcheck disable=SC2086
fuse_mount samba ${FUSE_ARGS:-}
share samba
smbd --version

# Files and directories through the share are files and directories of the
# mount, and the other way around.
head -c 3000000 /dev/urandom >/tmp/big
echo hello >/tmp/small
smb 'put /tmp/big big; put /tmp/small small; mkdir dir; put /tmp/small dir/inside'
cmp /tmp/big /mnt/samba/big
test "$(cat /mnt/samba/dir/inside)" = hello
smb 'get big /tmp/big.back'
cmp /tmp/big /tmp/big.back
echo local >/mnt/samba/local
smb 'get local /tmp/local.back'
test "$(cat /tmp/local.back)" = local
smb 'rename small renamed; del local; ls'
test ! -e /mnt/samba/small
test ! -e /mnt/samba/local
test "$(cat /mnt/samba/renamed)" = hello
# A rename over a file, as a program does that saves a document.
echo new >/tmp/new
smb 'put /tmp/new tmp; rename tmp renamed -f'
test "$(cat /mnt/samba/renamed)" = new
test ! -e /mnt/samba/tmp
# The attributes of DOS are an extended attribute of the user namespace.
smb 'setmode renamed +h'
getfattr -n user.DOSATTRIB /mnt/samba/renamed >/dev/null
smb 'allinfo renamed' | tee /tmp/allinfo
grep -q 'attributes:.*H' /tmp/allinfo
smb 'deltree dir; del big; del renamed'
test -z "$(ls -A /mnt/samba)"

# What is known not to work is said, and does not fail the test: each has
# an issue, and becomes a check when it is done.
known() {
    echo "KNOWN ISSUE: $*"
}

# Samba makes a directory under another name and renames it without
# replacing (renameat2 with RENAME_NOREPLACE).
smb 'mkdir made'
test "$(stat -c %a /mnt/samba/made)" != 0
smb 'rmdir made'
mkdir /mnt/samba/from /mnt/samba/taken
# noreplace FROM TO prints what renameat2 says.
noreplace() {
    python3 - "$1" "$2" <<'PY'
import ctypes, os, sys
libc = ctypes.CDLL(None, use_errno=True)
r = libc.renameat2(-100, sys.argv[1].encode(), -100, sys.argv[2].encode(), 1)
print("ok" if r == 0 else os.strerror(ctypes.get_errno()))
PY
}
test "$(noreplace /mnt/samba/from /mnt/samba/taken)" = "File exists"
test "$(noreplace /mnt/samba/from /mnt/samba/to)" = ok
test -d /mnt/samba/to
test ! -e /mnt/samba/from
rmdir /mnt/samba/to /mnt/samba/taken
# No rename with a flag was refused: Samba did not have to do without.
if grep 'rename with flags' /root/server-samba.log; then
    exit 1
fi

# Samba keeps the ACL of Windows in the attribute security.NTACL, which
# only root may set. The mount takes that name of the namespace and no other.
echo raw >/mnt/samba/raw
setfattr -n security.NTACL -v test /mnt/samba/raw
test "$(getfattr --only-values -n security.NTACL /mnt/samba/raw)" = test
getfattr -d -m - /mnt/samba/raw | grep -q '^security.NTACL='
if setfattr -n security.other -v test /mnt/samba/raw; then
    exit 1
fi
if setpriv --reuid 1000 --regid 1000 --clear-groups setfattr -n security.NTACL -v mine /mnt/samba/raw; then
    exit 1
fi
rm /mnt/samba/raw

# An entry that the mode of a file cannot say: it is in the list afterwards,
# and still when Samba was started again.
echo acl >/mnt/samba/acl
smbcacls //127.0.0.1/fs acl --no-pass | tee /tmp/acl.before
if grep 'Everyone:DENIED' /tmp/acl.before; then
    exit 1
fi
smbcacls //127.0.0.1/fs acl --no-pass --add 'ACL:Everyone:DENIED/0x0/D'
smbcacls //127.0.0.1/fs acl --no-pass | tee /tmp/acl.after
grep 'Everyone:DENIED' /tmp/acl.after
getfattr -d -m - /mnt/samba/acl | grep -q '^security.NTACL='
share_stop
share samba
smbcacls //127.0.0.1/fs acl --no-pass | tee /tmp/acl.again
cmp /tmp/acl.after /tmp/acl.again
rm /mnt/samba/acl

share_stop
guest_server_stop

# A document that is saved by writing another file and renaming it over the
# old one, on a server that answers before S3 has the changes, and a crash
# of the server soon after: the document is the old one or the new one.
# shellcheck disable=SC2086
fuse_mount sambacrash --async all ${FUSE_ARGS:-}
share sambacrash
# Too large to be stored with the metadata.
head -c 300000 /dev/urandom >/tmp/old
head -c 300000 /dev/urandom >/tmp/new
smb 'put /tmp/old doc'
# The old document is in S3 when the server has stopped. The next one keeps
# data for a minute, so that the crash is at a known point: the rename is
# in S3 (within --async-interval, 1 s), and the data of the file only if
# the rename waited for it.
share_stop
kill "$guest_server_pid"
wait "$guest_server_pid"
fuse_again --async all --flush-interval 1m ${FUSE_ARGS:-}
cmp /tmp/old /mnt/sambacrash/doc
share sambacrash
smb 'put /tmp/new tmp; rename tmp doc -f'
sleep 3
fuse_crash
share_stop
fuse_again --async all --flush-interval 1m ${FUSE_ARGS:-}
# The rename had three seconds to reach S3, and it waited for the data: the
# document is the new one. Before the rename waited, it was empty (#75).
cmp /tmp/new /mnt/sambacrash/doc
guest_server_stop
echo NFS4S3-TEST-DONE
