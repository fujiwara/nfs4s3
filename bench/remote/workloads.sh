#!/bin/bash
# Runs the workloads of one phase in a directory, as root.
#
#   workloads.sh PHASE DIR OUT posix|objects
#
# "write" is everything that writes. The other phases read what it left, each
# after the server was started again with nothing kept:
#
#   read-seq-jJ           a sequential read with J jobs: once cold, then warm
#   read-rand-cold-BS-QD  random reads of one size and depth, cold
#   read-rand-warm        all random reads, after the whole file was read
#   v42                   what NFSv4.2 adds, on the file of the sequential
#                         write: a copy and a clone made by the server, a
#                         hole; for a mount with vers=4.2
#
# "objects" leaves out what a target cannot do that only creates and reads
# whole files (Mountpoint).
#
# The sizes come from the profile, in the environment. The output of fio goes
# to OUT as JSON, one file per job and repetition; what is timed by hand goes
# to OUT/timed.tsv. A job that fails is noted in OUT/failed and the rest runs.
set -uo pipefail
phase=$1 dir=$2 out=$3 can=$4
jobs=$(dirname "$0")/../fio
mkdir -p "$dir" "$out"
# MAX_IOS bounds the jobs that otherwise run for RUNTIME by their number of
# reads or writes, for a target that charges for each.
: "${MAX_IOS:=0}"
time_based=1
if [ "$MAX_IOS" != 0 ]; then
    # Nothing is measured during the ramp, and such a job may end in it.
    time_based=0
    RAMP=0
fi

drop_caches() {
    sync
    # BENCH_NO_DROP is for trying the script out where that is not allowed.
    test -n "${BENCH_NO_DROP:-}" || echo 3 >/proc/sys/vm/drop_caches
}

failed() {
    echo "$*" >>"$out/failed"
    echo "FAILED: $*" >&2
}

# fio_job NAME JOBFILE [VAR=VALUE...] runs a job file once and keeps its
# output as OUT/NAME.json.
fio_job() {
    local name=$1 file=$2
    shift 2
    echo "--- $name"
    local start
    start=$(date +%s)
    if ! env BENCH_DIR="$dir" RUNTIME="$RUNTIME" RAMP="$RAMP" MAX_IOS="$MAX_IOS" TIME_BASED="$time_based" "$@" \
        fio --output-format=json --output="$out/$name.json" "$jobs/$file" 2>"$out/$name.err"; then
        failed "$name: $(tail -n 3 "$out/$name.err" | tr '\n' ' ')"
    fi
    test -s "$out/$name.err" || rm -f "$out/$name.err"
    printf '%s\t%s\t%s\n' "$name" "$start" "$(date +%s)" >>"$out/timeline.tsv"
}

# timed NAME COMMAND... notes how long a command took.
timed() {
    local name=$1
    shift
    echo "--- $name"
    local start end status=ok
    start=$(date +%s.%N)
    "$@" >"$out/$name.log" 2>&1 || status=failed
    end=$(date +%s.%N)
    test $status = ok || failed "$name: $(tail -n 3 "$out/$name.log" | tr '\n' ' ')"
    test -s "$out/$name.log" || rm -f "$out/$name.log"
    printf '%s\t%s\t%s\n' "$name" "$(echo "$end $start" | awk '{ printf "%.3f", $1 - $2 }')" "$status" >>"$out/timed.tsv"
}

# The files of the sequential write with J jobs are seq-jJ.0, seq-jJ.1, ...
# A file of Mountpoint is not written twice, so there every repetition has
# files of its own, and the first are the ones that are read.
seq_tag() {
    local j=$1 r=$2
    if [ "$can" = objects ] && [ "$r" != 1 ]; then
        echo "seq-j$j-r$r"
    else
        echo "seq-j$j"
    fi
}

