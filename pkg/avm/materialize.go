package avm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/xz1220/agent-vm/internal/infra/fsutil"
)

// MaterializeOptions configures a single isolated boundary projection via
// [Materialize].
type MaterializeOptions struct {
	// Runtime is the target runtime name or alias ("codex", "claude-code",
	// "claude", "opencode", "agy"). If empty, Materialize falls back to
	// Agent.DefaultRuntime().
	Runtime string
	// BoundaryDir is the host-owned isolated state directory for this Agent and
	// runtime (for example <host-data>/bots/<bot-id>/boundaries/<runtime>). All
	// files written by Materialize stay strictly inside BoundaryDir.
	BoundaryDir string
	// Agent is the declarative Agent specification to project.
	Agent AgentSpec
	// AgentDir is the optional directory containing the Agent's local assets.
	// Relative paths in Agent.Instructions.Files and local skills under
	// <AgentDir>/skills/ are resolved against AgentDir.
	AgentDir string
	// SkillDirs lists optional additional local skill roots (for example a
	// per-Bot skills directory). Later roots override earlier ones and override
	// inherited global skills of the same name.
	SkillDirs []string
	// ExtraInstructions holds optional runtime instructions appended by the
	// host (for example a per-Bot instructions.md) after Agent.Instructions.
	ExtraInstructions string
	// UserHomeDir optionally overrides os.UserHomeDir() for read-only global
	// discovery and auth copying. When explicitly set, Materialize reads only
	// from UserHomeDir and ignores ambient runtime env vars and OS keychains,
	// enabling hermetically isolated unit tests.
	UserHomeDir string
	// SkipAuthCopy disables best-effort copying of user auth credentials into
	// BoundaryDir when true.
	SkipAuthCopy bool
}

// PreparedBoundary is the result of [Materialize], describing the materialized
// boundary directory, environment overrides, instructions, effective
// capabilities, per-field mappings, and non-fatal warnings.
type PreparedBoundary struct {
	// Runtime is the canonical normalized runtime name ("codex", "claude-code",
	// "opencode", or "agy").
	Runtime string
	// StateDir is the cleaned absolute BoundaryDir path.
	StateDir string
	// Env holds the child process environment overrides required to point the
	// runtime at this isolated boundary.
	Env map[string]string
	// LaunchArgs holds runtime CLI arguments required to activate this
	// isolated boundary (for example ["--add-dir", StateDir] for agy).
	LaunchArgs []string
	// InstructionsFile is the absolute path of the materialized instructions
	// file inside StateDir (for example workspace/AGENTS.md or CLAUDE.md).
	InstructionsFile string
	// InstructionsText is the exact rendered instructions content written to
	// InstructionsFile.
	InstructionsText string
	// SessionsDir is the isolated session storage directory for runtimes that
	// relocate session state inside StateDir (empty for runtimes such as agy
	// without a boundary session env var).
	SessionsDir string
	// EffectiveSkills is the sorted list of final active skill names projected
	// into the boundary.
	EffectiveSkills []string
	// EffectiveMCP is the sorted list of final active MCP server names written
	// into the boundary configuration.
	EffectiveMCP []string
	// Mappings records how each AgentSpec field mapped onto this runtime.
	Mappings []FieldMapping
	// Warnings contains non-fatal diagnostics encountered during projection
	// (such as missing auth files, unreadable optional includes, or unsupported
	// runtime features).
	Warnings []string
}

// Materialize projects opts.Agent into an isolated runtime boundary under
// opts.BoundaryDir.
//
// It never writes to or modifies files in the user's home directory. All writes
// are performed atomically inside opts.BoundaryDir, with 0600 permissions for
// generated config and credential files.
func Materialize(ctx context.Context, opts MaterializeOptions) (*PreparedBoundary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	rtRaw := strings.TrimSpace(opts.Runtime)
	if rtRaw == "" {
		rtRaw = opts.Agent.DefaultRuntime()
	}
	rt := NormalizeRuntime(rtRaw)
	switch rt {
	case RuntimeCodex, RuntimeClaudeCode, RuntimeOpenCode, RuntimeAGY:
	case "":
		return nil, errors.New("avm: runtime is required")
	default:
		return nil, fmt.Errorf("avm: unsupported runtime %q", opts.Runtime)
	}

	if strings.TrimSpace(opts.BoundaryDir) == "" {
		return nil, errors.New("avm: boundary dir is required")
	}
	boundaryDir, err := filepath.Abs(strings.TrimSpace(opts.BoundaryDir))
	if err != nil {
		return nil, fmt.Errorf("avm: resolve boundary dir: %w", err)
	}

	for i, srv := range opts.Agent.MCPServers {
		if strings.TrimSpace(srv.Name) == "" {
			return nil, fmt.Errorf("avm: mcp_servers[%d] has empty name", i)
		}
	}

	userHome := strings.TrimSpace(opts.UserHomeDir)
	allowAmbientEnv := userHome == ""
	if userHome != "" {
		userHome = filepath.Clean(userHome)
	} else if hd, herr := os.UserHomeDir(); herr == nil {
		userHome = filepath.Clean(hd)
	}

	if err := os.MkdirAll(boundaryDir, 0o755); err != nil {
		return nil, fmt.Errorf("avm: create boundary dir: %w", err)
	}

	var warnings []string

	// Render merged instructions (identity + instructions + files + extra).
	instructionsText, instrWarnings := renderAgentInstructions(opts.Agent, opts.AgentDir, opts.ExtraInstructions)
	warnings = append(warnings, instrWarnings...)

	// Resolve effective skills:
	//   1. Global skills (when InheritGlobal == true), excluding DisabledSkills.
	//   2. Explicit AgentSpec.Skills refs from capstore (best-effort read-only).
	//   3. Local <AgentDir>/skills/ and opts.SkillDirs (override global on same name).
	disabledSkills := toNameSet(opts.Agent.DisabledSkills)
	skillsByName := map[string]skillSource{}
	if opts.Agent.InheritGlobal && userHome != "" {
		for _, sk := range discoverGlobalSkills(rt, userHome, allowAmbientEnv, boundaryDir) {
			if _, blocked := disabledSkills[sk.Name]; blocked {
				continue
			}
			skillsByName[sk.Name] = sk
		}
	}
	if len(opts.Agent.Skills) > 0 {
		capSkills, capWarns := resolveCapstoreSkills(opts.Agent.Skills, userHome, allowAmbientEnv)
		warnings = append(warnings, capWarns...)
		for _, sk := range capSkills {
			skillsByName[sk.Name] = sk
		}
	}
	var localSkillRoots []string
	if strings.TrimSpace(opts.AgentDir) != "" {
		localSkillRoots = append(localSkillRoots, filepath.Join(strings.TrimSpace(opts.AgentDir), "skills"))
	}
	for _, dir := range opts.SkillDirs {
		if trimmed := strings.TrimSpace(dir); trimmed != "" {
			localSkillRoots = append(localSkillRoots, trimmed)
		}
	}
	for _, root := range localSkillRoots {
		if pathIsInside(root, boundaryDir) {
			continue
		}
		for _, sk := range scanSkillRoot(root, "local") {
			skillsByName[sk.Name] = sk
		}
	}
	effectiveSkills := sortedMapKeys(skillsByName)

	// Resolve effective MCP servers:
	//   1. Global MCP servers (when InheritGlobal == true), excluding DisabledMCP.
	//   2. Explicit AgentSpec.MCP refs from capstore (best-effort read-only).
	//   3. Inline AgentSpec.MCPServers (override global on same name).
	disabledMCP := toNameSet(opts.Agent.DisabledMCP)
	mcpByName := map[string]MCPServerSpec{}
	if opts.Agent.InheritGlobal && userHome != "" {
		globalMCP, mcpWarns := discoverGlobalMCP(rt, userHome, allowAmbientEnv, boundaryDir)
		warnings = append(warnings, mcpWarns...)
		for name, srv := range globalMCP {
			if _, blocked := disabledMCP[name]; blocked {
				continue
			}
			mcpByName[name] = cloneMCPServerSpec(srv)
		}
	}
	if len(opts.Agent.MCP) > 0 {
		capMCP, capWarns := resolveCapstoreMCP(opts.Agent.MCP, userHome, allowAmbientEnv)
		warnings = append(warnings, capWarns...)
		for _, srv := range capMCP {
			mcpByName[srv.Name] = cloneMCPServerSpec(srv)
		}
	}
	for _, srv := range opts.Agent.MCPServers {
		cloned := cloneMCPServerSpec(srv)
		mcpByName[cloned.Name] = cloned
	}
	effectiveMCPNames := sortedMapKeys(mcpByName)
	effectiveMCPs := make([]MCPServerSpec, 0, len(effectiveMCPNames))
	for _, name := range effectiveMCPNames {
		effectiveMCPs = append(effectiveMCPs, mcpByName[name])
	}

	mctx := materializeContext{
		ctx:               ctx,
		opts:              opts,
		runtime:           rt,
		boundaryDir:       boundaryDir,
		userHome:          userHome,
		allowAmbientEnv:   allowAmbientEnv,
		instructionsText:  instructionsText,
		skillsByName:      skillsByName,
		effectiveSkills:   effectiveSkills,
		effectiveMCPs:     effectiveMCPs,
		effectiveMCPNames: effectiveMCPNames,
		warnings:          warnings,
	}

	switch rt {
	case RuntimeCodex:
		return materializeCodex(mctx)
	case RuntimeClaudeCode:
		return materializeClaudeCode(mctx)
	case RuntimeOpenCode:
		return materializeOpenCode(mctx)
	case RuntimeAGY:
		return materializeAGY(mctx)
	default:
		return nil, fmt.Errorf("avm: unsupported runtime %q", opts.Runtime)
	}
}

