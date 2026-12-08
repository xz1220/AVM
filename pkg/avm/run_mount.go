package avm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"

	"github.com/xz1220/agent-vm/internal/infra/fsutil"
)

// PrepareRunOptions configures a single-turn dynamic plugin overlay on top of
// an already materialized static [PreparedBoundary].
type PrepareRunOptions struct {
	// Base is the static per-Agent boundary produced by [Materialize].
	// PrepareRun treats Base and Base.StateDir as strictly read-only.
	Base *PreparedBoundary
	// Plugins lists open-standard Agent Plugins 1.0 bundles to overlay for this
	// single run only. Passing an empty slice returns Base's configuration
	// without allocating temporary files on disk.
	Plugins []PluginSpec
	// TempDir is an optional parent directory under which PrepareRun allocates a
	// private mode-0700 per-run directory. Defaults to os.TempDir() when empty.
	TempDir string
}

// PreparedRun holds the single-run environment variables, CLI launch arguments,
// effective capability inventory, and idempotent cleanup closure produced by
// [PrepareRun].
type PreparedRun struct {
	Runtime         string
	Env             map[string]string
	LaunchArgs      []string
	EffectiveSkills []string
	EffectiveMCP    []string
	Cleanup         func() error
}

// PrepareRun dynamically overlays opts.Plugins onto opts.Base inside an
// isolated mode-0700 temporary directory without mutating opts.Base.StateDir.
//
// Callers must invoke PreparedRun.Cleanup after the single run finishes.
// Cleanup removes only the single-run temporary directory and never touches
// Base.StateDir or Base.SessionsDir.
func PrepareRun(ctx context.Context, opts PrepareRunOptions) (*PreparedRun, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.Base == nil {
		return nil, errors.New("avm: PrepareRun requires non-nil Base boundary")
	}

	rt := NormalizeRuntime(opts.Base.Runtime)
	switch rt {
	case RuntimeCodex, RuntimeClaudeCode, RuntimeOpenCode, RuntimeAGY:
	case "":
		return nil, errors.New("avm: PrepareRun Base.Runtime is required")
	default:
		return nil, fmt.Errorf("avm: unsupported runtime %q in PrepareRun", opts.Base.Runtime)
	}

	if strings.TrimSpace(opts.Base.StateDir) == "" {
		return nil, errors.New("avm: PrepareRun Base.StateDir is required")
	}
	baseStateDir, err := filepath.Abs(strings.TrimSpace(opts.Base.StateDir))
	if err != nil {
		return nil, fmt.Errorf("avm: resolve Base.StateDir: %w", err)
	}
	var baseSessionsDir string
	if strings.TrimSpace(opts.Base.SessionsDir) != "" {
		baseSessionsDir, err = filepath.Abs(strings.TrimSpace(opts.Base.SessionsDir))
		if err != nil {
			return nil, fmt.Errorf("avm: resolve Base.SessionsDir: %w", err)
		}
	}

	env := cloneStringMap(opts.Base.Env)
	launchArgs := append([]string(nil), opts.Base.LaunchArgs...)
	if rt == RuntimeAGY && !hasAddDirArg(launchArgs, baseStateDir) {
		launchArgs = append([]string{"--add-dir", baseStateDir}, launchArgs...)
	}

	if len(opts.Plugins) == 0 {
		return &PreparedRun{
			Runtime:         rt,
			Env:             env,
			LaunchArgs:      launchArgs,
			EffectiveSkills: cloneSortedStrings(opts.Base.EffectiveSkills),
			EffectiveMCP:    cloneSortedStrings(opts.Base.EffectiveMCP),
			Cleanup:         func() error { return nil },
		}, nil
	}

	seenPluginDirs := map[string]string{}
	for i, p := range opts.Plugins {
		pName := strings.TrimSpace(p.Name)
		if !isSafePluginName(pName) {
			return nil, fmt.Errorf("avm: plugins[%d] has invalid name %q", i, p.Name)
		}
		dirKey := sanitizePluginDirName(pName)
		if prev, dup := seenPluginDirs[dirKey]; dup {
			return nil, fmt.Errorf("avm: duplicate plugin name %q (collides with %q)", pName, prev)
		}
		seenPluginDirs[dirKey] = pName
		for j, srv := range p.MCPServers {
			if !isValidMCPServerName(strings.TrimSpace(srv.Name)) {
				return nil, fmt.Errorf("avm: plugins[%d] (%s) mcp_servers[%d] has invalid name %q", i, pName, j, srv.Name)
			}
		}
	}

	tempParent := strings.TrimSpace(opts.TempDir)
	if tempParent == "" {
		tempParent = os.TempDir()
	}
	tempParent, err = filepath.Abs(tempParent)
	if err != nil {
		return nil, fmt.Errorf("avm: resolve TempDir: %w", err)
	}
	if err := os.MkdirAll(tempParent, 0o700); err != nil {
		return nil, fmt.Errorf("avm: create TempDir %q: %w", tempParent, err)
	}

	runDir, err := os.MkdirTemp(tempParent, "avm-run-"+rt+"-*")
	if err != nil {
		return nil, fmt.Errorf("avm: create run temp dir: %w", err)
	}
	if err := os.Chmod(runDir, 0o700); err != nil {
		_ = os.RemoveAll(runDir)
		return nil, fmt.Errorf("avm: chmod run temp dir: %w", err)
	}

	cleanupFn := newSafeRunCleanup(runDir, baseStateDir, baseSessionsDir)
	succeeded := false
	defer func() {
		if !succeeded {
			_ = cleanupFn()
		}
	}()

	overlay := collectPluginOverlay(opts.Base, opts.Plugins)

	switch rt {
	case RuntimeCodex:
		if err := prepareCodexRun(ctx, runDir, baseStateDir, baseSessionsDir, overlay, env, &launchArgs); err != nil {
			return nil, err
		}
	case RuntimeClaudeCode:
		if err := prepareClaudeCodeRun(ctx, runDir, overlay, env, &launchArgs); err != nil {
			return nil, err
		}
	case RuntimeAGY:
		if err := prepareAGYRun(ctx, runDir, overlay, &launchArgs); err != nil {
			return nil, err
		}
	case RuntimeOpenCode:
		if err := prepareOpenCodeRun(ctx, runDir, baseStateDir, baseSessionsDir, overlay, env); err != nil {
			return nil, err
		}
	}

	succeeded = true
	return &PreparedRun{
		Runtime:         rt,
		Env:             env,
		LaunchArgs:      launchArgs,
		EffectiveSkills: overlay.effectiveSkills,
		EffectiveMCP:    overlay.effectiveMCP,
		Cleanup:         cleanupFn,
	}, nil
}

