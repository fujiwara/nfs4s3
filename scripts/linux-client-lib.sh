# Sourced by the guest scripts of linux-client-test.sh, which puts it at
# /root/lib.sh: what differs between the distributions.

# packages installs what the arguments name, whatever the packages are called
# here: nfs (the NFS client), build (a C compiler, make and the headers of
# libc), or the name of a package that is the same everywhere.
packages() {
    local packages=() name
    if command -v apt-get >/dev/null; then
        for name in "$@"; do
            case $name in
            nfs) packages+=(nfs-common) ;;
            build) packages+=(gcc make libc6-dev) ;;
            stunnel) packages+=(stunnel4) ;;
            samba) packages+=(samba smbclient) ;;
            *) packages+=("$name") ;;
            esac
        done
        export DEBIAN_FRONTEND=noninteractive
        install_retry sh -c 'apt-get update -qq && apt-get install -y -qq "$@" >/dev/null' sh "${packages[@]}"
    else
        for name in "$@"; do
            case $name in
            nfs) packages+=(nfs-utils) ;;
            build) packages+=(gcc make glibc-devel) ;;
            # The images have curl-minimal, which conflicts with curl.
            curl) command -v curl >/dev/null || packages+=(curl) ;;
            samba) packages+=(samba samba-client) ;;
            *) packages+=("$name") ;;
            esac
        done
        install_retry dnf install -y -q "${packages[@]}"
    fi
}

# A mirror that is being updated fails for a moment.
install_retry() {
    local try
    for try in 1 2 3 4 5; do
        if "$@"; then
            return 0
        fi
        sleep 20
    done
    echo "could not install the packages" >&2
    return 1
}

# clone URL DIR clones a repository of a test suite, and tries again when
# the server it comes from fails for a moment.
clone() {
    local try
    for try in 1 2 3 4 5; do
        if git clone -q "$1" "$2"; then
            return 0
        fi
        rm -rf "$2"
        sleep 20
    done
    echo "could not clone $1" >&2
    return 1
}

# guest_server NAME ARGS... runs a server of its own in the guest, on a new
# file system NAME in the S3 of the test, with ARGS for the serve command,
# and leaves its process id in guest_server_pid. The harness passes the
# binary and the port of S3; with a real bucket (S3_BUCKET) there is none.
guest_server() {
    local name=$1
    shift
    if [ -z "${S3_PORT:-}" ]; then
        echo "no S3 server of the test for a server in the guest" >&2
        return 1
    fi
    if [ ! -x /root/nfs4s3 ]; then
        curl -fsS -o /root/nfs4s3 "http://10.0.2.2:$HTTP_PORT/nfs4s3" || return 1
        chmod +x /root/nfs4s3
    fi
    export AWS_ACCESS_KEY_ID=nfs4s3test AWS_SECRET_ACCESS_KEY=nfs4s3testsecret AWS_REGION=us-east-1
    guest_server_common=(/root/nfs4s3 --bucket nfs4s3-test --fs-id "$name" --endpoint "http://10.0.2.2:$S3_PORT" --path-style --dir "/root/meta-$name" --log-format text)
    "${guest_server_common[@]}" init --root-mode 1777 || return 1
    "${guest_server_common[@]}" serve "$@" >"/root/server-$name.log" 2>&1 &
    guest_server_pid=$!
    guest_server_name=$name
}

# fuse_mount NAME ARGS... is guest_server with the file system mounted
# through FUSE at /mnt/NAME, and waits for the mount.
fuse_mount() {
    local name=$1
    shift
    mkdir -p "/mnt/$name"
    guest_server "$name" --fuse-mount "/mnt/$name" "$@" || return 1
    fuse_wait "$name"
}

# fuse_crash kills the server of the guest, as a crash would, and takes the
# dead mount away. fuse_again ARGS... then serves the same file system
# again, mounted at the same place.
fuse_crash() {
    kill -KILL "$guest_server_pid"
    wait "$guest_server_pid" || true
    fusermount3 -u -z "/mnt/$guest_server_name"
}

fuse_again() {
    echo "--- the server was killed and starts again ---" >>"/root/server-$guest_server_name.log"
    "${guest_server_common[@]}" serve --fuse-mount "/mnt/$guest_server_name" "$@" >>"/root/server-$guest_server_name.log" 2>&1 &
    guest_server_pid=$!
    fuse_wait "$guest_server_name"
}

# fuse_wait NAME waits for the mount of the server of the guest.
fuse_wait() {
    local name=$1
    local _
    for _ in $(seq 300); do
        if grep -q " /mnt/$name fuse" /proc/mounts; then
            return 0
        fi
        if ! kill -0 "$guest_server_pid" 2>/dev/null; then
            break
        fi
        sleep 0.1
    done
    tail -n 20 "/root/server-$name.log" >&2
    return 1
}

# guest_server_stop stops the server of the guest and checks the file
# system it leaves.
guest_server_stop() {
    kill "$guest_server_pid"
    wait "$guest_server_pid" || {
        echo "the server in the guest ended with an error" >&2
        tail -n 20 "/root/server-$guest_server_name.log" >&2
        return 1
    }
    "${guest_server_common[@]}" fsck | tee /root/fsck.log
    grep -q '^0 problems' /root/fsck.log
}