type materializeContext struct {
	ctx               context.Context
	opts              MaterializeOptions
	runtime           string
	boundaryDir       string
	userHome          string
	allowAmbientEnv   bool
	instructionsText  string
	skillsByName      map[string]skillSource
	effectiveSkills   []string
	effectiveMCPs     []MCPServerSpec
	effectiveMCPNames []string
	warnings          []string
}

func materializeCodex(m materializeContext) (*PreparedBoundary, error) {
	if err := m.ctx.Err(); err != nil {
		return nil, err
	}

	// 1. workspace/AGENTS.md
	instrPath := filepath.Join(m.boundaryDir, "workspace", "AGENTS.md")
	if err := writeBoundaryFile(m.boundaryDir, instrPath, []byte(m.instructionsText), 0o600); err != nil {
		return nil, fmt.Errorf("avm: codex write AGENTS.md: %w", err)
	}

	// 2. config.toml
	pref, _ := m.opts.Agent.PreferenceFor(RuntimeCodex)
	cfgBytes, err := renderCodexConfigTOML(m.effectiveMCPs, pref)
	if err != nil {
		return nil, fmt.Errorf("avm: codex render config.toml: %w", err)
	}
	if err := writeBoundaryFile(m.boundaryDir, filepath.Join(m.boundaryDir, "config.toml"), cfgBytes, 0o600); err != nil {
		return nil, fmt.Errorf("avm: codex write config.toml: %w", err)
	}

	// 3. skills/<name>/...
	if err := syncSkillsDir(m.ctx, m.boundaryDir, filepath.Join(m.boundaryDir, "skills"), m.skillsByName, m.effectiveSkills); err != nil {
		return nil, fmt.Errorf("avm: codex sync skills: %w", err)
	}

	// 4. auth.json (best-effort copy)
	warnings := append([]string(nil), m.warnings...)
	if !m.opts.SkipAuthCopy {
		if w := copyCodexAuth(m.boundaryDir, m.userHome, m.allowAmbientEnv); w != "" {
			warnings = append(warnings, w)
		}
	}

	// 5. Ensure sessions dir exists.
	sessionsDir := filepath.Join(m.boundaryDir, "sessions")
	if err := os.MkdirAll(sessionsDir, 0o755); err != nil {
		return nil, fmt.Errorf("avm: codex create sessions dir: %w", err)
	}

	mappings := []FieldMapping{
		{Field: "identity.name", Status: MappingNative, Note: "rendered into AGENTS.md heading and CODEX_HOME boundary"},
		{Field: "identity.description", Status: MappingNative, Note: "rendered into AGENTS.md preface"},
	}
	if m.opts.Agent.Identity.Role != "" {
		mappings = append(mappings, FieldMapping{
			Field:  "identity.role",
			Status: MappingRenderedAsInstructions,
			Note:   "Codex has no native role slot; role text concatenated into workspace/AGENTS.md.",
		})
	}
	mappings = append(mappings, FieldMapping{
		Field:  "instructions",
		Status: MappingNative,
		Note:   "written to <CODEX_HOME>/workspace/AGENTS.md",
	})
	if m.opts.Agent.InheritGlobal {
		mappings = append(mappings, FieldMapping{
			Field:  "inherit_global",
			Status: MappingNative,
			Note:   "read-only global Codex/agents skills and MCP servers merged into boundary.",
		})
	}
	if len(m.effectiveSkills) > 0 || len(m.opts.Agent.Skills) > 0 || len(m.opts.Agent.DisabledSkills) > 0 {
		mappings = append(mappings, FieldMapping{
			Field:  "skills",
			Status: MappingNative,
			Note:   "materialized under <CODEX_HOME>/skills/<name>/ with full directory contents.",
		})
	}
	if len(m.effectiveMCPNames) > 0 || len(m.opts.Agent.MCP) > 0 || len(m.opts.Agent.MCPServers) > 0 || len(m.opts.Agent.DisabledMCP) > 0 {
		mappings = append(mappings, FieldMapping{
			Field:  "mcp",
			Status: MappingNative,
			Note:   "rendered into <CODEX_HOME>/config.toml [mcp_servers.<name>] sections.",
		})
	}
	if len(m.opts.Agent.Runtimes) > 0 {
		if pref.Model != "" || pref.Effort != "" {
			mappings = append(mappings, FieldMapping{
				Field:  "runtimes",
				Status: MappingNative,
				Note:   "model/effort preferences rendered into <CODEX_HOME>/config.toml.",
			})
		} else {
			mappings = append(mappings, FieldMapping{
				Field:  "runtimes",
				Status: MappingIgnored,
				Note:   "AVM-side preference; never written into Codex config.",
			})
		}
	}

	return &PreparedBoundary{
		Runtime:          RuntimeCodex,
		StateDir:         m.boundaryDir,
		Env:              map[string]string{"CODEX_HOME": m.boundaryDir},
		InstructionsFile: instrPath,
		InstructionsText: m.instructionsText,
		SessionsDir:      sessionsDir,
		EffectiveSkills:  m.effectiveSkills,
		EffectiveMCP:     m.effectiveMCPNames,
		Mappings:         mappings,
		Warnings:         warnings,
	}, nil
}