type resolvedPluginItem struct {
	spec       PluginSpec
	dirName    string
	skills     map[string]skillSource
	skillNames []string
	mcps       []MCPServerSpec
}

type pluginOverlay struct {
	items              []resolvedPluginItem
	pluginSkillsByName map[string]skillSource
	pluginSkillNames   []string
	pluginMCPByName    map[string]MCPServerSpec
	pluginMCPs         []MCPServerSpec
	mergedInstructions string
	effectiveSkills    []string
	effectiveMCP       []string
}

func collectPluginOverlay(base *PreparedBoundary, plugins []PluginSpec) pluginOverlay {
	effectiveSkillSet := map[string]struct{}{}
	for _, s := range base.EffectiveSkills {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			effectiveSkillSet[trimmed] = struct{}{}
		}
	}
	effectiveMCPSet := map[string]struct{}{}
	for _, m := range base.EffectiveMCP {
		if trimmed := strings.TrimSpace(m); trimmed != "" {
			effectiveMCPSet[trimmed] = struct{}{}
		}
	}

	pluginSkillsByName := map[string]skillSource{}
	pluginMCPByName := map[string]MCPServerSpec{}
	var instrParts []string
	items := make([]resolvedPluginItem, 0, len(plugins))

	for _, p := range plugins {
		pName := strings.TrimSpace(p.Name)
		item := resolvedPluginItem{
			spec:    p,
			dirName: sanitizePluginDirName(pName),
			skills:  map[string]skillSource{},
		}
		for _, root := range p.SkillDirs {
			if trimmed := strings.TrimSpace(root); trimmed != "" {
				for _, sk := range scanSkillRoot(trimmed, "plugin:"+pName) {
					item.skills[sk.Name] = sk
					pluginSkillsByName[sk.Name] = sk
					effectiveSkillSet[sk.Name] = struct{}{}
				}
			}
		}
		item.skillNames = sortedMapKeys(item.skills)

		for _, srv := range p.MCPServers {
			cloned := cloneMCPServerSpec(srv)
			item.mcps = append(item.mcps, cloned)
			pluginMCPByName[cloned.Name] = cloned
			effectiveMCPSet[cloned.Name] = struct{}{}
		}
		if instr := strings.TrimSpace(p.Instructions); instr != "" {
			instrParts = append(instrParts, instr)
		}
		items = append(items, item)
	}

	pluginMCPNames := sortedMapKeys(pluginMCPByName)
	pluginMCPs := make([]MCPServerSpec, 0, len(pluginMCPNames))
	for _, name := range pluginMCPNames {
		pluginMCPs = append(pluginMCPs, pluginMCPByName[name])
	}

	return pluginOverlay{
		items:              items,
		pluginSkillsByName: pluginSkillsByName,
		pluginSkillNames:   sortedMapKeys(pluginSkillsByName),
		pluginMCPByName:    pluginMCPByName,
		pluginMCPs:         pluginMCPs,
		mergedInstructions: strings.Join(instrParts, "\n\n"),
		effectiveSkills:    sortedMapKeys(effectiveSkillSet),
		effectiveMCP:       sortedMapKeys(effectiveMCPSet),
	}
}

