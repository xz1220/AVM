package avm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

type fileFingerprint struct {
	Size int64
	Hash string
}

func snapshotDir(t *testing.T, root string) map[string]fileFingerprint {
	t.Helper()
	out := map[string]fileFingerprint{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256([]byte("symlink:" + target))
			out[rel] = fileFingerprint{Size: int64(len(target)), Hash: hex.EncodeToString(sum[:])}
			return nil
		}
		if d.IsDir() {
			out[rel+"/"] = fileFingerprint{}
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		out[rel] = fileFingerprint{Size: int64(len(data)), Hash: hex.EncodeToString(sum[:])}
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return out
}

func assertDirUnchanged(t *testing.T, root string, before map[string]fileFingerprint) {
	t.Helper()
	after := snapshotDir(t, root)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("user home %s was mutated!\nbefore=%+v\nafter=%+v", root, before, after)
	}
}

func mustWriteFile(t *testing.T, path string, data []byte, mode fs.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestAgentYAML_RoundTrip(t *testing.T) {
	want := AgentSpec{
		Identity: Identity{
			Name:        "research-bot",
			Description: "Deep technical research assistant",
			Role:        "principal-engineer",
		},
		Instructions: Instructions{
			System: "Always cite concrete file paths.",
			Files:  []string{"prompts/extra.md", "rules.md"},
			Inline: "Prefer minimal diffs.",
		},
		InheritGlobal: true,
		Skills: []CapabilityRef{
			{ID: "cap_123456", Kind: CapabilityKindSkill},
		},
		DisabledSkills: []string{"noisy-skill", "legacy-skill"},
		MCP: []CapabilityRef{
			{ID: "cap_abcdef", Kind: CapabilityKindMCP},
		},
		MCPServers: []MCPServerSpec{
			{
				Name:    "github",
				Command: "npx",
				Args:    []string{"-y", "@modelcontextprotocol/server-github"},
				Env:     map[string]string{"GITHUB_TOKEN": "token-placeholder"},
				Extra:   map[string]any{"startup_timeout_sec": 30},
			},
		},
		DisabledMCP: []string{"old-mcp"},
		Runtimes: []RuntimePref{
			{Runtime: "codex", Model: "gpt-5.4", Effort: "high", Default: true},
			{Runtime: "claude", Model: "claude-opus-4-1", Effort: "xhigh"},
			{Runtime: "agy"},
		},
	}

	raw, err := MarshalAgentYAML(want)
	if err != nil {
		t.Fatalf("MarshalAgentYAML: %v", err)
	}

	got, err := ParseAgentYAML(raw)
	if err != nil {
		t.Fatalf("ParseAgentYAML: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round-trip mismatch:\ngot:  %#v\nwant: %#v\nyaml:\n%s", got, want, string(raw))
	}

	agentFile := filepath.Join(t.TempDir(), "agent.yaml")
	mustWriteFile(t, agentFile, raw, 0o644)

	loaded, err := LoadAgentFile(agentFile)
	if err != nil {
		t.Fatalf("LoadAgentFile: %v", err)
	}
	if !reflect.DeepEqual(loaded, want) {
		t.Fatalf("LoadAgentFile mismatch:\ngot:  %#v\nwant: %#v", loaded, want)
	}

	if _, err := LoadAgentFile(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatalf("expected error for missing file")
	}
	if _, err := ParseAgentYAML([]byte("identity:\n\t[broken")); err == nil {
		t.Fatalf("expected error for invalid YAML")
	}
}

func TestNormalizeRuntime(t *testing.T) {
	cases := map[string]string{
		"codex":       RuntimeCodex,
		" CODEX ":     RuntimeCodex,
		"claude":      RuntimeClaudeCode,
		"claude-code": RuntimeClaudeCode,
		"claude_code": RuntimeClaudeCode,
		"opencode":    RuntimeOpenCode,
		"openclaw":    RuntimeOpenCode,
		"agy":         RuntimeAGY,
		"antigravity": RuntimeAGY,
	}
	for in, want := range cases {
		if got := NormalizeRuntime(in); got != want {
			t.Errorf("NormalizeRuntime(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMaterialize_InheritGlobal_CodexAndClaude_ReadOnlyUserHome(t *testing.T) {
	fakeHome := t.TempDir()

	// Seed Codex globals: ~/.codex/skills, ~/.agents/skills, ~/.codex/config.toml, ~/.codex/auth.json
	mustWriteFile(t, filepath.Join(fakeHome, ".codex", "skills", "codex-tool", "SKILL.md"), []byte("# codex-tool\n"), 0o644)
	mustWriteFile(t, filepath.Join(fakeHome, ".codex", "skills", "codex-tool", "scripts", "run.sh"), []byte("#!/bin/sh\necho hi\n"), 0o755)
	mustWriteFile(t, filepath.Join(fakeHome, ".agents", "skills", "agent-shared", "SKILL.md"), []byte("# agent-shared\n"), 0o644)
	codexTOML := `
[mcp_servers.github]
command = "npx"
args = ["-y", "@modelcontextprotocol/server-github"]
startup_timeout_sec = 45

[mcp_servers.github.env]
GITHUB_TOKEN = "gh-tok"

[mcp_servers.linear]
url = "https://mcp.linear.app/sse"
`
	mustWriteFile(t, filepath.Join(fakeHome, ".codex", "config.toml"), []byte(codexTOML), 0o600)
	codexAuth := `{"tokens":{"access_token":"codex-auth-token"}}`
	mustWriteFile(t, filepath.Join(fakeHome, ".codex", "auth.json"), []byte(codexAuth), 0o600)

	// Seed Claude Code globals: ~/.claude/skills (including symlink), ~/.claude/plugins/*/skills,
	// ~/.claude.json, ~/.claude/.credentials.json, ~/.claude/settings.json
	mustWriteFile(t, filepath.Join(fakeHome, ".claude", "skills", "claude-direct", "SKILL.md"), []byte("# claude-direct\n"), 0o644)
	if err := os.Symlink(
		filepath.Join(fakeHome, ".agents", "skills", "agent-shared"),
		filepath.Join(fakeHome, ".claude", "skills", "linked-shared"),
	); err != nil {
		t.Fatalf("symlink skill: %v", err)
	}
	mustWriteFile(t, filepath.Join(fakeHome, ".claude", "plugins", "feishu-pack", "skills", "lark-doc", "SKILL.md"), []byte("# lark-doc\n"), 0o644)
	claudeJSON := `{
  "oauthAccount": {"emailAddress": "dev@example.com"},
  "hasCompletedOnboarding": true,
  "projects": {"/Users/dev/secret-repo": {"trusted": true}},
  "skillUsage": {"lark-doc": 12},
  "mcpServers": {
    "feishu": {"command": "lark-mcp", "args": ["serve"], "env": {"LARK_ENV": "prod"}}
  }
}`
	mustWriteFile(t, filepath.Join(fakeHome, ".claude.json"), []byte(claudeJSON), 0o600)
	claudeCreds := `{"claudeAiOauth":{"accessToken":"claude-oauth-token"}}`
	mustWriteFile(t, filepath.Join(fakeHome, ".claude", ".credentials.json"), []byte(claudeCreds), 0o600)
	claudeSettings := `{"theme":"dark","model":"sonnet","permissions":{"defaultMode":"auto"}}`
	mustWriteFile(t, filepath.Join(fakeHome, ".claude", "settings.json"), []byte(claudeSettings), 0o600)

	homeBefore := snapshotDir(t, fakeHome)

	// 1) Codex materialization
	codexBoundary := filepath.Join(t.TempDir(), "bots", "bot-a", "boundaries", "codex")
	codexRes, err := Materialize(context.Background(), MaterializeOptions{
		Runtime:     "codex",
		BoundaryDir: codexBoundary,
		UserHomeDir: fakeHome,
		Agent: AgentSpec{
			Identity:      Identity{Name: "bot-a", Description: "Codex bot", Role: "reviewer"},
			Instructions:  Instructions{System: "Review carefully."},
			InheritGlobal: true,
			Runtimes:      []RuntimePref{{Runtime: "codex", Model: "gpt-5.4", Effort: "high", Default: true}},
		},
	})
	if err != nil {
		t.Fatalf("Materialize codex: %v", err)
	}

	if codexRes.Runtime != RuntimeCodex {
		t.Errorf("Runtime = %q, want %q", codexRes.Runtime, RuntimeCodex)
	}
	if codexRes.Env["CODEX_HOME"] != codexBoundary || len(codexRes.Env) != 1 {
		t.Errorf("Env = %#v, want {\"CODEX_HOME\": %q}", codexRes.Env, codexBoundary)
	}
	if codexRes.SessionsDir != filepath.Join(codexBoundary, "sessions") {
		t.Errorf("SessionsDir = %q, want %q", codexRes.SessionsDir, filepath.Join(codexBoundary, "sessions"))
	}
	if codexRes.InstructionsFile != filepath.Join(codexBoundary, "workspace", "AGENTS.md") {
		t.Errorf("InstructionsFile = %q", codexRes.InstructionsFile)
	}
	if !reflect.DeepEqual(codexRes.EffectiveSkills, []string{"agent-shared", "codex-tool"}) {
		t.Errorf("EffectiveSkills = %v", codexRes.EffectiveSkills)
	}
	if !reflect.DeepEqual(codexRes.EffectiveMCP, []string{"github", "linear"}) {
		t.Errorf("EffectiveMCP = %v", codexRes.EffectiveMCP)
	}

	// Verify auxiliary script inside skill was copied with executable bit.
	scriptInfo, err := os.Stat(filepath.Join(codexBoundary, "skills", "codex-tool", "scripts", "run.sh"))
	if err != nil {
		t.Fatalf("expected auxiliary skill file run.sh: %v", err)
	}
	if scriptInfo.Mode().Perm()&0o100 == 0 {
		t.Errorf("expected run.sh executable bit preserved, got mode %o", scriptInfo.Mode().Perm())
	}

	// Verify config.toml mode 0600 and valid TOML content.
	cfgPath := filepath.Join(codexBoundary, "config.toml")
	cfgInfo, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("stat config.toml: %v", err)
	}
	if cfgInfo.Mode().Perm() != 0o600 {
		t.Errorf("config.toml mode = %o, want 0600", cfgInfo.Mode().Perm())
	}
	var parsedTOML map[string]any
	if _, err := toml.DecodeFile(cfgPath, &parsedTOML); err != nil {
		t.Fatalf("decode config.toml: %v", err)
	}
	if parsedTOML["model"] != "gpt-5.4" || parsedTOML["model_reasoning_effort"] != "high" {
		t.Errorf("unexpected model/effort in config.toml: %+v", parsedTOML)
	}
	mcpTable, ok := parsedTOML["mcp_servers"].(map[string]any)
	if !ok {
		t.Fatalf("missing mcp_servers table in config.toml: %+v", parsedTOML)
	}
	ghTable, ok := mcpTable["github"].(map[string]any)
	if !ok || ghTable["command"] != "npx" || ghTable["startup_timeout_sec"] != int64(45) {
		t.Errorf("unexpected github mcp section: %+v", mcpTable["github"])
	}
	linearTable, ok := mcpTable["linear"].(map[string]any)
	if !ok || linearTable["url"] != "https://mcp.linear.app/sse" {
		t.Errorf("unexpected linear mcp section: %+v", mcpTable["linear"])
	}

	// Verify auth.json copied with mode 0600.
	authPath := filepath.Join(codexBoundary, "auth.json")
	authInfo, err := os.Stat(authPath)
	if err != nil {
		t.Fatalf("expected auth.json copied: %v", err)
	}
	if authInfo.Mode().Perm() != 0o600 {
		t.Errorf("auth.json mode = %o, want 0600", authInfo.Mode().Perm())
	}
	gotAuth, _ := os.ReadFile(authPath)
	if string(gotAuth) != codexAuth {
		t.Errorf("auth.json content mismatch: %q", string(gotAuth))
	}

	// 2) Claude Code materialization (with "claude" alias)
	claudeBoundary := filepath.Join(t.TempDir(), "bots", "bot-b", "boundaries", "claude-code")
	claudeRes, err := Materialize(context.Background(), MaterializeOptions{
		Runtime:     "claude",
		BoundaryDir: claudeBoundary,
		UserHomeDir: fakeHome,
		Agent: AgentSpec{
			Identity:      Identity{Name: "bot-b", Description: "Claude bot", Role: "architect"},
			Instructions:  Instructions{System: "Design cleanly."},
			InheritGlobal: true,
			Runtimes:      []RuntimePref{{Runtime: "claude", Model: "claude-opus-4-1", Effort: "xhigh"}},
		},
	})
	if err != nil {
		t.Fatalf("Materialize claude: %v", err)
	}

	if claudeRes.Runtime != RuntimeClaudeCode {
		t.Errorf("Runtime = %q, want %q", claudeRes.Runtime, RuntimeClaudeCode)
	}
	for _, envKey := range []string{
		"CLAUDE_CONFIG_DIR",
		"CLAUDE_CODE_PLUGIN_CACHE_DIR",
		"CLAUDE_CODE_TMPDIR",
		"CLAUDE_CODE_DEBUG_LOGS_DIR",
	} {
		if claudeRes.Env[envKey] == "" {
			t.Errorf("missing env key %q in %+v", envKey, claudeRes.Env)
		}
	}
	if claudeRes.Env["CLAUDE_CONFIG_DIR"] != claudeBoundary {
		t.Errorf("CLAUDE_CONFIG_DIR = %q, want %q", claudeRes.Env["CLAUDE_CONFIG_DIR"], claudeBoundary)
	}
	if claudeRes.SessionsDir != filepath.Join(claudeBoundary, "projects") {
		t.Errorf("SessionsDir = %q, want %q", claudeRes.SessionsDir, filepath.Join(claudeBoundary, "projects"))
	}
	if claudeRes.InstructionsFile != filepath.Join(claudeBoundary, "CLAUDE.md") {
		t.Errorf("InstructionsFile = %q", claudeRes.InstructionsFile)
	}
	if !reflect.DeepEqual(claudeRes.EffectiveSkills, []string{"claude-direct", "lark-doc", "linked-shared"}) {
		t.Errorf("EffectiveSkills = %v", claudeRes.EffectiveSkills)
	}
	if !reflect.DeepEqual(claudeRes.EffectiveMCP, []string{"feishu"}) {
		t.Errorf("EffectiveMCP = %v", claudeRes.EffectiveMCP)
	}

	// Verify settings.json inherits theme, overrides model/effort, and writes mcpServers.
	var gotSettings map[string]any
	rawSettings, err := os.ReadFile(filepath.Join(claudeBoundary, "settings.json"))
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	if err := json.Unmarshal(rawSettings, &gotSettings); err != nil {
		t.Fatalf("unmarshal settings.json: %v", err)
	}
	if gotSettings["theme"] != "dark" || gotSettings["model"] != "claude-opus-4-1" || gotSettings["effortLevel"] != "xhigh" {
		t.Errorf("unexpected settings.json: %+v", gotSettings)
	}
	if _, ok := gotSettings["mcpServers"].(map[string]any)["feishu"]; !ok {
		t.Errorf("expected feishu in settings.json mcpServers: %+v", gotSettings)
	}

	// Verify .claude.json copies whitelisted auth + mcpServers without leaking projects/skillUsage.
	var gotClaudeJSON map[string]any
	rawClaudeJSON, err := os.ReadFile(filepath.Join(claudeBoundary, ".claude.json"))
	if err != nil {
		t.Fatalf("read .claude.json: %v", err)
	}
	if err := json.Unmarshal(rawClaudeJSON, &gotClaudeJSON); err != nil {
		t.Fatalf("unmarshal .claude.json: %v", err)
	}
	if _, ok := gotClaudeJSON["oauthAccount"]; !ok {
		t.Errorf("missing oauthAccount in boundary .claude.json")
	}
	if _, leaked := gotClaudeJSON["projects"]; leaked {
		t.Errorf("global projects leaked into boundary .claude.json")
	}
	if _, leaked := gotClaudeJSON["skillUsage"]; leaked {
		t.Errorf("global skillUsage leaked into boundary .claude.json")
	}
	if _, ok := gotClaudeJSON["mcpServers"].(map[string]any)["feishu"]; !ok {
		t.Errorf("expected feishu in .claude.json mcpServers: %+v", gotClaudeJSON)
	}

	// Verify .credentials.json copied with mode 0600.
	credInfo, err := os.Stat(filepath.Join(claudeBoundary, ".credentials.json"))
	if err != nil {
		t.Fatalf("expected .credentials.json: %v", err)
	}
	if credInfo.Mode().Perm() != 0o600 {
		t.Errorf(".credentials.json mode = %o, want 0600", credInfo.Mode().Perm())
	}

	// Critically: fake user home must remain 100% untouched.
	assertDirUnchanged(t, fakeHome, homeBefore)
}

func TestMaterialize_IndependentEvolution_OverrideDisableAndReMaterialize(t *testing.T) {
	fakeHome := t.TempDir()
	mustWriteFile(t, filepath.Join(fakeHome, ".codex", "skills", "keep-global", "SKILL.md"), []byte("# keep global\n"), 0o644)
	mustWriteFile(t, filepath.Join(fakeHome, ".codex", "skills", "override-skill", "SKILL.md"), []byte("# global version\n"), 0o644)
	mustWriteFile(t, filepath.Join(fakeHome, ".codex", "skills", "override-skill", "global-only.txt"), []byte("stale"), 0o644)
	mustWriteFile(t, filepath.Join(fakeHome, ".codex", "skills", "blocked-skill", "SKILL.md"), []byte("# blocked\n"), 0o644)
	mustWriteFile(t, filepath.Join(fakeHome, ".codex", "config.toml"), []byte(`
[mcp_servers.keep-mcp]
command = "keep-bin"

[mcp_servers.override-mcp]
command = "global-mcp-bin"
args = ["--global"]

[mcp_servers.blocked-mcp]
command = "blocked-bin"
`), 0o600)

	agentDir := t.TempDir()
	mustWriteFile(t, filepath.Join(agentDir, "rules.md"), []byte("Follow repo rules from file."), 0o644)
	mustWriteFile(t, filepath.Join(agentDir, "skills", "override-skill", "SKILL.md"), []byte("# bot local override\n"), 0o644)
	mustWriteFile(t, filepath.Join(agentDir, "skills", "override-skill", "local-only.txt"), []byte("fresh"), 0o644)

	extraSkillDir := t.TempDir()
	mustWriteFile(t, filepath.Join(extraSkillDir, "bot-exclusive", "SKILL.md"), []byte("# exclusive skill\n"), 0o644)

	homeBefore := snapshotDir(t, fakeHome)
	boundaryDir := filepath.Join(t.TempDir(), "boundary-codex")

	spec := AgentSpec{
		Identity: Identity{
			Name:        "evolved-bot",
			Description: "Diverged from global defaults",
			Role:        "release-manager",
		},
		Instructions: Instructions{
			System: "System rule.",
			Files:  []string{"rules.md"},
			Inline: "Inline rule.",
		},
		InheritGlobal:  true,
		DisabledSkills: []string{"blocked-skill"},
		DisabledMCP:    []string{"blocked-mcp"},
		MCPServers: []MCPServerSpec{
			{
				Name:    "override-mcp",
				Command: "bot-mcp-bin",
				Args:    []string{"--local"},
				Env:     map[string]string{"MODE": "bot"},
			},
			{
				Name:    "bot-only-mcp",
				Command: "custom-bin",
			},
		},
	}

	res, err := Materialize(context.Background(), MaterializeOptions{
		Runtime:           "codex",
		BoundaryDir:       boundaryDir,
		Agent:             spec,
		AgentDir:          agentDir,
		SkillDirs:         []string{extraSkillDir},
		ExtraInstructions: "Runtime host overlay.",
		UserHomeDir:       fakeHome,
	})
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	// Missing auth.json must not fail; it should emit a warning.
	if len(res.Warnings) == 0 {
		t.Errorf("expected warning when auth.json is absent")
	}

	if !reflect.DeepEqual(res.EffectiveSkills, []string{"bot-exclusive", "keep-global", "override-skill"}) {
		t.Fatalf("EffectiveSkills = %v", res.EffectiveSkills)
	}
	if !reflect.DeepEqual(res.EffectiveMCP, []string{"bot-only-mcp", "keep-mcp", "override-mcp"}) {
		t.Fatalf("EffectiveMCP = %v", res.EffectiveMCP)
	}

	// Verify local override replaced global content and did not leave global-only.txt behind.
	gotOverride, err := os.ReadFile(filepath.Join(boundaryDir, "skills", "override-skill", "SKILL.md"))
	if err != nil {
		t.Fatalf("read override skill: %v", err)
	}
	if string(gotOverride) != "# bot local override\n" {
		t.Errorf("override skill body = %q", string(gotOverride))
	}
	if _, err := os.Stat(filepath.Join(boundaryDir, "skills", "override-skill", "local-only.txt")); err != nil {
		t.Errorf("expected local-only.txt in overridden skill: %v", err)
	}
	if _, err := os.Stat(filepath.Join(boundaryDir, "skills", "override-skill", "global-only.txt")); !os.IsNotExist(err) {
		t.Errorf("unexpected global-only.txt leaked into overridden skill")
	}
	if _, err := os.Stat(filepath.Join(boundaryDir, "skills", "blocked-skill")); !os.IsNotExist(err) {
		t.Errorf("blocked-skill must not exist in boundary")
	}

	// Verify config.toml MCP override & blocking.
	var parsedTOML map[string]any
	if _, err := toml.DecodeFile(filepath.Join(boundaryDir, "config.toml"), &parsedTOML); err != nil {
		t.Fatalf("decode config.toml: %v", err)
	}
	mcpTable := parsedTOML["mcp_servers"].(map[string]any)
	if _, exists := mcpTable["blocked-mcp"]; exists {
		t.Errorf("blocked-mcp should not exist in config.toml")
	}
	ov := mcpTable["override-mcp"].(map[string]any)
	if ov["command"] != "bot-mcp-bin" {
		t.Errorf("override-mcp command = %v, want bot-mcp-bin", ov["command"])
	}
	if _, exists := mcpTable["bot-only-mcp"]; !exists {
		t.Errorf("bot-only-mcp missing from config.toml")
	}

	// Verify merged instructions include files + extra instructions.
	for _, want := range []string{"# evolved-bot", "Role: release-manager", "System rule.", "Inline rule.", "Follow repo rules from file.", "Runtime host overlay."} {
		if !strings.Contains(res.InstructionsText, want) {
			t.Errorf("InstructionsText missing %q:\n%s", want, res.InstructionsText)
		}
	}

	// Re-materialize after adding keep-global to DisabledSkills: stale dir must be pruned.
	spec.DisabledSkills = append(spec.DisabledSkills, "keep-global")
	res2, err := Materialize(context.Background(), MaterializeOptions{
		Runtime:      "codex",
		BoundaryDir:  boundaryDir,
		Agent:        spec,
		AgentDir:     agentDir,
		SkillDirs:    []string{extraSkillDir},
		UserHomeDir:  fakeHome,
		SkipAuthCopy: true,
	})
	if err != nil {
		t.Fatalf("re-Materialize: %v", err)
	}
	if !reflect.DeepEqual(res2.EffectiveSkills, []string{"bot-exclusive", "override-skill"}) {
		t.Fatalf("re-Materialize EffectiveSkills = %v", res2.EffectiveSkills)
	}
	if _, err := os.Stat(filepath.Join(boundaryDir, "skills", "keep-global")); !os.IsNotExist(err) {
		t.Errorf("stale keep-global skill was not pruned on re-materialization")
	}

	assertDirUnchanged(t, fakeHome, homeBefore)
}

func TestMaterialize_BlankSlate_InheritGlobalFalse(t *testing.T) {
	fakeHome := t.TempDir()
	mustWriteFile(t, filepath.Join(fakeHome, ".codex", "skills", "global-codex", "SKILL.md"), []byte("# g\n"), 0o644)
	mustWriteFile(t, filepath.Join(fakeHome, ".agents", "skills", "global-agents", "SKILL.md"), []byte("# g\n"), 0o644)
	mustWriteFile(t, filepath.Join(fakeHome, ".codex", "config.toml"), []byte("[mcp_servers.global]\ncommand = \"true\"\n"), 0o600)
	mustWriteFile(t, filepath.Join(fakeHome, ".codex", "auth.json"), []byte(`{"token":"t"}`), 0o600)

	mustWriteFile(t, filepath.Join(fakeHome, ".claude", "skills", "global-claude", "SKILL.md"), []byte("# g\n"), 0o644)
	mustWriteFile(t, filepath.Join(fakeHome, ".claude.json"), []byte(`{"oauthAccount":{"email":"a@b.c"},"mcpServers":{"global":{"command":"true"}}}`), 0o600)
	mustWriteFile(t, filepath.Join(fakeHome, ".claude", "settings.json"), []byte(`{"theme":"dark","mcpServers":{"s":{"command":"true"}}}`), 0o600)

	homeBefore := snapshotDir(t, fakeHome)

	// Codex blank slate
	codexDir := filepath.Join(t.TempDir(), "codex-blank")
	codexRes, err := Materialize(context.Background(), MaterializeOptions{
		Runtime:      "codex",
		BoundaryDir:  codexDir,
		UserHomeDir:  fakeHome,
		SkipAuthCopy: true,
		Agent: AgentSpec{
			Identity:      Identity{Name: "blank-codex"},
			InheritGlobal: false,
		},
	})
	if err != nil {
		t.Fatalf("Materialize codex blank: %v", err)
	}
	if len(codexRes.EffectiveSkills) != 0 || len(codexRes.EffectiveMCP) != 0 {
		t.Fatalf("blank codex leaked globals: skills=%v mcp=%v", codexRes.EffectiveSkills, codexRes.EffectiveMCP)
	}
	if _, err := os.Stat(filepath.Join(codexDir, "auth.json")); !os.IsNotExist(err) {
		t.Errorf("SkipAuthCopy=true should not copy auth.json")
	}
	var codexTOML map[string]any
	if _, err := toml.DecodeFile(filepath.Join(codexDir, "config.toml"), &codexTOML); err != nil {
		t.Fatalf("decode blank config.toml: %v", err)
	}
	if _, leaked := codexTOML["mcp_servers"]; leaked {
		t.Errorf("blank codex config.toml leaked mcp_servers: %+v", codexTOML)
	}

	// Claude blank slate
	claudeDir := filepath.Join(t.TempDir(), "claude-blank")
	claudeRes, err := Materialize(context.Background(), MaterializeOptions{
		Runtime:      "claude-code",
		BoundaryDir:  claudeDir,
		UserHomeDir:  fakeHome,
		SkipAuthCopy: true,
		Agent: AgentSpec{
			Identity:      Identity{Name: "blank-claude"},
			InheritGlobal: false,
		},
	})
	if err != nil {
		t.Fatalf("Materialize claude blank: %v", err)
	}
	if len(claudeRes.EffectiveSkills) != 0 || len(claudeRes.EffectiveMCP) != 0 {
		t.Fatalf("blank claude leaked globals: skills=%v mcp=%v", claudeRes.EffectiveSkills, claudeRes.EffectiveMCP)
	}
	var gotSettings map[string]any
	rawSettings, _ := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
	_ = json.Unmarshal(rawSettings, &gotSettings)
	if _, leaked := gotSettings["theme"]; leaked {
		t.Errorf("blank claude should not inherit user settings theme: %+v", gotSettings)
	}
	if _, leaked := gotSettings["mcpServers"]; leaked {
		t.Errorf("blank claude leaked mcpServers in settings.json: %+v", gotSettings)
	}
	var gotClaudeJSON map[string]any
	rawCJ, _ := os.ReadFile(filepath.Join(claudeDir, ".claude.json"))
	_ = json.Unmarshal(rawCJ, &gotClaudeJSON)
	if _, leaked := gotClaudeJSON["mcpServers"]; leaked {
		t.Errorf("blank claude leaked mcpServers in .claude.json: %+v", gotClaudeJSON)
	}

	assertDirUnchanged(t, fakeHome, homeBefore)
}

func TestMaterialize_AGYAndOpenCode_MappingsAndLayout(t *testing.T) {
	fakeHome := t.TempDir()
	mustWriteFile(t, filepath.Join(fakeHome, ".agents", "skills", "shared-skill", "SKILL.md"), []byte("# shared\n"), 0o644)
	mustWriteFile(t, filepath.Join(fakeHome, ".gemini", "antigravity", "mcp_config.json"), []byte(`{"mcpServers":{"legacy-agy-mcp":{"command":"legacy-bin"},"override-agy-mcp":{"command":"old-bin"}}}`), 0o600)
	mustWriteFile(t, filepath.Join(fakeHome, ".gemini", "config", "mcp_config.json"), []byte(`{"mcpServers":{"global-agy-mcp":{"url":"http://127.0.0.1:9100/mcp"},"override-agy-mcp":{"command":"new-bin"}}}`), 0o600)
	mustWriteFile(t, filepath.Join(fakeHome, ".openclaw", "openclaw.json"), []byte(`{"mcp":{"servers":{"oc-mcp":{"command":"oc-bin"}}}}`), 0o600)

	agentDir := t.TempDir()
	mustWriteFile(t, filepath.Join(agentDir, "skills", "local-skill", "SKILL.md"), []byte("# local\n"), 0o644)

	spec := AgentSpec{
		Identity: Identity{
			Name:        "multi-rt-bot",
			Description: "Cross-runtime bot",
			Role:        "analyst",
		},
		Instructions:  Instructions{System: "Be concise."},
		InheritGlobal: true,
		DisabledMCP:   []string{"legacy-agy-mcp"},
		MCPServers: []MCPServerSpec{
			{Name: "custom-mcp", Command: "custom-mcp-bin", Extra: map[string]any{"type": "stdio"}},
		},
		Runtimes: []RuntimePref{
			{Runtime: "agy", Default: true},
			{Runtime: "opencode", Model: "gpt-5.4"},
		},
	}

	// 1) AGY
	agyDir := filepath.Join(t.TempDir(), "agy-boundary")
	// Pre-seed legacy layout to ensure Materialize cleans it up on upgrade.
	mustWriteFile(t, filepath.Join(agyDir, "AGENTS.md"), []byte("stale legacy"), 0o600)
	mustWriteFile(t, filepath.Join(agyDir, "skills", "stale-legacy", "SKILL.md"), []byte("stale"), 0o644)

	agyRes, err := Materialize(context.Background(), MaterializeOptions{
		Runtime:     "agy",
		BoundaryDir: agyDir,
		Agent:       spec,
		AgentDir:    agentDir,
		UserHomeDir: fakeHome,
	})
	if err != nil {
		t.Fatalf("Materialize agy: %v", err)
	}
	if agyRes.Runtime != RuntimeAGY {
		t.Errorf("agy Runtime = %q", agyRes.Runtime)
	}
	if len(agyRes.Env) != 0 {
		t.Errorf("agy should not fabricate env vars, got %+v", agyRes.Env)
	}
	if !reflect.DeepEqual(agyRes.LaunchArgs, []string{"--add-dir", agyDir}) {
		t.Errorf("agy LaunchArgs = %v, want [--add-dir %s]", agyRes.LaunchArgs, agyDir)
	}
	if agyRes.SessionsDir != "" {
		t.Errorf("agy SessionsDir = %q, want empty", agyRes.SessionsDir)
	}
	agyPluginDir := filepath.Join(agyDir, ".agents", "plugins", "multi-rt-bot")
	if agyRes.InstructionsFile != filepath.Join(agyPluginDir, "rules", "AGENTS.md") {
		t.Errorf("agy InstructionsFile = %q", agyRes.InstructionsFile)
	}
	if _, err := os.Stat(agyRes.InstructionsFile); err != nil {
		t.Fatalf("agy rules/AGENTS.md missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(agyDir, "AGENTS.md")); !os.IsNotExist(err) {
		t.Errorf("legacy root AGENTS.md should have been pruned")
	}
	if !reflect.DeepEqual(agyRes.EffectiveSkills, []string{"local-skill", "shared-skill"}) {
		t.Errorf("agy EffectiveSkills = %v", agyRes.EffectiveSkills)
	}
	for _, skillName := range agyRes.EffectiveSkills {
		if _, err := os.Stat(filepath.Join(agyPluginDir, "skills", skillName, "SKILL.md")); err != nil {
			t.Errorf("agy skill %q missing SKILL.md: %v", skillName, err)
		}
	}
	if !reflect.DeepEqual(agyRes.EffectiveMCP, []string{"custom-mcp", "global-agy-mcp", "override-agy-mcp"}) {
		t.Errorf("agy EffectiveMCP = %v", agyRes.EffectiveMCP)
	}

	// Verify plugin.json and mcp_config.json mode 0600 and schema compliance.
	for _, rel := range []string{"plugin.json", "mcp_config.json", filepath.Join("rules", "AGENTS.md")} {
		st, err := os.Stat(filepath.Join(agyPluginDir, rel))
		if err != nil {
			t.Fatalf("stat %s: %v", rel, err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Errorf("agy %s mode = %o, want 0600", rel, st.Mode().Perm())
		}
	}
	var agyMCPDoc struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	rawAGYMCP, err := os.ReadFile(filepath.Join(agyPluginDir, "mcp_config.json"))
	if err != nil {
		t.Fatalf("read mcp_config.json: %v", err)
	}
	if err := json.Unmarshal(rawAGYMCP, &agyMCPDoc); err != nil {
		t.Fatalf("unmarshal mcp_config.json: %v", err)
	}
	if _, leaked := agyMCPDoc.MCPServers["legacy-agy-mcp"]; leaked {
		t.Errorf("DisabledMCP legacy-agy-mcp leaked into mcp_config.json")
	}
	if agyMCPDoc.MCPServers["override-agy-mcp"]["command"] != "new-bin" {
		t.Errorf("expected ~/.gemini/config/mcp_config.json to override legacy path, got %+v", agyMCPDoc.MCPServers["override-agy-mcp"])
	}
	if _, hasType := agyMCPDoc.MCPServers["custom-mcp"]["type"]; hasType {
		t.Errorf("agy mcp_config.json must omit \"type\" field for native strict validation, got %+v", agyMCPDoc.MCPServers["custom-mcp"])
	}

	agyMappings := map[string]MappingStatus{}
	for _, m := range agyRes.Mappings {
		agyMappings[m.Field] = m.Status
	}
	wantAGYMappings := map[string]MappingStatus{
		"identity.name":        MappingNative,
		"identity.description": MappingNative,
		"identity.role":        MappingRenderedAsInstructions,
		"instructions":         MappingNative,
		"skills":               MappingNative,
		"mcp":                  MappingNative,
		"runtimes":             MappingIgnored,
	}
	for field, want := range wantAGYMappings {
		if agyMappings[field] != want {
			t.Errorf("agy mapping[%q] = %q, want %q", field, agyMappings[field], want)
		}
	}

	// 2) OpenCode
	ocDir := filepath.Join(t.TempDir(), "opencode-boundary")
	ocRes, err := Materialize(context.Background(), MaterializeOptions{
		Runtime:     "opencode",
		BoundaryDir: ocDir,
		Agent:       spec,
		AgentDir:    agentDir,
		UserHomeDir: fakeHome,
	})
	if err != nil {
		t.Fatalf("Materialize opencode: %v", err)
	}
	if ocRes.Runtime != RuntimeOpenCode {
		t.Errorf("opencode Runtime = %q", ocRes.Runtime)
	}
	if ocRes.Env["OPENCLAW_STATE_DIR"] != ocDir ||
		ocRes.Env["OPENCLAW_CONFIG_PATH"] != filepath.Join(ocDir, "openclaw.json") ||
		ocRes.Env["OPENCLAW_AGENT_DIR"] != filepath.Join(ocDir, "agent") {
		t.Errorf("opencode Env = %+v", ocRes.Env)
	}
	if ocRes.InstructionsFile != filepath.Join(ocDir, "agent", "AGENTS.md") {
		t.Errorf("opencode InstructionsFile = %q", ocRes.InstructionsFile)
	}
	if !reflect.DeepEqual(ocRes.EffectiveSkills, []string{"local-skill", "shared-skill"}) {
		t.Errorf("opencode EffectiveSkills = %v", ocRes.EffectiveSkills)
	}
	if !reflect.DeepEqual(ocRes.EffectiveMCP, []string{"custom-mcp", "oc-mcp"}) {
		t.Errorf("opencode EffectiveMCP = %v", ocRes.EffectiveMCP)
	}
	if _, err := os.Stat(filepath.Join(ocDir, "workspace", "skills", "local-skill", "SKILL.md")); err != nil {
		t.Errorf("opencode skill missing: %v", err)
	}
}

func TestMaterialize_ClaudeIndependentEvolutionAndEdgeCases(t *testing.T) {
	fakeHome := t.TempDir()
	mustWriteFile(t, filepath.Join(fakeHome, ".claude", "skills", "keep-skill", "SKILL.md"), []byte("# global keep\n"), 0o644)
	mustWriteFile(t, filepath.Join(fakeHome, ".claude", "skills", "override-skill", "SKILL.md"), []byte("# global override\n"), 0o644)
	mustWriteFile(t, filepath.Join(fakeHome, ".claude", "plugins", "pack", "skills", "blocked-plugin-skill", "SKILL.md"), []byte("# blocked plugin\n"), 0o644)
	mustWriteFile(t, filepath.Join(fakeHome, ".claude.json"), []byte(`{
  "oauthAccount": {"emailAddress": "dev@example.com"},
  "mcpServers": {
    "keep-mcp": {"command": "keep"},
    "override-mcp": {"command": "global-old"},
    "blocked-mcp": {"command": "blocked"}
  }
}`), 0o600)

	agentDir := t.TempDir()
	mustWriteFile(t, filepath.Join(agentDir, "skills", "override-skill", "SKILL.md"), []byte("# claude local override\n"), 0o644)

	homeBefore := snapshotDir(t, fakeHome)
	boundaryDir := filepath.Join(t.TempDir(), "claude-evolved")

	// Leave Runtime empty to verify fallback to Agent.DefaultRuntime() ("claude" -> "claude-code").
	res, err := Materialize(context.Background(), MaterializeOptions{
		BoundaryDir: boundaryDir,
		AgentDir:    agentDir,
		UserHomeDir: fakeHome,
		Agent: AgentSpec{
			Identity:       Identity{Name: "claude-evolved"},
			Instructions:   Instructions{Files: []string{"missing-optional.md"}},
			InheritGlobal:  true,
			DisabledSkills: []string{"blocked-plugin-skill"},
			DisabledMCP:    []string{"blocked-mcp"},
			MCPServers: []MCPServerSpec{
				{Name: "override-mcp", Command: "claude-local-mcp", Args: []string{"--v2"}},
				{Name: "added-mcp", Command: "added-bin"},
			},
			Runtimes: []RuntimePref{
				{Runtime: "codex"},
				{Runtime: "claude", Default: true},
			},
		},
	})
	if err != nil {
		t.Fatalf("Materialize claude evolved: %v", err)
	}
	if res.Runtime != RuntimeClaudeCode {
		t.Errorf("Runtime = %q, want %q", res.Runtime, RuntimeClaudeCode)
	}
	if !reflect.DeepEqual(res.EffectiveSkills, []string{"keep-skill", "override-skill"}) {
		t.Errorf("EffectiveSkills = %v", res.EffectiveSkills)
	}
	if !reflect.DeepEqual(res.EffectiveMCP, []string{"added-mcp", "keep-mcp", "override-mcp"}) {
		t.Errorf("EffectiveMCP = %v", res.EffectiveMCP)
	}
	gotSkill, _ := os.ReadFile(filepath.Join(boundaryDir, "skills", "override-skill", "SKILL.md"))
	if string(gotSkill) != "# claude local override\n" {
		t.Errorf("override-skill content = %q", string(gotSkill))
	}

	// Verify both settings.json and .claude.json have identical merged mcpServers without blocked-mcp.
	for _, filename := range []string{"settings.json", ".claude.json"} {
		var doc map[string]any
		raw, err := os.ReadFile(filepath.Join(boundaryDir, filename))
		if err != nil {
			t.Fatalf("read %s: %v", filename, err)
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal %s: %v", filename, err)
		}
		servers := doc["mcpServers"].(map[string]any)
		if _, leaked := servers["blocked-mcp"]; leaked {
			t.Errorf("%s leaked blocked-mcp: %+v", filename, servers)
		}
		ov := servers["override-mcp"].(map[string]any)
		if ov["command"] != "claude-local-mcp" {
			t.Errorf("%s override-mcp command = %v", filename, ov["command"])
		}
		if _, ok := servers["added-mcp"]; !ok {
			t.Errorf("%s missing added-mcp", filename)
		}
	}

	// Missing instructions file should surface as warning rather than hard failure.
	foundMissingWarn := false
	for _, w := range res.Warnings {
		if strings.Contains(w, "missing-optional.md") {
			foundMissingWarn = true
			break
		}
	}
	if !foundMissingWarn {
		t.Errorf("expected warning for missing instructions file, got %v", res.Warnings)
	}

	// Validation error cases.
	if _, err := Materialize(context.Background(), MaterializeOptions{Runtime: "codex"}); err == nil {
		t.Errorf("expected error for empty BoundaryDir")
	}
	if _, err := Materialize(context.Background(), MaterializeOptions{Runtime: "unknown-rt", BoundaryDir: t.TempDir()}); err == nil {
		t.Errorf("expected error for unsupported Runtime")
	}
	if _, err := Materialize(context.Background(), MaterializeOptions{
		Runtime:     "codex",
		BoundaryDir: t.TempDir(),
		Agent:       AgentSpec{MCPServers: []MCPServerSpec{{Command: "missing-name"}}},
	}); err == nil {
		t.Errorf("expected error for MCPServerSpec with empty Name")
	}

	assertDirUnchanged(t, fakeHome, homeBefore)
}

func TestMaterialize_SkipsHeavySkillDirsAndIncrementalSync(t *testing.T) {
	fakeHome := t.TempDir()
	skillRoot := filepath.Join(fakeHome, ".codex", "skills", "heavy-skill")

	// Valid skill files that MUST be projected.
	mustWriteFile(t, filepath.Join(skillRoot, "SKILL.md"), []byte("# v1\n"), 0o644)
	mustWriteFile(t, filepath.Join(skillRoot, "scripts", "run.sh"), []byte("#!/bin/sh\necho ok\n"), 0o755)
	// Large regular asset (> 64 KiB) to verify metadata-based incremental skip.
	largePayload := bytes.Repeat([]byte("A"), 96*1024)
	largeSrc := filepath.Join(skillRoot, "references", "large.bin")
	mustWriteFile(t, largeSrc, largePayload, 0o644)

	// Heavy virtualenv / dependency / cache / VCS subdirs that MUST be skipped.
	mustWriteFile(t, filepath.Join(skillRoot, ".venv312", "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644)
	mustWriteFile(t, filepath.Join(skillRoot, ".venv312", "lib", "pkg.py"), []byte("print(1)\n"), 0o644)
	mustWriteFile(t, filepath.Join(skillRoot, "custom-py-env", "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644)
	mustWriteFile(t, filepath.Join(skillRoot, "custom-py-env", "lib", "pkg.py"), []byte("print(2)\n"), 0o644)
	mustWriteFile(t, filepath.Join(skillRoot, "node_modules", "leftpad", "index.js"), []byte("module.exports={}\n"), 0o644)
	mustWriteFile(t, filepath.Join(skillRoot, "__pycache__", "mod.pyc"), []byte("pyc"), 0o644)
	mustWriteFile(t, filepath.Join(skillRoot, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)

	boundaryDir := filepath.Join(t.TempDir(), "bots", "bot-fast", "boundaries", "codex")
	// Pre-seed stale .venv312 inside boundary to confirm pruneStaleFiles cleans up legacy copies.
	mustWriteFile(t, filepath.Join(boundaryDir, "skills", "heavy-skill", ".venv312", "stale.py"), []byte("old"), 0o644)

	homeBefore := snapshotDir(t, fakeHome)
	opts := MaterializeOptions{
		Runtime:      "codex",
		BoundaryDir:  boundaryDir,
		UserHomeDir:  fakeHome,
		SkipAuthCopy: true,
		Agent: AgentSpec{
			Identity:      Identity{Name: "bot-fast"},
			InheritGlobal: true,
		},
	}

	res1, err := Materialize(context.Background(), opts)
	if err != nil {
		t.Fatalf("first Materialize: %v", err)
	}
	if !reflect.DeepEqual(res1.EffectiveSkills, []string{"heavy-skill"}) {
		t.Fatalf("EffectiveSkills = %v", res1.EffectiveSkills)
	}

	dstSkill := filepath.Join(boundaryDir, "skills", "heavy-skill")
	if got, err := os.ReadFile(filepath.Join(dstSkill, "SKILL.md")); err != nil || string(got) != "# v1\n" {
		t.Fatalf("SKILL.md = %q, err=%v", got, err)
	}
	if info, err := os.Stat(filepath.Join(dstSkill, "scripts", "run.sh")); err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("scripts/run.sh missing or non-executable: info=%v err=%v", info, err)
	}
	largeDst := filepath.Join(dstSkill, "references", "large.bin")
	largeStat1, err := os.Stat(largeDst)
	if err != nil || largeStat1.Size() != int64(len(largePayload)) {
		t.Fatalf("large.bin stat=%v err=%v", largeStat1, err)
	}

	for _, skipped := range []string{".venv312", "custom-py-env", "node_modules", "__pycache__", ".git"} {
		if _, err := os.Lstat(filepath.Join(dstSkill, skipped)); !os.IsNotExist(err) {
			t.Errorf("expected heavy subdir %q to be skipped/pruned, lstat err=%v", skipped, err)
		}
	}

	// Second Materialize with unchanged source must skip rewriting unchanged files.
	skillDstPath := filepath.Join(dstSkill, "SKILL.md")
	beforeSkillStat, err := os.Lstat(skillDstPath)
	if err != nil {
		t.Fatalf("lstat SKILL.md before second Materialize: %v", err)
	}
	if _, err := Materialize(context.Background(), opts); err != nil {
		t.Fatalf("second Materialize: %v", err)
	}
	afterSkillStat, err := os.Lstat(skillDstPath)
	if err != nil {
		t.Fatalf("lstat SKILL.md after second Materialize: %v", err)
	}
	if !os.SameFile(beforeSkillStat, afterSkillStat) {
		t.Errorf("expected unchanged SKILL.md to skip rewrite (same inode)")
	}
	largeStat2, err := os.Lstat(largeDst)
	if err != nil {
		t.Fatalf("lstat large.bin after second Materialize: %v", err)
	}
	if !os.SameFile(largeStat1, largeStat2) {
		t.Errorf("expected unchanged large.bin to skip rewrite (same inode)")
	}

	// Equal-length edit to SKILL.md must still propagate immediately.
	mustWriteFile(t, filepath.Join(skillRoot, "SKILL.md"), []byte("# v2\n"), 0o644)
	if _, err := Materialize(context.Background(), opts); err != nil {
		t.Fatalf("third Materialize after equal-length edit: %v", err)
	}
	if got, err := os.ReadFile(skillDstPath); err != nil || string(got) != "# v2\n" {
		t.Fatalf("updated SKILL.md = %q, want # v2\\n (err=%v)", got, err)
	}

	// Restore SKILL.md before verifying fakeHome was never mutated by Materialize itself.
	mustWriteFile(t, filepath.Join(skillRoot, "SKILL.md"), []byte("# v1\n"), 0o644)
	assertDirUnchanged(t, fakeHome, homeBefore)
}
