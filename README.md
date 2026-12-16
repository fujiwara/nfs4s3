# nfs4s3

An NFSv4.1 server that keeps everything in Amazon S3. A single Go process serves one file system; metadata goes to an ordered key-value store persisted to S3, and file data goes to immutable segments in S3. The local disk holds only caches and temporary files, so the machine is disposable.

The design is described in [docs/design.md](docs/design.md) (in Japanese).

## Status

Work in progress. The server does not serve NFS yet.

## LICENSE

MIT

## Author

fujiwara
