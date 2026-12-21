#!/bin/bash
# Runs inside the virtual machine of linux-client-test.sh, as root: the
# long-running test. It fetches its workload, linux-client-soak.py, from
# the HTTP server of the test and runs it for SOAK_SECONDS, with a restart
# of the NFS server every RESTART_SECONDS.
set -euo pipefail
echo NFS4S3-TEST-BEGIN
uname -r

. /root/lib.sh
packages nfs python3 curl

mnt=/mnt/nfs
mkdir -p $mnt
mount -t nfs4 -o "vers=$NFS_VERS,port=$NFS_PORT,hard,timeo=600" 10.0.2.2:/ $mnt
grep nfs4 /proc/mounts

curl --fail --silent --show-error --output /root/soak.py "http://10.0.2.2:$HTTP_PORT/linux-client-soak.py"
python3 /root/soak.py $mnt "${SOAK_SECONDS:-600}" "${RESTART_SECONDS:-150}" "$NFS_PORT" "$HTTP_PORT"
df -h $mnt
umount $mnt
echo "soak test passed"
