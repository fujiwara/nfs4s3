#!/bin/bash
# Runs pjdfstest, a test suite for POSIX file system semantics, on a FUSE
# mount: the server runs in the virtual machine of linux-client-test.sh
# with --fuse-mount, on a file system of its own in the S3 of the test.
#
#   GUEST_SCRIPT=scripts/linux-fuse-pjdfstest.sh TIMEOUT=3600 scripts/linux-client-test.sh
#
# The script passes when no test fails.
set -euxo pipefail
echo NFS4S3-TEST-BEGIN
uname -r

. /root/lib.sh
packages git build autoconf automake perl fuse3

clone https://github.com/pjd/pjdfstest /root/pjdfstest
cd /root/pjdfstest
git checkout -q 85a8aea9e685999ef0540392fd80535f873d7ff7
autoreconf -ifs >/dev/null 2>&1
./configure >/dev/null
make -s pjdfstest >/dev/null

# FUSE_ARGS are more flags for the server, such as --fuse-no-writeback-cache.
# shellcheck disable=SC2086
fuse_mount pjdfstest ${FUSE_ARGS:-}
# The server, which is root here, has told the kernel to read ahead as much
# as a request holds.
test "$(cat "/sys/class/bdi/$(mountpoint -d /mnt/pjdfstest)/read_ahead_kb")" = 1024
mkdir /mnt/pjdfstest/pjdfstest
cd /mnt/pjdfstest/pjdfstest

set +x
status=0
prove -r /root/pjdfstest/tests >/root/prove.log 2>&1 || status=$?
# The lines of the files that failed, and the summary.
grep -v ' ok$' /root/prove.log | tail -n 150
cd /
guest_server_stop
if [ $status -ne 0 ]; then
    echo "pjdfstest failed"
    exit 1
fi
echo "pjdfstest passed"
