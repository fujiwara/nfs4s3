#!/bin/bash
# Runs pynfs, the NFSv4.1 protocol test suite, against the server.
#
# Usage: scripts/pynfs-test.sh [FLAG-OR-TEST...]   (default: all reboot)
#
# The reboot tests kill the server and start it again. The lease time of the
# server, which is how long many tests sleep, is LEASE_TIME (default 15s).
#
# Needs docker, curl and python3. The results are written to
# .cache/pynfs/results.json and summarized on standard output.
set -euo pipefail

cd "$(dirname "$0")/.."
root=$PWD
cache=$root/.cache/pynfs
mkdir -p "$cache"
work=$(mktemp -d "$cache/run.XXXXXX")
s3_container=
pids=()
cleanup() {
    for pid in "${pids[@]}"; do
        kill "$pid" 2>/dev/null || true
    done
    stop_nfs
    wait 2>/dev/null || true
    if [ -n "$s3_container" ]; then
        docker rm --force "$s3_container" >/dev/null 2>&1 || true
    fi
    cp "$work/server.log" "$cache/last-server.log" 2>/dev/null || true
    rm -rf "$work"
}
trap cleanup EXIT

docker build --quiet --tag nfs4s3-pynfs "$root/scripts/pynfs" >/dev/null

. "$root/scripts/lib-test-server.sh"
start_s3
# pynfs runs as root and as other users, and expects root to be root.
start_nfs --no-root-squash --lease-time "${LEASE_TIME:-15s}"
serve_restarts &
pids+=($!)

if [ $# -eq 0 ]; then
    set -- all reboot
fi
touch "$work/results.json"
# The container shares the network of the host to reach the server on
# 127.0.0.1.
docker run --rm --network host --volume "$work:/out" nfs4s3-pynfs \
    "127.0.0.1:$nfs_port/" --maketree --minorversion=1 --serverhelper=/serverhelper.sh --json=/out/results.json "$@" \
    >"$work/pynfs.log" 2>&1 || true
cp "$work/pynfs.log" "$cache/last.log"
cp "$work/results.json" "$cache/results.json"
python3 "$root/scripts/pynfs/summary.py" "$cache/results.json" "$root/scripts/pynfs/expected-failures.txt"