# small_files JOBS creates SMALL_FILES files in one directory per job, lists
# them with their attributes for a client that knows none, and removes them.
small_files() {
    local j=$1 base=$dir/small-j$1 dirs=''
    for n in $(seq 0 $((j - 1))); do
        mkdir -p "$base/d$n"
        dirs=${dirs:+$dirs:}$base/d$n
    done
    create() {
        env BENCH_DIR="$dirs" NRFILES=$((SMALL_FILES / j)) JOBS="$j" fio --output-format=json --output="$out/small-j$j-create.json" "$jobs/small-files.fio" &&
            { sync -f "$base" || test "$can" = objects; }
    }
    timed "small-j$j-create" create
    drop_caches
    timed "small-j$j-list" ls -lR "$base"
    remove() {
        # A directory of Mountpoint goes with its last file, and rmdir of
        # one that is gone fails.
        if test "$can" = objects; then
            find "$base" -type f -delete
        else
            rm -r "$base" && sync -f "$dir"
        fi
    }
    timed "small-j$j-remove" remove
}

# fetched URL prints the name of the local copy of an archive, which it
# downloads once. Named after the URL: a tree that an earlier run with
# another profile fetched is not this one.
fetched() {
    local tarball
    tarball=/var/tmp/bench-tree-$(echo "$1" | sha256sum | cut -c1-12).tar
    if [ ! -s "$tarball" ]; then
        curl --fail --silent --show-error --location --output "$tarball" "$1" || return 1
    fi
    echo "$tarball"
}

# keep unpacks a source tree that stays, for read-kept, and gives the server
# KEEP_SETTLE seconds for what it does in the background with what was
# written, such as merging the segments of small files.
keep() {
    local tarball
    tarball=$(fetched "$KEEP_URL") || {
        failed "kept: download of $KEEP_URL"
        return
    }
    mkdir -p "$dir/kept"
    unpack() {
        tar -xf "$tarball" -C "$dir/kept" && sync -f "$dir/kept"
    }
    timed kept-unpack unpack
    echo "--- settling for ${KEEP_SETTLE:-0} s"
    sleep "${KEEP_SETTLE:-0}"
}

# read_kept reads every file of the kept tree, 16 at a time.
read_kept() {
    find "$dir/kept" -type f -print0 | xargs -0 -P 16 -n 32 cat >/dev/null
}

# tree unpacks a source tree, has git look at all of it, and removes it.
tree() {
    local tarball
    tarball=$(fetched "$TREE_URL") || {
        failed "tree: download of $TREE_URL"
        return
    }
    mkdir -p "$dir/tree"
    timed tree-unpack tar -xf "$tarball" -C "$dir/tree"
    add() {
        git -C "$dir/tree" init -q && git -C "$dir/tree" add -A
    }
    timed tree-git-add add
    drop_caches
    timed tree-git-status git -C "$dir/tree" status
    timed tree-remove rm -rf "$dir/tree"
}

failed_before=$(cat "$out/failed" 2>/dev/null | wc -l)

case $phase in
write)
    for r in $(seq "$REPEAT"); do
        for j in $SEQ_JOBS; do
            fio_job "seq-write-j$j.$r" seq-write.fio SIZE=$((SEQ_MB / j))M JOBS="$j" TAG="$(seq_tag "$j" "$r")"
        done
    done
    if [ "$can" = posix ]; then
        for r in $(seq "$REPEAT"); do
            for j in $FSYNC_JOBS; do
                fio_job "rand-write-fsync-j$j.$r" rand-write-fsync.fio SIZE="${RAND_MB}M" JOBS="$j"
            done
            fio_job "rand-write-buffered.$r" rand-write-buffered.fio SIZE="${RAND_MB}M"
        done
    fi
    echo "$SMALL_FILES" >"$out/small-files-count"
    for j in $SMALL_JOBS; do
        small_files "$j"
    done
    # Where every file waits for S3 a large tree takes hours and says nothing
    # that the small files did not say; TREE_WHERE_WAITS=no leaves it out.
    if [ "$can" = posix ] && [ -n "${TREE_URL:-}" ]; then
        if [ -n "${BENCH_WAITS:-}" ] && [ "${TREE_WHERE_WAITS:-yes}" = no ]; then
            echo "--- tree skipped"
        else
            tree
        fi
    fi
    if [ "$can" = posix ] && [ -n "${KEEP_URL:-}" ]; then
        keep
    fi
    ;;
