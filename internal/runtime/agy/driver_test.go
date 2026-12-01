package agy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xz1220/agent-vm/internal/app/model"
	"github.com/xz1220/agent-vm/internal/infra/capstore"
	"github.com/xz1220/agent-vm/internal/runtime"
)

func TestName(t *testing.T) {
	if got := New(nil).Name(); got != Name {
		t.Fatalf("Name=%q want %q", got, Name)
	}
}

func TestFacts_BinaryMissingAndPresent(t *testing.T) {
	t.Setenv("PATH", "/nonexistent")
	d := New(nil)
	f, err := d.Facts(context.Background())
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	if f.Available {
		t.Fatalf("expected Available=false, got %+v", f)
	}

	dir := t.TempDir()
	bin := filepath.Join(dir, "agy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho agy 0.9.0\n"), 0o755); err != nil {
		t.Fatalf("write fake bin: %v", err)
	}
	t.Setenv("PATH", dir)
	f, err = d.Facts(context.Background())
	if err != nil {
		t.Fatalf("Facts present: %v", err)
	}
	if !f.Available || f.BinaryPath != bin || !strings.Contains(f.Version, "0.9.0") {
		t.Fatalf("unexpected facts: %+v", f)
	}
}

func TestBoundary_NoSyntheticEnv(t *testing.T) {
	avmHome := t.TempDir()
	t.Setenv("AVM_HOME", avmHome)
	d := New(nil)
	b, err := d.Boundary(context.Background(), &model.Agent{Identity: model.Identity{Name: "demo"}})
	if err != nil {
		t.Fatalf("Boundary: %v", err)
	}
	want := filepath.Join(avmHome, "boundaries", "demo", Name)
	if b.StateDir != want {
		t.Fatalf("StateDir=%q want %q", b.StateDir, want)
	}
	if len(b.Env) != 0 {
		t.Fatalf("expected empty Env for agy, got %+v", b.Env)
	}
}

func TestPlan_MappingsAndSkills(t *testing.T) {
	avmHome := t.TempDir()
	t.Setenv("AVM_HOME", avmHome)

	caps := capstore.New(t.TempDir())
	skillID, err := caps.Add(model.CapabilityRecord{
		Kind:   model.CapabilityKindSkill,
		Name:   "planner",
		Format: model.PayloadFormatSkillMD,
	}, bytes.NewReader([]byte("# planner\n")))
	if err != nil {
		t.Fatalf("add skill: %v", err)
	}

	d := New(caps)
	plan, err := d.Plan(context.Background(), &model.Agent{
		Identity:     model.Identity{Name: "demo", Description: "desc", Role: "lead"},
		Instructions: model.Instructions{System: "plan well"},
		Skills:       []model.CapabilityRef{{ID: skillID, Kind: model.CapabilityKindSkill}},
		MCPServers:   []model.MCPServerSpec{{Name: "gh", Command: "npx"}},
		Runtimes:     []model.RuntimePref{{Runtime: Name, Default: true}},
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}

	got := map[string]model.MappingStatus{}
	for _, m := range plan.Mappings {
		got[m.Field] = m.Status
	}
	want := map[string]model.MappingStatus{
		"identity.name":        model.MappingNative,
		"identity.description": model.MappingNative,
		"identity.role":        model.MappingRenderedAsInstructions,
		"instructions":         model.MappingNative,
		"skills":               model.MappingNative,
		"mcp":                  model.MappingUnsupported,
		"runtimes":             model.MappingIgnored,
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("mapping[%q]=%q want %q", k, got[k], w)
		}
	}

	bnd := filepath.Join(avmHome, "boundaries", "demo", Name)
	files := map[string]string{}
	for _, f := range plan.Files {
		files[f.Path] = string(f.Contents)
	}
	if !strings.Contains(files[filepath.Join(bnd, "AGENTS.md")], "plan well") {
		t.Fatalf("missing AGENTS.md content: %+v", files)
	}
	if files[filepath.Join(bnd, "skills", "planner", "SKILL.md")] != "# planner\n" {
		t.Fatalf("missing planner skill file: %+v", files)
	}
}

func TestDiscoverAndExportGlobal(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	skillDir := filepath.Join(home, ".agents", "skills", "hello")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	body := "---\nversion: 2.0\n---\n# hello\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	d := New(nil)
	got, err := d.DiscoverGlobal(context.Background())
	if err != nil {
		t.Fatalf("DiscoverGlobal: %v", err)
	}
	if len(got) != 1 || got[0].Name != "hello" || got[0].Version != "2.0" {
		t.Fatalf("unexpected DiscoverGlobal: %+v", got)
	}

	exp, err := d.ExportGlobal(context.Background(), model.CapabilityKindSkill, "hello")
	if err != nil {
		t.Fatalf("ExportGlobal: %v", err)
	}
	raw, err := io.ReadAll(exp.Content)
	exp.Content.Close()
	if err != nil || string(raw) != body {
		t.Fatalf("exported content=%q err=%v", string(raw), err)
	}

	_, err = d.ExportGlobal(context.Background(), model.CapabilityKindMCP, "any")
	if !errors.Is(err, runtime.ErrGlobalCapabilityNotFound) {
		t.Fatalf("expected ErrGlobalCapabilityNotFound for MCP, got %v", err)
	}
}

func TestLaunchSpec(t *testing.T) {
	t.Setenv("AVM_HOME", t.TempDir())
	t.Setenv("PATH", "/nonexistent")
	d := New(nil)
	a := &model.Agent{Identity: model.Identity{Name: "demo"}}
	if _, err := d.LaunchSpec(context.Background(), a, &runtime.Plan{}, runtime.LaunchOptions{}); !errors.Is(err, runtime.ErrBinaryNotAvailable) {
		t.Fatalf("expected ErrBinaryNotAvailable, got %v", err)
	}

	dir := t.TempDir()
	bin := filepath.Join(dir, "agy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write bin: %v", err)
	}
	t.Setenv("PATH", dir)
	proj := t.TempDir()
	spec, err := d.LaunchSpec(context.Background(), a, &runtime.Plan{}, runtime.LaunchOptions{ProjectDir: proj})
	if err != nil {
		t.Fatalf("LaunchSpec: %v", err)
	}
	if spec.Bin != bin || spec.Workdir != proj || len(spec.Env) != 0 || !spec.Stdin {
		t.Fatalf("unexpected LaunchSpec: %+v", spec)
	}
}
