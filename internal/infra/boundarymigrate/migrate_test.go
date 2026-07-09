package boundarymigrate

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestMigrate_RenamesRuntimeFirstDir(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AVM_HOME", root)

	legacy := filepath.Join(root, "boundaries", "fake", "alpha")
	preferred := filepath.Join(root, "boundaries", "alpha", "fake")
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatalf("mkdir legacy boundary: %v", err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "state.txt"), []byte("kept"), 0o600); err != nil {
		t.Fatalf("write legacy state: %v", err)
	}

	err := Migrate("alpha", "fake", preferred)
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if _, err := os.Stat(legacy); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy boundary should be moved, stat err=%v", err)
	}
	body, err := os.ReadFile(filepath.Join(preferred, "state.txt"))
	if err != nil {
		t.Fatalf("read migrated state: %v", err)
	}
	if string(body) != "kept" {
		t.Fatalf("state=%q want kept", string(body))
	}
}

func TestMigrate_RewritesInternalAbsoluteSymlinks(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AVM_HOME", root)

	legacy := filepath.Join(root, "boundaries", "codex", "mbti")
	preferred := filepath.Join(root, "boundaries", "mbti", "codex")
	target := filepath.Join(legacy, ".codex", "superpowers", "skills")
	link := filepath.Join(legacy, ".agents", "skills", "superpowers")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("mkdir link dir: %v", err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	err := Migrate("mbti", "codex", preferred)
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	migratedLink := filepath.Join(preferred, ".agents", "skills", "superpowers")
	got, err := os.Readlink(migratedLink)
	if err != nil {
		t.Fatalf("read migrated symlink: %v", err)
	}
	want := filepath.Join(preferred, ".codex", "superpowers", "skills")
	if got != want {
		t.Fatalf("symlink target=%q want %q", got, want)
	}
	if info, err := os.Stat(migratedLink); err != nil || !info.IsDir() {
		t.Fatalf("migrated symlink should resolve to directory, info=%v err=%v", info, err)
	}
}

func TestMigrate_PreservesExistingPreferredDir(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AVM_HOME", root)

	legacy := filepath.Join(root, "boundaries", "fake", "alpha")
	preferred := filepath.Join(root, "boundaries", "alpha", "fake")
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatalf("mkdir legacy boundary: %v", err)
	}
	if err := os.MkdirAll(preferred, 0o755); err != nil {
		t.Fatalf("mkdir preferred boundary: %v", err)
	}

	err := Migrate("alpha", "fake", preferred)
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("legacy boundary should remain when preferred exists: %v", err)
	}
}