func newSafeRunCleanup(runDir, baseStateDir, baseSessionsDir string) func() error {
	var once sync.Once
	var cleanupErr error
	return func() error {
		once.Do(func() {
			if strings.TrimSpace(runDir) == "" {
				return
			}
			if sameCleanPath(runDir, baseStateDir) || pathIsInside(baseStateDir, runDir) {
				cleanupErr = fmt.Errorf("avm: refused cleanup of path %q overlapping Base.StateDir %q", runDir, baseStateDir)
				return
			}
			if baseSessionsDir != "" && (sameCleanPath(runDir, baseSessionsDir) || pathIsInside(baseSessionsDir, runDir)) {
				cleanupErr = fmt.Errorf("avm: refused cleanup of path %q overlapping Base.SessionsDir %q", runDir, baseSessionsDir)
				return
			}
			cleanupErr = os.RemoveAll(runDir)
		})
		return cleanupErr
	}
}

func prepareCodexRun(
	ctx context.Context,
	runDir, baseStateDir, baseSessionsDir string,
	overlay pluginOverlay,
	env map[string]string,
	launchArgs *[]string,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	// 1. Dynamic MCP servers via `-c mcp_servers.<name>=<inline-toml-table>`.
	for _, srv := range overlay.pluginMCPs {
		inlineTOML, err := renderCodexInlineMCPTable(srv)
		if err != nil {
			return fmt.Errorf("avm: codex render -c mcp_servers.%s: %w", srv.Name, err)
		}
		*launchArgs = append(*launchArgs, "-c", fmt.Sprintf("mcp_servers.%s=%s", srv.Name, inlineTOML))
	}

	// 2. Dynamic plugin instructions via `-c developer_instructions=...`.
	if overlay.mergedInstructions != "" {
		*launchArgs = append(*launchArgs, "-c", "developer_instructions="+formatTOMLBasicString(overlay.mergedInstructions))
	}

	// 3. Single-run skills without mutating shared Base.StateDir:
	// Build a per-run overlaid CODEX_HOME that symlinks Base.SessionsDir and
	// durable Base.StateDir files (auth.json, config.toml, workspace, etc.)
	// while merging Base skills + single-run plugin skills in runDir.
	if len(overlay.pluginSkillNames) > 0 {
		codexHome := filepath.Join(runDir, "codex_home")
		if err := os.MkdirAll(codexHome, 0o700); err != nil {
			return fmt.Errorf("avm: codex create run codex_home: %w", err)
		}

		sessionsTarget := baseSessionsDir
		if sessionsTarget == "" {
			sessionsTarget = filepath.Join(baseStateDir, "sessions")
		}
		if _, err := os.Stat(sessionsTarget); err == nil {
			if err := os.Symlink(sessionsTarget, filepath.Join(codexHome, "sessions")); err != nil {
				return fmt.Errorf("avm: codex symlink sessions dir: %w", err)
			}
		}

		if entries, err := os.ReadDir(baseStateDir); err == nil {
			for _, entry := range entries {
				name := entry.Name()
				if name == "skills" || name == "sessions" {
					continue
				}
				src := filepath.Join(baseStateDir, name)
				dst := filepath.Join(codexHome, name)
				if _, lerr := os.Lstat(dst); lerr == nil {
					continue
				}
				if err := os.Symlink(src, dst); err != nil {
					return fmt.Errorf("avm: codex symlink base entry %q: %w", name, err)
				}
			}
		}

		mergedSkillsDir := filepath.Join(codexHome, "skills")
		if err := os.MkdirAll(mergedSkillsDir, 0o700); err != nil {
			return fmt.Errorf("avm: codex create run skills dir: %w", err)
		}

		// Link existing base skills that are not overridden by plugin skills.
		if baseEntries, err := os.ReadDir(filepath.Join(baseStateDir, "skills")); err == nil {
			for _, entry := range baseEntries {
				name := entry.Name()
				if !isSafeSkillName(name) {
					continue
				}
				if _, overridden := overlay.pluginSkillsByName[name]; overridden {
					continue
				}
				srcSkill := filepath.Join(baseStateDir, "skills", name)
				dstSkill := filepath.Join(mergedSkillsDir, name)
				if err := os.Symlink(srcSkill, dstSkill); err != nil {
					return fmt.Errorf("avm: codex symlink base skill %q: %w", name, err)
				}
			}
		}

		// Materialize single-run plugin skills inside runDir.
		for _, name := range overlay.pluginSkillNames {
			if err := ctx.Err(); err != nil {
				return err
			}
			src := overlay.pluginSkillsByName[name]
			dstSkillDir := filepath.Join(mergedSkillsDir, name)
			if err := materializeSingleSkill(ctx, runDir, src, dstSkillDir); err != nil {
				return fmt.Errorf("avm: codex materialize plugin skill %q: %w", name, err)
			}
		}

		env["CODEX_HOME"] = codexHome
	} else if env["CODEX_HOME"] == "" {
		env["CODEX_HOME"] = baseStateDir
	}

	return nil
}

