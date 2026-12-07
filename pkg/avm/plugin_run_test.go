package avm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestLoadPluginDir_AgentPlugins10AndClaudeThinShell(t *testing.T) {
	// 1) Canonical Agent Plugins 1.0 layout (plugin.json + mcp.json + skills/ + rules/ + .claude-plugin thin shell)
	pluginRoot := filepath.Join(t.TempDir(), "universal-kit")
	mustWriteFile(t, filepath.Join(pluginRoot, "plugin.json"), []byte(`{
  "$schema": "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json",
  "name": "universal-kit",
  "version": "1.0.0",
  "description": "Open standard plugin bundle"
}`), 0o644)
	// Also place .claude-plugin/plugin.json to verify root plugin.json takes precedence.
	mustWriteFile(t, filepath.Join(pluginRoot, ".claude-plugin", "plugin.json"), []byte(`{
  "name": "fallback-shell-name",
  "description": "Should not override root plugin.json"
}`), 0o644)
	mustWriteFile(t, filepath.Join(pluginRoot, "mcp.json"), []byte(`{
  "mcpServers": {
    "http-svc": {
      "type": "streamable-http",
      "url": "http://127.0.0.1:19800/mcp",
      "headers": {
        "Authorization": "Bearer tok-123"
      }
    },
    "stdio-svc": {
      "type": "stdio",
      "command": "kit-mcp",
      "args": ["serve", "--stdio"],
      "env": {
        "KIT_MODE": "local"
      }
    }
  }
}`), 0o600)
	mustWriteFile(t, filepath.Join(pluginRoot, "README.md"), []byte("# Human README\nMust not pollute agent instructions.\n"), 0o644)
	mustWriteFile(t, filepath.Join(pluginRoot, "skills", "kit-helper", "SKILL.md"), []byte("---\nname: kit-helper\ndescription: Helps run kit workflows.\n---\n# Kit Helper\n"), 0o644)
	mustWriteFile(t, filepath.Join(pluginRoot, "rules", "AGENTS.md"), []byte("Primary plugin rule."), 0o644)
	mustWriteFile(t, filepath.Join(pluginRoot, "rules", "02-extra.md"), []byte("Secondary plugin rule."), 0o644)

	got, err := LoadPluginDir(pluginRoot)
	if err != nil {
		t.Fatalf("LoadPluginDir: %v", err)
	}
	if got.Name != "universal-kit" {
		t.Errorf("Name = %q, want universal-kit", got.Name)
	}
	if got.Description != "Open standard plugin bundle" {
		t.Errorf("Description = %q", got.Description)
	}
	wantSkillDirs := []string{filepath.Join(pluginRoot, "skills")}
	if !reflect.DeepEqual(got.SkillDirs, wantSkillDirs) {
		t.Errorf("SkillDirs = %v, want %v", got.SkillDirs, wantSkillDirs)
	}
	if len(got.MCPServers) != 2 || got.MCPServers[0].Name != "http-svc" || got.MCPServers[1].Name != "stdio-svc" {
		t.Fatalf("MCPServers = %+v", got.MCPServers)
	}
	if got.MCPServers[0].Extra["url"] != "http://127.0.0.1:19800/mcp" {
		t.Errorf("http-svc url = %v", got.MCPServers[0].Extra["url"])
	}
	if got.MCPServers[1].Command != "kit-mcp" || !reflect.DeepEqual(got.MCPServers[1].Args, []string{"serve", "--stdio"}) {
		t.Errorf("stdio-svc = %+v", got.MCPServers[1])
	}
	if got.Instructions != "Primary plugin rule.\n\nSecondary plugin rule." {
		t.Errorf("Instructions = %q", got.Instructions)
	}
	if strings.Contains(got.Instructions, "Human README") {
		t.Errorf("README.md leaked into Instructions: %q", got.Instructions)
	}

	// 2) Pure .claude-plugin/plugin.json fallback + .mcp.json + defaulted directory name
	claudePluginDir := filepath.Join(t.TempDir(), "claude-compat-pack")
	mustWriteFile(t, filepath.Join(claudePluginDir, ".claude-plugin", "plugin.json"), []byte(`{"description":"Claude thin shell"}`), 0o644)
	mustWriteFile(t, filepath.Join(claudePluginDir, ".mcp.json"), []byte(`{"mcpServers":{"compat-mcp":{"command":"echo"}}}`), 0o600)

	compat, err := LoadPluginDir(claudePluginDir)
	if err != nil {
		t.Fatalf("LoadPluginDir claude thin shell: %v", err)
	}
	if compat.Name != "claude-compat-pack" || compat.Description != "Claude thin shell" {
		t.Errorf("compat = %+v", compat)
	}
	if len(compat.MCPServers) != 1 || compat.MCPServers[0].Name != "compat-mcp" {
		t.Errorf("compat MCPServers = %+v", compat.MCPServers)
	}

	// 3) Error & path-escape cases
	if _, err := LoadPluginDir(""); err == nil {
		t.Errorf("expected error for empty dir")
	}
	if _, err := LoadPluginDir(t.TempDir()); err == nil {
		t.Errorf("expected error for dir without plugin.json")
	}
	escapeDir := filepath.Join(t.TempDir(), "escape-plugin")
	mustWriteFile(t, filepath.Join(escapeDir, "plugin.json"), []byte(`{"name":"escape","skills":["../outside"]}`), 0o644)
	if _, err := LoadPluginDir(escapeDir); err == nil {
		t.Errorf("expected error for skill path escaping plugin dir")
	}
	badMCPDir := filepath.Join(t.TempDir(), "bad-mcp")
	mustWriteFile(t, filepath.Join(badMCPDir, "plugin.json"), []byte(`{"name":"bad-mcp"}`), 0o644)
	mustWriteFile(t, filepath.Join(badMCPDir, "mcp.json"), []byte(`{"mcpServers":{"broken":`), 0o600)
	if _, err := LoadPluginDir(badMCPDir); err == nil {
		t.Errorf("expected error for malformed mcp.json")
	}
}

