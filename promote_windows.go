//go:build windows

package nfs4s3

import "os"

// promoteSignals are the signals that tell a standby to take over: none
// here, where POST /promote is the only way.
func promoteSignals() []os.Signal {
	return nil
}
