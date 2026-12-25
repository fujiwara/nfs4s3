#!/bin/bash
# Runs inside the virtual machine of linux-client-test.sh, as root.
set -euxo pipefail
echo NFS4S3-TEST-BEGIN
uname -r

. /root/lib.sh
packages nfs git curl python3

mnt=/mnt/nfs
mkdir -p $mnt
mount_nfs() {
    mount -t nfs4 -o "vers=$NFS_VERS,port=$NFS_PORT,hard,timeo=600" 10.0.2.2:/ $mnt
}
mount_nfs
grep nfs4 /proc/mounts
df -h $mnt
ls -la $mnt

# Files and directories.
mkdir $mnt/dir
echo hello >$mnt/dir/a
cp /etc/services $mnt/dir/services
cmp /etc/services $mnt/dir/services
ls -l $mnt/dir
test "$(cat $mnt/dir/a)" = hello
echo more >>$mnt/dir/a
test "$(wc -l <$mnt/dir/a)" = 2

mv $mnt/dir/a $mnt/dir/b
ln $mnt/dir/b $mnt/dir/hard
ln -s b $mnt/dir/soft
test "$(stat -c %h $mnt/dir/b)" = 2
test "$(readlink $mnt/dir/soft)" = b
test "$(cat $mnt/dir/soft)" = "$(cat $mnt/dir/hard)"
chmod 600 $mnt/dir/b
test "$(stat -c %a $mnt/dir/b)" = 600
chown 1000:1000 $mnt/dir/b
test "$(stat -c %u:%g $mnt/dir/b)" = 1000:1000
touch -d '2001-02-03 04:05:06' $mnt/dir/b
test "$(stat -c %Y $mnt/dir/b)" = "$(date -d '2001-02-03 04:05:06' +%s)"
truncate -s 3 $mnt/dir/b
test "$(cat $mnt/dir/b)" = hel
mkfifo $mnt/dir/fifo
test -p $mnt/dir/fifo

# Permissions are those of the user.
install -d -m 700 -o 1000 -g 1000 $mnt/private
setpriv --reuid 1000 --regid 1000 --clear-groups sh -c "echo secret >$mnt/private/s"
if setpriv --reuid 1001 --regid 1001 --clear-groups cat $mnt/private/s; then
    echo "another user read a private file"
    exit 1
fi
setpriv --reuid 1000 --regid 1000 --clear-groups cat $mnt/private/s

# A file larger than one write, and one larger than a segment.
dd if=/dev/urandom of=/tmp/big bs=1M count=80 status=none
cp /tmp/big $mnt/big
cmp /tmp/big $mnt/big
dd if=/tmp/big of=$mnt/big bs=4k seek=1000 count=500 conv=notrunc status=none
dd if=/tmp/big of=/tmp/big bs=4k seek=1000 count=500 conv=notrunc status=none
cmp /tmp/big $mnt/big

# Many small files.
mkdir $mnt/many
for i in $(seq 300); do echo "file $i" >$mnt/many/f$i; done
test "$(ls $mnt/many | wc -l)" = 300
tar -C $mnt -cf /tmp/many.tar many
rm -r $mnt/many
test ! -e $mnt/many
tar -C $mnt -xf /tmp/many.tar
test "$(cat $mnt/many/f300)" = "file 300"

# git.
src=/tmp/src
git init -q $src
git -C $src config user.email test@example.org
git -C $src config user.name test
for c in 1 2 3; do
    for i in $(seq 200); do echo "commit $c file $i $RANDOM" >$src/f$i.txt; done
    mkdir -p $src/sub$c
    cp /etc/services $src/sub$c/
    git -C $src add -A
    git -C $src commit -q -m "commit $c"
done
git clone -q $src $mnt/clone
git -C $mnt/clone fsck --strict
test "$(git -C $mnt/clone rev-parse HEAD)" = "$(git -C $src rev-parse HEAD)"
test -z "$(git -C $mnt/clone status --porcelain)"
diff -r --exclude=.git $src $mnt/clone
echo change >>$mnt/clone/f1.txt
git -C $mnt/clone -c user.email=test@example.org -c user.name=test commit -q -am "on nfs"
git -C $mnt/clone log --oneline -n 2

