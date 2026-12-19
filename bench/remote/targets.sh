# shellcheck shell=bash
# What each target of the benchmark is. Sourced on the server and on the
# client.
#
# target_config NAME sets
#   kind         the program on the server: nfs4s3, zerofs or none
#   server_args  more arguments for it
#   mount        how the client mounts it: nfs4, nfs3, 9p, efs, gp3, mountpoint
#   mount_opts   options of that mount
#   can          posix, or objects for what only creates and reads whole files
#   waits        yes when every change, or every file that is closed, waits
#                for S3
target_config() {
    local nfs41=vers=4.1,hard,rsize=1048576,wsize=1048576
    kind=none server_args='' mount='' mount_opts='' can=posix waits=''
    case $1 in
    gp3) mount=gp3 ;;
    nfs4s3) kind=nfs4s3 mount=nfs4 mount_opts=$nfs41 waits=yes ;;
    nfs4s3-nconnect4) kind=nfs4s3 mount=nfs4 mount_opts=$nfs41,nconnect=4 waits=yes ;;
    nfs4s3-readahead0) kind=nfs4s3 server_args='--read-ahead 0' mount=nfs4 mount_opts=$nfs41 waits=yes ;;
    nfs4s3-flush2) kind=nfs4s3 server_args='--flush-interval 2s' mount=nfs4 mount_opts=$nfs41 waits=yes ;;
    nfs4s3-flush10) kind=nfs4s3 server_args='--flush-interval 10s' mount=nfs4 mount_opts=$nfs41 waits=yes ;;
    nfs4s3-pipeline8) kind=nfs4s3 server_args='--commit-pipeline 8' mount=nfs4 mount_opts=$nfs41 waits=yes ;;
    nfs4s3-async-namespace) kind=nfs4s3 server_args='--async namespace' mount=nfs4 mount_opts=$nfs41 waits=yes ;;
    nfs4s3-async-all) kind=nfs4s3 server_args='--async all' mount=nfs4 mount_opts=$nfs41 ;;
    # Small files: without the merging of small segments, with a garbage
    # collection that gets to it before the files are read, and with less
    # stored inline.
    nfs4s3-nomerge) kind=nfs4s3 server_args='--gc-merge-below 0' mount=nfs4 mount_opts=$nfs41 waits=yes ;;
    nfs4s3-merge) kind=nfs4s3 server_args='--gc-interval 30s' mount=nfs4 mount_opts=$nfs41 waits=yes ;;
    nfs4s3-inline900) kind=nfs4s3 server_args='--gc-interval 30s --inline-threshold 900' mount=nfs4 mount_opts=$nfs41 waits=yes ;;
    nfs4s3-async-all-nomerge) kind=nfs4s3 server_args='--async all --gc-merge-below 0' mount=nfs4 mount_opts=$nfs41 ;;
    nfs4s3-async-all-merge) kind=nfs4s3 server_args='--async all --gc-interval 30s' mount=nfs4 mount_opts=$nfs41 ;;
    nfs4s3-async-all-inline900) kind=nfs4s3 server_args='--async all --gc-interval 30s --inline-threshold 900' mount=nfs4 mount_opts=$nfs41 ;;
    zerofs-nfs) kind=zerofs mount=nfs3 mount_opts=async,nolock,rsize=1048576,wsize=1048576,tcp,port=2049,mountport=2049,hard ;;
    # Every write waits for S3, which is what nfs4s3 promises by default.
    zerofs-nfs-sync) kind=zerofs server_args=$'[lsm]\nsync_writes = true' mount=nfs3 mount_opts=async,nolock,rsize=1048576,wsize=1048576,tcp,port=2049,mountport=2049,hard waits=yes ;;
    zerofs-9p) kind=zerofs mount=9p mount_opts=trans=tcp,port=5564,version=9p2000.L,cache=mmap,access=user,msize=1048576 ;;
    efs) mount=efs mount_opts=$nfs41,noresvport ;;
    mountpoint) mount=mountpoint can=objects waits=yes ;;
    mountpoint-cache) mount=mountpoint mount_opts=cache can=objects waits=yes ;;
    *)
        echo "unknown target $1" >&2
        return 1
        ;;
    esac
}