read-kept)
    # After a start of the server with nothing kept: a request to where the
    # target keeps its data for every file, unless files share what is read.
    drop_caches
    find "$dir/kept" -type f | wc -l >"$out/kept-files-count"
    du -sb --apparent-size "$dir/kept" | cut -f1 >"$out/kept-bytes"
    drop_caches
    timed kept-read-cold read_kept
    drop_caches
    timed kept-read-warm read_kept
    ;;
read-seq-j*)
    # After a start of the server with nothing kept: the first pass comes
    # from where the target keeps its data, the passes after it from what
    # the server kept of the first. The client has dropped what it kept.
    j=${phase#read-seq-j}
    for r in $(seq $((REPEAT + 1))); do
        drop_caches
        name=seq-read-j$j-warm.$((r - 1))
        test "$r" != 1 || name=seq-read-j$j-cold.1
        fio_job "$name" seq-read.fio SIZE=$((SEQ_MB / j))M JOBS="$j" TAG="seq-j$j"
    done
    ;;
read-rand-cold-*)
    # One job after a start of the server with nothing kept. What it reads
    # stays with the server, so a second job would not be cold, and a long
    # one is cold only at its beginning.
    spec=${phase#read-rand-cold-}
    drop_caches
    fio_job "rand-read-${spec%-*}-qd${spec#*-}-cold.1" rand-read.fio BS="${spec%-*}" DEPTH="${spec#*-}" FILE=seq-j1.0 SIZE="${SEQ_MB}M"
    ;;
v42)
    # The copy is made by the server, of large files by S3 itself
    # (CopyObject), and a clone is a change of the metadata alone. Both are
    # read and compared with the file afterwards: that it took no time
    # says nothing if what is there is something else.
    here=$(dirname "$0")
    src=$dir/seq-j1.0
    timed v42-copy python3 "$here/v42.py" copy "$src" "$dir/v42-copy"
    drop_caches
    timed v42-copy-compare cmp "$src" "$dir/v42-copy"
    timed v42-clone cp --reflink=always "$src" "$dir/v42-clone"
    drop_caches
    timed v42-clone-compare cmp "$src" "$dir/v42-clone"
    # The hole goes into the copy; the file and its clone stay as they are.
    timed v42-holes python3 "$here/v42.py" holes "$dir/v42-copy"
    drop_caches
    timed v42-clone-compare-after-the-hole cmp "$src" "$dir/v42-clone"
    timed v42-remove rm -f "$dir/v42-copy" "$dir/v42-clone"
    ;;
read-rand-warm)
    # The server has read the whole file once.
    echo "--- filling the caches of the server"
    drop_caches
    cat "$dir/seq-j1.0" >/dev/null || failed "read-rand-warm: reading the file"
    for r in $(seq "$REPEAT"); do
        for bs in $RAND_BS; do
            for depth in $RAND_DEPTHS; do
                drop_caches
                fio_job "rand-read-$bs-qd$depth-warm.$r" rand-read.fio BS="$bs" DEPTH="$depth" FILE=seq-j1.0 SIZE="${SEQ_MB}M"
            done
        done
    done
    ;;
*)
    echo "usage: $0 write|read-seq-jJ|read-rand-cold-BS-QD|read-kept|v42|read-rand-warm DIR OUT posix|objects" >&2
    exit 2
    ;;
esac
# Only what failed in this phase: the other phase writes to the same file.
test "$(cat "$out/failed" 2>/dev/null | wc -l)" = "$failed_before"
