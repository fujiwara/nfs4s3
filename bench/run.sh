#!/bin/bash
# Runs the benchmark of docs/bench-plan.md on the instances that Terraform
# made in bench/terraform, and brings the results to bench/results/<run>.
#
#   bench/run.sh smoke       every step at a small size, to see that it works
#   bench/run.sh full        the run of the plan
#   bench/run.sh variations  the settings of nfs4s3 that the plan varies
#   bench/run.sh small       small files that are read after a restart
#   bench/run.sh tree        a large tree, written while the collection runs
#   bench/run.sh writes      the random writes of full and the start after them
#   bench/run.sh v42         what NFSv4.2 adds: copies, clones and holes
#   bench/run.sh helper      what the mount helper of examples/mount-helper costs
#
# It needs the aws CLI with credentials for the account (AWS_PROFILE), jq, go
# and the state of Terraform. The instances are reached through Systems
# Manager. It creates nothing in AWS and removes nothing: `terraform apply`
# before and `terraform destroy` after are for the caller.
#
#   TARGETS="nfs4s3 zerofs-nfs"   only these targets, see remote/targets.sh
#   OLD_COMMIT=abc1234            the commit that the targets NAME-old run, as
#                                 in TARGETS="nfs4s3 nfs4s3-old": what has
#                                 changed since, on the same instances
#   DRY_RUN=1                     print what would run on which instance
#
# A target that fails is reported at the end, and the others still run.
#
# A run takes hours and the credentials of a session may not last as long.
# When they stop working the run waits and says so; it goes on when they
# work again (aws sso login, in another terminal). What runs on the
# instances does not need them. The results of every target that is done
# are fetched at once.
set -euo pipefail
cd "$(dirname "$0")/.."
profile=${1:-}
if [ ! -f "bench/profiles/$profile.env" ]; then
    echo "usage: $0 PROFILE, one of: $(ls bench/profiles | sed 's/\.env$//' | tr '\n' ' ')" >&2
    exit 2
fi
only=${TARGETS:-}
. "bench/profiles/$profile.env"
. bench/remote/targets.sh
targets=${only:-$TARGETS}
old_commit=
for target in $targets; do
    target_config "$target" || exit 2
    if [ "$binary" = nfs4s3-old ]; then
        if [ -z "${OLD_COMMIT:-}" ]; then
            echo "the target $target needs OLD_COMMIT" >&2
            exit 2
        fi
        old_commit=$(git rev-parse --verify "$OLD_COMMIT^{commit}")
    fi
done
run_id=$(date -u +%Y%m%d-%H%M%S)-$profile
dry=${DRY_RUN:-}

if [ -n "$dry" ]; then
    region=REGION bucket=BUCKET server=SERVER client=CLIENT server_ip=SERVER_IP efs_dns=EFS_DNS
else
    tf() { terraform -chdir=bench/terraform output -raw "$1"; }
    region=$(tf region) bucket=$(tf bucket) server=$(tf server_instance_id) client=$(tf client_instance_id)
    server_ip=$(tf server_private_ip)
    # Without EFS (enable_efs=false) the output is not there at all.
    efs_dns=$( (terraform -chdir=bench/terraform output -json efs_dns_name 2>/dev/null || echo null) | jq -r '. // ""')
fi
if [ -z "$efs_dns" ] && [[ " $targets " == *" efs "* ]]; then
    echo "no EFS file system (enable_efs=false): leaving the target efs out"
    targets=$(echo " $targets " | sed 's/ efs / /')
fi

# authed waits until the credentials work, and says once that it waits.
authed() {
    local told=
    until aws sts get-caller-identity --region "$region" >/dev/null 2>&1; do
        if [ -z "$told" ]; then
            echo "    $(date +%H:%M:%S) the credentials do not work. If the session has ended, log in again (aws sso login); the run goes on then." >&2
            told=yes
        fi
        sleep 15
    done
    test -z "$told" || echo "    $(date +%H:%M:%S) the credentials work again" >&2
}

