// Package process provides ProcessRunner: spawning runtime processes
// described by runtime.LaunchSpec and reporting their lifecycle.
package process

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sort"
	"strings"

	"github.com/xz1220/agent-vm/internal/runtime"
)

// Result reports a finished process.
type Result struct {
	ExitCode int
}

// Runner is the contract Application layer uses to launch runtimes.
type Runner interface {
	Run(ctx context.Context, spec runtime.LaunchSpec) (Result, error)
}

// OS is the default os/exec-backed runner.
type OS struct{}

func New() *OS { return &OS{} }

// Run spawns the configured binary and waits for it. The runtime's
// stdout/stderr always inherit from the parent. Stdin is inherited only
// when spec.Stdin == true. spec.Env contains child environment overrides
// only; they are merged over os.Environ, override values win on key
// collision, and the resulting environment is sorted by key.
func (OS) Run(ctx context.Context, spec runtime.LaunchSpec) (Result, error) {
	if spec.Bin == "" {
		return Result{}, errors.New("process: empty Bin")
	}
	cmd := exec.CommandContext(ctx, spec.Bin, spec.Args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if spec.Stdin {
		cmd.Stdin = os.Stdin
	}
	if spec.Workdir != "" {
		cmd.Dir = spec.Workdir
	}
	cmd.Env = mergeEnv(os.Environ(), spec.Env)

	if err := cmd.Run(); err != nil {
		// Honor cancellation explicitly.
		if ctx.Err() != nil {
			return Result{ExitCode: -1}, ctx.Err()
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return Result{ExitCode: ee.ExitCode()}, nil
		}
		return Result{ExitCode: -1}, err
	}
	return Result{ExitCode: cmd.ProcessState.ExitCode()}, nil
}

func mergeEnv(parent []string, overrides map[string]string) []string {
	env := make(map[string]string, len(parent)+len(overrides))
	for _, entry := range parent {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			continue
		}
		env[key] = value
	}
	for key, value := range overrides {
		if key == "" {
			continue
		}
		env[key] = value
	}

	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, key+"="+env[key])
	}
	return out
}