func prepareClaudeCodeRun(
	ctx context.Context,
	runDir string,
	overlay pluginOverlay,
	env map[string]string,
	launchArgs *[]string,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	// 1. Dynamic MCP servers via mode-0600 temporary JSON + `--mcp-config`.
	if len(overlay.pluginMCPs) > 0 {
		doc := map[string]any{
			"mcpServers": claudeMCPServersMap(overlay.pluginMCPs),
		}
		raw, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return fmt.Errorf("avm: claude-code marshal mcp-config.json: %w", err)
		}
		raw = append(raw, '\n')
		mcpConfigPath := filepath.Join(runDir, "mcp-config.json")
		if err := writeBoundaryFile(runDir, mcpConfigPath, raw, 0o600); err != nil {
			return fmt.Errorf("avm: claude-code write mcp-config.json: %w", err)
		}
		*launchArgs = append(*launchArgs, "--mcp-config", mcpConfigPath)
	}

	// 2. Single-run skills via session-only `--plugin-dir` inside runDir.
	for _, item := range overlay.items {
		if len(item.skillNames) == 0 {
			continue
		}
		pluginDir := filepath.Join(runDir, "plugins", item.dirName)
		manifestBytes, err := renderAGYPluginManifest(strings.TrimSpace(item.spec.Name), item.spec.Description)
		if err != nil {
			return fmt.Errorf("avm: claude-code render plugin.json for %q: %w", item.spec.Name, err)
		}
		if err := writeBoundaryFile(runDir, filepath.Join(pluginDir, ".claude-plugin", "plugin.json"), manifestBytes, 0o600); err != nil {
			return fmt.Errorf("avm: claude-code write .claude-plugin/plugin.json: %w", err)
		}
		if err := syncSkillsDir(ctx, runDir, filepath.Join(pluginDir, "skills"), item.skills, item.skillNames); err != nil {
			return fmt.Errorf("avm: claude-code sync plugin skills for %q: %w", item.spec.Name, err)
		}
		*launchArgs = append(*launchArgs, "--plugin-dir", pluginDir)
	}

	// 3. Single-run plugin instructions via mode-0600 CLAUDE.md in an additional dir.
	if overlay.mergedInstructions != "" {
		instrDir := filepath.Join(runDir, "instructions")
		instrFile := filepath.Join(instrDir, "CLAUDE.md")
		if err := writeBoundaryFile(runDir, instrFile, []byte(overlay.mergedInstructions+"\n"), 0o600); err != nil {
			return fmt.Errorf("avm: claude-code write run CLAUDE.md: %w", err)
		}
		env["CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD"] = "1"
		*launchArgs = append(*launchArgs, "--add-dir", instrDir)
	}

	return nil
}

