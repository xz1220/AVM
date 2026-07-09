package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/xz1220/agent-vm/internal/app/model"
	"github.com/xz1220/agent-vm/internal/runtime"
)

func TestProfileSkillSyncer_PromotesBundledSkillsFromSymlinkRoot(t *testing.T) {
	avmHome := t.TempDir()
	t.Setenv("AVM_HOME", avmHome)

	codexBoundary := filepath.Join(avmHome, "boundaries", "mbti", "codex")
	bundle := filepath.Join(codexBoundary, ".codex", "superpowers", "skills")
	writeServiceTestSkill(t, filepath.Join(bundle, "plan"), "# plan\n")
	writeServiceTestSkill(t, filepath.Join(bundle, "execute"), "# execute\n")
	link := filepath.Join(codexBoundary, ".agents", "skills", "superpowers")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("mkdir link parent: %v", err)
	}
	if err := os.Symlink(bundle, link); err != nil {
		t.Fatalf("symlink bundle: %v", err)
	}

	reg := registryWith(t, &fakeDriver{
		name: "codex",
		bnd: runtime.Boundary{
			StateDir: codexBoundary,
			SkillRoots: []runtime.SkillRoot{
				{Path: filepath.Join(codexBoundary, ".agents", "skills")},
			},
		},
	})

	warnings, err := (ProfileSkillSyncer{Runtimes: reg}).Sync(context.Background(), &model.Agent{Identity: model.Identity{Name: "mbti"}})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings=%+v", warnings)
	}
	shared, _ := runtime.ProfileSharedSkillsDir("mbti")
	for _, name := range []string{"plan", "execute"} {
		body, err := os.ReadFile(filepath.Join(shared, name, "SKILL.md"))
		if err != nil {
			t.Fatalf("read promoted %s: %v", name, err)
		}
		if string(body) != "# "+name+"\n" {
			t.Fatalf("%s body=%q", name, body)
		}
	}
}

func TestProfileSkillSyncer_PreservesExistingSharedSkillOnConflict(t *testing.T) {
	avmHome := t.TempDir()
	t.Setenv("AVM_HOME", avmHome)

	shared, _ := runtime.ProfileSharedSkillsDir("mbti")
	writeServiceTestSkill(t, filepath.Join(shared, "dup"), "# kept\n")

	boundary := filepath.Join(avmHome, "boundaries", "mbti", "codex")
	writeServiceTestSkill(t, filepath.Join(boundary, "skills", "dup"), "# different\n")
	reg := registryWith(t, &fakeDriver{
		name: "codex",
		bnd: runtime.Boundary{
			StateDir:   boundary,
			SkillRoots: []runtime.SkillRoot{{Path: filepath.Join(boundary, "skills")}},
		},
	})

	warnings, err := (ProfileSkillSyncer{Runtimes: reg}).Sync(context.Background(), &model.Agent{Identity: model.Identity{Name: "mbti"}})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	wantMessage := "Profile shared skill \"dup\" already exists; kept the existing shared copy and skipped a different runtime-boundary copy."
	if len(warnings) != 1 || warnings[0].Code != "profile-skill-conflict" || warnings[0].Message != wantMessage {
		t.Fatalf("warnings=%+v", warnings)
	}
	body, err := os.ReadFile(filepath.Join(shared, "dup", "SKILL.md"))
	if err != nil {
		t.Fatalf("read shared dup: %v", err)
	}
	if string(body) != "# kept\n" {
		t.Fatalf("shared dup overwritten: %q", body)
	}
}

func TestProfileSkillSyncer_ScansLegacyRuntimeFirstBoundary(t *testing.T) {
	avmHome := t.TempDir()
	t.Setenv("AVM_HOME", avmHome)

	preferred := filepath.Join(avmHome, "boundaries", "mbti", "codex")
	legacy := filepath.Join(avmHome, "boundaries", "codex", "mbti")
	writeServiceTestSkill(t, filepath.Join(legacy, ".agents", "skills", "legacy"), "# legacy\n")

	reg := registryWith(t, &fakeDriver{
		name: "codex",
		bnd: runtime.Boundary{
			StateDir:   preferred,
			SkillRoots: []runtime.SkillRoot{{Path: filepath.Join(preferred, ".agents", "skills")}},
		},
	})

	if _, err := (ProfileSkillSyncer{Runtimes: reg}).Sync(context.Background(), &model.Agent{Identity: model.Identity{Name: "mbti"}}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	shared, _ := runtime.ProfileSharedSkillsDir("mbti")
	body, err := os.ReadFile(filepath.Join(shared, "legacy", "SKILL.md"))
	if err != nil {
		t.Fatalf("read promoted legacy: %v", err)
	}
	if string(body) != "# legacy\n" {
		t.Fatalf("legacy body=%q", body)
	}
}

func TestProfileSkillSyncer_WarnsWhenBoundaryScanFails(t *testing.T) {
	avmHome := t.TempDir()
	t.Setenv("AVM_HOME", avmHome)

	reg := registryWith(t, &fakeDriver{
		name:   "codex",
		bndErr: errors.New("boundary failed"),
	})

	warnings, err := (ProfileSkillSyncer{Runtimes: reg}).Sync(context.Background(), &model.Agent{Identity: model.Identity{Name: "mbti"}})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	want := model.Warning{
		Code:    "profile-skill-boundary-scan-failed",
		Message: "Could not inspect \"codex\" boundary skill roots for profile shared skill sync.",
	}
	if len(warnings) != 1 || warnings[0] != want {
		t.Fatalf("warnings=%+v want %+v", warnings, want)
	}
}
