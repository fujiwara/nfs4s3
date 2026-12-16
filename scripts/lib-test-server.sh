# Functions for the scripts that test the server with real clients. They
# expect $root (the repository), $work (a scratch directory) and the array
# pids, and set s3_container, endpoint and nfs_port. The caller cleans up:
# kills the pids and removes the container.

free_port() {
    python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'
}

# start_s3 runs an S3 server in a container and creates a bucket.
start_s3() {
export AWS_ACCESS_KEY_ID=nfs4s3test AWS_SECRET_ACCESS_KEY=nfs4s3testsecret AWS_REGION=us-east-1
s3_container=$(docker run --detach --rm --publish 127.0.0.1::7070 \
    --env ROOT_ACCESS_KEY=$AWS_ACCESS_KEY_ID --env ROOT_SECRET_KEY=$AWS_SECRET_ACCESS_KEY \
    versity/versitygw:v1.12.0 posix /tmp)
s3_port=$(docker port "$s3_container" 7070/tcp | head -n 1 | sed 's/.*://')
endpoint=http://127.0.0.1:$s3_port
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
}

# start_nfs builds the server, creates a file system and serves it on
# 127.0.0.1:$nfs_port. Its arguments are passed to the serve command.
start_nfs() {
go build -o "$work/nfs4s3" "$root/cmd/nfs4s3"
nfs_port=$(free_port)
common=(--bucket nfs4s3-test --fs-id fs1 --endpoint "$endpoint" --path-style --dir "$work/local")
"$work/nfs4s3" "${common[@]}" init --root-mode 1777
"$work/nfs4s3" "${common[@]}" --log-level "${LOG_LEVEL:-info}" serve --listen "127.0.0.1:$nfs_port" "$@" \
    >"$work/server.log" 2>&1 &
pids+=($!)
for _ in $(seq 300); do
    if python3 -c 'import socket, sys; socket.create_connection(("127.0.0.1", int(sys.argv[1])), 1)' "$nfs_port" 2>/dev/null; then
        return 0
    fi
    sleep 0.1
done
echo "the server did not start" >&2
cat "$work/server.log" >&2
return 1
}