func materializeClaudeCode(m materializeContext) (*PreparedBoundary, error) {
	if err := m.ctx.Err(); err != nil {
		return nil, err
	}

	warnings := append([]string(nil), m.warnings...)

	// 1. CLAUDE.md
	instrPath := filepath.Join(m.boundaryDir, "CLAUDE.md")
	if err := writeBoundaryFile(m.boundaryDir, instrPath, []byte(m.instructionsText), 0o600); err != nil {
		return nil, fmt.Errorf("avm: claude-code write CLAUDE.md: %w", err)
	}

	// 2. settings.json (optionally inherit non-MCP user keys when InheritGlobal == true)
	pref, _ := m.opts.Agent.PreferenceFor(RuntimeClaudeCode)
	settingsBytes, settingsWarn, err := renderClaudeSettings(m.opts.Agent.InheritGlobal, m.userHome, m.allowAmbientEnv, m.boundaryDir, m.effectiveMCPs, pref)
	if err != nil {
		return nil, fmt.Errorf("avm: claude-code render settings.json: %w", err)
	}
	if settingsWarn != "" {
		warnings = append(warnings, settingsWarn)
	}
	if err := writeBoundaryFile(m.boundaryDir, filepath.Join(m.boundaryDir, "settings.json"), settingsBytes, 0o600); err != nil {
		return nil, fmt.Errorf("avm: claude-code write settings.json: %w", err)
	}

	// 3. settings.local.json (best-effort copy when InheritGlobal == true)
	if m.opts.Agent.InheritGlobal && m.userHome != "" {
		if w := copyOptionalFile(m.boundaryDir, filepath.Join(m.userHome, ".claude", "settings.local.json"), filepath.Join(m.boundaryDir, "settings.local.json"), 0o600); w != "" {
			warnings = append(warnings, w)
		}
	}

	// 4. .claude.json (preserve boundary-local state, overlay whitelisted user auth keys,
	// and write merged mcpServers) + .credentials.json + config.json
	claudeJSONBytes, authCopied, authWarns, err := renderClaudeJSONAndAuth(m.boundaryDir, m.userHome, m.allowAmbientEnv, m.opts.SkipAuthCopy, m.effectiveMCPs)
	if err != nil {
		return nil, fmt.Errorf("avm: claude-code render .claude.json: %w", err)
	}
	warnings = append(warnings, authWarns...)
	if err := writeBoundaryFile(m.boundaryDir, filepath.Join(m.boundaryDir, ".claude.json"), claudeJSONBytes, 0o600); err != nil {
		return nil, fmt.Errorf("avm: claude-code write .claude.json: %w", err)
	}
	if !m.opts.SkipAuthCopy && !authCopied {
		warnings = append(warnings, "claude-code credentials not found in user home; runtime may prompt for login")
	}

	// 5. skills/<name>/...
	if err := syncSkillsDir(m.ctx, m.boundaryDir, filepath.Join(m.boundaryDir, "skills"), m.skillsByName, m.effectiveSkills); err != nil {
		return nil, fmt.Errorf("avm: claude-code sync skills: %w", err)
	}

	// 6. Ensure isolated runtime subdirectories exist.
	sessionsDir := filepath.Join(m.boundaryDir, "projects")
	pluginCacheDir := filepath.Join(m.boundaryDir, "plugins")
	tmpDir := filepath.Join(m.boundaryDir, "tmp")
	debugDir := filepath.Join(m.boundaryDir, "debug")
	for _, dir := range []string{sessionsDir, pluginCacheDir, tmpDir, debugDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("avm: claude-code create dir %q: %w", dir, err)
		}
	}

	mappings := []FieldMapping{
		{Field: "identity.name", Status: MappingNative, Note: "rendered into CLAUDE.md heading and CLAUDE_CONFIG_DIR boundary"},
		{Field: "identity.description", Status: MappingNative, Note: "rendered into CLAUDE.md preface"},
	}
	if m.opts.Agent.Identity.Role != "" {
		mappings = append(mappings, FieldMapping{
			Field:  "identity.role",
			Status: MappingRenderedAsInstructions,
			Note:   "Claude Code has no native role slot; role text concatenated into CLAUDE.md.",
		})
	}
	mappings = append(mappings, FieldMapping{
		Field:  "instructions",
		Status: MappingNative,
		Note:   "written to <CLAUDE_CONFIG_DIR>/CLAUDE.md",
	})
	if m.opts.Agent.InheritGlobal {
		mappings = append(mappings, FieldMapping{
			Field:  "inherit_global",
			Status: MappingNative,
			Note:   "read-only global Claude Code skills, plugin skills, settings, and MCP servers merged into boundary.",
		})
	}
	if len(m.effectiveSkills) > 0 || len(m.opts.Agent.Skills) > 0 || len(m.opts.Agent.DisabledSkills) > 0 {
		mappings = append(mappings, FieldMapping{
			Field:  "skills",
			Status: MappingNative,
			Note:   "materialized under <CLAUDE_CONFIG_DIR>/skills/<name>/ with full directory contents.",
		})
	}
	if len(m.effectiveMCPNames) > 0 || len(m.opts.Agent.MCP) > 0 || len(m.opts.Agent.MCPServers) > 0 || len(m.opts.Agent.DisabledMCP) > 0 {
		mappings = append(mappings, FieldMapping{
			Field:  "mcp",
			Status: MappingNative,
			Note:   "rendered into <CLAUDE_CONFIG_DIR>/settings.json and <CLAUDE_CONFIG_DIR>/.claude.json mcpServers.",
		})
	}
	if len(m.opts.Agent.Runtimes) > 0 {
		if pref.Model != "" || pref.Effort != "" {
			mappings = append(mappings, FieldMapping{
				Field:  "runtimes",
				Status: MappingNative,
				Note:   "model/effort preferences rendered into <CLAUDE_CONFIG_DIR>/settings.json.",
			})
		} else {
			mappings = append(mappings, FieldMapping{
				Field:  "runtimes",
				Status: MappingIgnored,
				Note:   "AVM-side preference; never written into Claude Code config.",
			})
		}
	}

	return &PreparedBoundary{
		Runtime:  RuntimeClaudeCode,
		StateDir: m.boundaryDir,
		Env: map[string]string{
			"CLAUDE_CONFIG_DIR":            m.boundaryDir,
			"CLAUDE_CODE_PLUGIN_CACHE_DIR": pluginCacheDir,
			"CLAUDE_CODE_TMPDIR":           tmpDir,
			"CLAUDE_CODE_DEBUG_LOGS_DIR":   debugDir,
		},
		InstructionsFile: instrPath,
		InstructionsText: m.instructionsText,
		SessionsDir:      sessionsDir,
		EffectiveSkills:  m.effectiveSkills,
		EffectiveMCP:     m.effectiveMCPNames,
		Mappings:         mappings,
		Warnings:         warnings,
	}, nil
}

