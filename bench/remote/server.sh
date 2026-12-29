#!/bin/bash
# The server side of one target, as root on the server.
#
#   server.sh start TARGET     a new file system, served
#   server.sh restart TARGET [again]
#                              stopped and started with nothing kept locally;
#                              with "again" the time of the start is not noted
#   server.sh takeover TARGET N
#                              the server is killed N times and started
#                              again, and N times a standby takes over; the
#                              times are noted in takeover.tsv
#   server.sh switch TARGET restart|standby AT LABEL
#                              at the time AT (seconds since the epoch) the
#                              server is killed, and started again or
#                              replaced by a standby that was started for
#                              it; for bench/takeover.sh, with a client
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
    "./$binary" --bucket "$BUCKET" --region "$REGION" --fs-id "$fs_id" --dir /data/nfs4s3 "$@"
}

# Where a target that is mounted through FUSE is mounted, see client.sh.
fuse_dir=/mnt/bench

# wait_for_port PORT [UNIT] waits until the port answers, or the file system
# is mounted where the server mounts it itself, as long as the unit runs.
wait_for_port() {
    # A start restores the metadata from S3: a minute for 2 GB.
    for _ in $(seq 3000); do
        if [ "$mount" = fuse ]; then
            if mountpoint -q $fuse_dir; then
                return 0
            fi
        elif (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; then
            return 0
        fi
        if ! systemctl is-active --quiet "${2:-$unit}"; then
            return 1
        fi
        sleep 0.1
    done
    return 1
}

# run_nfs4s3 UNIT DIR [ARGUMENT...] starts nfs4s3 as a unit on an empty local
# directory, with more arguments of serve.
run_nfs4s3() {
    local name=$1 dir=$2
    shift 2
    rm -rf "$dir"
    # With memlimit the Go runtime is told how much memory there is: the
    # write buffer twice, since what is on its way to S3 is in memory a
    # second time, the cache, and 256 MiB for everything else.
    local limit=()
    if [ -n "$memlimit" ]; then
        limit=(-E "GOMEMLIMIT=$((2 * BUFFER_LIMIT_MB + CACHE_MEMORY_GB * 1024 + 256))MiB")
    fi
    local program=$binary serve=(serve) front=(--listen 0.0.0.0:2049 --no-root-squash)
    if [ "$mount" = fuse ]; then
        mkdir -p $fuse_dir
        front=(--fuse-mount $fuse_dir)
    fi
    # The server of the mount helper has the flags of serve and no commands,
    # and a certificate that the helper is told not to check: the key stays
    # on this host.
    if [ "$mount" = helper ]; then
        if [ ! -f /data/tls/cert.pem ]; then
            mkdir -p /data/tls
            openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 7 \
                -subj /CN=nfs4s3-bench -keyout /data/tls/key.pem -out /data/tls/cert.pem 2>/dev/null
        fi
        program=nfs4s3-tls serve=()
        front+=(--tls-cert /data/tls/cert.pem --tls-key /data/tls/key.pem)
    fi
    # shellcheck disable=SC2086
    systemd-run --quiet --unit="$name" --collect -p TimeoutStopSec=600 -p LimitNOFILE=65536 \
        -E OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318 -E OTEL_METRIC_EXPORT_INTERVAL=10000 "${limit[@]}" \
        "$PWD/$program" --bucket "$BUCKET" --region "$REGION" --fs-id "$fs_id" --dir "$dir" \
        "${serve[@]}" "${front[@]}" \
        --buffer-limit "${BUFFER_LIMIT_MB}MiB" \
        --cache-memory "${CACHE_MEMORY_GB}GiB" --cache-disk "${CACHE_DISK_GB}GiB" $server_args "$@"
}

# watch_memory notes the memory of the server until the target is stopped,
# see memory.sh.
watch_memory() {
    systemd-run --quiet --unit=bench-memory --collect "$PWD/remote/memory.sh" "$unit" "$PWD/$out/memory.tsv"
}

# The NFS server of the kernel on the gp3 volume of the server, which the
# first boot mounted at /export/gp3.
knfsd_empty() {
    # The volume, and not a directory of the root volume in its place.
    mountpoint -q /export/gp3
    find /export/gp3 -mindepth 1 -delete
}

knfsd_export() {
    mkdir -p /etc/exports.d /etc/nfs.conf.d
    echo "/export/gp3 *(rw,$server_args,no_root_squash,no_subtree_check,fsid=0)" >/etc/exports.d/bench.exports
    # A client that mounts after a start is not kept waiting for clients of
    # before the start, which there are none of: the shortest grace period.
    printf '[nfsd]\ngrace-time=10\nlease-time=10\n' >/etc/nfs.conf.d/bench.conf
}

since() { echo "$(date +%s.%N) $1" | awk '{ printf "%.3f", $1 - $2 }'; }

# kill_unit UNIT kills the server as a crash does, and waits until it is gone.
kill_unit() {
    systemctl kill --signal=KILL "$1"
    while systemctl is-active --quiet "$1"; do
        sleep 0.02
    done
    systemctl reset-failed "$1" 2>/dev/null || true
}

# The two units that take turns, their directories and admin addresses. The
# server that a standby became keeps its admin address.
dir_of() { if [ "$1" = $unit ]; then echo /data/nfs4s3; else echo /data/nfs4s3-standby; fi; }
admin_of() { if [ "$1" = $unit ]; then echo 127.0.0.1:9092; else echo 127.0.0.1:9091; fi; }

# wait_for_copy UNIT waits until the standby has restored the metadata.
wait_for_copy() {
    until curl -fsS "http://$(admin_of "$1")/healthz" 2>/dev/null | grep -q 'restored=true'; do
        systemctl is-active --quiet "$1"
        sleep 0.2
    done
}

# switch restart|standby AT LABEL: whichever unit serves is killed at AT. It
# is started again, or the other unit, started as a standby before, takes
# over. switch.tsv gets the times of the kill and of the port answering.
switch() {
    local how=$1 at=$2 label=$3 serving=$unit other=bench-standby killed
    if ! systemctl is-active --quiet $unit; then
        serving=bench-standby other=$unit
    fi
    if [ "$how" = standby ]; then
        run_nfs4s3 $other "$(dir_of $other)" --standby --admin-listen "$(admin_of $other)"
        wait_for_copy $other
    fi
    sleep "$(echo "$at $(date +%s.%N)" | awk '{ d = $1 - $2; print (d > 0 ? d : 0) }')"
    curl -fsS "http://$(admin_of $other)/healthz" 2>/dev/null | sed "s/^/$label /" >>"$out/switch.log" || true
    killed=$(date +%s.%N)
    kill_unit $serving
    if [ "$how" = standby ]; then
        systemctl kill --signal=USR1 $other
        wait_for_port 2049 $other
    else
        run_nfs4s3 $serving "$(dir_of $serving)"
        wait_for_port 2049 $serving
    fi
    printf '%s\t%s\t%s\t%s\n' "$label" "$how" "$killed" "$(date +%s.%N)" | tee -a "$out/switch.tsv"
}

# takeover N: with what the writes left in the metadata, the server is killed
# and started again N times, and then N times a standby that follows it takes
# over. At the end the unit of the target serves, started anew.
takeover() {
    local n=$1 i start serving=$unit other=bench-standby swap port=2049 admin
    note() { printf '%s\t%s\n' "$1" "$2" | tee -a "$out/takeover.tsv"; }
    # What the writes left behind goes to S3 first: with --async, a kill
    # may lose what a stop does not.
    systemctl stop $unit
    run_nfs4s3 $unit /data/nfs4s3
    wait_for_port $port
    for i in $(seq "$n"); do
        kill_unit $unit
        start=$(date +%s.%N)
        run_nfs4s3 $unit /data/nfs4s3
        wait_for_port $port
        note "start after a kill" "$(since "$start")"
        sleep 10
    done
    for i in $(seq "$n"); do
        start=$(date +%s.%N)
        admin=$(admin_of $other)
        run_nfs4s3 $other "$(dir_of $other)" --standby --admin-listen "$admin"
        wait_for_copy $other
        note "standby has its copy" "$(since "$start")"
        # More than its interval, so that it has followed once.
        sleep 12
        curl -fsS "http://$admin/healthz" >>"$out/takeover.log" || true
        kill_unit $serving
        start=$(date +%s.%N)
        systemctl kill --signal=USR1 $other
        wait_for_port $port $other
        note "standby takes over" "$(since "$start")"
        sleep 10
        swap=$serving serving=$other other=$swap
    done
    journalctl --unit=bench-standby --no-pager --since "$(cat "$out/since")" >"$out/standby.log" || true
    if [ $serving != $unit ]; then
        kill_unit $serving
        run_nfs4s3 $unit /data/nfs4s3
        wait_for_port $port
    fi
    rm -rf /data/nfs4s3-standby
}

# start_server WHY starts the program of the target on empty local
# directories, and notes how long that took unless WHY is empty.
start_server() {
    local start port=2049
    case $kind in
    none) return 0 ;;
    knfsd)
        # Nothing kept: what the server has of the files in memory goes.
        sync
        echo 3 >/proc/sys/vm/drop_caches
        start=$(date +%s.%N)
        systemctl start nfs-server
        unit=nfs-server
        ;;
    nfs4s3)
        start=$(date +%s.%N)
        run_nfs4s3 $unit /data/nfs4s3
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
        printf '%s\t%s\n' "$1" "$(since "$start")" >>"$out/startup.tsv"
    fi
}