func prepareAGYRun(
	ctx context.Context,
	runDir string,
	overlay pluginOverlay,
	launchArgs *[]string,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	for _, item := range overlay.items {
		pluginDir := filepath.Join(runDir, ".agents", "plugins", item.dirName)

		displayName := strings.TrimSpace(item.spec.Name)
		if !isSafePluginName(displayName) {
			displayName = item.dirName
		}
		manifestBytes, err := renderAGYPluginManifest(displayName, item.spec.Description)
		if err != nil {
			return fmt.Errorf("avm: agy render plugin.json for %q: %w", displayName, err)
		}
		if err := writeBoundaryFile(runDir, filepath.Join(pluginDir, "plugin.json"), manifestBytes, 0o600); err != nil {
			return fmt.Errorf("avm: agy write plugin.json for %q: %w", displayName, err)
		}

		mcpBytes, err := renderAGYMCPConfigJSON(item.mcps)
		if err != nil {
			return fmt.Errorf("avm: agy render mcp_config.json for %q: %w", displayName, err)
		}
		if err := writeBoundaryFile(runDir, filepath.Join(pluginDir, "mcp_config.json"), mcpBytes, 0o600); err != nil {
			return fmt.Errorf("avm: agy write mcp_config.json for %q: %w", displayName, err)
		}

		skillsDir := filepath.Join(pluginDir, "skills")
		if err := os.MkdirAll(skillsDir, 0o755); err != nil {
			return fmt.Errorf("avm: agy create plugin skills dir for %q: %w", displayName, err)
		}
		if err := syncSkillsDir(ctx, runDir, skillsDir, item.skills, item.skillNames); err != nil {
			return fmt.Errorf("avm: agy sync plugin skills for %q: %w", displayName, err)
		}

		if instr := strings.TrimSpace(item.spec.Instructions); instr != "" {
			rulesPath := filepath.Join(pluginDir, "rules", "AGENTS.md")
			if err := writeBoundaryFile(runDir, rulesPath, []byte(instr+"\n"), 0o600); err != nil {
				return fmt.Errorf("avm: agy write plugin rules/AGENTS.md for %q: %w", displayName, err)
			}
		}
	}

	*launchArgs = append(*launchArgs, "--add-dir", runDir)
	return nil
}

