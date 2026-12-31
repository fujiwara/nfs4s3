.PHONY: clean test test-linux-client test-linux-export test-linux-mount-helper test-linux-snapshot test-freebsd-client test-macos-client test-pjdfstest test-fuse-pjdfstest test-fuse-samba test-fuse-soak test-fuse-container test-cthon test-nfstest test-xfstests test-fuse-xfstests test-pynfs test-soak test-stress test-models bench install dist

nfs4s3: go.* *.go
	go build -o $@ ./cmd/nfs4s3

clean:
	rm -rf nfs4s3 dist/ .cache/

test:
	go test -v ./...
	NFS4S3_TEST_FUSE_NO_WRITEBACK_CACHE=1 go test -v ./fusefs
	cd examples/pebble-localdir && go test -v ./...

bench:
	go test -run '^$$' -bench . -benchtime 3s ./metastore/sqlitestore/

# Mounts the server from a Linux virtual machine. Needs docker and QEMU with KVM.
# CLIENT chooses the distribution: ubuntu-24.04 (the default), ubuntu-26.04,
# alma-9, alma-10 or al2023.
# NFS_VERS chooses the version of the mount, here and in the tests below
# that run in this virtual machine: 4.1 (the default) or 4.2.
test-linux-client:
	scripts/linux-client-test.sh

# Mounts exports from the Linux virtual machine: NFS behind TLS, where the
# certificate of the client says what it gets of the file system.
test-linux-export:
	GUEST_SCRIPT=$(CURDIR)/scripts/linux-client-export.sh EXPORT_SERVER=1 scripts/linux-client-test.sh

# Mounts the server of examples/mount-helper with its mount helper, in the
# Linux virtual machine.
test-linux-mount-helper:
	GUEST_SCRIPT=$(CURDIR)/scripts/linux-client-helper.sh MOUNT_HELPER=1 scripts/linux-client-test.sh

# Serves a snapshot beside the file system, in the Linux virtual machine,
# where one NFS client mounts both.
test-linux-snapshot:
	GUEST_SCRIPT=$(CURDIR)/scripts/linux-client-snapshot.sh scripts/linux-client-test.sh

# The tests of test-linux-client from a FreeBSD virtual machine.
test-freebsd-client:
	scripts/freebsd-client-test.sh

# Runs pjdfstest on a mount in the Linux virtual machine.
test-pjdfstest:
	GUEST_SCRIPT=$(CURDIR)/scripts/linux-client-pjdfstest.sh TIMEOUT=3000 scripts/linux-client-test.sh

# Runs pjdfstest on a FUSE mount of a server in the Linux virtual machine.
# FUSE_ARGS are more flags for that server, here and for the other tests
# on FUSE mounts: FUSE_ARGS=--fuse-no-writeback-cache.
FUSE_ARGS ?=
test-fuse-pjdfstest:
	GUEST_SCRIPT=$(CURDIR)/scripts/linux-fuse-pjdfstest.sh GUEST_ENV="FUSE_ARGS='$(FUSE_ARGS)'" TIMEOUT=3000 scripts/linux-client-test.sh

# Shares a FUSE mount of a server in the Linux virtual machine with Samba
# and uses the share.
test-fuse-samba:
	GUEST_SCRIPT=$(CURDIR)/scripts/linux-fuse-samba.sh GUEST_ENV="FUSE_ARGS='$(FUSE_ARGS)'" scripts/linux-client-test.sh

# Runs the Connectathon suite (cthon04) on a mount in the Linux virtual machine.
test-cthon:
	GUEST_SCRIPT=$(CURDIR)/scripts/linux-client-cthon.sh TIMEOUT=1800 scripts/linux-client-test.sh

# The same with the client of macOS. Runs on a Mac, without a virtual
# machine and without docker.
test-macos-client:
	scripts/macos-client-test.sh

# Runs NFStest (nfstest_posix and nfstest_lock) in the Linux virtual machine.
test-nfstest:
	GUEST_SCRIPT=$(CURDIR)/scripts/linux-client-nfstest.sh TIMEOUT=5400 scripts/linux-client-test.sh

