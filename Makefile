.PHONY: clean test test-slatedb test-linux-client test-pjdfstest test-pynfs bench install dist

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

# Runs the pynfs protocol tests against the server. Needs docker.
test-pynfs:
	scripts/pynfs-test.sh $(PYNFS_ARGS)

install:
	go install github.com/fujiwara/nfs4s3/cmd/nfs4s3

dist:
	goreleaser build --snapshot --clean
