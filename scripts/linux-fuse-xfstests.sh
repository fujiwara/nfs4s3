#!/bin/bash
# Runs xfstests, the test suite of the Linux file systems, on FUSE mounts:
# the tests of the group "quick" that apply to a FUSE file system. Runs
# inside the virtual machine of linux-client-test.sh, as root, where a
# server with --fuse-mount is started for every mount that the tests ask
# for, on two file systems in the S3 of the test:
#
#   make test-fuse-xfstests
#
# XFSTESTS_ARGS replaces the selection of the tests, such as
# "generic/013 generic/126"; the failures are then only reported.
#
# XFSTESTS_SHARD runs a part of the group, so that several virtual machines
# share it: "2/4" is the second of four parts. Every fourth test goes to a
# part, as the slow tests are next to each other.
#
# The script passes when exactly the tests named in the list of expected
# failures at its end fail; a part passes when no other test fails. With
# --fuse-no-writeback-cache in FUSE_ARGS one more is expected to fail.
set -euxo pipefail
echo NFS4S3-TEST-BEGIN
uname -r

. /root/lib.sh
packages git build fuse3 acl attr autoconf automake pkg-config bc dbench dump e2fsprogs fio gawk indent \
    libacl1-dev libaio-dev libcap-dev libgdbm-dev libtool-bin liburing-dev libuuid1 \
    psmisc python3 quota sed uuid-dev uuid-runtime xfsprogs xfslibs-dev sqlite3 libattr1-dev

clone https://git.kernel.org/pub/scm/fs/xfs/xfstests-dev.git /root/xfstests
cd /root/xfstests
# v2026.12.07
git checkout -q 51346b3cce8c5a8b60b1ad890fa8773b558d0369
# The tests expect a FUSE mount to be of the type "fuse"; this one is
# "fuse.nfs4s3", as those of other FUSE file systems that the tests know.
# Before that they make "nfs" of every "nfs4" in the type.
sed -i "s|-e 's/fuse.ceph-fuse/ceph-fuse/'|& -e 's/fuse.nfss3/fuse/'|" common/rc
grep -q "fuse.nfss3/fuse" common/rc
make -j"$(nproc)" >/root/make.log 2>&1 || {
    tail -n 50 /root/make.log
    exit 1
}

# The users that the tests switch to.
useradd -m fsgqa
useradd fsgqa2
useradd --badname 123456-fsgqa

# Two file systems: one that the tests keep, one that they empty. The tests
# mount and unmount them with "mount -t fuse.nfs4s3 NAME DIR", which runs
# this helper: it starts the server of the file system NAME and returns
# when the directory is mounted. The server ends when it is unmounted.
curl -fsS -o /root/nfs4s3 "http://10.0.2.2:$HTTP_PORT/nfs4s3"
chmod +x /root/nfs4s3
cat >/sbin/mount.fuse.nfs4s3 <<HELPER
#!/bin/bash
name=\$1 dir=\$2
export AWS_ACCESS_KEY_ID=nfs4s3test AWS_SECRET_ACCESS_KEY=nfs4s3testsecret AWS_REGION=us-east-1
common=(/root/nfs4s3 --bucket nfs4s3-test --fs-id "\$name" --endpoint "http://10.0.2.2:$S3_PORT" --path-style --dir "/root/meta-\$name" --log-format text)
if [ "\${3:-}" = init ]; then
    exec "\${common[@]}" init
fi
if [ "\${3:-}" = fsck ]; then
    exec "\${common[@]}" fsck
fi
# A mount that is there is changed by the kernel alone (read-only and back).
case " \$* " in
*remount*) exec mount -i -t fuse.nfs4s3 "\$@" ;;
esac
# One server serves a file system, so it is mounted in one place.
if grep -q "^\$name [^ ]* fuse.nfs4s3 " /proc/mounts; then
    echo "\$name is mounted already" >&2
    # The tests mount what df does not list. Why it did not, if it is here:
    # what df says now, with its errors, and the last lines of the server.
    {
        date
        grep "^\$name " /proc/mounts
        df -T -P -k 2>&1 | grep -e "\$name" -e "^df:"
        tail -n 5 "/root/server-\$name.log"
    } >>/root/mounted-already.log 2>&1
    exit 1
