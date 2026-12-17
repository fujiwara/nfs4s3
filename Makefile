.PHONY: clean test test-slatedb test-linux-client test-pjdfstest test-pynfs test-soak test-tla bench install dist

# The SlateDB metadata store links against a shared library through cgo.
SLATEDB_ENV = CGO_ENABLED=1 CGO_LDFLAGS="-L$(CURDIR)/lib" LD_LIBRARY_PATH="$(CURDIR)/lib" DYLD_LIBRARY_PATH="$(CURDIR)/lib"

nfs4s3: go.* *.go
	go build -o $@ ./cmd/nfs4s3

clean:
	rm -rf nfs4s3 dist/ lib/ .cache/

test:
	go test -v ./...

lib/slatedb.version: go.mod scripts/build-slatedb.sh
	./scripts/build-slatedb.sh

test-slatedb: lib/slatedb.version
	$(SLATEDB_ENV) go test -v -tags slatedb ./internal/metastore/slatedbstore/

bench: lib/slatedb.version
	go test -run '^$$' -bench . -benchtime 3s ./internal/metastore/sqlitestore/
	$(SLATEDB_ENV) go test -tags slatedb -run '^$$' -bench . -benchtime 3s ./internal/metastore/slatedbstore/

# Mounts the server from a Linux virtual machine. Needs docker and QEMU with KVM.
test-linux-client:
	scripts/linux-client-test.sh

# Runs pjdfstest on a mount in the Linux virtual machine.
test-pjdfstest:
	GUEST_SCRIPT=$(CURDIR)/scripts/linux-client-pjdfstest.sh TIMEOUT=3000 scripts/linux-client-test.sh

# The long-running test. First without a client: random operations on the
# VFS with failures of the object store, an eager garbage collection and
# restarts. Then with a Linux client that works on a mount while the server
# is killed and restarted and collects garbage eagerly; afterwards fsck must
# find nothing. Each part runs for SOAK_SECONDS.
#
# The server of the second part reaches S3 through the s3fault proxy, which
# makes S3 as slow as a distant one and fails some requests. Writes lose no
# reply: a start fails when that happens to the head of the metadata store.
SOAK_SECONDS ?= 600
SOAK_S3FAULT_ARGS ?= -delay-reply 50ms -fault SlowDown:0.5% -fault InternalError:0.3% -fault ConnError:0.2%:GetObject,HeadObject,DeleteObject,ListObjectsV2,UploadPart \
	-fault LostReply:0.3%:GetObject,HeadObject,DeleteObject,ListObjectsV2 -fault DelayReply=500ms:1%
test-soak:
	NFS4S3_SOAK=$(SOAK_SECONDS)s go test -count=1 -timeout 0 -run TestSoak -v ./internal/vfs/
	GUEST_SCRIPT=$(CURDIR)/scripts/linux-client-soak.sh GUEST_ENV="SOAK_SECONDS=$(SOAK_SECONDS)" \
		TIMEOUT=$$(( $(SOAK_SECONDS) + 900 )) \
		SERVE_ARGS="--lease-time 15s --flush-interval 2s --segment-size 4MiB --gc-interval 15s --gc-grace 20s --gc-stray-age 30s" \
		S3FAULT_ARGS="$(SOAK_S3FAULT_ARGS)" \
		scripts/linux-client-test.sh

# Model-checks the TLA+ specifications in tla/. Needs Java.
test-tla:
	tla/check.sh

# Runs the pynfs protocol tests against the server. Needs docker.
test-pynfs:
	scripts/pynfs-test.sh $(PYNFS_ARGS)

install:
	go install github.com/fujiwara/nfs4s3/cmd/nfs4s3

dist:
	goreleaser build --snapshot --clean
