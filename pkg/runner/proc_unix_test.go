//go:build unix

package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestUnixProcessGroupKill_NoOrphanGrandchild(t *testing.T) {
	tmp := t.TempDir()
	childPIDFile := filepath.Join(tmp, "grandchild.pid")

	// Spawns a background grandchild (sleep 30), records its PID atomically, then blocks.
	// When parent context is canceled, negative-pgid SIGTERM->SIGKILL must kill BOTH parent and grandchild.
	script := fmt.Sprintf(`#!/bin/sh
sleep 30 >/dev/null 2>&1 &
child_pid=$!
printf '%%s' "$child_pid" > %q.tmp && mv %q.tmp %q
printf '{"event":"init","conversation_id":"agy_pg_1"}\n'
sleep 30
`, childPIDFile, childPIDFile, childPIDFile)

	bin := writeFakeCLI(t, tmp, "agy-pg", script)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	res, err := Run(ctx, Request{
		Engine:  EngineAgy,
		BinPath: bin,
		WorkDir: tmp,
		Prompt:  "spawn grandchild",
		OnSessionRef: func(_ string) {
			// Cancel as soon as init event arrives (after grandchild.pid is written).
			cancel()
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got res=%+v err=%v", res, err)
	}
	if res == nil || res.TimedOut || res.SessionRef != "agy_pg_1" {
		t.Fatalf("unexpected result on cancel: %+v", res)
	}

	rawPID, readErr := os.ReadFile(childPIDFile)
	if readErr != nil {
		t.Fatalf("read grandchild pid: %v", readErr)
	}
	childPID, convErr := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if convErr != nil || childPID <= 0 {
		t.Fatalf("invalid grandchild pid %q: %v", string(rawPID), convErr)
	}

	// Poll briefly to allow OS reaping after SIGKILL.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		kerr := syscall.Kill(childPID, 0)
		if errors.Is(kerr, syscall.ESRCH) {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	// Clean up before failing so we never leave a stray sleep in CI.
	_ = syscall.Kill(childPID, syscall.SIGKILL)
	t.Fatalf("orphan grandchild pid %d survived process-group kill", childPID)
}
