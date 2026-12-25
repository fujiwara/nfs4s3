#!/bin/bash
# Runs xfstests, the test suite of the Linux file systems, on the mounted
# server: the tests of the group "quick" that apply to NFS. Runs inside the
# virtual machine of linux-client-test.sh, as root:
#
#   make test-xfstests
#
# XFSTESTS_ARGS replaces the selection of the tests, such as
# "generic/013 generic/126"; the failures are then only reported.
#
# XFSTESTS_SHARD runs a part of the group, so that several virtual machines
# share it: "2/4" is the second of four parts. Every fourth test goes to a
# part, as the slow tests are next to each other.
#
# The script passes when exactly the tests named in the list of expected
# failures at its end fail; a part passes when no other test fails.
set -euxo pipefail
echo NFS4S3-TEST-BEGIN
uname -r

. /root/lib.sh
packages nfs git build acl attr autoconf automake pkg-config bc dbench dump e2fsprogs fio gawk indent \
    libacl1-dev libaio-dev libcap-dev libgdbm-dev libtool-bin liburing-dev libuuid1 \
    psmisc python3 quota sed uuid-dev uuid-runtime xfsprogs xfslibs-dev sqlite3 libattr1-dev

clone https://git.kernel.org/pub/scm/fs/xfs/xfstests-dev.git /root/xfstests
cd /root/xfstests
# v2026.12.07
git checkout -q 51346b3cce8c5a8b60b1ad890fa8773b558d0369
# The tests of clones compare two ranges with cmp, each read by a process
# that the shell does not wait for. When the ranges differ, cmp ends at the
# first difference, and a test that ends with such a comparison removes its
# directory while the readers have their files open: the client renames
# those files instead of removing them, and the directory is not empty
# (generic/118, once in the weeks that these tests have run). The readers
# are waited for instead.
cat >/root/compare.sed <<'SED'
/^\tcmp -s <(_read_range "\$file1" "\$offset1" "\$len") \\$/{
N
c\
\t[ "$(_read_range "$file1" "$offset1" "$len" | md5sum)" = "$(_read_range "$file2" "$offset2" "$len" | md5sum)" ]
}
SED
sed -i -f /root/compare.sed common/reflink
if grep -q 'cmp -s <(_read_range' common/reflink; then
    echo "the comparison of ranges in common/reflink is not the one that this script replaces"
    exit 1
fi
make -j"$(nproc)" >/root/make.log 2>&1 || {
    tail -n 50 /root/make.log
    exit 1
}

# The users that the tests switch to.
useradd -m fsgqa
useradd fsgqa2
useradd --badname 123456-fsgqa

# Two directories of the server: one that the tests keep, one that they
# make anew. Both are in the one file system of the server, and the client
# would use one superblock for the two mounts, so that a test that remounts
# one of them read-only (generic/306) does that to the other as well:
# nosharecache gives each mount its own.
opts="vers=$NFS_VERS,port=$NFS_PORT,hard,timeo=600,nosharecache"
# The tests of clones size their files in blocks, 2000 of them and more, and
# a client takes the size of a write for the block size: 1 MiB, which makes
# files of gigabytes. They run with 4.2 only.
if [ "$NFS_VERS" = 4.2 ]; then
    opts="$opts,bsize=4096"
fi
mkdir -p /mnt/nfs /mnt/test /mnt/scratch
mount -t nfs4 -o "$opts" 10.0.2.2:/ /mnt/nfs
mkdir /mnt/nfs/test /mnt/nfs/scratch
umount /mnt/nfs
cat >local.config <<CONFIG
export FSTYP=nfs
export TEST_DEV=10.0.2.2:/test
export TEST_DIR=/mnt/test
export SCRATCH_DEV=10.0.2.2:/scratch
export SCRATCH_MNT=/mnt/scratch
export TEST_FS_MOUNT_OPTS="-o $opts"
export MOUNT_OPTIONS="-o $opts"
CONFIG

set +x
sed -n '/^# NOT RUN$/,/^# EXPECTED FAILURES$/p' /root/guest.sh | sed -n 's/^# \([a-z]*\/[0-9]*\)$/\1/p' >/root/exclude.txt
selection=${XFSTESTS_ARGS:--g quick}
if [ -n "${XFSTESTS_SHARD:-}" ]; then
    # The tests of the group, from the lists that the build made.
    part=${XFSTESTS_SHARD%/*} parts=${XFSTESTS_SHARD#*/}
    for dir in generic nfs; do
        awk -v dir="$dir" '/^[0-9]/ && / quick( |$)/ { print dir "/" $1 }' "tests/$dir/group.list"
    done >/root/group.txt
    awk -v part="$part" -v parts="$parts" 'NR % parts == part - 1' /root/group.txt >/root/part.txt
    echo "part $XFSTESTS_SHARD: $(wc -l </root/part.txt) of $(wc -l </root/group.txt) tests"
    test -s /root/part.txt
    selection=$(tr '\n' ' ' </root/part.txt)
fi
# shellcheck disable=SC2086
./check --fs nfs -E /root/exclude.txt $selection >/root/check.log 2>&1 || true
# What did not pass, and the summary.
grep -v -e '^[a-z]*/[0-9]* *[0-9]*s' -e '^[a-z]*/[0-9]* *$' /root/check.log | grep -v 'not run' | tail -n 200
echo "--- not run: $(grep -c 'not run' /root/check.log || true) tests, for these reasons ---"
grep -o '\[not run\].*' /root/check.log | sed -e 's/^\[not run\] *//' -e 's/[0-9][0-9]*/N/g' | cut -c 1-100 | sort | uniq -c | sort -rn | head -n 40 || true

sed -n 's/^Failures: //p' /root/check.log | tr ' ' '\n' | grep . | sort >/root/failed.txt || true
{
    sed -n '/^# EXPECTED FAILURES$/,/^# EXPECTED FAILURES WITH NFSv4.2$/p' /root/guest.sh
    if [ "$NFS_VERS" = 4.2 ]; then
        sed -n '/^# EXPECTED FAILURES WITH NFSv4.2$/,$p' /root/guest.sh
    fi
} | sed -n 's/^# \([a-z]*\/[0-9]*\)$/\1/p' | sort >/root/expected.txt
echo "--- failed ---"
cat /root/failed.txt
for t in $(cat /root/failed.txt); do
    echo "--- $t ---"
    tail -n 25 "results/$t.out.bad" 2>/dev/null | cut -c 1-200 || true
done
if ! grep -q '^Ran: ' /root/check.log; then
    echo "the tests did not run to the end"
    tail -n 30 /root/check.log
    exit 1
fi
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
# EXPECTED FAILURES
#
# EXPECTED FAILURES WITH NFSv4.2
#
# A write into a range that was allocated must not make the file take more
# space. ALLOCATE reserves nothing, so the range takes space when written.
# generic/568
#
# A clone of the end of a file, which is not a whole block, into the middle
# of another file must be refused. The server has no blocks and clones any
# range.
# generic/518