# A file that is removed while open stays usable until it is closed.
echo before >$mnt/unlinked
exec 3>>$mnt/unlinked 4<$mnt/unlinked
rm $mnt/unlinked
test ! -e $mnt/unlinked
echo after >&3
test "$(cat <&4)" = "$(printf 'before\nafter')"
exec 3>&- 4<&-
test -z "$(ls -A $mnt | grep -v -e '^clone$' -e '^many$' -e '^dir$' -e '^private$' -e '^big$' || true)"

# Sparse files, which NFSv4.2 has operations for: a hole is made and found
# on the server, and the client must have asked the server for it.
if [ "$NFS_VERS" = 4.2 ]; then
    dd if=/dev/urandom of=/tmp/sparse bs=1M count=4 status=none
    cp /tmp/sparse $mnt/sparse
    fallocate --punch-hole --offset 1M --length 2M /tmp/sparse
    fallocate --punch-hole --offset 1M --length 2M $mnt/sparse
    cmp /tmp/sparse $mnt/sparse
    test "$(stat -c %s $mnt/sparse)" = $((4 << 20))
    fallocate --length 8M $mnt/sparse
    test "$(stat -c %s $mnt/sparse)" = $((8 << 20))
    truncate -s 1G $mnt/hole
    python3 - $mnt <<'PY'
import errno, os, sys
mnt = sys.argv[1]
M = 1 << 20
fd = os.open(mnt + "/sparse", os.O_RDONLY)
assert os.lseek(fd, 0, os.SEEK_DATA) == 0
assert os.lseek(fd, 0, os.SEEK_HOLE) == M
assert os.lseek(fd, M, os.SEEK_DATA) == 3 * M
assert os.lseek(fd, 3 * M, os.SEEK_HOLE) == 4 * M
assert os.lseek(fd, 5 * M, os.SEEK_HOLE) == 5 * M
os.close(fd)
fd = os.open(mnt + "/hole", os.O_RDONLY)
assert os.lseek(fd, 0, os.SEEK_HOLE) == 0
try:
    os.lseek(fd, 0, os.SEEK_DATA)
    raise SystemExit("data in a file that is one hole")
except OSError as e:
    assert e.errno == errno.ENXIO, e
assert os.pread(fd, 4096, 512 * M) == bytes(4096)
os.close(fd)
PY
    # The holes take no space: 2 MiB of data in 8 MiB, none in 1 GiB.
    # The client may show the space of a moment ago.
    used() { du --block-size=1 "$1" | cut -f 1; }
    for _ in $(seq 20); do
        [ "$(used $mnt/sparse)" = $((2 << 20)) ] && break
        sleep 1
    done
    test "$(used $mnt/sparse)" = $((2 << 20))
    test "$(used $mnt/hole)" = 0
    # A copy that keeps the holes reads only the data.
    cp --sparse=always $mnt/sparse /tmp/sparse-copy
    cmp /tmp/sparse-copy $mnt/sparse
    # A copy from the mount to the mount is made by the server: cp asks
    # for it with copy_file_range, as does the call itself for a part.
    dd if=/dev/urandom of=/tmp/copysrc bs=1M count=40 status=none
    cp /tmp/copysrc $mnt/copysrc
    cp $mnt/copysrc $mnt/copydst
    cmp /tmp/copysrc $mnt/copydst
    # A clone shares the data: nothing is copied, and a write to the one
    # is not in the other.
    cp --reflink=always $mnt/copysrc $mnt/copyclone
    cmp /tmp/copysrc $mnt/copyclone
    printf changed | dd of=$mnt/copyclone bs=1 seek=1000 conv=notrunc status=none
    cmp /tmp/copysrc $mnt/copysrc
    cmp -n 1000 /tmp/copysrc $mnt/copyclone
    [ "$(dd if=$mnt/copyclone bs=1 skip=1000 count=7 status=none)" = changed ]
    rm $mnt/copysrc
    cmp -i 1007 /tmp/copysrc $mnt/copyclone
    cp /tmp/copysrc $mnt/copysrc
    cp --sparse=always $mnt/sparse $mnt/sparse-copy
    cmp $mnt/sparse $mnt/sparse-copy
    python3 - $mnt <<'PY'
