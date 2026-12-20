#!/bin/bash
# The server side of one target, as root on the server.
#
#   server.sh start TARGET     a new file system, served
#   server.sh restart TARGET [again]
#                              stopped and started with nothing kept locally;
#                              with "again" the time of the start is not noted
#   server.sh stop TARGET      stopped, checked, and its logs uploaded
#   server.sh finish           the metrics the collector wrote are uploaded
#
# Every start notes in startup.tsv how long it took until the port answered.
set -euo pipefail
action=$1 target=${2:-} again=${3:-}
cd "$(dirname "$0")/.."
. ./env
. remote/targets.sh
export PATH=$PATH:/snap/bin
unit=bench-server

if [ "$action" = finish ]; then
    aws s3 sync --only-show-errors /data/metrics "s3://$BUCKET/results/$RUN_ID/metrics/"
    aws s3 cp --only-show-errors "results/$RUN_ID/versions-server.txt" "s3://$BUCKET/results/$RUN_ID/"
    exit 0
fi

target_config "$target"
out=results/$RUN_ID/$target/server
mkdir -p "$out"
fs_id=nfs4s3/$RUN_ID-$target

nfs4s3() {
    ./nfs4s3 --bucket "$BUCKET" --region "$REGION" --fs-id "$fs_id" --dir /data/nfs4s3 "$@"
}

wait_for_port() {
    # A start restores the metadata from S3: a minute for 2 GB.
    for _ in $(seq 3000); do
        if (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; then
            return 0
        fi
        if ! systemctl is-active --quiet $unit; then
            return 1
        fi
        sleep 0.1
    done
    return 1
}

# start_server WHY starts the program of the target on empty local
# directories, and notes how long that took unless WHY is empty.
start_server() {
    local start port=2049
    case $kind in
    none) return 0 ;;
    nfs4s3)
        rm -rf /data/nfs4s3
        start=$(date +%s.%N)
        # shellcheck disable=SC2086
        systemd-run --quiet --unit=$unit --collect -p TimeoutStopSec=600 -p LimitNOFILE=65536 \
            -E OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318 -E OTEL_METRIC_EXPORT_INTERVAL=10000 \
            "$PWD/nfs4s3" --bucket "$BUCKET" --region "$REGION" --fs-id "$fs_id" --dir /data/nfs4s3 \
            serve --listen 0.0.0.0:2049 --no-root-squash \
            --cache-memory "${CACHE_MEMORY_GB}GiB" --cache-disk "${CACHE_DISK_GB}GiB" $server_args
        ;;
    zerofs)
        rm -rf /data/zerofs
        mkdir -p /data/zerofs
        # No credentials: they come from the role of the instance.
        cat >/data/zerofs.toml <<TOML
[cache]
dir = "/data/zerofs"
disk_size_gb = $CACHE_DISK_GB.0
memory_size_gb = $CACHE_MEMORY_GB.0

[storage]
url = "s3://$BUCKET/zerofs/$RUN_ID-$target"
encryption_password = "benchmark"

[servers.nfs]
addresses = ["0.0.0.0:2049"]

[servers.ninep]
addresses = ["0.0.0.0:5564"]

[aws]
default_region = "$REGION"

$server_args
TOML
        start=$(date +%s.%N)
        systemd-run --quiet --unit=$unit --collect -p TimeoutStopSec=600 -p LimitNOFILE=65536 \
            /usr/local/bin/zerofs run -c /data/zerofs.toml
        ;;
    esac
    if ! wait_for_port $port; then
        journalctl --unit=$unit --no-pager --lines=50 >&2
        return 1
    fi
    if [ -n "$1" ]; then
        printf '%s\t%s\n' "$1" "$(echo "$(date +%s.%N) $start" | awk '{ printf "%.3f", $1 - $2 }')" >>"$out/startup.tsv"
    fi
}

stop_server() {
    if [ "$kind" != none ] && systemctl is-active --quiet $unit; then
        systemctl stop $unit
    fi
}

case $action in
start)
    date --iso-8601=seconds >"$out/since"
    if [ "$kind" = nfs4s3 ]; then
        nfs4s3 init >"$out/init.log" 2>&1
    fi
    start_server new
    ;;
restart)
    stop_server
    if [ -n "$again" ]; then
        start_server ""
    else
        start_server "after the writes"
    fi
    ;;
stop)
    status=0
    stop_server
    if [ "$kind" != none ]; then
        journalctl --unit=$unit --no-pager --since "$(cat "$out/since")" >"$out/server.log" || true
    fi
    if [ "$kind" = nfs4s3 ]; then
        # As in the client tests: what was written must be there, whole.
        nfs4s3 fsck --verify-data >"$out/fsck.log" 2>&1 || status=1
        tail -n 1 "$out/fsck.log"
    fi
    aws s3 sync --only-show-errors "$out" "s3://$BUCKET/results/$RUN_ID/$target/server/"
    exit $status
    ;;
*)
    echo "usage: $0 start|restart|stop TARGET, or $0 finish" >&2
    exit 2
    ;;
esac