func seedSamplePlugin(t *testing.T, name, token string) PluginSpec {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	mustWriteFile(t, filepath.Join(dir, "plugin.json"), []byte(fmt.Sprintf(`{
  "$schema": "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json",
  "name": %q,
  "version": "1.0.0",
  "description": "Sample dynamic plugin"
}`, name)), 0o644)
	mustWriteFile(t, filepath.Join(dir, "mcp.json"), []byte(fmt.Sprintf(`{
  "mcpServers": {
    "%s-http": {
      "type": "streamable-http",
      "url": "http://127.0.0.1:18999/mcp",
      "headers": {
        "Authorization": "Bearer %s"
      }
    },
    "%s-stdio": {
      "type": "stdio",
      "command": "sample-mcp-bin",
      "args": ["--flag", "val"],
      "env": {
        "TURN_TOKEN": %q
      }
    }
  }
}`, name, token, name, token)), 0o600)
	mustWriteFile(t, filepath.Join(dir, "skills", name+"-skill", "SKILL.md"), []byte(fmt.Sprintf(
		"---\nname: %s-skill\ndescription: Dynamic turn skill for %s.\n---\n# %s Skill\n",
		name, name, name,
	)), 0o644)
	mustWriteFile(t, filepath.Join(dir, "skills", name+"-skill", "scripts", "helper.sh"), []byte("#!/bin/sh\necho ok\n"), 0o755)
	mustWriteFile(t, filepath.Join(dir, "rules", "AGENTS.md"), []byte("Follow "+name+" turn guideline."), 0o644)

	spec, err := LoadPluginDir(dir)
	if err != nil {
		t.Fatalf("LoadPluginDir(%s): %v", name, err)
	}
	return spec
}

