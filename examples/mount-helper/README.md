# A mount helper, and a server that takes what it asks for

One server process serves one file system, to the clients of one tenant. What a client gets of it is said where the client mounts, as options of `mount`, and not in a table on the server:

```console
# mount -t nfs4s3 -o uid=1000,gid=1000,async=all server.example.com:/build /mnt/build
# mount -t nfs4s3 server.example.com:/ /mnt/docs
```

The first mount acts as the user 1000 whoever uses it on the client, and its changes are answered before they are in S3. The second is as the server was started: every user is who the client says, and a change is in S3 when it is answered.

Two commands:

- [`nfs4s3-tls`](nfs4s3-tls) is the server: `nfs4s3 serve` behind TLS, which asks every connection what it wants before the first NFS request ([`server.NFS`](../../README.md#nfs-behind-tls-and-a-part-of-the-file-system-for-each-client)).
- [`mount.nfs4s3`](mount.nfs4s3) is the helper that `mount` runs for the type `nfs4s3`, on Linux. It keeps a process on the client that makes the TLS connections, as `stunnel` does for the mount helper of Amazon EFS, and mounts through it with the NFS client of the kernel.

This is an example and not a part of `nfs4s3` that is kept compatible: what the two say to each other is theirs alone.

## What a mount can ask for

| Option | |
| --- | --- |
| `uid=N,gid=N` | Every request of the mount acts as this user, whoever makes it on the client. Without them a request acts as the user that the client says it is from, and root as nobody unless the server has `--no-root-squash` |
| `groups=N:N` | The other groups of that user, separated by colons |
| `ro` | The server refuses every change, and so does the client |
| `async=none\|namespace\|all` | Which changes are answered before they are in S3, as [`--async`](../../README.md#acknowledging-before-s3-has-it) says for a whole server. Without it, what the server was started with |
| `tlsport=N` | The port of the server. Default 2049 |
| `tlsname=NAME` | The name that the certificate of the server must have. Default: the host that is mounted |
| `cafile=FILE` | The authorities that may have signed the certificate of the server, in PEM. Default: those of the system |
| `tlsinsecure` | Do not check the certificate of the server |

Every other option goes to the NFS client (`hard`, `timeo=`, `vers=4.2`, …). The version is 4.1 unless one is given. `port`, `addr`, `clientaddr`, `proto` and `sec` are set by the helper and refused.

A path after the colon is a directory of the file system, which the NFS client walks to from the root: it keeps nobody out of the rest.

## Nothing of this is checked

**The server believes what the helper says**, as an NFS server believes the user IDs that a client sends with AUTH_SYS. Whoever can connect to the port can be any user, and can ask not to wait for S3. TLS keeps others from reading and changing what is sent, and tells the client that it talks to the server; it does not tell the server who the client is.

So this is for clients that the one who runs the server trusts as one: the hosts of one tenant, on a network that only they reach. Where a tenant must be kept to what it was given, the server has to check who asks. `allow` in [`nfs4s3-tls/main.go`](nfs4s3-tls/main.go) is where: it sees the hello of each connection, and can refuse it. What it would look at is not in this example: a signature over the hello by a key that the server knows, as the mount helper of EFS signs with the credentials of IAM, or a certificate of the client. The [test server of the exports](../../internal/testutil/exportserver) decides by the certificate of the client alone.

## Running it

The file system is one of `nfs4s3`: create it with `nfs4s3 init`, then serve it with `nfs4s3-tls` in place of `nfs4s3 serve`, with the same flags and a certificate.

```console
$ go build ./examples/mount-helper/nfs4s3-tls
$ nfs4s3 --bucket my-bucket --fs-id fs1 init --root-mode 0777
$ ./nfs4s3-tls --bucket my-bucket --fs-id fs1 --dir /var/lib/nfs4s3 \
    --tls-cert server.pem --tls-key server-key.pem
```

On a client, with the helper where `mount` looks for it:

```console
$ CGO_ENABLED=0 go build ./examples/mount-helper/mount.nfs4s3
# install -m 755 mount.nfs4s3 /sbin/mount.nfs4s3
# mount -t nfs4s3 -o uid=1000,gid=1000,async=all,cafile=/etc/nfs4s3/ca.pem server.example.com:/ /mnt
# umount /mnt
```

Or as a line of `/etc/fstab`:

```
server.example.com:/ /mnt nfs4s3 uid=1000,gid=1000,async=all,cafile=/etc/nfs4s3/ca.pem,_netdev 0 0
```

- **A root that is sticky does not go with `uid=`.** The client of Linux refuses to open a file that it has just created in a sticky directory that others may write to, such as one of mode 1777, when the file is then not of the process: and it is not, since the server made it one of the user of the mount (`fs.protected_regular`).
- **`async=` needs a server that can answer early.** `nfs4s3-tls` always can; `--async-interval` is how long such a change may wait, and `async=all` is refused by a server without a flush interval.
- **What a mount asked for is in the log of the server**, with each connection.

## How it works

1. `mount -t nfs4s3` runs `/sbin/mount.nfs4s3` with the source, the directory and the options.
2. The helper connects to the server once, over TLS, and says what the mount asks for: a line of JSON ([`handshake`](handshake)). The server answers `ok`, or why not, which is then the error of `mount`.
3. The helper starts itself again as a process that stays: it listens on a port of `127.0.0.1` that the system chose, and carries every connection that arrives there to the server, over a TLS connection of its own on which it has said the same hello ([`tunnel`](tunnel)). The client of the kernel connects again when a connection is lost, and gets a new one.
4. The helper runs `mount -t nfs4 -o port=…` on `127.0.0.1` with the rest of the options, and ends.
5. The process that stays looks at the table of mounts every five seconds, and ends when no NFS mount goes through its port any more. `umount` is that of any file system. It logs to the log of the system as `mount.nfs4s3`.

On the server, `nfs4s3-tls` gives the NFS server a TLS listener and a function that is asked about each connection before its first request. The function reads the hello from the connection, not a byte further, and returns what the connection gets as an [`nfs4.Export`](../../nfs4): the credentials, read-only, and what waits for S3.

## What it does not do

- **Mounts that ask for the same share a connection.** The server tells the clients of mounts apart by what they asked for, and two mounts that asked for the same are one client to it; the client of the kernel then uses the connection of the first for both. The process of the first mount stays until both are unmounted, and that of the second ends unused.
- **Only Linux.** macOS and FreeBSD have other ways for a helper of `mount`.
- **No remount** with other options, and no option that takes effect on a mount that is there: unmount and mount again.
- **The process on the client is not restarted** when it dies. The mount then waits, as for a server that is away, until it is unmounted (`umount -f`).
- **One request at a time takes a fifth longer than without the helper**, and with one connection many at a time are a third to a half: mount with `nconnect=4` for those. What waits for S3, large files and writes that are not synced cost the same. The process stays at 7 to 9 MiB ([measured on EC2](../../docs/bench-results.md#the-mount-helper)).
- **Not RPC over TLS** (RFC 9289), which the kernel speaks itself with `xprtsec=tls`: the NFS server of this repository does not.

## Tests

`go test ./examples/mount-helper/...` has the hello, the tunnel against a TLS server, and the options of the helper. `make test-linux-mount-helper` mounts the server from a Linux virtual machine with the helper: as nobody, as a user, read-only, with each `async`, by a line of `fstab` at a directory with a space in its name, twice with the same options, without checking the certificate and with `nconnect`; what must be refused is, with what the helper says; and the processes end when the file systems are unmounted.