func materializeOpenCode(m materializeContext) (*PreparedBoundary, error) {
	if err := m.ctx.Err(); err != nil {
		return nil, err
	}

	warnings := append([]string(nil), m.warnings...)

	// 1. agent/AGENTS.md
	agentDir := filepath.Join(m.boundaryDir, "agent")
	instrPath := filepath.Join(agentDir, "AGENTS.md")
	if err := writeBoundaryFile(m.boundaryDir, instrPath, []byte(m.instructionsText), 0o600); err != nil {
		return nil, fmt.Errorf("avm: opencode write AGENTS.md: %w", err)
	}

	// 2. openclaw.json
	pref, _ := m.opts.Agent.PreferenceFor(RuntimeOpenCode)
	cfgPath := filepath.Join(m.boundaryDir, "openclaw.json")
	cfgBytes, err := renderOpenCodeConfig(m.opts.Agent, m.effectiveMCPs, pref)
	if err != nil {
		return nil, fmt.Errorf("avm: opencode render openclaw.json: %w", err)
	}
	if err := writeBoundaryFile(m.boundaryDir, cfgPath, cfgBytes, 0o600); err != nil {
		return nil, fmt.Errorf("avm: opencode write openclaw.json: %w", err)
	}

	// 3. workspace/skills/<name>/...
	if err := syncSkillsDir(m.ctx, m.boundaryDir, filepath.Join(m.boundaryDir, "workspace", "skills"), m.skillsByName, m.effectiveSkills); err != nil {
		return nil, fmt.Errorf("avm: opencode sync skills: %w", err)
	}

	// 4. credentials/oauth.json (best-effort copy)
	if !m.opts.SkipAuthCopy && m.userHome != "" {
		src := filepath.Join(m.userHome, ".openclaw", "credentials", "oauth.json")
		dst := filepath.Join(m.boundaryDir, "credentials", "oauth.json")
		if w := copyOptionalFile(m.boundaryDir, src, dst, 0o600); w != "" {
			warnings = append(warnings, w)
		}
	}

	sessionsDir := filepath.Join(m.boundaryDir, "sessions")
	if err := os.MkdirAll(sessionsDir, 0o755); err != nil {
		return nil, fmt.Errorf("avm: opencode create sessions dir: %w", err)
	}

	mappings := []FieldMapping{
		{Field: "identity.name", Status: MappingNative, Note: "stored as _avmAgentName and OpenClaw boundary identity"},
		{Field: "identity.description", Status: MappingNative, Note: "rendered into agent/AGENTS.md preface"},
	}
	if m.opts.Agent.Identity.Role != "" {
		mappings = append(mappings, FieldMapping{
			Field:  "identity.role",
			Status: MappingRenderedAsInstructions,
			Note:   "OpenClaw has no native role slot; role text concatenated into agent/AGENTS.md.",
		})
	}
	mappings = append(mappings, FieldMapping{
		Field:  "instructions",
		Status: MappingNative,
		Note:   "written to <OPENCLAW_STATE_DIR>/agent/AGENTS.md",
	})
	if m.opts.Agent.InheritGlobal {
		mappings = append(mappings, FieldMapping{
			Field:  "inherit_global",
			Status: MappingNative,
			Note:   "read-only global OpenClaw/agents skills and MCP servers merged into boundary.",
		})
	}
	if len(m.effectiveSkills) > 0 || len(m.opts.Agent.Skills) > 0 || len(m.opts.Agent.DisabledSkills) > 0 {
		mappings = append(mappings, FieldMapping{
			Field:  "skills",
			Status: MappingNative,
			Note:   "materialized under <OPENCLAW_STATE_DIR>/workspace/skills/<name>/.",
		})
	}
	if len(m.effectiveMCPNames) > 0 || len(m.opts.Agent.MCP) > 0 || len(m.opts.Agent.MCPServers) > 0 || len(m.opts.Agent.DisabledMCP) > 0 {
		mappings = append(mappings, FieldMapping{
			Field:  "mcp",
			Status: MappingNative,
			Note:   "rendered into <OPENCLAW_CONFIG_PATH> mcp.servers.",
		})
	}
	if len(m.opts.Agent.Runtimes) > 0 {
		if pref.Model != "" {
			mappings = append(mappings, FieldMapping{
				Field:  "runtimes",
				Status: MappingNative,
				Note:   "model preference rendered into openclaw.json.",
			})
		} else {
			mappings = append(mappings, FieldMapping{
				Field:  "runtimes",
				Status: MappingIgnored,
				Note:   "AVM-side preference; never written into OpenClaw config.",
			})
		}
	}

	return &PreparedBoundary{
		Runtime:  RuntimeOpenCode,
		StateDir: m.boundaryDir,
		Env: map[string]string{
			"OPENCLAW_STATE_DIR":   m.boundaryDir,
			"OPENCLAW_CONFIG_PATH": cfgPath,
			"OPENCLAW_AGENT_DIR":   agentDir,
		},
		InstructionsFile: instrPath,
		InstructionsText: m.instructionsText,
		SessionsDir:      sessionsDir,
		EffectiveSkills:  m.effectiveSkills,
		EffectiveMCP:     m.effectiveMCPNames,
		Mappings:         mappings,
		Warnings:         warnings,
	}, nil
}

