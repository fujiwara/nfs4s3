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
