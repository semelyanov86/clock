//go:build unix

package hardening

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
)

// IsolateProcessGroup runs cmd in a process group of its own, so the CLI and
// every helper it spawns (agy starts MCP servers, codex may fork) can be
// signalled together. Cancelling cmd's context kills the whole group instead of
// the direct child only, and the returned reap kills whatever is left of the
// group once cmd.Wait has returned — a helper that outlived its parent would
// otherwise be orphaned on every poll. Call it before cmd.Start.
//
// The group id is the child's pid. While any member — the unreaped leader
// included — is alive, the kernel does not hand that number to a new process,
// so the reap cannot hit an unrelated group except in the window after the last
// member exited, when it finds no group (ESRCH) or, with a pid reused within
// that window, a stranger: a risk accepted for a 5-minute poll on a host whose
// pid space is not exhausted.
func IsolateProcessGroup(cmd *exec.Cmd) (reap func() error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error { return killGroup(cmd) }
	return func() error { return killGroup(cmd) }
}

func killGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return fmt.Errorf("kill process group %d: %w", cmd.Process.Pid, err)
}
