# Functions for the scripts that test the server with real clients. They
# expect $root (the repository), $work (a scratch directory) and the array
# pids, and set s3_container, s3_args, s3_direct_args and nfs_port. The caller cleans up:
# calls stop_nfs, kills the pids and removes the container.
#
# With S3_BUCKET set, they use that bucket, which must exist, with the
# credentials and the region of the environment, instead of an S3 server of
# their own. Every run creates a file system of its own in it (S3_FS_ID, by
# default named after the time) and leaves it there.
#
# With S3FAULT_ARGS set, the server reaches the S3 server of the test through
# the s3fault proxy with those arguments, such as "-delay-reply 50ms -fault
# SlowDown:1%": an S3 as slow as a distant one, and one that fails. Creating
# the file system and checking it go to the S3 server directly.

free_port() {
    python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'
}

# start_s3 runs an S3 server in a container and creates a bucket.
start_s3() {
if [ -n "${S3_BUCKET:-}" ]; then
    if [ -n "${S3FAULT_ARGS:-}" ]; then
        echo "S3FAULT_ARGS needs the S3 server of the test: a real S3 does not take requests signed for a proxy" >&2
        return 1
    fi
    s3_direct_args=()
    s3_bucket=$S3_BUCKET
    s3_fs_id=${S3_FS_ID:-test-$(date +%Y%m%d-%H%M%S)-$$}
    s3_args=()
    echo "using the bucket $s3_bucket, file system $s3_fs_id"
    return 0
fi
s3_bucket=nfs4s3-test
s3_fs_id=fs1
export AWS_ACCESS_KEY_ID=nfs4s3test AWS_SECRET_ACCESS_KEY=nfs4s3testsecret AWS_REGION=us-east-1
s3_container=$(docker run --detach --rm --publish 127.0.0.1::7070 \
    --env ROOT_ACCESS_KEY=$AWS_ACCESS_KEY_ID --env ROOT_SECRET_KEY=$AWS_SECRET_ACCESS_KEY \
    versity/versitygw:v1.12.0 posix /tmp)
s3_port=$(docker port "$s3_container" 7070/tcp | head -n 1 | sed 's/.*://')
endpoint=http://127.0.0.1:$s3_port
s3_args=(--endpoint "$endpoint" --path-style)
for _ in $(seq 100); do
    if curl --silent --output /dev/null "$endpoint"; then break; fi
    sleep 0.1
done
python3 - "$endpoint" <<'PY'
import sys, time, urllib.request, urllib.error
# Create the bucket. That takes a signed request, which is done by hand here
# so that the scripts need no AWS tools.
import datetime, hashlib, hmac, os
endpoint = sys.argv[1]
access, secret, region = os.environ["AWS_ACCESS_KEY_ID"], os.environ["AWS_SECRET_ACCESS_KEY"], os.environ["AWS_REGION"]
def sign(key, msg): return hmac.new(key, msg.encode(), hashlib.sha256).digest()
def put_bucket(name):
    now = datetime.datetime.now(datetime.timezone.utc)
    amz, day = now.strftime("%Y%m%dT%H%M%SZ"), now.strftime("%Y%m%d")
    host = endpoint.split("//")[1]
    payload = hashlib.sha256(b"").hexdigest()
    headers = f"host:{host}\nx-amz-content-sha256:{payload}\nx-amz-date:{amz}\n"
    signed = "host;x-amz-content-sha256;x-amz-date"
    canonical = f"PUT\n/{name}\n\n{headers}\n{signed}\n{payload}"
    scope = f"{day}/{region}/s3/aws4_request"
    to_sign = f"AWS4-HMAC-SHA256\n{amz}\n{scope}\n{hashlib.sha256(canonical.encode()).hexdigest()}"
    key = sign(sign(sign(sign(("AWS4" + secret).encode(), day), region), "s3"), "aws4_request")
    sig = hmac.new(key, to_sign.encode(), hashlib.sha256).hexdigest()
    req = urllib.request.Request(f"{endpoint}/{name}", method="PUT", headers={
        "x-amz-date": amz, "x-amz-content-sha256": payload,
        "Authorization": f"AWS4-HMAC-SHA256 Credential={access}/{scope}, SignedHeaders={signed}, Signature={sig}"})
    urllib.request.urlopen(req).read()
for attempt in range(100):
    try:
        put_bucket("nfs4s3-test")
        break
    except (urllib.error.URLError, ConnectionError) as e:
        if attempt == 99: raise
        time.sleep(0.2)
PY
s3_direct_args=("${s3_args[@]}")
if [ -n "${S3FAULT_ARGS:-}" ]; then
    start_s3fault
fi
}

