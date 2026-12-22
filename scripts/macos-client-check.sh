#!/bin/sh
# Checks the server with the NFSv4.1 client of macOS, by hand: what
# freebsd-client-guest.sh does, as far as a user who is not root can. There
# is no virtual machine of macOS in the tests, so this runs on a Mac against
# a server that somebody started:
#
#   sh macos-client-check.sh SERVER[:PORT]
#
# MOUNT_OPTS adds mount options. The mount has the option namedattr, with
# which the client keeps extended attributes on the server, as named
# attributes; NAMEDATTR=0 leaves it out, and the client keeps them in files
# "._name" then, as it does by default.
#
# It mounts the server on a new directory (sudo asks for the password).
# With RESTART=1 it stops in the middle to have the server killed and
# started again while a process holds a file open and locked. The client of
# macOS does not get through that (docs/known-issues.md): the process hangs.
# Needs git and python3, which come with the command line tools of Xcode.
set -eux
server=${1%%:*}
port=2049
case $1 in *:*) port=${1##*:} ;; esac
echo NFS4S3-TEST-BEGIN
uname -rs
sw_vers

tmp=$(mktemp -d)
mnt=$tmp/mnt
mkdir "$mnt"
namedattr=,namedattr
if [ "${NAMEDATTR:-1}" = 0 ]; then namedattr=; fi
mount_nfs() {
    sudo mount -t nfs -o "vers=4.1,port=$port$namedattr${MOUNT_OPTS:+,$MOUNT_OPTS}" "$server:/" "$mnt"
}
mount_nfs
trap 'cd /; sudo umount "$mnt" || true' EXIT
nfsstat -m "$mnt"
df -h "$mnt"
top=$mnt/macos-check.$$
mkdir "$top"

# Files and directories.
mkdir "$top/dir"
echo hello >"$top/dir/a"
cp /etc/services "$top/dir/services"
cmp /etc/services "$top/dir/services"
ls -l "$top/dir"
test "$(cat "$top/dir/a")" = hello
echo more >>"$top/dir/a"
test "$(wc -l <"$top/dir/a" | tr -d ' ')" = 2

mv "$top/dir/a" "$top/dir/b"
ln "$top/dir/b" "$top/dir/hard"
ln -s b "$top/dir/soft"
test "$(stat -f %l "$top/dir/b")" = 2
test "$(readlink "$top/dir/soft")" = b
test "$(cat "$top/dir/soft")" = "$(cat "$top/dir/hard")"
chmod 600 "$top/dir/b"
test "$(stat -f %Lp "$top/dir/b")" = 600
test "$(stat -f %u "$top/dir/b")" = "$(id -u)"
# Only root may give a file away.
if chown 1000 "$top/dir/b"; then
    echo "a user gave a file away"
    exit 1
fi
touch -d '2001-02-03T04:05:06Z' "$top/dir/b"
test "$(stat -f %m "$top/dir/b")" = "$(date -j -u -f '%Y-%m-%dT%H:%M:%SZ' '2001-02-03T04:05:06Z' +%s)"
perl -e 'truncate($ARGV[0], 3) or die $!' "$top/dir/b"
test "$(cat "$top/dir/b")" = hel
mkfifo "$top/dir/fifo"
test -p "$top/dir/fifo"

# A file larger than one write, and one larger than a segment.
dd if=/dev/urandom of="$tmp/big" bs=1m count=80
cp "$tmp/big" "$top/big"
cmp "$tmp/big" "$top/big"
dd if="$tmp/big" of="$top/big" bs=4k seek=1000 count=500 conv=notrunc
dd if="$tmp/big" of="$tmp/big" bs=4k seek=1000 count=500 conv=notrunc
cmp "$tmp/big" "$top/big"

# Many small files.
mkdir "$top/many"
for i in $(seq 300); do echo "file $i" >"$top/many/f$i"; done
test "$(ls "$top/many" | wc -l | tr -d ' ')" = 300
tar -C "$top" -cf "$tmp/many.tar" many
# -f: without named attributes the client keeps extended attributes in a
# file "._name" and removes it together with the file, so rm finds some of
# the names it listed gone, and asks.
rm -rf "$top/many"
test ! -e "$top/many"
tar -C "$top" -xf "$tmp/many.tar"
test "$(cat "$top/many/f300")" = "file 300"

# git.
src=$tmp/src
git init -q "$src"
git -C "$src" config user.email test@example.org
git -C "$src" config user.name test
for c in 1 2 3; do
    for i in $(seq 200); do echo "commit $c file $i $(jot -r 1 0 32767)" >"$src/f$i.txt"; done
    mkdir -p "$src/sub$c"
    cp /etc/services "$src/sub$c/"
    git -C "$src" add -A
    git -C "$src" commit -q -m "commit $c"
done
git clone -q "$src" "$top/clone"
# macOS sets extended attributes on the files it creates. Without named
# attributes the client keeps them in files "._name" next to them, and git
# takes those in .git for objects and references that are broken: its
# check cannot pass then, though the repository is whole.
appledouble=$(find "$top" -name '._*' | wc -l | tr -d ' ')
echo "files of extended attributes (._*): $appledouble"
if [ -n "$namedattr" ]; then
    test "$appledouble" = 0
fi
if [ "$appledouble" = 0 ]; then
    git -C "$top/clone" fsck --strict
fi
test "$(git -C "$top/clone" rev-parse HEAD)" = "$(git -C "$src" rev-parse HEAD)"
test -z "$(git -C "$top/clone" status --porcelain | grep -v '/\._\|^?? \._' || true)"
diff -r --exclude=.git --exclude='._*' "$src" "$top/clone"
echo change >>"$top/clone/f1.txt"
git -C "$top/clone" -c user.email=test@example.org -c user.name=test commit -q -am "on nfs"
git -C "$top/clone" log --oneline -n 2

# Extended attributes. With named attributes they are on the server: no
# file next to the file, any size, and they go where the file goes.
# Without, the client keeps them in a file next to the file, or refuses.
echo x >"$top/attr"
if [ -n "$namedattr" ]; then
    xattr -w org.example.test value "$top/attr"
    test "$(xattr -p org.example.test "$top/attr")" = value
    xattr -w org.example.other "" "$top/attr"
    xattr "$top/attr" | grep -qx org.example.test
    xattr "$top/attr" | grep -qx org.example.other
    test ! -e "$top/._attr"
    # Larger than an extended attribute of NFSv4.2 may be.
    large=$(head -c 200000 /dev/zero | tr '\0' v)
    xattr -w org.example.large "$large" "$top/attr"
    test "$(xattr -p org.example.large "$top/attr" | tr -d '\n' | wc -c | tr -d ' ')" = 200000
    xattr -w org.example.test changed "$top/attr"
    test "$(xattr -p org.example.test "$top/attr")" = changed
    xattr -d org.example.other "$top/attr"
    if xattr -p org.example.other "$top/attr"; then
        echo "an attribute that was removed is still there"
        exit 1
    fi
    mv "$top/attr" "$top/attr-moved"
    test "$(xattr -p org.example.test "$top/attr-moved")" = changed
    cp -p "$top/attr-moved" "$top/attr-copy"
    test "$(xattr -p org.example.test "$top/attr-copy")" = changed
    mkdir "$top/attr-dir"
    xattr -w org.example.test of-a-directory "$top/attr-dir"
    test "$(xattr -p org.example.test "$top/attr-dir")" = of-a-directory
    test -z "$(find "$top" -name '._*')"
elif xattr -w org.example.test value "$top/attr"; then
    test "$(xattr -p org.example.test "$top/attr")" = value
    ls -la "$top" | grep attr
fi

# A file that is removed while open stays usable until it is closed.
echo before >"$top/unlinked"
exec 3>>"$top/unlinked" 4<"$top/unlinked"
rm "$top/unlinked"
test ! -e "$top/unlinked"
echo after >&3
test "$(cat <&4)" = "$(printf 'before\nafter')"
exec 3>&- 4<&-

# A process writes a file and locks it; with RESTART=1 across a restart of
# the server, where a client should reclaim both.
cat >"$tmp/holder.py" <<'PY'
import fcntl, os, sys, time
path, tmp = sys.argv[1], sys.argv[2]
fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o644)
os.write(fd, b"before\n")
os.fsync(fd)
fcntl.lockf(fd, fcntl.LOCK_EX, 100, 0)
open(tmp + "/holder-ready", "w").close()
while not os.path.exists(tmp + "/restarted"):
    time.sleep(0.1)