func prepareOpenCodeRun(
	ctx context.Context,
	runDir, baseStateDir, baseSessionsDir string,
	overlay pluginOverlay,
	env map[string]string,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	stateDir := filepath.Join(runDir, "opencode_state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("avm: opencode create run state dir: %w", err)
	}

	sessionsTarget := baseSessionsDir
	if sessionsTarget == "" {
		sessionsTarget = filepath.Join(baseStateDir, "sessions")
	}
	if _, err := os.Stat(sessionsTarget); err == nil {
		if err := os.Symlink(sessionsTarget, filepath.Join(stateDir, "sessions")); err != nil {
			return fmt.Errorf("avm: opencode symlink sessions: %w", err)
		}
	}
	credSrc := filepath.Join(baseStateDir, "credentials")
	if _, err := os.Stat(credSrc); err == nil {
		if err := os.Symlink(credSrc, filepath.Join(stateDir, "credentials")); err != nil {
			return fmt.Errorf("avm: opencode symlink credentials: %w", err)
		}
	}

	// Merge openclaw.json
	baseCfg := map[string]any{}
	if raw, err := os.ReadFile(filepath.Join(baseStateDir, "openclaw.json")); err == nil {
		_ = json.Unmarshal(raw, &baseCfg)
	}
	mcpObj, _ := baseCfg["mcp"].(map[string]any)
	if mcpObj == nil {
		mcpObj = map[string]any{}
	}
	serversObj, _ := mcpObj["servers"].(map[string]any)
	if serversObj == nil {
		serversObj = map[string]any{}
	}
	for k, v := range mcpServersMap(overlay.pluginMCPs) {
		serversObj[k] = v
	}
	if len(serversObj) > 0 {
		mcpObj["servers"] = serversObj
	}
	baseCfg["mcp"] = mcpObj
	cfgBytes, err := json.MarshalIndent(baseCfg, "", "  ")
	if err != nil {
		return fmt.Errorf("avm: opencode marshal openclaw.json: %w", err)
	}
	cfgPath := filepath.Join(stateDir, "openclaw.json")
	if err := writeBoundaryFile(runDir, cfgPath, append(cfgBytes, '\n'), 0o600); err != nil {
		return fmt.Errorf("avm: opencode write openclaw.json: %w", err)
	}

	// Merge agent/AGENTS.md
	var baseInstr string
	if raw, err := os.ReadFile(filepath.Join(baseStateDir, "agent", "AGENTS.md")); err == nil {
		baseInstr = strings.TrimSpace(string(raw))
	}
	mergedInstr := baseInstr
	if overlay.mergedInstructions != "" {
		if mergedInstr != "" {
			mergedInstr += "\n\n" + overlay.mergedInstructions
		} else {
			mergedInstr = overlay.mergedInstructions
		}
	}
	if mergedInstr != "" {
		mergedInstr += "\n"
	}
	agentDir := filepath.Join(stateDir, "agent")
	if err := writeBoundaryFile(runDir, filepath.Join(agentDir, "AGENTS.md"), []byte(mergedInstr), 0o600); err != nil {
		return fmt.Errorf("avm: opencode write AGENTS.md: %w", err)
	}

	// Merge workspace/skills
	skillsDir := filepath.Join(stateDir, "workspace", "skills")
	if err := os.MkdirAll(skillsDir, 0o700); err != nil {
		return fmt.Errorf("avm: opencode create workspace/skills: %w", err)
	}
	if baseEntries, err := os.ReadDir(filepath.Join(baseStateDir, "workspace", "skills")); err == nil {
		for _, entry := range baseEntries {
			name := entry.Name()
			if !isSafeSkillName(name) {
				continue
			}
			if _, overridden := overlay.pluginSkillsByName[name]; overridden {
				continue
			}
			if err := os.Symlink(filepath.Join(baseStateDir, "workspace", "skills", name), filepath.Join(skillsDir, name)); err != nil {
				return fmt.Errorf("avm: opencode symlink base skill %q: %w", name, err)
			}
		}
	}
	for _, name := range overlay.pluginSkillNames {
		src := overlay.pluginSkillsByName[name]
		if err := materializeSingleSkill(ctx, runDir, src, filepath.Join(skillsDir, name)); err != nil {
			return fmt.Errorf("avm: opencode materialize plugin skill %q: %w", name, err)
		}
	}

	env["OPENCLAW_STATE_DIR"] = stateDir
	env["OPENCLAW_CONFIG_PATH"] = cfgPath
	env["OPENCLAW_AGENT_DIR"] = agentDir
	return nil
}

