//go:build !windows

package nfs4s3

import (
	"os"

	"golang.org/x/sys/unix"
)

// promoteSignals are the signals that tell a standby to take over.
func promoteSignals() []os.Signal {
	return []os.Signal{unix.SIGUSR1}
}
