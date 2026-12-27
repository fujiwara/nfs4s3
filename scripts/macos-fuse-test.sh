#!/bin/bash
# Tests a FUSE mount on macOS, with macFUSE, by hand. Runs on a Mac: it
# starts an S3 server (versitygw) and the server with --fuse-mount there,
# works on the mount, and stops, kills and starts the server. Afterwards the
# file system must be consistent.
#
# The runners of GitHub Actions cannot do this: the kernel extension of
# macFUSE loads only after somebody allowed it in the settings of the
# system. So this is in no workflow.
#
# Every check says PASS or FAIL, and one that fails does not stop the
# others. It ends with 1 when one failed.
#
# It needs macFUSE, go, git and python3, and no root. docker is not needed.
#
# Environment:
#   S3_PORT    the port of the S3 server on 127.0.0.1 (default 17070)
#   FUSE_ARGS  more flags for the server, such as --fuse-no-writeback-cache
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
s3_port=${S3_PORT:-17070}
# As the list of mounts names it.
work=$(cd "$(mktemp -d)" && pwd -P)
mnt=$work/mnt
logs=$root/.cache/macos-fuse
mkdir -p "$logs" "$mnt"
passed=0
failed=0

if [ ! -d /Library/Filesystems/macfuse.fs ]; then
    echo "macFUSE is not installed: brew install --cask macfuse, then allow its extension in the settings of the system" >&2
    exit 1
fi

