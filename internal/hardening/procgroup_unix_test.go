//go:build unix

package hardening

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// processGone reports whether pid no longer runs: it does not exist, or it is a
// zombie waiting for its new parent to reap it.
func processGone(pid int) bool {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return true
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	// The state follows the parenthesised command name.
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	return len(fields) > 0 && fields[0] == "Z"
}

// waitGone polls until pid is gone or the deadline passes.
func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !processGone(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("helper process %d is still running", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func readPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		raw, err := os.ReadFile(path)
		if err == nil && len(strings.TrimSpace(string(raw))) > 0 {
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				t.Fatalf("pid file: %v", err)
			}
			return pid
		}
		if time.Now().After(deadline) {
			t.Fatalf("pid file %s not written", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestIsolateProcessGroupReapsHelpers(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "helper.pid")
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", `sleep 30 >/dev/null 2>&1 & echo $! > "$1"`, "sh", pidFile)
	reap := IsolateProcessGroup(cmd)
	if err := cmd.Run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	pid := readPID(t, pidFile)
	if processGone(pid) {
		t.Fatal("helper exited on its own; the test proves nothing")
	}
	if err := reap(); err != nil {
		t.Fatalf("reap: %v", err)
	}
	waitGone(t, pid)
	// A second reap finds no group and is not an error.
	if err := reap(); err != nil {
		t.Errorf("second reap: %v", err)
	}
}

func TestIsolateProcessGroupCancelKillsTheGroup(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "helper.pid")
	ctx, cancel := context.WithCancel(t.Context())
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `sleep 30 >/dev/null 2>&1 & echo $! > "$1"; wait`, "sh", pidFile)
	IsolateProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	pid := readPID(t, pidFile)
	cancel()
	if err := cmd.Wait(); err == nil {
		t.Fatal("cancelled command exited cleanly")
	}
	waitGone(t, pid)
}

func TestIsolateProcessGroupBeforeStart(t *testing.T) {
	t.Parallel()
	reap := IsolateProcessGroup(exec.Command("/bin/true"))
	if err := reap(); err != nil {
		t.Errorf("reap before start: %v", err)
	}
}