func materializeAGY(m materializeContext) (*PreparedBoundary, error) {
	if err := m.ctx.Err(); err != nil {
		return nil, err
	}

	warnings := append([]string(nil), m.warnings...)

	pluginDirName := sanitizePluginDirName(m.opts.Agent.Identity.Name)
	displayName := strings.TrimSpace(m.opts.Agent.Identity.Name)
	if !isSafePluginName(displayName) {
		displayName = pluginDirName
	}

	pluginsRoot := filepath.Join(m.boundaryDir, ".agents", "plugins")
	pluginDir := filepath.Join(pluginsRoot, pluginDirName)

	// Remove stale sibling plugin directories or legacy pre-plugin boundary artifacts.
	if err := pruneAGYStaleBoundaryArtifacts(m.boundaryDir, pluginsRoot, pluginDirName); err != nil {
		return nil, fmt.Errorf("avm: agy prune stale boundary files: %w", err)
	}

	// 1. .agents/plugins/<name>/plugin.json
	manifestBytes, err := renderAGYPluginManifest(displayName, m.opts.Agent.Identity.Description)
	if err != nil {
		return nil, fmt.Errorf("avm: agy render plugin.json: %w", err)
	}
	if err := writeBoundaryFile(m.boundaryDir, filepath.Join(pluginDir, "plugin.json"), manifestBytes, 0o600); err != nil {
		return nil, fmt.Errorf("avm: agy write plugin.json: %w", err)
	}

	// 2. .agents/plugins/<name>/rules/AGENTS.md
	instrPath := filepath.Join(pluginDir, "rules", "AGENTS.md")
	if err := writeBoundaryFile(m.boundaryDir, instrPath, []byte(m.instructionsText), 0o600); err != nil {
		return nil, fmt.Errorf("avm: agy write rules/AGENTS.md: %w", err)
	}

	// 3. .agents/plugins/<name>/mcp_config.json
	mcpBytes, err := renderAGYMCPConfigJSON(m.effectiveMCPs)
	if err != nil {
		return nil, fmt.Errorf("avm: agy render mcp_config.json: %w", err)
	}
	if err := writeBoundaryFile(m.boundaryDir, filepath.Join(pluginDir, "mcp_config.json"), mcpBytes, 0o600); err != nil {
		return nil, fmt.Errorf("avm: agy write mcp_config.json: %w", err)
	}

	// 4. .agents/plugins/<name>/skills/<skill>/SKILL.md (+ helper files)
	skillsDir := filepath.Join(pluginDir, "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		return nil, fmt.Errorf("avm: agy create skills dir: %w", err)
	}
	if err := syncSkillsDir(m.ctx, m.boundaryDir, skillsDir, m.skillsByName, m.effectiveSkills); err != nil {
		return nil, fmt.Errorf("avm: agy sync skills: %w", err)
	}

	mappings := []FieldMapping{
		{Field: "identity.name", Status: MappingNative, Note: "rendered into plugin.json and rules/AGENTS.md heading"},
		{Field: "identity.description", Status: MappingNative, Note: "rendered into plugin.json description and rules/AGENTS.md preface"},
	}
	if m.opts.Agent.Identity.Role != "" {
		mappings = append(mappings, FieldMapping{
			Field:  "identity.role",
			Status: MappingRenderedAsInstructions,
			Note:   "agy has no native role slot; role text concatenated into rules/AGENTS.md.",
		})
	}
	mappings = append(mappings, FieldMapping{
		Field:  "instructions",
		Status: MappingNative,
		Note:   "written to <boundary>/.agents/plugins/<name>/rules/AGENTS.md",
	})
	if m.opts.Agent.InheritGlobal {
		mappings = append(mappings, FieldMapping{
			Field:  "inherit_global",
			Status: MappingNative,
			Note:   "read-only global AGY skills and MCP servers merged into boundary.",
		})
	}
	if len(m.effectiveSkills) > 0 || len(m.opts.Agent.Skills) > 0 || len(m.opts.Agent.DisabledSkills) > 0 {
		mappings = append(mappings, FieldMapping{
			Field:  "skills",
			Status: MappingNative,
			Note:   "materialized under <boundary>/.agents/plugins/<name>/skills/<skill>/SKILL.md.",
		})
	}
	if len(m.effectiveMCPNames) > 0 || len(m.opts.Agent.MCP) > 0 || len(m.opts.Agent.MCPServers) > 0 || len(m.opts.Agent.DisabledMCP) > 0 {
		mappings = append(mappings, FieldMapping{
			Field:  "mcp",
			Status: MappingNative,
			Note:   "rendered into <boundary>/.agents/plugins/<name>/mcp_config.json mcpServers.",
		})
	}
	if len(m.opts.Agent.Runtimes) > 0 {
		mappings = append(mappings, FieldMapping{
			Field:  "runtimes",
			Status: MappingIgnored,
			Note:   "AVM-side preference; never written into agy boundary files.",
		})
	}

	// AGY does not recognize a boundary home env var; return empty Env and
	// mount the boundary directory via --add-dir.
	return &PreparedBoundary{
		Runtime:          RuntimeAGY,
		StateDir:         m.boundaryDir,
		Env:              map[string]string{},
		LaunchArgs:       []string{"--add-dir", m.boundaryDir},
		InstructionsFile: instrPath,
		InstructionsText: m.instructionsText,
		SessionsDir:      "",
		EffectiveSkills:  m.effectiveSkills,
		EffectiveMCP:     m.effectiveMCPNames,
		Mappings:         mappings,
		Warnings:         warnings,
	}, nil
}

func pruneAGYStaleBoundaryArtifacts(boundaryDir, pluginsRoot, keepPluginDirName string) error {
	for _, legacyRel := range []string{"AGENTS.md", "skills"} {
		legacyPath := filepath.Join(boundaryDir, legacyRel)
		if err := fsutil.EnsureWithin(boundaryDir, legacyPath); err == nil {
			_ = os.RemoveAll(legacyPath)
		}
	}
	entries, err := os.ReadDir(pluginsRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == keepPluginDirName || strings.HasPrefix(name, ".") {
			continue
		}
		stalePath := filepath.Join(pluginsRoot, name)
		if err := fsutil.EnsureWithin(pluginsRoot, stalePath); err == nil {
			_ = os.RemoveAll(stalePath)
		}
	}
	return nil
}

type agyPluginManifestDoc struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
}