# remote INSTANCE SECONDS COMMAND runs a command as root on an instance and
# waits for it. The end of what it printed is shown.
remote() {
    local instance=$1 seconds=$2 command="export PATH=\$PATH:/snap/bin; $3"
    if [ -n "$dry" ]; then
        echo "  [$instance] $3"
        return 0
    fi
    local id='' status tries=0
    # A command that was not sent has no id to ask for: without one the
    # wait below would never end.
    until [ -n "$id" ] && [ "$id" != None ]; do
        authed
        id=$(aws ssm send-command --region "$region" --instance-ids "$instance" \
            --document-name AWS-RunShellScript --comment "nfs4s3 bench $run_id" \
            --parameters "$(jq -n --arg c "$command" --arg t "$seconds" '{commands: [$c], executionTimeout: [$t]}')" \
            --query Command.CommandId --output text) || id=''
        tries=$((tries + 1))
        if [ -z "$id" ] && [ $tries -ge 5 ]; then
            echo "    the command could not be sent to $instance" >&2
            return 1
        fi
        test -n "$id" || sleep 5
    done
    while :; do
        sleep 5
        # Right after it was sent the command may not be known yet, and
        # the credentials may have stopped working: neither is its end.
        if ! status=$(aws ssm get-command-invocation --region "$region" --command-id "$id" --instance-id "$instance" \
            --query Status --output text 2>/dev/null); then
            authed
            continue
        fi
        case $status in
        Pending | InProgress | Delayed) ;;
        *) break ;;
        esac
    done
    authed
    aws ssm get-command-invocation --region "$region" --command-id "$id" --instance-id "$instance" \
        --query '[StandardOutputContent, StandardErrorContent]' --output text | tail -n 25 | sed 's/^/    /'
    test "$status" = Success
}

# fetch_results brings what is in the bucket of this run so far, and writes
# the summary of it.
fetch_results() {
    test -z "$dry" || return 0
    authed
    mkdir -p "$results"
    aws s3 sync --only-show-errors --region "$region" "s3://$bucket/results/$run_id/" "$results/" || return 1
    cp "$stage/env" "$results/env"
    cp "$stage/profile.env" "$results/profile.env"
    python3 bench/summarize.py "$results" >"$results/summary.md" || true
}

