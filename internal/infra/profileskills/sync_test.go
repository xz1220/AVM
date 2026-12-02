package profileskills

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSameSkillManifest(t *testing.T) {
	root := t.TempDir()
	left := filepath.Join(root, "left")
	right := filepath.Join(root, "right")
	different := filepath.Join(root, "different")
	writeSkill(t, left, "# plan\n")
	writeSkill(t, right, "# plan\n")
	writeSkill(t, different, "# execute\n")

	same, err := SameSkillManifest(left, right)
	if err != nil {
		t.Fatalf("SameSkillManifest same: %v", err)
	}
	if !same {
		t.Fatal("SameSkillManifest reported different for matching manifests")
	}

	same, err = SameSkillManifest(left, different)
	if err != nil {
		t.Fatalf("SameSkillManifest different: %v", err)
	}
	if same {
		t.Fatal("SameSkillManifest reported same for different manifests")
	}
}

func TestCopySkillDir_CopiesRegularFilesAndSkipsSymlinks(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	dst := filepath.Join(root, "dst")
	writeSkill(t, src, "# plan\n")
	if err := os.MkdirAll(filepath.Join(src, "nested"), 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	if err := os.WriteFile(filepath.Join(src, "nested", "notes.md"), []byte("notes\n"), 0o644); err != nil {
		t.Fatalf("write nested: %v", err)
	}
	if err := os.Symlink(filepath.Join(src, "nested", "notes.md"), filepath.Join(src, "linked.md")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if err := CopySkillDir(src, dst); err != nil {
		t.Fatalf("CopySkillDir: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(dst, "SKILL.md"))
	if err != nil {
		t.Fatalf("read copied skill: %v", err)
	}
	if string(body) != "# plan\n" {
		t.Fatalf("copied SKILL.md=%q", body)
	}
	body, err = os.ReadFile(filepath.Join(dst, "nested", "notes.md"))
	if err != nil {
		t.Fatalf("read copied nested file: %v", err)
	}
	if string(body) != "notes\n" {
		t.Fatalf("copied nested file=%q", body)
	}
	if _, err := os.Lstat(filepath.Join(dst, "linked.md")); !os.IsNotExist(err) {
		t.Fatalf("symlink should not be copied, lstat err=%v", err)
	}
}

func TestCopySkillDir_PreservesExistingDestination(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	dst := filepath.Join(root, "dst")
	writeSkill(t, src, "# new\n")
	writeSkill(t, dst, "# kept\n")

	if err := CopySkillDir(src, dst); err != nil {
		t.Fatalf("CopySkillDir: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(dst, "SKILL.md"))
	if err != nil {
		t.Fatalf("read destination: %v", err)
	}
	if string(body) != "# kept\n" {
		t.Fatalf("destination overwritten: %q", body)
	}
}

func TestCopySkillDir_SkipsVenvAndCacheDirs(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	dst := filepath.Join(root, "dst")
	writeSkill(t, src, "# plan\n")
	for _, rel := range []string{
		filepath.Join(".venv312", "pyvenv.cfg"),
		filepath.Join(".venv312", "lib", "x.py"),
		filepath.Join("myenv", "pyvenv.cfg"),
		filepath.Join("node_modules", "pkg", "index.js"),
		filepath.Join("__pycache__", "a.pyc"),
		filepath.Join(".git", "HEAD"),
	} {
		full := filepath.Join(src, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	if err := CopySkillDir(src, dst); err != nil {
		t.Fatalf("CopySkillDir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "SKILL.md")); err != nil {
		t.Fatalf("missing SKILL.md: %v", err)
	}
	for _, dir := range []string{".venv312", "myenv", "node_modules", "__pycache__", ".git"} {
		if _, err := os.Lstat(filepath.Join(dst, dir)); !os.IsNotExist(err) {
			t.Fatalf("expected %q skipped, err=%v", dir, err)
		}
	}
}

func writeSkill(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatalf("write skill: %v", err)
	}
}