fi
# The server of the mount before this one may still be on its way out.
if [ -f "/run/nfs4s3-\$name.pid" ]; then
    while kill -0 "\$(cat "/run/nfs4s3-\$name.pid")" 2>/dev/null; do
        sleep 0.05
    done
fi
# The server uses its own mount for a moment after the kernel lists it, and
# a mount that is in use cannot be unmounted ("target is busy"): some tests
# unmount at once. So this waits until the server says that it has mounted.
mounted=\$(grep -c "msg=mounted" "/root/server-\$name.log" 2>/dev/null || true)
setsid "\${common[@]}" serve --fuse-mount "\$dir" ${FUSE_ARGS:-} >>"/root/server-\$name.log" 2>&1 </dev/null &
pid=\$!
echo \$pid >"/run/nfs4s3-\$name.pid"
for _ in \$(seq 600); do
    if [ "\$(grep -c "msg=mounted" "/root/server-\$name.log")" -gt "\${mounted:-0}" ] &&
        grep -q "^\$name \$dir fuse.nfs4s3 " /proc/mounts; then
        exit 0
    fi
    if ! kill -0 \$pid 2>/dev/null; then
        break
    fi
    sleep 0.1
done
tail -n 5 "/root/server-\$name.log" >&2
exit 1
HELPER
chmod +x /sbin/mount.fuse.nfs4s3
mkdir -p /mnt/test /mnt/scratch
mount.fuse.nfs4s3 xfstest /mnt/test init
mount.fuse.nfs4s3 xfsscratch /mnt/scratch init
cat >local.config <<CONFIG
export FSTYP=fuse
export FUSE_SUBTYP=.nfs4s3
export TEST_DEV=xfstest
export TEST_DIR=/mnt/test
export SCRATCH_DEV=xfsscratch
export SCRATCH_MNT=/mnt/scratch
CONFIG
mount -t fuse.nfs4s3 xfstest /mnt/test

set +x
sed -n '/^# NOT RUN$/,/^# EXPECTED FAILURES$/p' /root/guest.sh | sed -n 's/^# \([a-z]*\/[0-9]*\)$/\1/p' >/root/exclude.txt
selection=${XFSTESTS_ARGS:--g quick}
if [ -n "${XFSTESTS_SHARD:-}" ]; then
    # The tests of the group, from the list that the build made.
    part=${XFSTESTS_SHARD%/*} parts=${XFSTESTS_SHARD#*/}
    awk '/^[0-9]/ && / quick( |$)/ { print "generic/" $1 }' tests/generic/group.list >/root/group.txt
    awk -v part="$part" -v parts="$parts" 'NR % parts == part - 1' /root/group.txt >/root/part.txt
    echo "part $XFSTESTS_SHARD: $(wc -l </root/part.txt) of $(wc -l </root/group.txt) tests"
    test -s /root/part.txt
    selection=$(tr '\n' ' ' </root/part.txt)
fi
# shellcheck disable=SC2086
./check -E /root/exclude.txt $selection >/root/check.log 2>&1 || true
# What did not pass, and the summary.
grep -v -e '^[a-z]*/[0-9]* *[0-9]*s' -e '^[a-z]*/[0-9]* *$' /root/check.log | grep -v 'not run' | tail -n 200
echo "--- not run: $(grep -c 'not run' /root/check.log || true) tests, for these reasons ---"
grep -o '\[not run\].*' /root/check.log | sed -e 's/^\[not run\] *//' -e 's/[0-9][0-9]*/N/g' | cut -c 1-100 | sort | uniq -c | sort -rn | head -n 40 || true

