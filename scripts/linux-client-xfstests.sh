#!/bin/bash
# Runs xfstests, the test suite of the Linux file systems, on the mounted
# server: the tests of the group "quick" that apply to NFS. Runs inside the
# virtual machine of linux-client-test.sh, as root:
#
#   GUEST_SCRIPT=scripts/linux-client-xfstests.sh TIMEOUT=7200 scripts/linux-client-test.sh
#
# XFSTESTS_ARGS replaces the selection of the tests, such as "generic/013".
#
# The script passes when exactly the tests named in the list of expected
# failures at its end fail.
set -euxo pipefail
echo NFS4S3-TEST-BEGIN
uname -r

. /root/lib.sh
packages nfs git build acl attr autoconf automake pkg-config bc dbench dump e2fsprogs fio gawk indent \
    libacl1-dev libaio-dev libcap-dev libgdbm-dev libtool-bin liburing-dev libuuid1 \
    psmisc python3 quota sed uuid-dev uuid-runtime xfsprogs xfslibs-dev sqlite3 libattr1-dev

git clone -q https://git.kernel.org/pub/scm/fs/xfs/xfstests-dev.git /root/xfstests
cd /root/xfstests
# v2026.12.07
git checkout -q 51346b3cce8c5a8b60b1ad890fa8773b558d0369
make -j"$(nproc)" >/root/make.log 2>&1 || {
    tail -n 50 /root/make.log
    exit 1
}

# The users that the tests switch to.
useradd -m fsgqa
useradd fsgqa2
useradd --badname 123456-fsgqa

# Two directories of the server: one that the tests keep, one that they
# make anew.
opts="vers=4.1,port=$NFS_PORT,hard,timeo=600"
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
# shellcheck disable=SC2086
./check -nfs -E /root/exclude.txt ${XFSTESTS_ARGS:--g quick} >/root/check.log 2>&1 || true
# What did not pass, and the summary.
grep -v -e '^[a-z]*/[0-9]* *[0-9]*s' -e '^[a-z]*/[0-9]* *$' /root/check.log | grep -v 'not run' | tail -n 200
echo "--- not run: $(grep -c 'not run' /root/check.log) tests ---"

sed -n 's/^Failures: //p' /root/check.log | tr ' ' '\n' | grep . | sort >/root/failed.txt || true
sed -n '/^# EXPECTED FAILURES$/,$p' /root/guest.sh | sed -n 's/^# \([a-z]*\/[0-9]*\)$/\1/p' | sort >/root/expected.txt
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
if [ -z "${XFSTESTS_ARGS:-}" ] && ! diff /root/expected.txt /root/failed.txt; then
    echo "the failures differ from the expected ones"
    exit 1
fi
echo NFS4S3-TEST-DONE
exit 0

# NOT RUN
#
# EXPECTED FAILURES
#