# Runs the tests of xfstests for NFS on mounts in the Linux virtual machine:
# those of the group "quick", or the ones named in XFSTESTS_ARGS, or a part
# of the group: XFSTESTS_SHARD=2/4 is the second of four.
XFSTESTS_ARGS ?=
XFSTESTS_SHARD ?=
test-xfstests:
	GUEST_SCRIPT=$(CURDIR)/scripts/linux-client-xfstests.sh GUEST_ENV="XFSTESTS_ARGS='$(XFSTESTS_ARGS)' XFSTESTS_SHARD=$(XFSTESTS_SHARD)" \
		TIMEOUT=9000 scripts/linux-client-test.sh

# The same on FUSE mounts of servers inside the virtual machine.
test-fuse-xfstests:
	GUEST_SCRIPT=$(CURDIR)/scripts/linux-fuse-xfstests.sh GUEST_ENV="XFSTESTS_ARGS='$(XFSTESTS_ARGS)' XFSTESTS_SHARD=$(XFSTESTS_SHARD) FUSE_ARGS='$(FUSE_ARGS)'" \
		VM_MEMORY=4096 TIMEOUT=9000 scripts/linux-client-test.sh

# The long-running test. First without a client: random operations on the
# VFS with failures of the object store, an eager garbage collection and
# restarts, and crashes with --async. Then with a Linux client that works on a mount while the server
# is killed and restarted and collects garbage eagerly; afterwards fsck must
# find nothing. Each part runs for SOAK_SECONDS.
#
# The server of the second part reaches S3 through the s3fault proxy, which
# makes S3 as slow as a distant one and fails some requests, of every kind.
SOAK_SECONDS ?= 600
SOAK_S3FAULT_ARGS ?= -delay-reply 50ms -fault SlowDown:0.5% -fault InternalError:0.3% -fault ConnError:0.2% -fault LostReply:0.3% -fault DelayReply=500ms:1%
test-soak:
	NFS4S3_SOAK=$(SOAK_SECONDS)s go test -count=1 -timeout 0 -run 'TestSoak|TestAsyncCrashes' -v ./vfs/
	GUEST_SCRIPT=$(CURDIR)/scripts/linux-client-soak.sh GUEST_ENV="SOAK_SECONDS=$(SOAK_SECONDS)" \
		TIMEOUT=$$(( $(SOAK_SECONDS) + 900 )) \
		SERVE_ARGS="--lease-time 15s --flush-interval 2s --segment-size 4MiB --gc-interval 15s --gc-grace 20s --gc-stray-age 30s" \
		S3FAULT_ARGS="$(SOAK_S3FAULT_ARGS)" \
		scripts/linux-client-test.sh

# The same with a FUSE mount of a server inside the virtual machine, for
# SOAK_SECONDS: programs work on the mount while the server is killed every
# FUSE_CRASH_SECONDS, every second time with its disk lost. What had
# completed must be there on the next mount, and fsck must find nothing.
FUSE_CRASH_SECONDS ?= 60
test-fuse-soak:
	GUEST_SCRIPT=$(CURDIR)/scripts/linux-fuse-soak.sh GUEST_ENV="SOAK_SECONDS=$(SOAK_SECONDS) CRASH_SECONDS=$(FUSE_CRASH_SECONDS) FUSE_ARGS='$(FUSE_ARGS)'" \
		TIMEOUT=$$(( $(SOAK_SECONDS) + 900 )) \
		S3FAULT_ARGS="$(SOAK_S3FAULT_ARGS)" \
		scripts/linux-client-test.sh

# Mounts through FUSE inside a container, and uses the mount there. Needs
# docker, and no virtual machine.
test-fuse-container:
	scripts/fuse-container-test.sh

# Looks for tests that fail now and then: runs the tests of every package
# with the race detector, several copies at once on two CPUs. Needs docker.
# STRESS_PACKAGES names the packages, COPIES, COUNT, CPUS and RUN are in the
# script.
test-stress:
	scripts/stress-tests.sh $(STRESS_PACKAGES)

# Checks the models in models/ with goint, which it builds first.
test-models:
	models/check.sh

# Runs the pynfs protocol tests against the server. Needs docker.
test-pynfs:
	scripts/pynfs-test.sh $(PYNFS_ARGS)

install:
	go install github.com/fujiwara/nfs4s3/cmd/nfs4s3

dist:
	goreleaser build --snapshot --clean