sed -n 's/^Failures: //p' /root/check.log | tr ' ' '\n' | grep . | sort >/root/failed.txt || true
expected='/^# EXPECTED FAILURES$/,/^# AND WITHOUT THE WRITE-BACK CACHE$/p'
case " ${FUSE_ARGS:-} " in
*" --fuse-no-writeback-cache "*) expected='/^# EXPECTED FAILURES$/,$p' ;;
esac
sed -n "$expected" /root/guest.sh | sed -n 's/^# \([a-z]*\/[0-9]*\)$/\1/p' | sort >/root/expected.txt
echo "--- failed ---"
cat /root/failed.txt
for t in $(cat /root/failed.txt); do
    echo "--- $t ---"
    tail -n 25 "results/$t.out.bad" 2>/dev/null | cut -c 1-200 || true
    tail -n 25 "results/$t.full" 2>/dev/null | cut -c 1-200 || true
    tail -n 25 "results/$t.mountfail" 2>/dev/null | cut -c 1-200 || true
done
if [ -s /root/mounted-already.log ]; then
    echo "--- mounts of what was mounted already ---"
    tail -n 60 /root/mounted-already.log | cut -c 1-300
fi
for name in xfstest xfsscratch; do
    # Every start of a server on a file system that has a snapshot of its
    # metadata warns that it took it.
    if grep -E 'level=(WARN|ERROR)' "/root/server-$name.log" | grep -v 'snapshot baseline adopted' >/root/problems.log; then
        echo "--- warnings and errors of the server of $name ---"
        tail -n 20 /root/problems.log | cut -c 1-300
    fi
done
if ! grep -q '^Ran: ' /root/check.log; then
    echo "the tests did not run to the end"
    tail -n 30 /root/check.log
    exit 1
fi

# What the tests left must be sound.
for name in xfstest xfsscratch; do
    dir=$(awk -v name="$name" '$1 == name && $3 == "fuse.nfs4s3" { print $2 }' /proc/mounts)
    if [ -n "$dir" ]; then
        umount "$dir"
    fi
    while kill -0 "$(cat "/run/nfs4s3-$name.pid" 2>/dev/null)" 2>/dev/null; do
        sleep 0.1
    done
    mount.fuse.nfs4s3 "$name" - fsck | tee /root/fsck.log
    grep -q '^0 problems' /root/fsck.log
done

if [ -n "${XFSTESTS_SHARD:-}" ]; then
    if [ -n "$(comm -13 /root/expected.txt /root/failed.txt)" ]; then
        echo "tests failed that are not expected to"
        exit 1
    fi
elif [ -z "${XFSTESTS_ARGS:-}" ] && ! diff /root/expected.txt /root/failed.txt; then
    echo "the failures differ from the expected ones"
    exit 1
fi
echo NFS4S3-TEST-DONE
exit 0

# NOT RUN
#
# The test mounts one file system at two directories. A second server of a
# file system takes it over from the first.
# generic/732
#
# The test opens 50,000 files without a name in each of its threads, and
# every one of them is a commit to S3: most of an hour.
# generic/531
#
# EXPECTED FAILURES
#
# The tests make a device node and open it. A FUSE mount that the server
# makes itself has nodev: a device node is kept and listed, and not opened.
# generic/184
# generic/434
#
# A write into a range that was allocated must not make the file take more
# space. An allocation reserves nothing, so the range takes space when
# written.
# generic/568
#
# The times of a file are set to the largest and smallest that the kernel
# takes, and must be the same after a new mount. An inode holds the years
# 1678 to 2262, and a time outside of them becomes the nearest of those.
# generic/634
#
# Reading a file must set its access time. Reads set no time: each would be
# a commit. The test also finds, after a new mount, another change time
# than the kernel showed before: the kernel keeps the times of a write
# itself, and of those the server stores the modification time.
# generic/003
#
# AND WITHOUT THE WRITE-BACK CACHE
#
# The test looks for the smallest hole that the file system keeps and finds
# two bytes: holes are kept to the byte, and the kernel sends writes as they
# are. From that it computes offsets that are past the end of its file.
# With the cache the kernel sends whole pages.
# generic/490