import os, sys
mnt = sys.argv[1]
M = 1 << 20
src = os.open(mnt + "/copysrc", os.O_RDONLY)
dst = os.open(mnt + "/copypart", os.O_RDWR | os.O_CREAT, 0o644)
os.pwrite(dst, b"x" * 100, 0)
done = 0
while done < 3 * M:
    n = os.copy_file_range(src, dst, 3 * M - done, 5 * M + 7 + done, 1000 + done)
    assert n > 0, n
    done += n
os.fsync(dst)
want = b"x" * 100 + bytes(900) + os.pread(src, 3 * M, 5 * M + 7)
got = os.pread(dst, 4 * M, 0)
assert got == want, (len(got), len(want))
os.close(src)
os.close(dst)
PY
    # Extended attributes: the client has them as user.<name>.
    python3 - $mnt <<'PY'
import errno, os, sys
mnt = sys.argv[1]
f = mnt + "/xattr"
open(f, "w").close()
# A client with SELinux adds security.selinux, which is not the server's.
def names(path):
    return sorted(n for n in os.listxattr(path) if n.startswith("user."))
assert names(f) == [], names(f)
os.setxattr(f, "user.a", b"one", os.XATTR_CREATE)
try:
    os.setxattr(f, "user.a", b"two", os.XATTR_CREATE)
    raise AssertionError("created twice")
except FileExistsError:
    pass
os.setxattr(f, "user.a", b"two", os.XATTR_REPLACE)
try:
    os.setxattr(f, "user.none", b"", os.XATTR_REPLACE)
    raise AssertionError("replaced what is not there")
except OSError as e:
    assert e.errno == errno.ENODATA, e
big = os.urandom(64 << 10)
os.setxattr(f, "user.big", big)
os.setxattr(f, "user.empty", b"")
assert os.getxattr(f, "user.a") == b"two"
assert os.getxattr(f, "user.big") == big
assert os.getxattr(f, "user.empty") == b""
assert names(f) == ["user.a", "user.big", "user.empty"], names(f)
os.removexattr(f, "user.empty")
try:
    os.getxattr(f, "user.empty")
    raise AssertionError("read what was removed")
except OSError as e:
    assert e.errno == errno.ENODATA, e
# They stay with the file when it is renamed, and a directory has them too.
os.rename(f, f + "2")
assert os.getxattr(f + "2", "user.a") == b"two"
os.mkdir(mnt + "/xattrdir")
os.setxattr(mnt + "/xattrdir", "user.d", b"dir")
assert names(mnt + "/xattrdir") == ["user.d"]
# Many names: the list comes in several replies.
for i in range(200):
    os.setxattr(mnt + "/xattrdir", "user.name-%03d-%s" % (i, "x" * 200), b"v")
assert len(names(mnt + "/xattrdir")) == 201
os.rmdir(mnt + "/xattrdir")
os.remove(f + "2")
PY
    for op in SEEK ALLOCATE DEALLOCATE COPY CLONE GETXATTR SETXATTR LISTXATTRS REMOVEXATTR; do
        awk -v op="$op:" '$1 == op { n += $2 } END { if (n == 0) { print "the client sent no " op; exit 1 } }' /proc/self/mountstats
    done
    rm $mnt/sparse $mnt/hole $mnt/copysrc $mnt/copydst $mnt/copypart $mnt/sparse-copy $mnt/copyclone
fi