func renderAGYPluginManifest(name, description string) ([]byte, error) {
	doc := agyPluginManifestDoc{
		Name:        strings.TrimSpace(name),
		Version:     "1.0.0",
		Description: strings.TrimSpace(description),
	}
	body, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

func renderAGYMCPConfigJSON(mcps []MCPServerSpec) ([]byte, error) {
	doc := map[string]any{
		"mcpServers": agyMCPServersMap(mcps),
	}
	body, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

// ---------------------------------------------------------------------------
// Rendering & filesystem helpers
// ---------------------------------------------------------------------------

func renderAgentInstructions(spec AgentSpec, agentDir, extraInstructions string) (string, []string) {
	var sections []string
	var warnings []string

	if name := strings.TrimSpace(spec.Identity.Name); name != "" {
		sections = append(sections, "# "+name)
	}
	if desc := strings.TrimSpace(spec.Identity.Description); desc != "" {
		sections = append(sections, desc)
	}
	if role := strings.TrimSpace(spec.Identity.Role); role != "" {
		sections = append(sections, "Role: "+role)
	}
	if sys := strings.TrimSpace(spec.Instructions.System); sys != "" {
		sections = append(sections, sys)
	}
	if inline := strings.TrimSpace(spec.Instructions.Inline); inline != "" {
		sections = append(sections, inline)
	}
	for _, ref := range spec.Instructions.Files {
		trimmed := strings.TrimSpace(ref)
		if trimmed == "" {
			continue
		}
		resolved := trimmed
		if !filepath.IsAbs(resolved) && strings.TrimSpace(agentDir) != "" {
			resolved = filepath.Join(strings.TrimSpace(agentDir), resolved)
		}
		data, err := os.ReadFile(resolved)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("instructions file %q could not be read: %v", ref, err))
			sections = append(sections, fmt.Sprintf("<!-- include: %s -->", trimmed))
			continue
		}
		if body := strings.TrimSpace(string(data)); body != "" {
			sections = append(sections, body)
		}
	}
	if extra := strings.TrimSpace(extraInstructions); extra != "" {
		sections = append(sections, extra)
	}
	if len(sections) == 0 {
		return "", warnings
	}
	return strings.Join(sections, "\n\n") + "\n", warnings
}

func renderCodexConfigTOML(mcps []MCPServerSpec, pref RuntimePref) ([]byte, error) {
	var b strings.Builder
	b.WriteString("# AVM-managed Codex config.toml\n")
	b.WriteString("# Do not edit by hand; AVM rewrites this file on materialize.\n\n")
	b.WriteString("project_root_markers = []\n")
	b.WriteString("default_permissions = \":workspace\"\n")
	if modelName := strings.TrimSpace(pref.Model); modelName != "" {
		fmt.Fprintf(&b, "model = %q\n", modelName)
	}
	if effort := strings.TrimSpace(pref.Effort); effort != "" {
		fmt.Fprintf(&b, "model_reasoning_effort = %q\n", effort)
	}
	b.WriteString("\n[skills.bundled]\n")
	b.WriteString("enabled = false\n")

	if len(mcps) == 0 {
		return []byte(b.String()), nil
	}

	servers := codexMCPServersMap(mcps)

	var mcpBuf bytes.Buffer
	enc := toml.NewEncoder(&mcpBuf)
	enc.Indent = ""
	if err := enc.Encode(map[string]any{"mcp_servers": servers}); err != nil {
		return nil, err
	}
	b.WriteString("\n")
	b.Write(mcpBuf.Bytes())
	return []byte(b.String()), nil
}

func renderClaudeSettings(inheritGlobal bool, userHome string, allowAmbientEnv bool, boundaryDir string, mcps []MCPServerSpec, pref RuntimePref) ([]byte, string, error) {
	base := map[string]any{}
	var warning string

	if inheritGlobal && userHome != "" {
		src := filepath.Join(userHome, ".claude", "settings.json")
		if allowAmbientEnv {
			if envDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); envDir != "" && !sameCleanPath(envDir, boundaryDir) {
				candidate := filepath.Join(envDir, "settings.json")
				if _, err := os.Stat(candidate); err == nil {
					src = candidate
				}
			}
		}
		if !pathIsInside(src, boundaryDir) {
			if data, err := os.ReadFile(src); err == nil {
				if jerr := json.Unmarshal(data, &base); jerr != nil {
					warning = fmt.Sprintf("could not parse user settings.json %q (falling back to AVM-only keys): %v", src, jerr)
					base = map[string]any{}
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				warning = fmt.Sprintf("could not read user settings.json %q: %v", src, err)
			}
		}
	}

	if modelName := strings.TrimSpace(pref.Model); modelName != "" {
		base["model"] = modelName
	}
	if effort := strings.TrimSpace(pref.Effort); effort != "" {
		base["effortLevel"] = effort
	}

	if len(mcps) > 0 {
		base["mcpServers"] = claudeMCPServersMap(mcps)
	} else {
		delete(base, "mcpServers")
	}

	body, err := json.MarshalIndent(base, "", "  ")
	if err != nil {
		return nil, warning, err
	}
	return append(body, '\n'), warning, nil
}

var claudeAuthStateKeys = []string{
	"oauthAccount",
	"userID",
	"hasAvailableSubscription",
	"hasCompletedOnboarding",
	"lastOnboardingVersion",
	"firstStartTime",
	"claudeCodeFirstTokenDate",
	"installMethod",
	"migrationVersion",
	"opusProMigrationComplete",
	"sonnet1m45MigrationComplete",
	"hasResetAutoModeOptInForDefaultOffer",
	"officialMarketplaceAutoInstallAttempted",
	"officialMarketplaceAutoInstalled",
}

func renderClaudeJSONAndAuth(boundaryDir, userHome string, allowAmbientEnv, skipAuthCopy bool, mcps []MCPServerSpec) ([]byte, bool, []string, error) {
	var warnings []string
	authCopied := false

	// Preserve existing boundary-local .claude.json runtime state (e.g. projects).
	doc := map[string]any{}
	if existingRaw, err := os.ReadFile(filepath.Join(boundaryDir, ".claude.json")); err == nil {
		if jerr := json.Unmarshal(existingRaw, &doc); jerr != nil {
			doc = map[string]any{}
		}
	}

	if !skipAuthCopy && userHome != "" {
		// 1. Whitelisted auth/onboarding fields from ~/.claude.json
		srcState := filepath.Join(userHome, ".claude.json")
		if !pathIsInside(srcState, boundaryDir) {
			if raw, err := os.ReadFile(srcState); err == nil {
				var full map[string]any
				if jerr := json.Unmarshal(raw, &full); jerr != nil {
					warnings = append(warnings, fmt.Sprintf("could not parse user .claude.json: %v", jerr))
				} else {
					for _, key := range claudeAuthStateKeys {
						if val, ok := full[key]; ok {
							doc[key] = val
							if key == "oauthAccount" || key == "userID" {
								authCopied = true
							}
						}
					}
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				warnings = append(warnings, fmt.Sprintf("could not read user .claude.json: %v", err))
			}
		}

		// 2. ~/.claude/.credentials.json (with macOS Keychain fallback only when using real home)
		credSrc := filepath.Join(userHome, ".claude", ".credentials.json")
		credDst := filepath.Join(boundaryDir, ".credentials.json")
		if data, err := os.ReadFile(credSrc); err == nil {
			if werr := writeBoundaryFile(boundaryDir, credDst, data, 0o600); werr != nil {
				return nil, false, warnings, werr
			}
			authCopied = true
		} else if errors.Is(err, os.ErrNotExist) {
			if allowAmbientEnv {
				if kcData, ok := readMacOSClaudeKeychain(); ok {
					if werr := writeBoundaryFile(boundaryDir, credDst, kcData, 0o600); werr != nil {
						return nil, false, warnings, werr
					}
					authCopied = true
				}
			}
		} else {
			warnings = append(warnings, fmt.Sprintf("could not read user .credentials.json: %v", err))
		}

		// 3. ~/.claude/config.json (API-key login state such as primaryApiKey)
		cfgSrc := filepath.Join(userHome, ".claude", "config.json")
		cfgDst := filepath.Join(boundaryDir, "config.json")
		if data, err := os.ReadFile(cfgSrc); err == nil {
			if werr := writeBoundaryFile(boundaryDir, cfgDst, data, 0o600); werr != nil {
				return nil, false, warnings, werr
			}
			authCopied = true
		} else if !errors.Is(err, os.ErrNotExist) {
			warnings = append(warnings, fmt.Sprintf("could not read user .claude/config.json: %v", err))
		}
	}

	if len(mcps) > 0 {
		doc["mcpServers"] = claudeMCPServersMap(mcps)
	} else {
		delete(doc, "mcpServers")
	}

	body, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, authCopied, warnings, err
	}
	return append(body, '\n'), authCopied, warnings, nil
}