stop_server() {
    if [ "$kind" = knfsd ]; then
        systemctl stop nfs-server
        return 0
    fi
    if [ "$kind" != none ] && systemctl is-active --quiet $unit; then
        systemctl stop $unit
    fi
    # A standby that took over, or what a takeover that failed left.
    if systemctl is-active --quiet bench-standby; then
        systemctl stop bench-standby
    fi
    rm -rf /data/nfs4s3-standby
}

case $action in
start)
    date --iso-8601=seconds >"$out/since"
    if [ "$kind" = nfs4s3 ]; then
        nfs4s3 init >"$out/init.log" 2>&1
        watch_memory
    fi
    if [ "$kind" = knfsd ]; then
        # A new file system: the volume, empty.
        systemctl stop nfs-server
        knfsd_empty
        knfsd_export
        {
            cat /etc/exports.d/bench.exports
            findmnt -no SOURCE,FSTYPE,OPTIONS /export/gp3
        } >"$out/export.txt"
    fi
    start_server new
    if [ "$kind" = knfsd ]; then
        echo "nfsd threads: $(cat /proc/fs/nfsd/threads)" >>"$out/export.txt"
    fi
    ;;
restart)
    stop_server
    if [ -n "$again" ]; then
        start_server ""
    else
        start_server "after the writes"
    fi
    ;;
takeover)
    # A standby serves NFS, and was not tried behind the mount helper.
    test "$kind" = nfs4s3 && test "$mount" != fuse && test "$mount" != helper
    takeover "${again:-3}"
    ;;
switch)
    test "$kind" = nfs4s3 && test "$mount" != fuse && test "$mount" != helper
    switch "$3" "$4" "$5"
    ;;
stop)
    status=0
    stop_server
    systemctl stop bench-memory 2>/dev/null || true
    if [ "$kind" = knfsd ]; then
        rm -f /etc/exports.d/bench.exports /etc/nfs.conf.d/bench.conf
        knfsd_empty
    elif [ "$kind" != none ]; then
        journalctl --unit=$unit --no-pager --since "$(cat "$out/since")" >"$out/server.log" || true
    fi
    if [ -f "$out/switch.tsv" ]; then
        journalctl --unit=bench-standby --no-pager --since "$(cat "$out/since")" >"$out/standby.log" || true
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
    echo "usage: $0 start|restart|takeover|switch|stop TARGET, or $0 finish" >&2
    exit 2
    ;;
esac
