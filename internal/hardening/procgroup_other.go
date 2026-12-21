//go:build !unix

package hardening

import "os/exec"

// IsolateProcessGroup is a no-op where process groups are not available: the
// default cancellation (kill the direct child) and cmd.WaitDelay still apply.
func IsolateProcessGroup(*exec.Cmd) (reap func() error) {
	return func() error { return nil }
}
