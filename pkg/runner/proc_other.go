//go:build !unix

package runner

import (
	"errors"
	"os/exec"
	"time"
)

func configureProcessGroup(_ *exec.Cmd) {}

func killProcessGroupImmediate(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func terminateProcessGroup(cmd *exec.Cmd, waitCh <-chan error, _ time.Duration) error {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	return <-waitCh
}

func cleanupProcessGroup(_ *exec.Cmd) {}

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
