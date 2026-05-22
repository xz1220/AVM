package runtime

import (
	"path/filepath"
	"testing"
)

func TestBoundaryStateDir_GroupsByAgentThenRuntime(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AVM_HOME", root)

	got, err := BoundaryStateDir("codex", "mbti")
	if err != nil {
		t.Fatalf("BoundaryStateDir: %v", err)
	}
	want := filepath.Join(root, "boundaries", "mbti", "codex")
	if got != want {
		t.Fatalf("BoundaryStateDir=%q want %q", got, want)
	}
}

func TestLegacyBoundaryStateDir_RuntimeFirstCompatibility(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AVM_HOME", root)

	got, err := LegacyBoundaryStateDir("codex", "mbti")
	if err != nil {
		t.Fatalf("LegacyBoundaryStateDir: %v", err)
	}
	want := filepath.Join(root, "boundaries", "codex", "mbti")
	if got != want {
		t.Fatalf("LegacyBoundaryStateDir=%q want %q", got, want)
	}
}
