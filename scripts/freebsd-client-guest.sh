#!/bin/sh
# Runs inside the virtual machine of freebsd-client-test.sh, as root: what
# linux-client-guest.sh does, with the NFSv4.1 client of FreeBSD, which was
# written independently of the one of Linux. The test script puts NFS_PORT
# and HTTP_PORT in front of this.
set -eux
echo NFS4S3-TEST-BEGIN
uname -rs

# The script of the first boot runs without the directories of the packages.
export PATH=/sbin:/bin:/usr/sbin:/usr/bin:/usr/local/sbin:/usr/local/bin
export ASSUME_ALWAYS_YES=yes
# A mirror that is being updated fails for a moment.
for try in 1 2 3 4 5; do
    if pkg install -y -q python3 git-lite >/dev/null; then
        break
    fi
    test $try != 5
    sleep 20
done

# Owners go over the wire as numbers, as the server expects without a
# mapping of names.
sysctl vfs.nfs.enable_uidtostring=1
mnt=/mnt/nfs
mkdir -p $mnt
mount_nfs() {
    mount -t nfs -o "nfsv4,minorversion=1,port=$NFS_PORT" 10.0.2.2:/ $mnt
}
mount_nfs
mount -p | grep nfs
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
test "$(wc -l <$mnt/dir/a | tr -d ' ')" = 2

mv $mnt/dir/a $mnt/dir/b
ln $mnt/dir/b $mnt/dir/hard
ln -s b $mnt/dir/soft
test "$(stat -f %l $mnt/dir/b)" = 2
test "$(readlink $mnt/dir/soft)" = b
test "$(cat $mnt/dir/soft)" = "$(cat $mnt/dir/hard)"
chmod 600 $mnt/dir/b
test "$(stat -f %Lp $mnt/dir/b)" = 600
chown 1000:1000 $mnt/dir/b
test "$(stat -f %u:%g $mnt/dir/b)" = 1000:1000
touch -d '2001-02-03T04:05:06Z' $mnt/dir/b
test "$(stat -f %m $mnt/dir/b)" = "$(date -j -u -f '%Y-%m-%dT%H:%M:%SZ' '2001-02-03T04:05:06Z' +%s)"
truncate -s 3 $mnt/dir/b
test "$(cat $mnt/dir/b)" = hel
mkfifo $mnt/dir/fifo
test -p $mnt/dir/fifo

# Permissions are those of the user.
pw useradd one -u 2000 -d /nonexistent -s /bin/sh
pw useradd two -u 2001 -d /nonexistent -s /bin/sh
install -d -m 700 -o 2000 -g 2000 $mnt/private
su -m one -c "echo secret >$mnt/private/s"
if su -m two -c "cat $mnt/private/s"; then
    echo "another user read a private file"
    exit 1
fi
su -m one -c "cat $mnt/private/s"

# A file larger than one write, and one larger than a segment.
dd if=/dev/urandom of=/tmp/big bs=1m count=80 status=none
cp /tmp/big $mnt/big
cmp /tmp/big $mnt/big
dd if=/tmp/big of=$mnt/big bs=4k seek=1000 count=500 conv=notrunc status=none
dd if=/tmp/big of=/tmp/big bs=4k seek=1000 count=500 conv=notrunc status=none
cmp /tmp/big $mnt/big

# Many small files.
mkdir $mnt/many
for i in $(seq 300); do echo "file $i" >$mnt/many/f$i; done
test "$(ls $mnt/many | wc -l | tr -d ' ')" = 300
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
    for i in $(seq 200); do echo "commit $c file $i $(jot -r 1 0 32767)" >$src/f$i.txt; done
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
fetch -q -o /dev/null "http://10.0.2.2:$HTTP_PORT/restart"
touch /tmp/restarted
wait $holder
test "$(cat $mnt/locked)" = "$(printf 'before\nafter')"
ls -la $mnt
rm $mnt/locked

# Named attributes: runat runs a command in the directory of the named
# attributes of a file, where each attribute is a file.
echo x >$mnt/attr
runat -- $mnt/attr cp /etc/services services
runat -- $mnt/attr cp /tmp/big large
runat -- $mnt/attr ls -la
test "$(runat -- $mnt/attr ls | sort | tr '\n' ' ')" = "large services "
runat -- $mnt/attr cat services | cmp - /etc/services
runat -- $mnt/attr cat large | cmp - /tmp/big
runat -- $mnt/attr rm services
test "$(runat -- $mnt/attr ls)" = large
# No listing of the directory of the file shows them, and they move with it.
test -z "$(ls -A $mnt | grep -v -x -e attr -e big -e clone -e many -e dir -e private)"
mv $mnt/attr $mnt/attr-moved
runat -- $mnt/attr-moved cat large | cmp - /tmp/big
mkdir $mnt/attr-dir
runat -- $mnt/attr-dir cp /etc/services services
runat -- $mnt/attr-dir cat services | cmp - /etc/services
rmdir $mnt/attr-dir

# Everything is still there after the cache of the client is gone.
sum_before=$(cd $mnt && find . -type f -print0 | sort -z | xargs -0 sha256 -q | sha256 -q)
umount $mnt
mount_nfs
sum_after=$(cd $mnt && find . -type f -print0 | sort -z | xargs -0 sha256 -q | sha256 -q)
test "$sum_before" = "$sum_after"
cmp /tmp/big $mnt/big
runat -- $mnt/attr-moved cat large | cmp - /tmp/big
rm -rf $mnt/clone $mnt/many $mnt/dir $mnt/private $mnt/big $mnt/attr-moved
test -z "$(ls -A $mnt)"
umount $mnt
echo NFS4S3-TEST-DONE
