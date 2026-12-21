#!/bin/bash
# Tests the server with the NFSv4.1 client of macOS. Runs on a Mac, where no
# virtual machine is needed: it starts an S3 server (versitygw) and the
# server on the Mac itself, and runs macos-client-check.sh on a mount of
# 127.0.0.1. Afterwards the file system must be consistent.
#
# It needs go, git, python3 and sudo without a password, as on the macOS
# runners of GitHub Actions. docker is not needed.
#
# Environment:
#   NFS_PORT, S3_PORT   ports on 127.0.0.1 (default 12049 and 17070)
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
nfs_port=${NFS_PORT:-12049}
s3_port=${S3_PORT:-17070}
work=$(mktemp -d)
logs=$root/.cache/macos-client
mkdir -p "$logs"

cleanup() {
    kill "${nfs_pid:-}" "${s3_pid:-}" 2>/dev/null || true
    cp "$work"/*.log "$logs/" 2>/dev/null || true
}
trap cleanup EXIT

wait_port() {
    for _ in $(seq 100); do
        if nc -z 127.0.0.1 "$1" 2>/dev/null; then
            return 0
        fi
        sleep 0.2
    done
    echo "nothing listens on port $1" >&2
    return 1
}

(cd "$root" && go build -o "$work/nfs4s3" ./cmd/nfs4s3)
# The S3 server of the other tests, built here instead of run in a container.
GOBIN=$work go install github.com/versity/versitygw/cmd/versitygw@v1.12.0

export AWS_ACCESS_KEY_ID=nfs4s3test AWS_SECRET_ACCESS_KEY=nfs4s3testsecret AWS_REGION=us-east-1
# A bucket of the posix backend is a directory.
mkdir -p "$work/s3/nfs4s3-test"
"$work/versitygw" --access "$AWS_ACCESS_KEY_ID" --secret "$AWS_SECRET_ACCESS_KEY" --port "127.0.0.1:$s3_port" \
    posix "$work/s3" >"$work/s3.log" 2>&1 &
s3_pid=$!
wait_port "$s3_port"

nfs=("$work/nfs4s3" --bucket nfs4s3-test --fs-id fs1 --endpoint "http://127.0.0.1:$s3_port" --path-style --dir "$work/local")
"${nfs[@]}" --log-level warn init --root-mode 1777
"${nfs[@]}" --log-format text serve --listen "127.0.0.1:$nfs_port" >"$work/server.log" 2>&1 &
nfs_pid=$!
wait_port "$nfs_port"

result=ok
sh "$root/scripts/macos-client-check.sh" "127.0.0.1:$nfs_port" 2>&1 | tee "$work/check.log" || result=failed
grep -q NFS4S3-TEST-DONE "$work/check.log" || result=failed

# Whatever the client did, the file system must be consistent afterwards: as
# the server leaves it, and again after a garbage collection.
kill -TERM "$nfs_pid"
wait "$nfs_pid" || true
nfs_pid=
check_fs() {
    echo "--- fsck $1 ---"
    "${nfs[@]}" --log-level warn fsck --verify-data || result=failed
}
check_fs "after the server stopped"
echo "--- gc ---"
"${nfs[@]}" --log-level warn gc || result=failed
check_fs "after the garbage collection"

if [ $result = ok ]; then
    echo "PASS"
else
    echo "--- server log ---"
    tail -n 50 "$work/server.log"
    echo "FAIL"
    exit 1
fi