# start_s3fault puts the s3fault proxy, in the version of go.mod, in front of
# the S3 server.
start_s3fault() {
    (cd "$root" && go build -o "$work/s3fault" github.com/fujiwara/s3fault/cmd/s3fault)
    local port
    port=$(free_port)
    # shellcheck disable=SC2086
    "$work/s3fault" -listen "127.0.0.1:$port" -target "$endpoint" $S3FAULT_ARGS >"$work/s3fault.log" 2>&1 &
    s3fault_pid=$!
    pids+=("$s3fault_pid")
    for _ in $(seq 100); do
        if curl --silent --output /dev/null "http://127.0.0.1:$port"; then break; fi
        if ! kill -0 "$s3fault_pid" 2>/dev/null; then
            cat "$work/s3fault.log" >&2
            return 1
        fi
        sleep 0.1
    done
    s3_args=(--endpoint "http://127.0.0.1:$port" --path-style)
    echo "S3 through s3fault $S3FAULT_ARGS"
}

# stop_s3fault stops the proxy and prints how often it injected what.
stop_s3fault() {
    if [ -z "${s3fault_pid:-}" ]; then
        return 0
    fi
    kill "$s3fault_pid" 2>/dev/null || true
    while kill -0 "$s3fault_pid" 2>/dev/null; do
        sleep 0.1
    done
    echo "--- s3fault ---"
    sed -n '/ [0-9]* requests$/,$p' "$work/s3fault.log"
}

# start_nfs builds the server, creates a file system and serves it on
# 127.0.0.1:$nfs_port. Its arguments are passed to the serve command.
start_nfs() {
    go build -o "$work/nfs4s3" "$root/cmd/nfs4s3"
    nfs_port=$(free_port)
    nfs_common=(--bucket "$s3_bucket" --fs-id "$s3_fs_id" "${s3_args[@]}" --dir "$work/local")
    # For the commands that are not under test: no proxy.
    nfs_direct=(--bucket "$s3_bucket" --fs-id "$s3_fs_id" "${s3_direct_args[@]}" --dir "$work/local")
    nfs_serve_args=("$@")
    "$work/nfs4s3" "${nfs_direct[@]}" init --root-mode 1777
    run_nfs
}

# nfs_restart_args is more arguments of serve, from whoever asked for the
# last restart.
nfs_restart_args=()

# run_nfs starts the server and waits until it accepts connections.
run_nfs() {
    "$work/nfs4s3" "${nfs_common[@]}" --log-level "${LOG_LEVEL:-info}" --log-format text serve --listen "127.0.0.1:$nfs_port" "${nfs_serve_args[@]}" "${nfs_restart_args[@]}" \
        >>"$work/server.log" 2>&1 &
    nfs_pid=$!
    echo "$nfs_pid" >"$work/nfs.pid"
    for _ in $(seq 300); do
        if python3 -c 'import socket, sys; socket.create_connection(("127.0.0.1", int(sys.argv[1])), 1)' "$nfs_port" 2>/dev/null; then
            return 0
        fi
        sleep 0.1
    done
    echo "the server did not start" >&2
    # Have it say where it is: a Go program prints the stacks of its
    # goroutines when it is asked to quit.
    kill -QUIT "$nfs_pid" 2>/dev/null || true
    sleep 2
    tail -n 300 "$work/server.log" >&2
    return 1
}

# stop_nfs stops the server, whichever shell started it last.
stop_nfs() {
    if [ -e "$work/nfs.pid" ]; then
        kill "$(cat "$work/nfs.pid")" 2>/dev/null || true
    fi
}

# restart_nfs kills the server, as a crash would, and starts it again. With
# RESTART_SIGNAL=TERM it stops the server as an operator would instead.
restart_nfs() {
    kill "-${RESTART_SIGNAL:-KILL}" "$nfs_pid" 2>/dev/null || true
    while kill -0 "$nfs_pid" 2>/dev/null; do
        sleep 0.05
    done
    echo "--- the server was stopped with ${RESTART_SIGNAL:-KILL} and starts again ---" >>"$work/server.log"
    run_nfs
}

# serve_restarts restarts the server whenever the file $work/restart-request
# appears, and answers with $work/restart-done. This lets a client that
# cannot reach the process, in a container or a virtual machine with $work
# or a way to create files in it, ask for a restart. Run it in the
# background, in the shell that started the server.
#
# What the file holds is more arguments of serve, split at spaces, for the
# server that starts: until the next restart, which has its own or none.
serve_restarts() {
    while true; do
        if [ -e "$work/restart-request" ]; then
            read -r -a nfs_restart_args <"$work/restart-request" || true
            rm -f "$work/restart-request"
            # Answer also when the server did not come back: whoever
            # asked would wait for ever, and finds out soon enough.
            restart_nfs || echo "--- the server did not start again ---" >>"$work/server.log"
            touch "$work/restart-done"
        fi
        sleep 0.2
    done
}
