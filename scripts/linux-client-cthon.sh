#!/bin/bash
# Runs the Connectathon NFS test suite (cthon04) on the mounted server: the
# basic, general, special and lock tests. Runs inside the virtual machine of
# linux-client-test.sh, as root:
#
#   GUEST_SCRIPT=scripts/linux-client-cthon.sh scripts/linux-client-test.sh
set -euxo pipefail
echo NFS4S3-TEST-BEGIN
uname -r

. /root/lib.sh
packages nfs git build pkg-config libtirpc-dev time

git clone -q git://git.linux-nfs.org/projects/steved/cthon04.git /root/cthon04
cd /root/cthon04
git checkout -q 86a4501a6e1e415844dc632894a85a5253cc1505
make >/root/make.log 2>&1 || {
    tail -n 50 /root/make.log
    exit 1
}

mnt=/mnt/nfs
mkdir -p $mnt
mount -t nfs4 -o "vers=4.1,port=$NFS_PORT,hard,timeo=600" 10.0.2.2:/ $mnt

# -a: all four groups; -t: with the timings, which are the full runs.
NFSTESTDIR=$mnt/cthon ./runtests -a -t 2>&1 | tee /root/cthon.log
grep -q 'All tests completed' /root/cthon.log
cd /
umount $mnt
echo NFS4S3-TEST-DONE
