//go:build unix

package runner

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func signalProcessGroup(pid int, sig syscall.Signal) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(-pid, sig)
}

func killProcessGroupImmediate(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	signalProcessGroup(cmd.Process.Pid, syscall.SIGKILL)
}

// terminateProcessGroup gracefully sends SIGTERM to the entire process group,
// waits up to grace for exit, and then force-kills the entire process group with
// SIGKILL so no grandchild processes survive.
func terminateProcessGroup(cmd *exec.Cmd, waitCh <-chan error, grace time.Duration) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	pid := cmd.Process.Pid
	signalProcessGroup(pid, syscall.SIGTERM)

	timer := time.NewTimer(grace)
	defer timer.Stop()

	select {
	case err := <-waitCh:
		// Sweep any lingering grandchild processes in the same process group.
		signalProcessGroup(pid, syscall.SIGKILL)
		return err
	case <-timer.C:
		signalProcessGroup(pid, syscall.SIGKILL)
		return <-waitCh
	}
}

func cleanupProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	// Best-effort cleanup of any detached grandchildren remaining in the process group.
	signalProcessGroup(cmd.Process.Pid, syscall.SIGKILL)
}

func exitCodeFromError(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}
