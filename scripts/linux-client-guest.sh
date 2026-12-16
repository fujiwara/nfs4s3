#!/bin/bash
# Runs inside the virtual machine of linux-client-test.sh, as root.
set -euxo pipefail
echo NFS4S3-TEST-BEGIN
uname -r

export DEBIAN_FRONTEND=noninteractive
# A mirror that is being updated fails for a moment.
for try in 1 2 3 4 5; do
    if apt-get update -qq && apt-get install -y -qq nfs-common git curl python3 >/dev/null; then
        break
    fi
    test $try != 5
    sleep 20
done

mnt=/mnt/nfs
mkdir -p $mnt
mount_nfs() {
    mount -t nfs4 -o "vers=4.1,port=$NFS_PORT,hard,timeo=600" 10.0.2.2:/ $mnt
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
umount $mnt
echo NFS4S3-TEST-DONE
