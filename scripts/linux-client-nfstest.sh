#!/bin/bash
# Runs NFStest on the server: nfstest_posix, which checks what the calls of
# POSIX do on a mount, and nfstest_lock, which checks locks between
# processes and what the client sends for them. Runs inside the virtual
# machine of linux-client-test.sh, as root:
#
#   GUEST_SCRIPT=scripts/linux-client-nfstest.sh scripts/linux-client-test.sh
#
# The script passes when exactly the checks named in the list of expected
# failures at its end fail.
#
# Not run: nfstest_delegation (the server grants no delegations),
# nfstest_cache (needs a second client), and nfstest_dio, which tests the
# direct I/O of the client and did not end within 50 minutes.
set -euxo pipefail
echo NFS4S3-TEST-BEGIN
uname -r

. /root/lib.sh
packages nfs git python3 tcpdump

git clone -q git://git.linux-nfs.org/projects/mora/nfstest.git /root/nfstest
cd /root/nfstest
git checkout -q 94089545caa18bbe4be1b055125d0721fe8dee80
export PYTHONPATH=/root/nfstest

set +x
for t in posix lock; do
    echo "--- nfstest_$t ---"
    # The status says only whether a check failed; the lists decide.
    timeout 2400 "./test/nfstest_$t" --server 10.0.2.2 --export / --nfsversion 4.1 --port "$NFS_PORT" --mtopts hard \
        >"/root/$t.out" 2>&1 || true
    grep -B 12 -A 3 '^ *FAIL: ' "/root/$t.out" | cut -c 1-200 | head -n 200 || true
    if ! grep -E '^[0-9]+ tests \(' "/root/$t.out"; then
        echo "nfstest_$t did not run to the end"
        tail -n 30 "/root/$t.out"
        exit 1
    fi
    sed -n "s/^ *FAIL: /$t: /p" "/root/$t.out" >>/root/failed.txt
done
sort -o /root/failed.txt /root/failed.txt
sed -n '/^# EXPECTED FAILURES$/,$p' /root/guest.sh | sed -n 's/^# \([a-z]*: .*\)$/\1/p' | sort >/root/expected.txt
if ! diff /root/expected.txt /root/failed.txt; then
    echo "the failures differ from the expected ones"
    exit 1
fi
echo NFS4S3-TEST-DONE
exit 0

# EXPECTED FAILURES
#
# A read does not update the access time: that would be a commit for
# every read.
# posix: read - file st_atime should be updated
