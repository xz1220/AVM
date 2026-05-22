package profileskills

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/xz1220/agent-vm/internal/app/model"
	"github.com/xz1220/agent-vm/internal/runtime"
)

type fakeDriver struct {
	name string
	bnd  runtime.Boundary
}

func (f fakeDriver) Name() string { return f.name }
func (f fakeDriver) Facts(context.Context) (runtime.Facts, error) {
	return runtime.Facts{Name: f.name}, nil
}
func (f fakeDriver) DiscoverGlobal(context.Context) ([]model.GlobalCapability, error) {
	return nil, nil
}
func (f fakeDriver) ExportGlobal(context.Context, model.CapabilityKind, string) (runtime.Exported, error) {
	return runtime.Exported{}, runtime.ErrGlobalCapabilityNotFound
}
func (f fakeDriver) Plan(context.Context, *model.Agent) (*runtime.Plan, error) {
	return &runtime.Plan{}, nil
}
func (f fakeDriver) Boundary(context.Context, *model.Agent) (runtime.Boundary, error) {
	return f.bnd, nil
}
func (f fakeDriver) LaunchSpec(context.Context, *model.Agent, *runtime.Plan) (runtime.LaunchSpec, error) {
	return runtime.LaunchSpec{}, nil
}

func TestSync_PromotesBundledSkillsFromSymlinkRoot(t *testing.T) {
	avmHome := t.TempDir()
	t.Setenv("AVM_HOME", avmHome)

	codexBoundary := filepath.Join(avmHome, "boundaries", "mbti", "codex")
	bundle := filepath.Join(codexBoundary, ".codex", "superpowers", "skills")
	writeSkill(t, filepath.Join(bundle, "plan"), "# plan\n")
	writeSkill(t, filepath.Join(bundle, "execute"), "# execute\n")
	link := filepath.Join(codexBoundary, ".agents", "skills", "superpowers")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("mkdir link parent: %v", err)
	}
	if err := os.Symlink(bundle, link); err != nil {
		t.Fatalf("symlink bundle: %v", err)
	}

	reg := runtime.NewRegistry()
	if err := reg.Register(fakeDriver{
		name: "codex",
		bnd: runtime.Boundary{
			StateDir: codexBoundary,
			SkillRoots: []runtime.SkillRoot{
				{Path: filepath.Join(codexBoundary, ".agents", "skills")},
			},
		},
	}); err != nil {
		t.Fatalf("register: %v", err)
	}

	warnings, err := Sync(context.Background(), &model.Agent{Identity: model.Identity{Name: "mbti"}}, reg)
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

func TestSync_PreservesExistingSharedSkillOnConflict(t *testing.T) {
	avmHome := t.TempDir()
	t.Setenv("AVM_HOME", avmHome)

	shared, _ := runtime.ProfileSharedSkillsDir("mbti")
	writeSkill(t, filepath.Join(shared, "dup"), "# kept\n")

	boundary := filepath.Join(avmHome, "boundaries", "mbti", "codex")
	writeSkill(t, filepath.Join(boundary, "skills", "dup"), "# different\n")
	reg := runtime.NewRegistry()
	if err := reg.Register(fakeDriver{
		name: "codex",
		bnd: runtime.Boundary{
			StateDir:   boundary,
			SkillRoots: []runtime.SkillRoot{{Path: filepath.Join(boundary, "skills")}},
		},
	}); err != nil {
		t.Fatalf("register: %v", err)
	}

	warnings, err := Sync(context.Background(), &model.Agent{Identity: model.Identity{Name: "mbti"}}, reg)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if len(warnings) != 1 || warnings[0].Code != "profile-skill-conflict" {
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

func TestSync_ScansLegacyRuntimeFirstBoundary(t *testing.T) {
	avmHome := t.TempDir()
	t.Setenv("AVM_HOME", avmHome)

	preferred := filepath.Join(avmHome, "boundaries", "mbti", "codex")
	legacy := filepath.Join(avmHome, "boundaries", "codex", "mbti")
	writeSkill(t, filepath.Join(legacy, ".agents", "skills", "legacy"), "# legacy\n")

	reg := runtime.NewRegistry()
	if err := reg.Register(fakeDriver{
		name: "codex",
		bnd: runtime.Boundary{
			StateDir:   preferred,
			SkillRoots: []runtime.SkillRoot{{Path: filepath.Join(preferred, ".agents", "skills")}},
		},
	}); err != nil {
		t.Fatalf("register: %v", err)
	}

	if _, err := Sync(context.Background(), &model.Agent{Identity: model.Identity{Name: "mbti"}}, reg); err != nil {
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

func writeSkill(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatalf("write skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("extra\n"), 0o644); err != nil {
		t.Fatalf("write extra: %v", err)
	}
}
