#!/bin/bash
# Runs pjdfstest, a test suite for POSIX file system semantics, on the
# mounted server. Runs inside the virtual machine of linux-client-test.sh,
# as root:
#
#   GUEST_SCRIPT=scripts/linux-client-pjdfstest.sh TIMEOUT=3600 scripts/linux-client-test.sh
#
# The script passes when exactly the tests named in the list of expected
# failures at its end fail.
set -euxo pipefail
echo NFS4S3-TEST-BEGIN
uname -r

export DEBIAN_FRONTEND=noninteractive
# A mirror that is being updated fails for a moment.
for try in 1 2 3 4 5; do
    if apt-get update -qq && apt-get install -y -qq nfs-common git gcc make autoconf automake libc6-dev perl >/dev/null; then
        break
    fi
    test $try != 5
    sleep 20
done

git clone -q https://github.com/pjd/pjdfstest /root/pjdfstest
cd /root/pjdfstest
git checkout -q 85a8aea9e685999ef0540392fd80535f873d7ff7
autoreconf -ifs >/dev/null 2>&1
./configure >/dev/null
make -s pjdfstest >/dev/null

mnt=/mnt/nfs
mkdir -p $mnt
mount -t nfs4 -o "vers=4.1,port=$NFS_PORT,hard,timeo=600" 10.0.2.2:/ $mnt
mkdir $mnt/pjdfstest
cd $mnt/pjdfstest

set +x
prove -r /root/pjdfstest/tests >/root/prove.log 2>&1 || true
# The lines of the files that failed, and the summary.
grep -v ' ok$' /root/prove.log | tail -n 150

# Compare the failures with those that are expected: "file: test numbers".
sed -n 's|^/root/pjdfstest/tests/\(.*\.t\) *(Wstat.*Failed: \([1-9][0-9]*\))$|\1 \2|p' /root/prove.log | sort >/root/failed.txt
sed -n '/^# EXPECTED FAILURES$/,$p' /root/guest.sh | sed -n 's/^# \([a-z_]*\/[0-9]*\.t [0-9]*\)$/\1/p' | sort >/root/expected.txt
echo "--- failed, with the number of failed tests per file ---"
cat /root/failed.txt
if ! diff /root/expected.txt /root/failed.txt; then
    echo "the failures differ from the expected ones"
    exit 1
fi
cd /
umount $mnt
echo NFS4S3-TEST-DONE
exit 0

# EXPECTED FAILURES
#
# The Linux client renames a file that is removed while it has it open, and
# removes it on the last close, so the link count stays 1:
# unlink/14.t 1
