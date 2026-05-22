package runtime

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProfileSharedSkillsDir(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AVM_HOME", root)

	got, err := ProfileSharedSkillsDir("mbti")
	if err != nil {
		t.Fatalf("ProfileSharedSkillsDir: %v", err)
	}
	want := filepath.Join(root, "boundaries", "mbti", "shared", "skills")
	if got != want {
		t.Fatalf("ProfileSharedSkillsDir=%q want %q", got, want)
	}
}

func TestDiscoverSkillDirs_SingleBundleAndSymlinkBundle(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, filepath.Join(root, "skills", "single"), "# single\n")
	writeSkill(t, filepath.Join(root, "skills", "bundle", "alpha"), "# alpha\n")
	writeSkill(t, filepath.Join(root, "skills", "bundle", "beta"), "# beta\n")

	bundleTarget := filepath.Join(root, "actual-bundle")
	writeSkill(t, filepath.Join(bundleTarget, "gamma"), "# gamma\n")
	writeSkill(t, filepath.Join(bundleTarget, "delta"), "# delta\n")
	if err := os.Symlink(bundleTarget, filepath.Join(root, "skills", "linked-bundle")); err != nil {
		t.Fatalf("symlink bundle: %v", err)
	}

	got, err := DiscoverSkillDirs([]SkillRoot{{Path: filepath.Join(root, "skills")}})
	if err != nil {
		t.Fatalf("DiscoverSkillDirs: %v", err)
	}
	byName := map[string]SkillDir{}
	for _, skill := range got {
		byName[skill.Name] = skill
	}
	for _, name := range []string{"single", "alpha", "beta", "gamma", "delta"} {
		if _, ok := byName[name]; !ok {
			t.Fatalf("missing skill %q in %+v", name, got)
		}
	}
}

func TestProfileSharedSkillFiles_CopiesWholeSkillTreeAndSkipsExplicitNames(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AVM_HOME", root)
	shared, err := ProfileSharedSkillsDir("mbti")
	if err != nil {
		t.Fatalf("ProfileSharedSkillsDir: %v", err)
	}
	writeSkill(t, filepath.Join(shared, "shared"), "# shared\n")
	if err := os.WriteFile(filepath.Join(shared, "shared", "script.sh"), []byte("echo ok\n"), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	writeSkill(t, filepath.Join(shared, "explicit"), "# explicit shared\n")

	target := filepath.Join(root, "target", "skills")
	got, err := ProfileSharedSkillFiles("mbti", target, map[string]struct{}{"explicit": {}})
	if err != nil {
		t.Fatalf("ProfileSharedSkillFiles: %v", err)
	}
	paths := map[string]string{}
	for _, file := range got {
		paths[file.Path] = string(file.Contents)
	}
	if paths[filepath.Join(target, "shared", "SKILL.md")] != "# shared\n" {
		t.Fatalf("missing shared SKILL.md in %+v", paths)
	}
	if paths[filepath.Join(target, "shared", "script.sh")] != "echo ok\n" {
		t.Fatalf("missing copied script in %+v", paths)
	}
	if _, ok := paths[filepath.Join(target, "explicit", "SKILL.md")]; ok {
		t.Fatalf("explicit skill should have been skipped, got %+v", paths)
	}
}

func writeSkill(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir skill %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatalf("write skill %s: %v", dir, err)
	}
}
