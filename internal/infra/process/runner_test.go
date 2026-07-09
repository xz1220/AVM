package process

import (
	"context"
	"errors"
	"os/exec"
	"reflect"
	"testing"
	"time"

	"github.com/xz1220/agent-vm/internal/runtime"
)

func mustLookPath(t *testing.T, bin string) string {
	t.Helper()
	p, err := exec.LookPath(bin)
	if err != nil {
		t.Skipf("skipping: %s not on PATH: %v", bin, err)
	}
	return p
}

func TestRun_Success(t *testing.T) {
	bin := mustLookPath(t, "true")
	r := New()
	res, err := r.Run(context.Background(), runtime.LaunchSpec{Bin: bin})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("exit code: %d", res.ExitCode)
	}
}

func TestRun_NonZeroExit(t *testing.T) {
	bin := mustLookPath(t, "false")
	r := New()
	res, err := r.Run(context.Background(), runtime.LaunchSpec{Bin: bin})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.ExitCode == 0 {
		t.Fatal("expected non-zero exit code")
	}
}

func TestRun_EmptyBin(t *testing.T) {
	r := New()
	if _, err := r.Run(context.Background(), runtime.LaunchSpec{}); err == nil {
		t.Fatal("expected error for empty Bin")
	}
}

func TestRun_Cancel(t *testing.T) {
	bin := mustLookPath(t, "sleep")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	r := New()
	_, err := r.Run(ctx, runtime.LaunchSpec{Bin: bin, Args: []string{"5"}})
	if err == nil {
		t.Fatal("expected error from cancelled context")
	}
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		// Some platforms surface the kill as a generic exit error;
		// accept any error here as long as we did not block forever.
		t.Logf("non-context error: %v", err)
	}
}

func TestRun_MergesEnvOverridesWithParent(t *testing.T) {
	bin := mustLookPath(t, "sh")
	t.Setenv("AVM_PROCESS_PARENT_ONLY", "parent-value")
	t.Setenv("AVM_PROCESS_OVERRIDE", "parent-value")
	r := New()
	res, err := r.Run(context.Background(), runtime.LaunchSpec{
		Bin:  bin,
		Args: []string{"-c", `test "$AVM_PROCESS_PARENT_ONLY" = parent-value && test "$AVM_PROCESS_OVERRIDE" = child-value`},
		Env:  map[string]string{"AVM_PROCESS_OVERRIDE": "child-value"},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("expected parent env preserved and override applied, exit=%d", res.ExitCode)
	}
}

func TestMergeEnv_SortedAndOverrides(t *testing.T) {
	got := mergeEnv(
		[]string{"B=parent", "A=1", "B=last-parent-value", "NO_EQUALS", "=empty"},
		map[string]string{"B": "override", "C": "3"},
	)
	want := []string{"A=1", "B=override", "C=3"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mergeEnv=%+v want %+v", got, want)
	}
}

func TestRun_InheritsParentEnvWhenEnvEmpty(t *testing.T) {
	bin := mustLookPath(t, "sh")
	t.Setenv("PARENT_ONLY_VAR", "parent-value")
	r := New()
	res, err := r.Run(context.Background(), runtime.LaunchSpec{
		Bin:  bin,
		Args: []string{"-c", "test \"$PARENT_ONLY_VAR\" = parent-value"},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("expected parent env to be inherited, exit=%d", res.ExitCode)
	}
}