func TestPrepareRun_AllRuntimes_FormatsPermissionsAndCleanup(t *testing.T) {
	fakeHome := t.TempDir()
	mustWriteFile(t, filepath.Join(fakeHome, ".agents", "skills", "base-shared", "SKILL.md"), []byte("---\nname: base-shared\ndescription: Base shared skill.\n---\n# Base\n"), 0o644)

	baseAgent := AgentSpec{
		Identity:      Identity{Name: "host-agent", Description: "Host primary agent"},
		Instructions:  Instructions{System: "Base instructions."},
		InheritGlobal: true,
		MCPServers: []MCPServerSpec{
			{Name: "base-mcp", Command: "base-mcp-bin"},
		},
	}

	pluginSpec := seedSamplePlugin(t, "turn-kit", "secret-turn-token-42")
	tempParent := t.TempDir()

	// -----------------------------------------------------------------------
	// 1. Codex: `-c mcp_servers.*` + `-c developer_instructions=...` + overlaid CODEX_HOME skills
	// -----------------------------------------------------------------------
	codexBase, err := Materialize(context.Background(), MaterializeOptions{
		Runtime:      RuntimeCodex,
		BoundaryDir:  filepath.Join(t.TempDir(), "codex-base"),
		Agent:        baseAgent,
		UserHomeDir:  fakeHome,
		SkipAuthCopy: true,
	})
	if err != nil {
		t.Fatalf("Materialize codex: %v", err)
	}
	mustWriteFile(t, filepath.Join(codexBase.SessionsDir, "2026", "12", "07", "existing-rollout.jsonl"), []byte(`{"id":"s0"}`), 0o600)
	codexBaseSnap := snapshotDir(t, codexBase.StateDir)

	// Empty plugins fast path: zero temp allocations.
	noPluginRun, err := PrepareRun(context.Background(), PrepareRunOptions{
		Base:    codexBase,
		TempDir: tempParent,
	})
	if err != nil {
		t.Fatalf("PrepareRun empty plugins: %v", err)
	}
	if noPluginRun.Env["CODEX_HOME"] != codexBase.StateDir || len(noPluginRun.LaunchArgs) != 0 {
		t.Fatalf("unexpected empty-plugin codex run: %+v", noPluginRun)
	}
	if err := noPluginRun.Cleanup(); err != nil {
		t.Fatalf("empty-plugin Cleanup: %v", err)
	}

	codexRun, err := PrepareRun(context.Background(), PrepareRunOptions{
		Base:    codexBase,
		Plugins: []PluginSpec{pluginSpec},
		TempDir: tempParent,
	})
	if err != nil {
		t.Fatalf("PrepareRun codex: %v", err)
	}
	if !reflect.DeepEqual(codexRun.EffectiveSkills, []string{"base-shared", "turn-kit-skill"}) {
		t.Errorf("codex EffectiveSkills = %v", codexRun.EffectiveSkills)
	}
	if !reflect.DeepEqual(codexRun.EffectiveMCP, []string{"base-mcp", "turn-kit-http", "turn-kit-stdio"}) {
		t.Errorf("codex EffectiveMCP = %v", codexRun.EffectiveMCP)
	}
	if codexRun.Env["CODEX_HOME"] == codexBase.StateDir || codexRun.Env["CODEX_HOME"] == "" {
		t.Fatalf("expected overlaid CODEX_HOME for single-run skills, got %q", codexRun.Env["CODEX_HOME"])
	}
	// Both base skill and plugin skill must be readable under overlaid CODEX_HOME, while base StateDir stays untouched!
	for _, sk := range []string{"base-shared", "turn-kit-skill"} {
		if _, err := os.Stat(filepath.Join(codexRun.Env["CODEX_HOME"], "skills", sk, "SKILL.md")); err != nil {
			t.Errorf("codex overlaid skill %q missing: %v", sk, err)
		}
	}
	if _, err := os.Stat(filepath.Join(codexBase.StateDir, "skills", "turn-kit-skill")); !os.IsNotExist(err) {
		t.Errorf("plugin skill leaked into shared codexBase.StateDir!")
	}
	assertDirUnchanged(t, codexBase.StateDir, codexBaseSnap)

	// Verify `-c` TOML flags parse cleanly and map `headers` -> `http_headers` without quoting server name.
	var tomlLines []string
	for i := 0; i+1 < len(codexRun.LaunchArgs); i += 2 {
		if codexRun.LaunchArgs[i] != "-c" {
			t.Fatalf("unexpected codex arg %q at %d: %v", codexRun.LaunchArgs[i], i, codexRun.LaunchArgs)
		}
		tomlLines = append(tomlLines, codexRun.LaunchArgs[i+1])
	}
	var parsedCodexOverrides struct {
		DeveloperInstructions string                    `toml:"developer_instructions"`
		MCPServers            map[string]map[string]any `toml:"mcp_servers"`
	}
	if err := toml.Unmarshal([]byte(strings.Join(tomlLines, "\n")+"\n"), &parsedCodexOverrides); err != nil {
		t.Fatalf("parse codex -c overrides as TOML: %v\nlines:\n%s", err, strings.Join(tomlLines, "\n"))
	}
	if parsedCodexOverrides.DeveloperInstructions != "Follow turn-kit turn guideline." {
		t.Errorf("developer_instructions = %q", parsedCodexOverrides.DeveloperInstructions)
	}
	httpSrv := parsedCodexOverrides.MCPServers["turn-kit-http"]
	if httpSrv == nil || httpSrv["url"] != "http://127.0.0.1:18999/mcp" {
		t.Fatalf("turn-kit-http missing or wrong url: %+v", parsedCodexOverrides.MCPServers)
	}
	if _, hasType := httpSrv["type"]; hasType {
		t.Errorf("codex -c MCP should strip transport type, got %+v", httpSrv)
	}
	hdrs, ok := httpSrv["http_headers"].(map[string]any)
	if !ok || hdrs["Authorization"] != "Bearer secret-turn-token-42" {
		t.Errorf("expected headers mapped to http_headers, got %+v", httpSrv)
	}

	// Simulate Codex writing a new rollout session via overlaid CODEX_HOME/sessions, then Cleanup!
	newRolloutRel := filepath.Join("2026", "12", "07", "turn-created-rollout.jsonl")
	mustWriteFile(t, filepath.Join(codexRun.Env["CODEX_HOME"], "sessions", newRolloutRel), []byte(`{"id":"s1"}`), 0o600)
	codexOverlayRoot := filepath.Dir(codexRun.Env["CODEX_HOME"])
	if err := codexRun.Cleanup(); err != nil {
		t.Fatalf("codex Cleanup: %v", err)
	}
	if err := codexRun.Cleanup(); err != nil {
		t.Fatalf("codex idempotent second Cleanup: %v", err)
	}
	if _, err := os.Stat(codexOverlayRoot); !os.IsNotExist(err) {
		t.Errorf("codex per-run temp dir still exists after Cleanup: %v", err)
	}
	for _, rel := range []string{filepath.Join("2026", "12", "07", "existing-rollout.jsonl"), newRolloutRel} {
		if _, err := os.Stat(filepath.Join(codexBase.SessionsDir, rel)); err != nil {
			t.Errorf("codex session rollout %q was lost after Cleanup: %v", rel, err)
		}
	}

	// -----------------------------------------------------------------------
	// 2. Claude Code: 0600 temporary JSON + `--mcp-config` + `--plugin-dir` + `--add-dir`
	// -----------------------------------------------------------------------
	claudeBase, err := Materialize(context.Background(), MaterializeOptions{
		Runtime:      RuntimeClaudeCode,
		BoundaryDir:  filepath.Join(t.TempDir(), "claude-base"),
		Agent:        baseAgent,
		UserHomeDir:  fakeHome,
		SkipAuthCopy: true,
	})
	if err != nil {
		t.Fatalf("Materialize claude-code: %v", err)
	}
	mustWriteFile(t, filepath.Join(claudeBase.SessionsDir, "repo", "session-1.jsonl"), []byte(`{"uuid":"u1"}`), 0o600)
	claudeBaseSnap := snapshotDir(t, claudeBase.StateDir)

	claudeRun, err := PrepareRun(context.Background(), PrepareRunOptions{
		Base:    claudeBase,
		Plugins: []PluginSpec{pluginSpec},
		TempDir: tempParent,
	})
	if err != nil {
		t.Fatalf("PrepareRun claude-code: %v", err)
	}
	assertDirUnchanged(t, claudeBase.StateDir, claudeBaseSnap)

	var mcpCfgPath, pluginDirPath string
	for i := 0; i+1 < len(claudeRun.LaunchArgs); i++ {
		switch claudeRun.LaunchArgs[i] {
		case "--mcp-config":
			mcpCfgPath = claudeRun.LaunchArgs[i+1]
		case "--plugin-dir":
			pluginDirPath = claudeRun.LaunchArgs[i+1]
		}
	}
	if mcpCfgPath == "" || pluginDirPath == "" {
		t.Fatalf("expected --mcp-config and --plugin-dir in claude LaunchArgs: %v", claudeRun.LaunchArgs)
	}
	mcpInfo, err := os.Stat(mcpCfgPath)
	if err != nil {
		t.Fatalf("stat claude mcp-config.json: %v", err)
	}
	if mcpInfo.Mode().Perm() != 0o600 {
		t.Errorf("claude mcp-config.json mode = %o, want 0600", mcpInfo.Mode().Perm())
	}
	var claudeMCPDoc struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	rawClaudeMCP, err := os.ReadFile(mcpCfgPath)
	if err != nil {
		t.Fatalf("read claude mcp-config.json: %v", err)
	}
	if err := json.Unmarshal(rawClaudeMCP, &claudeMCPDoc); err != nil {
		t.Fatalf("unmarshal claude mcp-config.json: %v", err)
	}
	claudeHTTP := claudeMCPDoc.MCPServers["turn-kit-http"]
	if claudeHTTP["type"] != "http" || claudeHTTP["url"] != "http://127.0.0.1:18999/mcp" {
		t.Errorf("claude HTTP MCP should normalize streamable-http -> http: %+v", claudeHTTP)
	}
	if _, err := os.Stat(filepath.Join(pluginDirPath, ".claude-plugin", "plugin.json")); err != nil {
		t.Errorf("claude --plugin-dir missing .claude-plugin/plugin.json: %v", err)
	}
	if _, err := os.Stat(filepath.Join(pluginDirPath, "skills", "turn-kit-skill", "SKILL.md")); err != nil {
		t.Errorf("claude --plugin-dir missing skill: %v", err)
	}

	if err := claudeRun.Cleanup(); err != nil {
		t.Fatalf("claude Cleanup: %v", err)
	}
	if _, err := os.Stat(mcpCfgPath); !os.IsNotExist(err) {
		t.Errorf("claude mcp-config.json still exists after Cleanup")
	}
	assertDirUnchanged(t, claudeBase.StateDir, claudeBaseSnap)

	// -----------------------------------------------------------------------
	// 3. AGY: `.agents/plugins/<name>/` + `--add-dir <Base.StateDir> --add-dir <runDir>`
	// -----------------------------------------------------------------------
	agyBase, err := Materialize(context.Background(), MaterializeOptions{
		Runtime:      RuntimeAGY,
		BoundaryDir:  filepath.Join(t.TempDir(), "agy-base"),
		Agent:        baseAgent,
		UserHomeDir:  fakeHome,
		SkipAuthCopy: true,
	})
	if err != nil {
		t.Fatalf("Materialize agy: %v", err)
	}
	agyBaseSnap := snapshotDir(t, agyBase.StateDir)

	agyRun, err := PrepareRun(context.Background(), PrepareRunOptions{
		Base:    agyBase,
		Plugins: []PluginSpec{pluginSpec},
		TempDir: tempParent,
	})
	if err != nil {
		t.Fatalf("PrepareRun agy: %v", err)
	}
	if len(agyRun.LaunchArgs) != 4 ||
		agyRun.LaunchArgs[0] != "--add-dir" || agyRun.LaunchArgs[1] != agyBase.StateDir ||
		agyRun.LaunchArgs[2] != "--add-dir" {
		t.Fatalf("unexpected agy LaunchArgs: %v", agyRun.LaunchArgs)
	}
	agyRunDir := agyRun.LaunchArgs[3]
	agyOverlayPlugin := filepath.Join(agyRunDir, ".agents", "plugins", "turn-kit")
	for _, rel := range []string{
		"plugin.json",
		"mcp_config.json",
		filepath.Join("rules", "AGENTS.md"),
	} {
		st, err := os.Stat(filepath.Join(agyOverlayPlugin, rel))
		if err != nil {
			t.Fatalf("stat agy overlay %s: %v", rel, err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Errorf("agy overlay %s mode = %o, want 0600", rel, st.Mode().Perm())
		}
	}
	if _, err := os.Stat(filepath.Join(agyOverlayPlugin, "skills", "turn-kit-skill", "SKILL.md")); err != nil {
		t.Errorf("agy overlay skill missing: %v", err)
	}
	assertDirUnchanged(t, agyBase.StateDir, agyBaseSnap)

	if err := agyRun.Cleanup(); err != nil {
		t.Fatalf("agy Cleanup: %v", err)
	}
	if _, err := os.Stat(agyRunDir); !os.IsNotExist(err) {
		t.Errorf("agy runDir still exists after Cleanup")
	}
	assertDirUnchanged(t, agyBase.StateDir, agyBaseSnap)
}

func TestPrepareRun_ConcurrentIsolationAndSessionsSafety(t *testing.T) {
	fakeHome := t.TempDir()
	mustWriteFile(t, filepath.Join(fakeHome, ".agents", "skills", "shared-skill", "SKILL.md"), []byte("---\nname: shared-skill\ndescription: Shared skill.\n---\n# Shared\n"), 0o644)

	agent := AgentSpec{
		Identity:      Identity{Name: "concurrent-bot"},
		Instructions:  Instructions{System: "Stay isolated."},
		InheritGlobal: true,
	}

	runtimes := []string{RuntimeCodex, RuntimeClaudeCode, RuntimeAGY}
	bases := make(map[string]*PreparedBoundary, len(runtimes))
	for _, rt := range runtimes {
		bnd, err := Materialize(context.Background(), MaterializeOptions{
			Runtime:      rt,
			BoundaryDir:  filepath.Join(t.TempDir(), "base-"+rt),
			Agent:        agent,
			UserHomeDir:  fakeHome,
			SkipAuthCopy: true,
		})
		if err != nil {
			t.Fatalf("Materialize(%s): %v", rt, err)
		}
		if bnd.SessionsDir != "" {
			mustWriteFile(t, filepath.Join(bnd.SessionsDir, "seed-session.jsonl"), []byte(`{"seed":true}`), 0o600)
		}
		bases[rt] = bnd
	}

	sharedTempDir := t.TempDir()
	const workersPerRuntime = 10

	var wg sync.WaitGroup
	errCh := make(chan error, len(runtimes)*workersPerRuntime)

	for _, rt := range runtimes {
		rt := rt
		base := bases[rt]
		for w := 0; w < workersPerRuntime; w++ {
			w := w
			token := fmt.Sprintf("tok-%s-%02d", rt, w)
			plugin := seedSamplePlugin(t, fmt.Sprintf("p-%s-%02d", rt, w), token)
			wg.Add(1)
			go func() {
				defer wg.Done()
				run, err := PrepareRun(context.Background(), PrepareRunOptions{
					Base:    base,
					Plugins: []PluginSpec{plugin},
					TempDir: sharedTempDir,
				})
				if err != nil {
					errCh <- fmt.Errorf("%s worker %d PrepareRun: %w", rt, w, err)
					return
				}

				switch rt {
				case RuntimeCodex:
					joined := strings.Join(run.LaunchArgs, "\n")
					if !strings.Contains(joined, token) {
						errCh <- fmt.Errorf("codex worker %d missing own token in args: %v", w, run.LaunchArgs)
						_ = run.Cleanup()
						return
					}
					sessionFile := filepath.Join(run.Env["CODEX_HOME"], "sessions", fmt.Sprintf("worker-%02d.jsonl", w))
					if err := os.WriteFile(sessionFile, []byte(token), 0o600); err != nil {
						errCh <- fmt.Errorf("codex worker %d write session: %w", w, err)
						_ = run.Cleanup()
						return
					}
				case RuntimeClaudeCode:
					var cfgPath string
					for i := 0; i+1 < len(run.LaunchArgs); i++ {
						if run.LaunchArgs[i] == "--mcp-config" {
							cfgPath = run.LaunchArgs[i+1]
						}
					}
					raw, err := os.ReadFile(cfgPath)
					if err != nil || !strings.Contains(string(raw), token) {
						errCh <- fmt.Errorf("claude worker %d token check failed: err=%v raw=%s", w, err, string(raw))
						_ = run.Cleanup()
						return
					}
					sessionFile := filepath.Join(base.SessionsDir, fmt.Sprintf("worker-%02d.jsonl", w))
					if err := os.WriteFile(sessionFile, []byte(token), 0o600); err != nil {
						errCh <- fmt.Errorf("claude worker %d write session: %w", w, err)
						_ = run.Cleanup()
						return
					}
				case RuntimeAGY:
					runDir := run.LaunchArgs[len(run.LaunchArgs)-1]
					mcpFile := filepath.Join(runDir, ".agents", "plugins", fmt.Sprintf("p-%s-%02d", rt, w), "mcp_config.json")
					raw, err := os.ReadFile(mcpFile)
					if err != nil || !strings.Contains(string(raw), token) {
						errCh <- fmt.Errorf("agy worker %d token check failed: err=%v raw=%s", w, err, string(raw))
						_ = run.Cleanup()
						return
					}
				}

				if err := run.Cleanup(); err != nil {
					errCh <- fmt.Errorf("%s worker %d Cleanup: %w", rt, w, err)
				}
			}()
		}
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}

	// Verify sharedTempDir has zero leftover avm-run-* directories.
	leftovers, err := os.ReadDir(sharedTempDir)
	if err != nil {
		t.Fatalf("ReadDir sharedTempDir: %v", err)
	}
	if len(leftovers) != 0 {
		t.Errorf("expected 0 leftover temp dirs after concurrent Cleanup, found %d", len(leftovers))
	}

	// Verify every seed session and worker-written session in Base.SessionsDir survived Cleanup.
	for _, rt := range []string{RuntimeCodex, RuntimeClaudeCode} {
		sessionsDir := bases[rt].SessionsDir
		if _, err := os.Stat(filepath.Join(sessionsDir, "seed-session.jsonl")); err != nil {
			t.Errorf("%s seed-session.jsonl missing: %v", rt, err)
		}
		for w := 0; w < workersPerRuntime; w++ {
			p := filepath.Join(sessionsDir, fmt.Sprintf("worker-%02d.jsonl", w))
			if _, err := os.Stat(p); err != nil {
				t.Errorf("%s worker session %q missing after Cleanup: %v", rt, p, err)
			}
		}
	}
}