os.write(fd, b"after\n")
os.fsync(fd)
assert os.pread(fd, 100, 0) == b"before\nafter\n"
fcntl.lockf(fd, fcntl.LOCK_UN, 100, 0)
fcntl.lockf(fd, fcntl.LOCK_SH, 10, 200)
os.close(fd)
PY
python3 "$tmp/holder.py" "$top/locked" "$tmp" &
holder=$!
while [ ! -e "$tmp/holder-ready" ]; do sleep 0.1; done
if [ "${RESTART:-}" = 1 ]; then
    set +x
    echo
    echo "*** Kill the server (kill -9) and start it again now. Then press Enter."
    read -r _
    set -x
fi
touch "$tmp/restarted"
wait $holder
test "$(cat "$top/locked")" = "$(printf 'before\nafter')"
rm "$top/locked"

# Everything is still there after the cache of the client is gone.
sum() { (cd "$top" && find . -type f -print0 | sort -z | xargs -0 shasum -a 256 | shasum -a 256); }
sum_before=$(sum)
cd /
sudo umount "$mnt"
mount_nfs
sum_after=$(sum)
test "$sum_before" = "$sum_after"
if [ -n "$namedattr" ]; then
    test "$(xattr -p org.example.test "$top/attr-moved")" = changed
    test "$(xattr -p org.example.large "$top/attr-moved" | tr -d '\n' | wc -c | tr -d ' ')" = 200000
fi
cmp "$tmp/big" "$top/big"
rm -rf "$top"
ls -la "$mnt"
echo NFS4S3-TEST-DONE