# An open file and a lock on it survive a restart of the server: the client
# reclaims both, and the process that holds them notices nothing.
cat >/root/holder.py <<'PY'
import fcntl, os, sys, time
path = sys.argv[1]
fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o644)
os.write(fd, b"before\n")
os.fsync(fd)
fcntl.lockf(fd, fcntl.LOCK_EX, 100, 0)
open("/tmp/holder-ready", "w").close()
while not os.path.exists("/tmp/restarted"):
    time.sleep(0.1)
os.write(fd, b"after\n")
os.fsync(fd)
assert os.pread(fd, 100, 0) == b"before\nafter\n"
fcntl.lockf(fd, fcntl.LOCK_UN, 100, 0)
fcntl.lockf(fd, fcntl.LOCK_SH, 10, 200)
os.close(fd)
PY
python3 /root/holder.py $mnt/locked &
holder=$!
while [ ! -e /tmp/holder-ready ]; do sleep 0.1; done
curl --fail --silent --show-error "http://10.0.2.2:$HTTP_PORT/restart"
touch /tmp/restarted
wait $holder
test "$(cat $mnt/locked)" = "$(printf 'before\nafter')"
ls -la $mnt
rm $mnt/locked

# Everything is still there after the cache of the client is gone.
sum_before=$(cd $mnt && find . -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum)
umount $mnt
mount_nfs
sum_after=$(cd $mnt && find . -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum)
test "$sum_before" = "$sum_after"
cmp /tmp/big $mnt/big
rm -rf $mnt/clone $mnt/many $mnt/dir $mnt/private $mnt/big
test -z "$(ls -A $mnt)"

# A server that shows one directory of the file system, as one user: the
# client sees that directory as the root and nothing beside it, and what it
# does, as root here, is done by that user.
mkdir -p $mnt/export/sub
echo inside >$mnt/export/file
echo outside >$mnt/outside
chown -R 1234:5678 $mnt/export
umount $mnt
restart_with() {
    curl --fail --silent --show-error --get --data-urlencode "args=$1" "http://10.0.2.2:$HTTP_PORT/restart"
}
restart_with "--export-root /export --export-uid 1234 --export-gid 5678"
mount_nfs
test "$(ls -A $mnt | sort | xargs)" = "file sub"
test "$(cat $mnt/file)" = inside
test ! -e $mnt/outside
# The parent of a directory in the root is the root, and above the root
# there is the mount point of the client and not the file system.
test "$(stat -c %i $mnt/sub/..)" = "$(stat -c %i $mnt)"
test "$(cd $mnt/sub/../.. && pwd -P)" = "$(dirname $mnt)"
echo new >$mnt/sub/new
mkdir $mnt/made
test "$(stat -c %u:%g $mnt/sub/new)" = 1234:5678
test "$(stat -c %u:%g $mnt/made)" = 1234:5678
# The user of the export is not root: the owner cannot be given away.
if chown 0:0 $mnt/sub/new 2>/dev/null; then
    echo "chown to root through an export with a user" >&2
    exit 1
fi
umount $mnt

# The same directory read-only: the mount is not, and the server refuses.
restart_with "--export-root /export --read-only"
mount_nfs
test "$(cat $mnt/sub/new)" = new
for change in "touch $mnt/more" "rm $mnt/file" "mkdir $mnt/dir" "mv $mnt/file $mnt/moved" "chmod 600 $mnt/file" "truncate -s 0 $mnt/file"; do
    if $change 2>/tmp/change.err; then
        echo "$change succeeded through a read-only export" >&2
        exit 1
    fi
    grep -q "Read-only file system" /tmp/change.err
done
if sh -c "echo more >>$mnt/file" 2>/tmp/change.err; then
    echo "a write succeeded through a read-only export" >&2
    exit 1
fi
grep -q "Read-only file system" /tmp/change.err
test "$(cat $mnt/file)" = inside
umount $mnt

# Without the options it is the whole file system again, with what was done.
restart_with ""
mount_nfs
test "$(cat $mnt/outside)" = outside
test "$(ls -A $mnt/export | sort | xargs)" = "file made sub"
rm -rf $mnt/export $mnt/outside
test -z "$(ls -A $mnt)"
umount $mnt
echo NFS4S3-TEST-DONE