func renderOpenCodeConfig(spec AgentSpec, mcps []MCPServerSpec, pref RuntimePref) ([]byte, error) {
	cfg := map[string]any{
		"sandbox":       map[string]any{"mode": "off"},
		"workspaceOnly": true,
		"approval":      "moderate",
		"_avmSchema":    "v1",
	}
	if name := strings.TrimSpace(spec.Identity.Name); name != "" {
		cfg["_avmAgentName"] = name
	}
	if modelName := strings.TrimSpace(pref.Model); modelName != "" {
		cfg["model"] = modelName
	}
	mcpObj := map[string]any{}
	if len(mcps) > 0 {
		mcpObj["servers"] = mcpServersMap(mcps)
	}
	cfg["mcp"] = mcpObj

	body, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

func mcpServersMap(mcps []MCPServerSpec) map[string]map[string]any {
	servers := make(map[string]map[string]any, len(mcps))
	for _, m := range mcps {
		servers[m.Name] = rawMCPServerObject(m)
	}
	return servers
}

func rawMCPServerObject(m MCPServerSpec) map[string]any {
	obj := map[string]any{}
	for k, v := range m.Extra {
		obj[k] = v
	}
	if m.Command != "" {
		obj["command"] = m.Command
	}
	if len(m.Args) > 0 {
		obj["args"] = append([]string(nil), m.Args...)
	}
	if len(m.Env) > 0 {
		envCopy := make(map[string]string, len(m.Env))
		for k, v := range m.Env {
			envCopy[k] = v
		}
		obj["env"] = envCopy
	}
	return obj
}

func codexMCPServersMap(mcps []MCPServerSpec) map[string]map[string]any {
	servers := make(map[string]map[string]any, len(mcps))
	for _, m := range mcps {
		servers[m.Name] = codexMCPServerObject(m)
	}
	return servers
}

func codexMCPServerObject(m MCPServerSpec) map[string]any {
	obj := rawMCPServerObject(m)
	if t, ok := obj["type"].(string); ok {
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "stdio", "streamable-http", "http":
			delete(obj, "type")
		}
	}
	if _, hasHTTPHeaders := obj["http_headers"]; !hasHTTPHeaders {
		if hdrs, hasHeaders := obj["headers"]; hasHeaders {
			obj["http_headers"] = hdrs
			delete(obj, "headers")
		}
	}
	return obj
}

func claudeMCPServersMap(mcps []MCPServerSpec) map[string]map[string]any {
	servers := make(map[string]map[string]any, len(mcps))
	for _, m := range mcps {
		obj := rawMCPServerObject(m)
		if _, hasHeaders := obj["headers"]; !hasHeaders {
			if hdrs, hasHTTPHeaders := obj["http_headers"]; hasHTTPHeaders {
				obj["headers"] = hdrs
				delete(obj, "http_headers")
			}
		}
		if t, ok := obj["type"].(string); ok {
			if strings.EqualFold(strings.TrimSpace(t), "streamable-http") {
				obj["type"] = "http"
			}
		} else if m.Command == "" {
			if u, ok := obj["url"].(string); ok && strings.TrimSpace(u) != "" {
				if strings.HasSuffix(strings.ToLower(strings.TrimSpace(u)), "/sse") {
					obj["type"] = "sse"
				} else {
					obj["type"] = "http"
				}
			}
		}
		servers[m.Name] = obj
	}
	return servers
}

func agyMCPServersMap(mcps []MCPServerSpec) map[string]map[string]any {
	servers := make(map[string]map[string]any, len(mcps))
	for _, m := range mcps {
		obj := rawMCPServerObject(m)
		delete(obj, "type")
		if _, hasHeaders := obj["headers"]; !hasHeaders {
			if hdrs, hasHTTPHeaders := obj["http_headers"]; hasHTTPHeaders {
				obj["headers"] = hdrs
				delete(obj, "http_headers")
			}
		}
		servers[m.Name] = obj
	}
	return servers
}

func copyCodexAuth(boundaryDir, userHome string, allowAmbientEnv bool) string {
	var candidates []string
	if allowAmbientEnv {
		if envHome := strings.TrimSpace(os.Getenv("CODEX_HOME")); envHome != "" && !sameCleanPath(envHome, boundaryDir) {
			candidates = append(candidates, filepath.Join(envHome, "auth.json"))
		}
	}
	if userHome != "" {
		candidates = append(candidates, filepath.Join(userHome, ".codex", "auth.json"))
	}
	for _, src := range candidates {
		if pathIsInside(src, boundaryDir) {
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Sprintf("could not read codex auth.json %q: %v", src, err)
		}
		if err := writeBoundaryFile(boundaryDir, filepath.Join(boundaryDir, "auth.json"), data, 0o600); err != nil {
			return fmt.Sprintf("could not write boundary auth.json: %v", err)
		}
		return ""
	}
	return "codex auth.json not found in user home; runtime may prompt for login"
}

func copyOptionalFile(boundaryDir, src, dst string, mode fs.FileMode) string {
	if src == "" || pathIsInside(src, boundaryDir) {
		return ""
	}
	data, err := os.ReadFile(src)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		return fmt.Sprintf("could not read %q: %v", src, err)
	}
	if err := writeBoundaryFile(boundaryDir, dst, data, mode); err != nil {
		return fmt.Sprintf("could not write %q: %v", dst, err)
	}
	return ""
}

