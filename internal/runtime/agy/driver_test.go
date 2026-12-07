package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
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
	wantCaps := []string{"instructions", "skills", "mcp", "plugins"}
	if !reflect.DeepEqual(f.Capabilities, wantCaps) {
		t.Fatalf("Capabilities = %v, want %v", f.Capabilities, wantCaps)
	}
	for _, r := range f.Risks {
		if r.Code == "agy.mcp-unsupported" {
			t.Fatalf("unexpected deprecated risk agy.mcp-unsupported in %+v", f.Risks)
		}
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
	wantSkillRoot := filepath.Join(want, ".agents", "plugins", "demo", "skills")
	if len(b.SkillRoots) != 1 || b.SkillRoots[0].Path != wantSkillRoot {
		t.Fatalf("SkillRoots=%+v want [%s]", b.SkillRoots, wantSkillRoot)
	}
}

func TestPlan_MappingsPluginLayoutAndNativeMCP(t *testing.T) {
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
	mcpPayload, _ := json.Marshal(runtime.MCPConfigV1{
		Kind:    string(model.CapabilityKindMCP),
		Name:    "cap-mcp",
		Command: "cap-mcp-bin",
		Args:    []string{"serve"},
	})
	mcpID, err := caps.Add(model.CapabilityRecord{
		Kind:   model.CapabilityKindMCP,
		Name:   "cap-mcp",
		Format: model.PayloadFormatMCPConfigV1,
	}, bytes.NewReader(mcpPayload))
	if err != nil {
		t.Fatalf("add mcp: %v", err)
	}

	d := New(caps)
	plan, err := d.Plan(context.Background(), &model.Agent{
		Identity:     model.Identity{Name: "demo", Description: "desc", Role: "lead"},
		Instructions: model.Instructions{System: "plan well"},
		Skills:       []model.CapabilityRef{{ID: skillID, Kind: model.CapabilityKindSkill}},
		MCP:          []model.CapabilityRef{{ID: mcpID, Kind: model.CapabilityKindMCP}},
		MCPServers: []model.MCPServerSpec{
			{
				Name:    "gh",
				Command: "npx",
				Extra:   map[string]any{"type": "stdio"},
			},
		},
		Runtimes: []model.RuntimePref{{Runtime: Name, Default: true}},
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
		"mcp":                  model.MappingNative,
		"runtimes":             model.MappingIgnored,
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("mapping[%q]=%q want %q", k, got[k], w)
		}
	}
	for _, w := range plan.Warnings {
		if w.Code == "agy.mcp-unsupported" {
			t.Errorf("unexpected deprecated warning agy.mcp-unsupported: %+v", w)
		}
	}

	pluginDir := filepath.Join(avmHome, "boundaries", "demo", Name, ".agents", "plugins", "demo")
	files := map[string]string{}
	for _, f := range plan.Files {
		files[f.Path] = string(f.Contents)
	}
	if !strings.Contains(files[filepath.Join(pluginDir, "plugin.json")], `"name": "demo"`) {
		t.Fatalf("missing plugin.json content: %+v", files)
	}
	if !strings.Contains(files[filepath.Join(pluginDir, "rules", "AGENTS.md")], "plan well") {
		t.Fatalf("missing rules/AGENTS.md content: %+v", files)
	}
	if files[filepath.Join(pluginDir, "skills", "planner", "SKILL.md")] != "# planner\n" {
		t.Fatalf("missing planner skill file: %+v", files)
	}
	var mcpDoc struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(files[filepath.Join(pluginDir, "mcp_config.json")]), &mcpDoc); err != nil {
		t.Fatalf("unmarshal mcp_config.json: %v", err)
	}
	if mcpDoc.MCPServers["cap-mcp"]["command"] != "cap-mcp-bin" || mcpDoc.MCPServers["gh"]["command"] != "npx" {
		t.Fatalf("unexpected mcp_config.json servers: %+v", mcpDoc.MCPServers)
	}
	if _, hasType := mcpDoc.MCPServers["gh"]["type"]; hasType {
		t.Errorf("expected native mcp_config.json to omit \"type\" field: %+v", mcpDoc.MCPServers["gh"])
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
	mcpConfigDir := filepath.Join(home, ".gemini", "config")
	if err := os.MkdirAll(mcpConfigDir, 0o755); err != nil {
		t.Fatalf("mkdir mcp config: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(mcpConfigDir, "mcp_config.json"),
		[]byte(`{"mcpServers":{"demo-mcp":{"command":"demo-bin","args":["--stdio"]}}}`),
		0o600,
	); err != nil {
		t.Fatalf("write mcp_config.json: %v", err)
	}

	d := New(nil)
	got, err := d.DiscoverGlobal(context.Background())
	if err != nil {
		t.Fatalf("DiscoverGlobal: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("unexpected DiscoverGlobal count: %+v", got)
	}

	exp, err := d.ExportGlobal(context.Background(), model.CapabilityKindSkill, "hello")
	if err != nil {
		t.Fatalf("ExportGlobal skill: %v", err)
	}
	raw, err := io.ReadAll(exp.Content)
	exp.Content.Close()
	if err != nil || string(raw) != body {
		t.Fatalf("exported content=%q err=%v", string(raw), err)
	}

	mcpExp, err := d.ExportGlobal(context.Background(), model.CapabilityKindMCP, "demo-mcp")
	if err != nil {
		t.Fatalf("ExportGlobal mcp: %v", err)
	}
	mcpRaw, err := io.ReadAll(mcpExp.Content)
	mcpExp.Content.Close()
	if err != nil || !strings.Contains(string(mcpRaw), `"demo-bin"`) {
		t.Fatalf("exported mcp=%q err=%v", string(mcpRaw), err)
	}

	_, err = d.ExportGlobal(context.Background(), model.CapabilityKindMCP, "missing-mcp")
	if !errors.Is(err, runtime.ErrGlobalCapabilityNotFound) {
		t.Fatalf("expected ErrGlobalCapabilityNotFound for missing MCP, got %v", err)
	}
}

func TestLaunchSpec(t *testing.T) {
	avmHome := t.TempDir()
	t.Setenv("AVM_HOME", avmHome)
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
	wantBoundary := filepath.Join(avmHome, "boundaries", "demo", Name)
	wantArgs := []string{"--add-dir", wantBoundary}
	if spec.Bin != bin || spec.Workdir != proj || len(spec.Env) != 0 || !spec.Stdin || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("unexpected LaunchSpec: %+v (wantArgs=%v)", spec, wantArgs)
	}
}
