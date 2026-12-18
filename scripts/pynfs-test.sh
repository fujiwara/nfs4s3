#!/bin/bash
# Runs pynfs, the NFSv4.1 protocol test suite, against the server.
#
# Usage: scripts/pynfs-test.sh [FLAG-OR-TEST...]   (default: all reboot)
#
# The reboot tests kill the server and start it again. The lease time of the
# server, which is how long many tests sleep, is LEASE_TIME (default 15s).
#
# PYNFS_TIMEOUT (default 2400) is how many seconds the suite may take.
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
    rm -rf "$work"
}
trap cleanup EXIT

docker build --quiet --tag nfs4s3-pynfs "$root/scripts/pynfs" >/dev/null

# The logs are written where they stay, so that they are there however the
# script ends.
: >"$cache/last-server.log"
ln -s "$cache/last-server.log" "$work/server.log"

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
pynfs_container=nfs4s3-pynfs-$$
# A test that waits for ever must not take the logs with it: stop the suite
# after PYNFS_TIMEOUT seconds, and show what it did until then.
# The suite ignores the signal that docker passes on to it, so the client is
# killed, and the container removed afterwards.
timeout --kill-after=5 "${PYNFS_TIMEOUT:-2400}" docker run --rm --name "$pynfs_container" --network host --volume "$work:/out" nfs4s3-pynfs \
    "127.0.0.1:$nfs_port/" --maketree --minorversion=1 --serverhelper=/serverhelper.sh --json=/out/results.json "$@" \
    >"$cache/last.log" 2>&1 || status=$?
if [ "${status:-0}" = 124 ] || [ "${status:-0}" = 137 ]; then
    docker rm --force "$pynfs_container" >/dev/null 2>&1 || true
    echo "pynfs did not finish within ${PYNFS_TIMEOUT:-2400} seconds; the end of its log:" >&2
    tail -n 40 "$cache/last.log" >&2
    echo "--- the end of the log of the server ---" >&2
    tail -n 40 "$work/server.log" >&2
    exit 1
fi
cp "$work/results.json" "$cache/results.json"
python3 "$root/scripts/pynfs/summary.py" "$cache/results.json" "$root/scripts/pynfs/expected-failures.txt"
