#!/bin/bash
# Looks for tests that fail now and then: runs the tests of each package
# with the race detector, several copies at once on few CPUs, so that the
# goroutines of a test get the CPU late and in another order than on an
# idle machine. A test that waits a fixed time for something, compares
# durations, or reads what a goroutine in the background changes fails here
# within minutes, where it fails once in a few weeks on a runner that is
# busy.
#
# Needs docker for the packages that talk to an S3 server; one server is
# shared by all copies. Nothing needs root.
#
# Usage: stress-tests.sh [PACKAGE...]   (default: all packages with tests)
#
# Environment:
#   COPIES   copies of a test binary that run at once (default 8)
#   COUNT    how often each copy runs every test (default 3)
#   CPUS     the CPUs the copies share, as taskset takes them (default 0,1)
#   RUN      a pattern of the tests to run (default all)
#   TIMEOUT  the timeout of one copy (default 20m)
#   KEEP     set to keep the work directory with the output of every copy
set -euo pipefail

cd "$(dirname "$0")/.."
copies=${COPIES:-8}
count=${COUNT:-3}
cpus=${CPUS:-0,1}
timeout=${TIMEOUT:-20m}
work=$(mktemp -d "${TMPDIR:-/tmp}/nfs4s3-stress.XXXXXX")
container=
cleanup() {
    if [ -n "$container" ]; then
        docker stop "$container" >/dev/null 2>&1 || true
    fi
    if [ -z "${KEEP:-}" ]; then
        rm -rf "$work"
    else
        echo "kept $work"
    fi
}
trap cleanup EXIT

if [ $# -gt 0 ]; then
    packages=("$@")
else
    mapfile -t packages < <(go list -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' ./...)
fi

# One S3 server for every copy: each test makes a bucket of its own.
if command -v docker >/dev/null; then
    export AWS_ACCESS_KEY_ID=nfs4s3test AWS_SECRET_ACCESS_KEY=nfs4s3testsecret
    port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
    image=$(sed -n 's/^const Image = "\(.*\)"$/\1/p' internal/testutil/s3test/s3test.go)
    container=$(docker run --detach --rm --publish "127.0.0.1:$port:7070" \
        --env ROOT_ACCESS_KEY=$AWS_ACCESS_KEY_ID --env ROOT_SECRET_KEY=$AWS_SECRET_ACCESS_KEY \
        "$image" posix /tmp)
    export NFS4S3_TEST_S3_ENDPOINT=http://127.0.0.1:$port
    for _ in $(seq 50); do
        if curl -s -o /dev/null "$NFS4S3_TEST_S3_ENDPOINT"; then break; fi
        sleep 0.2
    done
fi

failed=0
for pkg in "${packages[@]}"; do
    name=$(echo "$pkg" | sed 's|^\./||' | tr / _)
    dir=$(go list -f '{{.Dir}}' "$pkg")
    go test -race -c -o "$work/$name.test" "$pkg"
    start=$SECONDS
    pids=()
    for i in $(seq "$copies"); do
        # In the directory of the package, as go test runs a test binary.
        (cd "$dir" && exec taskset -c "$cpus" "$work/$name.test" \
            -test.count="$count" -test.timeout="$timeout" ${RUN:+-test.run="$RUN"} \
            >"$work/$name.$i.log" 2>&1) &
        pids+=($!)
    done
    bad=0
    for pid in "${pids[@]}"; do
        wait "$pid" || bad=$((bad + 1))
    done
    echo "$pkg: $bad of $copies copies failed, $((SECONDS - start)) s"
    if [ "$bad" -gt 0 ]; then
        failed=1
        # The tests that failed, how often, and what each said first.
        # (sed prints the first lines and reads on: head would end the
        # pipe, and with it the script.)
        cat "$work/$name".*.log | grep -a -- '^ *--- FAIL' | sed 's/ ([0-9.]*s)$//' | sort | uniq -c | sort -rn || true
        cat "$work/$name".*.log | grep -a -A3 -- '^ *--- FAIL\|^panic:\|WARNING: DATA RACE' |
            grep -a '_test.go:[0-9]*:\|^panic:\|DATA RACE' | sed 's/^ *//;s/[0-9.]*m\{0,1\}s\b/N/g' | cut -c1-300 |
            sort | uniq -c | sort -rn | sed -n '1,20p' || true
    fi
done
exit $failed
