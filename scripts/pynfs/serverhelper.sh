#!/bin/sh
# Called by the reboot tests of pynfs to restart the server, which runs
# outside the container: scripts/pynfs-test.sh watches for the request.
set -eu
if [ "$1" != reboot ]; then
    echo "unknown request: $*" >&2
    exit 1
fi
rm -f /out/restart-done
touch /out/restart-request
while [ ! -e /out/restart-done ]; do
    sleep 0.1
done
rm -f /out/restart-done