cleanup() {
    kill "${fuse_pid:-}" "${s3_pid:-}" 2>/dev/null || true
    if mounted; then
        umount "$mnt" 2>/dev/null || diskutil unmount force "$mnt" >/dev/null 2>&1 || true
    fi
    cp "$work"/*.log "$logs/" 2>/dev/null || true
}
trap cleanup EXIT

mounted() {
    mount | grep -q " on $mnt ("
}
# wait_for SECONDS COMMAND... waits until the command succeeds.
wait_for() {
    local n=$(($1 * 5))
    shift
    while [ $n -gt 0 ]; do
        if "$@" 2>/dev/null; then
            return 0
        fi
        sleep 0.2
        n=$((n - 1))
    done
    return 1
}
port_open() {
    nc -z 127.0.0.1 "$1"
}
not_mounted() {
    ! mounted
}

# check NAME FUNCTION runs a check in a shell of its own, which ends at the
# first command that fails. What it says is shown when it fails.
check() {
    local name=$1
    shift
    : >"$work/info"
    (
        set -ex
        "$@"
    ) >"$work/check.out" 2>&1
    local rc=$?
    cat "$work/info"
    if [ $rc = 0 ]; then
        echo "PASS  $name"
        passed=$((passed + 1))
    else
        echo "FAIL  $name"
        tail -n 12 "$work/check.out" | sed 's/^/      /'
        failed=$((failed + 1))
    fi
}
# info TEXT is said with the check, whether it passes or not.
info() {
    echo "INFO  $*" >>"$work/info"
}

echo NFS4S3-TEST-BEGIN
uname -rs
sw_vers
cat /Library/Filesystems/macfuse.fs/Contents/version.plist 2>/dev/null | grep -A1 CFBundleShortVersionString | tail -n 1 || true

(cd "$root" && go build -o "$work/nfs4s3" ./cmd/nfs4s3) || exit 1
# The S3 server of the other tests, built here instead of run in a container.
GOBIN=$work go install github.com/versity/versitygw/cmd/versitygw@v1.12.0 || exit 1

export AWS_ACCESS_KEY_ID=nfs4s3test AWS_SECRET_ACCESS_KEY=nfs4s3testsecret AWS_REGION=us-east-1
# A bucket of the posix backend is a directory.
mkdir -p "$work/s3/nfs4s3-test"
"$work/versitygw" --access "$AWS_ACCESS_KEY_ID" --secret "$AWS_SECRET_ACCESS_KEY" --port "127.0.0.1:$s3_port" \
    posix "$work/s3" >"$work/s3.log" 2>&1 &
s3_pid=$!
wait_for 20 port_open "$s3_port" || { echo "the S3 server does not listen" >&2; exit 1; }

nfs=("$work/nfs4s3" --bucket nfs4s3-test --fs-id fs1 --endpoint "http://127.0.0.1:$s3_port" --path-style --dir "$work/local")
"${nfs[@]}" --log-level warn init --root-mode 1777 || exit 1

# serve starts the server with the mount and waits for it.
serve() {
    echo "--- the server starts ---" >>"$work/server.log"
    # shellcheck disable=SC2086
    "${nfs[@]}" --log-format text serve --fuse-mount "$mnt" ${FUSE_ARGS:-} >>"$work/server.log" 2>&1 &
    fuse_pid=$!
    local n=300
    while [ $n -gt 0 ]; do
        if mounted; then
            return 0
        fi
        if ! kill -0 "$fuse_pid" 2>/dev/null; then
            break
        fi
        sleep 0.2
        n=$((n - 1))
    done
    return 1
}
if ! serve; then
    echo "the file system was not mounted:" >&2
    tail -n 20 "$work/server.log" >&2
    # A mount that neither comes nor fails waits for the kernel extension:
    # it is loaded only once it is allowed in the settings of the system,
    # and the Mac was started again.
    if ! kextstat 2>/dev/null | grep -qi fuse; then
        echo "the kernel extension of macFUSE is not loaded: allow it in the settings of the system (Privacy & Security), and start the Mac again" >&2
    fi
    # shellcheck disable=SC2009
    ps -axo pid,etime,command | grep -i '[m]ount_macfuse' >&2 || true
    exit 1
fi
mount | grep " on $mnt ("
df -h "$mnt"
top=$mnt/macos-fuse.$$
mkdir "$top" || exit 1
tmp=$work/tmp
mkdir "$tmp"

files() {
    mkdir "$top/dir"
    echo hello >"$top/dir/a"
    cp /etc/services "$top/dir/services"
    cmp /etc/services "$top/dir/services"
    ls -l "$top/dir"
    test "$(cat "$top/dir/a")" = hello
    echo more >>"$top/dir/a"
    test "$(wc -l <"$top/dir/a" | tr -d ' ')" = 2
    mv "$top/dir/a" "$top/dir/b"
    test ! -e "$top/dir/a"
    ln "$top/dir/b" "$top/dir/hard"
    ln -s b "$top/dir/soft"
    test "$(stat -f %l "$top/dir/b")" = 2
    test "$(readlink "$top/dir/soft")" = b
    test "$(cat "$top/dir/soft")" = "$(cat "$top/dir/hard")"
    mv "$top/dir" "$top/moved"
    test "$(cat "$top/moved/hard")" = "$(printf 'hello\nmore')"
    perl -e 'truncate($ARGV[0], 3) or die $!' "$top/moved/b"
    test "$(cat "$top/moved/b")" = hel
    mkfifo "$top/moved/fifo"
    test -p "$top/moved/fifo"
    if rmdir "$top/moved"; then
        echo "a directory with files was removed"
        exit 1
    fi
}

# The kernel checks who may do what, by the mode and the owner.
modes() {
    echo x >"$top/mode"
    chmod 600 "$top/mode"
    test "$(stat -f %Lp "$top/mode")" = 600
    test "$(stat -f %u "$top/mode")" = "$(id -u)"
    chmod 000 "$top/mode"
    if cat "$top/mode"; then
        echo "a file of mode 000 was read"
        exit 1
    fi
    # Only root may give a file away.
    if chown 1 "$top/mode"; then
        echo "a user gave a file away"
        exit 1
    fi
    chmod 644 "$top/mode"
    cat "$top/mode"
}

# A file larger than one write, and one larger than a segment.
large() {
    dd if=/dev/urandom of="$tmp/big" bs=1m count=80
    cp "$tmp/big" "$top/big"
    cmp "$tmp/big" "$top/big"
    dd if="$tmp/big" of="$top/big" bs=4k seek=1000 count=500 conv=notrunc
    dd if="$tmp/big" of="$tmp/big" bs=4k seek=1000 count=500 conv=notrunc
    cmp "$tmp/big" "$top/big"
}

many() {
    mkdir "$top/many"
    local i
    for i in $(seq 300); do echo "file $i" >"$top/many/f$i"; done
    test "$(ls "$top/many" | wc -l | tr -d ' ')" = 300
    tar -C "$top" -cf "$tmp/many.tar" many
    rm -rf "$top/many"
    test ! -e "$top/many"
    tar -C "$top" -xf "$tmp/many.tar"
    test "$(cat "$top/many/f300")" = "file 300"
}

# The time of a file is what was set, and that of its last write: it does
# not move when the kernel sends later what it gathered.
when() {
    date -j -u -f '%Y-%m-%dT%H:%M:%SZ' "$1" +%s
}
times() {
    local f=$top/times old
    old=$(when '2001-02-03T04:05:06Z')
    echo one >"$f"
    touch -d '2001-02-03T04:05:06Z' "$f"
    test "$(stat -f %m "$f")" = "$old"
    # Reading does not change it.
    cat "$f" >/dev/null
    test "$(stat -f %m "$f")" = "$old"
    # Set right after a write, it is what was set, also once the write is on the server.
    echo two >>"$f"
    touch -d '2001-02-03T04:05:06Z' "$f"
    sleep 2
    test "$(stat -f %m "$f")" = "$old"
    python3 -c 'import os, sys; fd = os.open(sys.argv[1], os.O_RDONLY); os.fsync(fd)' "$f"
    test "$(stat -f %m "$f")" = "$old"
    # A write makes it now.
    local before written
    before=$(date +%s)
    echo three >>"$f"
    written=$(stat -f %Fm "$f")
    test "${written%.*}" -ge "$before"
    sleep 2
    test "$(stat -f %Fm "$f")" = "$written"
    python3 -c 'import os, sys; fd = os.open(sys.argv[1], os.O_RDONLY); os.fsync(fd)' "$f"
    test "$(stat -f %Fm "$f")" = "$written"
    info "the time of a write is $written: with parts of a second, if it does not end in zeros"
}

# Extended attributes: the mount takes those of the namespace "user" of
# Linux. What macOS sets by itself has other names.
attributes() {
    echo x >"$top/attr"
    xattr -w user.test value "$top/attr"
    test "$(xattr -p user.test "$top/attr")" = value
    xattr "$top/attr" | grep -qx user.test
    xattr -d user.test "$top/attr"
    if xattr -p user.test "$top/attr"; then
        echo "an attribute that was removed is still there"
        exit 1
    fi
    if xattr -w org.example.test value "$top/attr"; then
        info "an attribute outside of the namespace user is taken: $(xattr "$top/attr" | tr '\n' ' ')"
    else
        info "an attribute outside of the namespace user is refused"
    fi
    info "files of extended attributes (._*) so far: $(find "$top" -name '._*' | wc -l | tr -d ' ')"
}

# A file that is removed while open stays usable until it is closed.
unlinked() {
    echo before >"$top/unlinked"
    exec 3>>"$top/unlinked" 4<"$top/unlinked"
    rm "$top/unlinked"
    test ! -e "$top/unlinked"
    echo after >&3
    test "$(cat <&4)" = "$(printf 'before\nafter')"
    exec 3>&- 4<&-
    test -z "$(ls -A "$top" | grep '^\.fuse_hidden\|^unlinked' || true)"
}

# A lock of one process keeps another out, until it is given up.
locks() {
    cat >"$tmp/holder.py" <<'PY'
import fcntl, os, sys, time
path, tmp = sys.argv[1], sys.argv[2]
fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o644)
fcntl.lockf(fd, fcntl.LOCK_EX, 100, 0)
open(tmp + "/holder-ready", "w").close()
while not os.path.exists(tmp + "/holder-go"):
    time.sleep(0.1)
fcntl.lockf(fd, fcntl.LOCK_UN, 100, 0)
open(tmp + "/holder-done", "w").close()
while not os.path.exists(tmp + "/holder-end"):
    time.sleep(0.1)
PY
    cat >"$tmp/other.py" <<'PY'
import fcntl, os, sys
fd = os.open(sys.argv[1], os.O_RDWR)
try:
    fcntl.lockf(fd, fcntl.LOCK_EX | fcntl.LOCK_NB, 10, 5)
    print("locked")
except OSError:
    print("refused")
# Beside the lock of the other.
fcntl.lockf(fd, fcntl.LOCK_EX | fcntl.LOCK_NB, 10, 200)
PY
    python3 "$tmp/holder.py" "$top/locked" "$tmp" &
    local holder=$!
    wait_for 60 test -e "$tmp/holder-ready"
    test "$(python3 "$tmp/other.py" "$top/locked")" = refused
    touch "$tmp/holder-go"
    wait_for 60 test -e "$tmp/holder-done"
    test "$(python3 "$tmp/other.py" "$top/locked")" = locked
    touch "$tmp/holder-end"
    wait $holder
}

# A file that is mapped into memory.
mapped() {
    head -c 100000 /dev/zero >"$top/mapped"
    python3 - "$top/mapped" <<'PY'
import mmap, sys
with open(sys.argv[1], "r+b") as f:
    m = mmap.mmap(f.fileno(), 0)
    m[50000:50005] = b"hello"
    m.flush()
    m.close()
PY
    test "$(dd if="$top/mapped" bs=1 skip=50000 count=5 2>/dev/null)" = hello
    test "$(wc -c <"$top/mapped" | tr -d ' ')" = 100000
}

repository() {
    local src=$tmp/src c i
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
    local appledouble
    appledouble=$(find "$top/clone" -name '._*' | wc -l | tr -d ' ')
    info "files of extended attributes (._*) in the clone: $appledouble"
    if [ "$appledouble" = 0 ]; then
        git -C "$top/clone" fsck --strict
    fi
    test "$(git -C "$top/clone" rev-parse HEAD)" = "$(git -C "$src" rev-parse HEAD)"
    test -z "$(git -C "$top/clone" status --porcelain | grep -v '/\._\|^?? \._' || true)"
    diff -r --exclude=.git --exclude='._*' "$src" "$top/clone"
    echo change >>"$top/clone/f1.txt"
    git -C "$top/clone" -c user.email=test@example.org -c user.name=test commit -q -am "on the mount"
    test "$(git -C "$top/clone" log --oneline | wc -l | tr -d ' ')" = 4
}

sum() {
    (cd "$top" && find . -type f -print0 | sort -z | xargs -0 shasum -a 256 | shasum -a 256)
}

remove() {
    rm -rf "$top"
    test ! -e "$top"
    test -z "$(ls -A "$mnt")"
}

check 'files and directories' files
check 'modes and owners' modes
check 'a large file' large
check 'many small files' many
check 'times of a file' times
check 'extended attributes' attributes
check 'a file that is removed while open' unlinked
check 'locks' locks
check 'a file that is mapped' mapped
check 'git' repository

# These change the server, so they run here and not in a shell of their own.
step() {
    local name=$1
    shift
    : >"$work/info"
    "$@" >"$work/check.out" 2>&1
    local rc=$?
    cat "$work/info"
    if [ $rc = 0 ]; then
        echo "PASS  $name"
        passed=$((passed + 1))
    else
        echo "FAIL  $name"
        tail -n 12 "$work/check.out" | sed 's/^/      /'
        failed=$((failed + 1))
    fi
}
# The mount goes with the server, and what was written is there again.
restart_all() {
    local before
    before=$(sum) || return 1
    kill -TERM "$fuse_pid"
    wait_for 60 not_mounted || { echo "the mount stays when the server has stopped"; return 1; }
    wait "$fuse_pid" || { echo "the server ended with an error"; return 1; }
    test -z "$(ls -A "$mnt")" || { echo "the directory of the mount is not empty"; return 1; }
    serve || { echo "the server did not mount again"; tail -n 5 "$work/server.log"; return 1; }
    test "$(sum)" = "$before" || { echo "the files differ after the server started again"; return 1; }
}
# A server that is killed: its mount is gone or can be taken away, and the
# next one has what programs had synced.
crash_all() {
    echo synced >"$top/synced" || return 1
    python3 -c 'import os, sys; fd = os.open(sys.argv[1], os.O_RDONLY); os.fsync(fd)' "$top/synced" || return 1
    kill -KILL "$fuse_pid"
    wait "$fuse_pid" 2>/dev/null
    if wait_for 30 not_mounted; then
        info "the mount of a server that was killed went by itself"
    else
        info "the mount of a server that was killed stays, and is taken away by hand"
        umount "$mnt" || diskutil unmount force "$mnt" || return 1
        wait_for 30 not_mounted || { echo "the dead mount cannot be taken away"; return 1; }
    fi
    serve || { echo "the server did not mount again"; tail -n 5 "$work/server.log"; return 1; }
    test "$(cat "$top/synced")" = synced || { echo "a file that was synced is not there after the crash"; return 1; }
    cmp "$tmp/big" "$top/big" || return 1
}
step 'the mount goes with the server, and the files are there again' restart_all
step 'a server that is killed' crash_all
check 'everything is removed' remove

# Whatever was done, the file system must be consistent afterwards: as the
# server leaves it, and again after a garbage collection.
kill -TERM "$fuse_pid"
wait "$fuse_pid" || { echo "FAIL  the server ended with an error"; failed=$((failed + 1)); }
fuse_pid=
echo "--- warnings and errors of the server ---"
grep -E 'level=(WARN|ERROR)' "$work/server.log" | tail -n 30
check_fs() {
    echo "--- fsck $1 ---"
    "${nfs[@]}" --log-level warn fsck --verify-data | tee "$work/fsck.out"
    grep -q '^0 problems' "$work/fsck.out" || { echo "FAIL  fsck $1"; failed=$((failed + 1)); }
}
check_fs "after the server stopped"
echo "--- gc ---"
"${nfs[@]}" --log-level warn gc || failed=$((failed + 1))
check_fs "after the garbage collection"

echo "NFS4S3-TEST-DONE: $passed passed, $failed failed (logs in $logs)"
if [ $failed -gt 0 ]; then
    exit 1
fi