func materializeSingleSkill(ctx context.Context, rootBoundary string, src skillSource, dstSkillDir string) error {
	if err := fsutil.EnsureWithin(rootBoundary, dstSkillDir); err != nil {
		return err
	}
	desired := map[string]struct{}{}
	if src.Dir != "" {
		return copySkillDirAtomically(ctx, rootBoundary, src.Dir, dstSkillDir, desired)
	}
	return writeBoundaryFile(rootBoundary, filepath.Join(dstSkillDir, "SKILL.md"), src.InlineBody, 0o644)
}

func renderCodexInlineMCPTable(srv MCPServerSpec) (string, error) {
	obj := codexMCPServerObject(srv)
	inline, err := formatTOMLInlineValue(obj)
	if err != nil {
		return "", err
	}
	var check map[string]any
	if err := toml.Unmarshal([]byte("v = "+inline+"\n"), &check); err != nil {
		return "", fmt.Errorf("generated invalid inline TOML %q: %w", inline, err)
	}
	return inline, nil
}

func formatTOMLInlineValue(v any) (string, error) {
	switch tv := v.(type) {
	case string:
		return formatTOMLBasicString(tv), nil
	case bool:
		if tv {
			return "true", nil
		}
		return "false", nil
	case int:
		return strconv.Itoa(tv), nil
	case int8:
		return strconv.FormatInt(int64(tv), 10), nil
	case int16:
		return strconv.FormatInt(int64(tv), 10), nil
	case int32:
		return strconv.FormatInt(int64(tv), 10), nil
	case int64:
		return strconv.FormatInt(tv, 10), nil
	case uint:
		return strconv.FormatUint(uint64(tv), 10), nil
	case uint8:
		return strconv.FormatUint(uint64(tv), 10), nil
	case uint16:
		return strconv.FormatUint(uint64(tv), 10), nil
	case uint32:
		return strconv.FormatUint(uint64(tv), 10), nil
	case uint64:
		return strconv.FormatUint(tv, 10), nil
	case float32:
		f := float64(tv)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return "", errors.New("non-finite float in MCP config")
		}
		return strconv.FormatFloat(f, 'g', -1, 32), nil
	case float64:
		if math.IsNaN(tv) || math.IsInf(tv, 0) {
			return "", errors.New("non-finite float in MCP config")
		}
		return strconv.FormatFloat(tv, 'g', -1, 64), nil
	case json.Number:
		return tv.String(), nil
	case []string:
		parts := make([]string, 0, len(tv))
		for _, elem := range tv {
			parts = append(parts, formatTOMLBasicString(elem))
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	case []any:
		parts := make([]string, 0, len(tv))
		for _, elem := range tv {
			if elem == nil {
				return "", errors.New("nil element in TOML array")
			}
			formatted, err := formatTOMLInlineValue(elem)
			if err != nil {
				return "", err
			}
			parts = append(parts, formatted)
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	case map[string]string:
		keys := sortedMapKeys(tv)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, formatTOMLKey(k)+" = "+formatTOMLBasicString(tv[k]))
		}
		return "{" + strings.Join(parts, ", ") + "}", nil
	case map[string]any:
		keys := sortedMapKeys(tv)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			val := tv[k]
			if val == nil {
				continue
			}
			formatted, err := formatTOMLInlineValue(val)
			if err != nil {
				return "", err
			}
			parts = append(parts, formatTOMLKey(k)+" = "+formatted)
		}
		return "{" + strings.Join(parts, ", ") + "}", nil
	default:
		return "", fmt.Errorf("unsupported MCP config value type %T", v)
	}
}

func formatTOMLKey(k string) string {
	if k != "" && isTOMLBareKey(k) {
		return k
	}
	return formatTOMLBasicString(k)
}

func isTOMLBareKey(k string) bool {
	for _, r := range k {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func formatTOMLBasicString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func cloneStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneSortedStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, item := range in {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; !dup {
			seen[trimmed] = struct{}{}
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

func hasAddDirArg(args []string, dir string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--add-dir" && sameCleanPath(args[i+1], dir) {
			return true
		}
	}
	return false
}
