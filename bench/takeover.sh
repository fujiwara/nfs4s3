#!/bin/bash
# Replaces the server while a client has it mounted, on the instances of
# bench/terraform, and notes how long the client waits. See run.sh for what
# it needs; like run.sh it creates nothing in AWS.
#
#   bench/takeover.sh [TARGET]      nfs4s3 by default, see remote/targets.sh
#
#   MODES="idle read readwrite"     what the client does meanwhile, see
#                                   remote/takeover_load.py
#   RESTARTS=2 STANDBYS=3           per mode: how often the server is killed
#                                   and started again, and how often a
#                                   standby takes over
#
# The server is killed at a time that both sides are told in advance, so the
# log of the client and the times of the server can be laid over each other.
set -euo pipefail
cd "$(dirname "$0")/.."
target=${1:-nfs4s3}
modes=${MODES:-idle read readwrite}
run_id=$(date -u +%Y%m%d-%H%M%S)-takeover
# From the start of a round to the kill: a standby is started and restores
# first, and follows for an interval or two.
lead=${LEAD:-40}

tf() { terraform -chdir=bench/terraform output -raw "$1"; }
region=$(tf region) bucket=$(tf bucket) server=$(tf server_instance_id) client=$(tf client_instance_id)
server_ip=$(tf server_private_ip)

# remote INSTANCE SECONDS COMMAND, as in run.sh.
remote() {
    local instance=$1 seconds=$2 command="export PATH=\$PATH:/snap/bin; $3"
    local id status
    id=$(aws ssm send-command --region "$region" --instance-ids "$instance" \
        --document-name AWS-RunShellScript --comment "nfs4s3 bench $run_id" \
        --parameters "$(jq -n --arg c "$command" --arg t "$seconds" '{commands: [$c], executionTimeout: [$t]}')" \
        --query Command.CommandId --output text)
    while :; do
        sleep 3
        status=$(aws ssm get-command-invocation --region "$region" --command-id "$id" --instance-id "$instance" \
            --query Status --output text 2>/dev/null || echo Pending)
        case $status in
        Pending | InProgress | Delayed) ;;
        *) break ;;
        esac
    done
    aws ssm get-command-invocation --region "$region" --command-id "$id" --instance-id "$instance" \
        --query '[StandardOutputContent, StandardErrorContent]' --output text | tail -n 12 | sed 's/^/    /'
    test "$status" = Success
}

echo "run $run_id: $target, $modes"
began=$(date +%s)
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
cp -r bench/remote "$stage/"
cat >"$stage/env" <<ENV
RUN_ID=$run_id
BUCKET=$bucket
REGION=$region
SERVER_IP=$server_ip
EFS_DNS=
ZEROFS_VERSION=${ZEROFS_VERSION:-v2.3.7}
MOUNTPOINT_VERSION=${MOUNTPOINT_VERSION:-latest}
CACHE_MEMORY_GB=${CACHE_MEMORY_GB:-1}
CACHE_DISK_GB=${CACHE_DISK_GB:-10}
ENV
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o "$stage/nfs4s3" ./cmd/nfs4s3
aws s3 sync --only-show-errors --region "$region" "$stage" "s3://$bucket/tools/$run_id/"
fetch="mkdir -p /opt/bench && aws s3 cp --recursive --only-show-errors s3://$bucket/tools/$run_id/ /opt/bench/ && bash /opt/bench/remote/install.sh"
remote "$server" 900 "$fetch server"
remote "$client" 900 "$fetch client"

ok=yes
remote "$server" 900 "/opt/bench/remote/server.sh start $target"
remote "$client" 900 "/opt/bench/remote/takeover-client.sh $target mount"
for mode in $modes; do
    for how in $(yes restart | head -n "${RESTARTS:-2}") $(yes standby | head -n "${STANDBYS:-3}"); do
        n=$((${n:-0} + 1))
        label=$(printf '%02d-%s-%s' "$n" "$mode" "$how")
        at=$(($(date +%s) + lead))
        echo "=== $label ($(date -u +%H:%M:%S))"
        remote "$client" 600 "/opt/bench/remote/takeover-client.sh $target load $mode $label $at" &
        load=$!
        remote "$server" 600 "/opt/bench/remote/server.sh switch $target $how $at $label" || ok=no
        wait $load || ok=no
    done
done
remote "$client" 600 "/opt/bench/remote/takeover-client.sh $target umount" || ok=no
remote "$server" 3600 "/opt/bench/remote/server.sh stop $target" || ok=no
remote "$server" 600 "/opt/bench/remote/server.sh finish" || true

results=bench/results/$run_id
mkdir -p "$results"
aws s3 sync --only-show-errors --region "$region" "s3://$bucket/results/$run_id/" "$results/"
cp "$stage/env" "$results/env"
python3 bench/takeover_summary.py "$results/$target" >"$results/summary.md"
cat "$results/summary.md"
echo "the run took $((($(date +%s) - began) / 60)) minutes"
test $ok = yes