# session_end says when the SSO session of this machine ends, where that can
# be told: a session that is renewed (one with a refresh token) has only the
# end of its current token in the cache, which says nothing.
session_end() {
    local newest
    newest=$(jq -r 'select(.accessToken != null and .refreshToken == null) | .expiresAt' ~/.aws/sso/cache/*.json 2>/dev/null | sort | tail -n 1)
    test -n "$newest" || return 0
    local left=$((($(date -d "$newest" +%s) - $(date +%s)) / 60))
    echo "the SSO session of this machine ends at $(date -d "$newest" +%H:%M), in $((left / 60)) h $((left % 60)) min"
}

echo "run $run_id: $targets"
results=bench/results/$run_id
test -n "$dry" || session_end || true
# The jobs that run for a fixed time, which is most of a run. Those that are
# bounded by size (sequential, small files, the tree) come on top.
count() { echo "$1" | wc -w; }
timed_jobs=$((REPEAT * ($(count "$FSYNC_JOBS") + 1) + (REPEAT + 1) * $(count "$RAND_BS") * $(count "$RAND_DEPTHS")))
echo "at least $((timed_jobs * (RUNTIME + RAMP) / 60)) minutes of timed jobs per target, $(($(count "$targets") * timed_jobs * (RUNTIME + RAMP) / 60)) in all"
began=$(date +%s)
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
cp -r bench/remote bench/fio "$stage/"
cp "bench/profiles/$profile.env" "$stage/profile.env"
cat >"$stage/env" <<ENV
RUN_ID=$run_id
BUCKET=$bucket
REGION=$region
SERVER_IP=$server_ip
EFS_DNS=$efs_dns
ZEROFS_VERSION=${ZEROFS_VERSION:-v2.3.7}
MOUNTPOINT_VERSION=${MOUNTPOINT_VERSION:-latest}
CACHE_MEMORY_GB=${CACHE_MEMORY_GB:-1}
BUFFER_LIMIT_MB=${BUFFER_LIMIT_MB:-256}
CACHE_DISK_GB=${CACHE_DISK_GB:-10}
OLD_COMMIT=$old_commit
ENV
if [ -z "$dry" ]; then
    GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o "$stage/nfs4s3" ./cmd/nfs4s3
    # The server and the helper of examples/mount-helper, for the targets
    # with -helper in their names.
    GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o "$stage/nfs4s3-tls" ./examples/mount-helper/nfs4s3-tls
    GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o "$stage/mount.nfs4s3" ./examples/mount-helper/mount.nfs4s3
    if [ -n "$old_commit" ]; then
        mkdir "$stage/old"
        git archive "$old_commit" | tar -x -C "$stage/old"
        (cd "$stage/old" && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o "$stage/nfs4s3-old" ./cmd/nfs4s3)
        rm -rf "$stage/old"
    fi
    authed
    aws s3 sync --only-show-errors --region "$region" "$stage" "s3://$bucket/tools/$run_id/"
fi

# Copied and not synced: sync keeps a file of the same size, such as the env
# of an earlier run, whose run id then stays.
fetch="mkdir -p /opt/bench && aws s3 cp --recursive --only-show-errors s3://$bucket/tools/$run_id/ /opt/bench/ && bash /opt/bench/remote/install.sh"
echo "preparing the server"
remote "$server" 900 "$fetch server"
echo "preparing the client"
remote "$client" 900 "$fetch client"

# How long one phase of one target may take: all of its jobs, with room.
phase_seconds=$((REPEAT * 40 * (RUNTIME + RAMP + 60) + 3600))
# The read phases of remote/workloads.sh, the last of which cleans up.
read_phases=
for j in $SEQ_JOBS; do
    read_phases+=" read-seq-j$j"
done
for bs in $RAND_BS; do
    for depth in $RAND_DEPTHS; do
        read_phases+=" read-rand-cold-$bs-$depth"
    done
done
# A tree that is kept (KEEP_URL) is read once, on a server that kept nothing.
test -z "${KEEP_URL:-}" || read_phases+=" read-kept"
# What NFSv4.2 adds, for targets that are mounted with it.
test -z "${V42:-}" || read_phases+=" v42"
read_phases+=" read-rand-warm"
failed=()
for target in $targets; do
    echo "=== $target ($(date -u +%H:%M:%S))"
    target_began=$(date +%s)
    ok=yes
    # The workloads of a target that the server mounts itself through FUSE
    # run on the server.
    target_config "$target"
    where=$client
    test "$mount" != fuse || where=$server
    remote "$server" 900 "/opt/bench/remote/server.sh start $target" || ok=no
    if [ $ok = yes ]; then
        remote "$where" "$phase_seconds" "/opt/bench/remote/client.sh $target write" || ok=no
        # Reading goes on after a failed write, on what there is. Every
        # read phase starts on a server that has kept nothing, so that what
        # one phase read is not in the caches of the next.
        # With TAKEOVER=N the server is killed and started again N times,
        # and N times a standby takes over, on what the writes left.
        if [ -n "${TAKEOVER:-}" ] && [ "$kind" = nfs4s3 ] && [ "$mount" != fuse ] && [ "$mount" != helper ]; then
            remote "$server" 3600 "/opt/bench/remote/server.sh takeover $target $TAKEOVER" || ok=no
        fi
        again=
        for phase in $read_phases; do
            last=
            test "$phase" != read-rand-warm || last=last
            if remote "$server" 1800 "/opt/bench/remote/server.sh restart $target $again"; then
                remote "$where" "$phase_seconds" "/opt/bench/remote/client.sh $target $phase $last" || ok=no
            else
                ok=no
            fi
            again=again
        done
    fi
    remote "$server" 3600 "/opt/bench/remote/server.sh stop $target" || ok=no
    test $ok = yes || failed+=("$target")
    echo "    $target took $(($(date +%s) - target_began)) s"
    # Now, and not only at the end: a run that is cut short has what it did.
    fetch_results || echo "    the results of $target were not fetched" >&2
done
remote "$server" 600 "/opt/bench/remote/server.sh finish" || true

if [ -z "$dry" ]; then
    fetch_results
    terraform -chdir=bench/terraform output -raw ami_id >"$results/ami_id"
    echo "results: $results/summary.md"
fi
echo "the run took $((($(date +%s) - began) / 60)) minutes"
if [ ${#failed[@]} != 0 ]; then
    echo "failed: ${failed[*]}"
    exit 1
fi