func readMacOSClaudeKeychain() ([]byte, bool) {
	if goruntime.GOOS != "darwin" {
		return nil, false
	}
	account := os.Getenv("USER")
	if account == "" {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "security", "find-generic-password", "-a", account, "-w", "-s", "Claude Code-credentials").Output()
	if err != nil {
		return nil, false
	}
	out = bytes.TrimRight(out, "\r\n")
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func writeBoundaryFile(boundaryDir, targetPath string, data []byte, mode fs.FileMode) error {
	if err := fsutil.EnsureWithin(boundaryDir, targetPath); err != nil {
		return fmt.Errorf("avm: refused write outside boundary %q: %w", boundaryDir, err)
	}
	return fsutil.AtomicWriteFile(targetPath, data, mode)
}

// syncSkillsDir projects effectiveSkills atomically into skillsDestDir inside
// boundaryDir and removes stale skill directories or stale files from previous
// materializations so DisabledSkills and local overrides remain authoritative.
func syncSkillsDir(ctx context.Context, boundaryDir, skillsDestDir string, skillsByName map[string]skillSource, effectiveNames []string) error {
	if err := fsutil.EnsureWithin(boundaryDir, skillsDestDir); err != nil {
		return fmt.Errorf("skills target escapes boundary: %w", err)
	}

	// Remove stale skill entries that are no longer effective.
	if existing, err := os.ReadDir(skillsDestDir); err == nil {
		for _, entry := range existing {
			name := entry.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			if _, keep := skillsByName[name]; !keep {
				stalePath := filepath.Join(skillsDestDir, name)
				if err := fsutil.EnsureWithin(skillsDestDir, stalePath); err == nil {
					_ = os.RemoveAll(stalePath)
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	if len(effectiveNames) == 0 {
		return nil
	}
	if err := os.MkdirAll(skillsDestDir, 0o755); err != nil {
		return err
	}

	for _, name := range effectiveNames {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !isSafeSkillName(name) {
			return fmt.Errorf("unsafe skill name %q", name)
		}
		src := skillsByName[name]
		dstSkillDir := filepath.Join(skillsDestDir, name)
		if err := fsutil.EnsureWithin(skillsDestDir, dstSkillDir); err != nil {
			return err
		}

		desiredFiles := map[string]struct{}{}
		if src.Dir != "" {
			if err := copySkillDirAtomically(ctx, boundaryDir, src.Dir, dstSkillDir, desiredFiles); err != nil {
				return fmt.Errorf("copy skill %q: %w", name, err)
			}
		} else {
			manifestPath := filepath.Join(dstSkillDir, "SKILL.md")
			if err := writeBoundaryFile(boundaryDir, manifestPath, src.InlineBody, 0o644); err != nil {
				return fmt.Errorf("write skill %q: %w", name, err)
			}
			desiredFiles["SKILL.md"] = struct{}{}
		}

		// Prune stale files left over inside dstSkillDir (e.g., helper files from
		// an overridden global skill that no longer exist in the local override).
		if err := pruneStaleFiles(dstSkillDir, desiredFiles); err != nil {
			return fmt.Errorf("prune stale skill files for %q: %w", name, err)
		}
	}
	return nil
}

const smallSkillFileCompareLimit = 64 * 1024

var skippedSkillSubdirs = map[string]struct{}{
	".git":          {},
	"node_modules":  {},
	"__pycache__":   {},
	".pytest_cache": {},
	".mypy_cache":   {},
	".ruff_cache":   {},
	".tox":          {},
	".nox":          {},
	".venv":         {},
	"venv":          {},
	".cache":        {},
	".parcel-cache": {},
	".next":         {},
	".nuxt":         {},
}

func shouldSkipSkillSubdir(dirPath, name string) bool {
	lower := strings.ToLower(name)
	if _, ok := skippedSkillSubdirs[lower]; ok {
		return true
	}
	if strings.HasPrefix(lower, ".venv") {
		return true
	}
	if _, err := os.Stat(filepath.Join(dirPath, "pyvenv.cfg")); err == nil {
		return true
	}
	return false
}

func writeSkillFileFast(boundaryDir, targetPath string, data []byte, mode fs.FileMode, modTime time.Time) error {
	if err := fsutil.EnsureWithin(boundaryDir, targetPath); err != nil {
		return fmt.Errorf("avm: refused write outside boundary %q: %w", boundaryDir, err)
	}
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(targetPath)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return err
	}
	cleanup = false
	if !modTime.IsZero() {
		_ = os.Chtimes(targetPath, modTime, modTime)
	}
	return nil
}

func copySkillDirAtomically(ctx context.Context, boundaryDir, srcDir, dstDir string, desiredFiles map[string]struct{}) error {
	return filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		// Skip symlinks inside skill dirs to avoid cycles or escaping the skill tree.
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			if shouldSkipSkillSubdir(path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		mode := info.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		target := filepath.Join(dstDir, rel)
		if err := fsutil.EnsureWithin(dstDir, target); err != nil {
			return err
		}

		dstInfo, statErr := os.Lstat(target)
		dstMatchesMeta := statErr == nil &&
			dstInfo.Mode().IsRegular() &&
			dstInfo.Mode().Perm() == mode &&
			dstInfo.Size() == info.Size()

		if info.Size() > smallSkillFileCompareLimit && dstMatchesMeta && dstInfo.ModTime().Equal(info.ModTime()) {
			desiredFiles[filepath.ToSlash(rel)] = struct{}{}
			return nil
		}

		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if dstMatchesMeta && info.Size() <= smallSkillFileCompareLimit {
			if existing, rerr := os.ReadFile(target); rerr == nil && bytes.Equal(existing, body) {
				desiredFiles[filepath.ToSlash(rel)] = struct{}{}
				return nil
			}
		}

		if err := writeSkillFileFast(boundaryDir, target, body, mode, info.ModTime()); err != nil {
			return err
		}
		desiredFiles[filepath.ToSlash(rel)] = struct{}{}
		return nil
	})
}

func pruneStaleFiles(root string, desired map[string]struct{}) error {
	var dirs []string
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
		if d.IsDir() {
			dirs = append(dirs, path)
			return nil
		}
		if _, keep := desired[filepath.ToSlash(rel)]; !keep {
			if err := fsutil.EnsureWithin(root, path); err == nil {
				_ = os.Remove(path)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Remove empty subdirectories deepest-first.
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err == nil && len(entries) == 0 {
			_ = os.Remove(dir)
		}
	}
	return nil
}

func toNameSet(items []string) map[string]struct{} {
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(items))
	for _, item := range items {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			out[trimmed] = struct{}{}
		}
	}
	return out
}

func sortedMapKeys[V any](m map[string]V) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
