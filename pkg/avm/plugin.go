package avm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/xz1220/agent-vm/internal/infra/fsutil"
)

func isSafePluginName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") {
		return false
	}
	if strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, '\x00') {
		return false
	}
	return filepath.Base(name) == name
}

func isValidMCPServerName(name string) bool {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || trimmed != name {
		return false
	}
	if strings.ContainsAny(name, ".=/\\\x00 \t\r\n\"") {
		return false
	}
	return true
}

func sanitizePluginDirName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "avm-boundary"
	}
	var b strings.Builder
	lastHyphen := false
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-':
			b.WriteRune(r)
			lastHyphen = r == '-'
		default:
			if !lastHyphen && b.Len() > 0 {
				b.WriteByte('-')
				lastHyphen = true
			}
		}
	}
	out := strings.Trim(b.String(), "-.")
	if out == "" || !isSafePluginName(out) {
		return "avm-boundary"
	}
	return out
}

// LoadPluginDir loads an open-standard Agent Plugins 1.0 directory into a
// runtime-neutral [PluginSpec].
//
// It recognizes:
//   - Manifest: <dir>/plugin.json, falling back to <dir>/.claude-plugin/plugin.json
//   - MCP servers: <dir>/mcp.json (plus compatible <dir>/.mcp.json, <dir>/mcp_config.json,
//     or inline/relative mcpServers declared in plugin.json)
//   - Skills: <dir>/skills/ (or relative skill directories declared in plugin.json)
//   - Rules / instructions: <dir>/rules/*.md (AGENTS.md, GEMINI.md, and sorted *.md)
//
// All referenced files and subdirectories must remain strictly confined within dir.
func LoadPluginDir(dir string) (PluginSpec, error) {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return PluginSpec{}, errors.New("avm: empty plugin directory path")
	}
	absDir, err := filepath.Abs(trimmed)
	if err != nil {
		return PluginSpec{}, fmt.Errorf("avm: resolve plugin dir %q: %w", dir, err)
	}
	info, err := os.Stat(absDir)
	if err != nil {
		return PluginSpec{}, fmt.Errorf("avm: stat plugin dir %q: %w", absDir, err)
	}
	if !info.IsDir() {
		return PluginSpec{}, fmt.Errorf("avm: plugin path %q is not a directory", absDir)
	}
	realRoot := absDir
	if eval, err := filepath.EvalSymlinks(absDir); err == nil {
		realRoot = eval
	}

	manifestPath, manifestRaw, err := readPluginManifestBytes(absDir, realRoot)
	if err != nil {
		return PluginSpec{}, err
	}

	var manifest map[string]json.RawMessage
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return PluginSpec{}, fmt.Errorf("avm: parse plugin manifest %q: %w", manifestPath, err)
	}

	var name string
	if rawName, ok := manifest["name"]; ok && !isJSONNull(rawName) {
		if err := json.Unmarshal(rawName, &name); err != nil {
			return PluginSpec{}, fmt.Errorf("avm: plugin manifest %q field \"name\" must be a string: %w", manifestPath, err)
		}
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = filepath.Base(absDir)
	}
	if !isSafePluginName(name) {
		return PluginSpec{}, fmt.Errorf("avm: invalid plugin name %q in %q", name, manifestPath)
	}

	var description string
	if rawDesc, ok := manifest["description"]; ok && !isJSONNull(rawDesc) {
		if err := json.Unmarshal(rawDesc, &description); err != nil {
			return PluginSpec{}, fmt.Errorf("avm: plugin manifest %q field \"description\" must be a string: %w", manifestPath, err)
		}
		description = strings.TrimSpace(description)
	}

	var instructionSections []string
	if rawInstr, ok := manifest["instructions"]; ok && !isJSONNull(rawInstr) {
		var inlineInstr string
		if err := json.Unmarshal(rawInstr, &inlineInstr); err != nil {
			return PluginSpec{}, fmt.Errorf("avm: plugin manifest %q field \"instructions\" must be a string: %w", manifestPath, err)
		}
		if s := strings.TrimSpace(inlineInstr); s != "" {
			instructionSections = append(instructionSections, s)
		}
	}

	skillDirs, err := resolvePluginSkillDirs(absDir, realRoot, manifestPath, manifest["skills"])
	if err != nil {
		return PluginSpec{}, err
	}

	mcpByName := map[string]MCPServerSpec{}
	for _, candidate := range []string{
		filepath.Join(absDir, ".mcp.json"),
		filepath.Join(absDir, "mcp_config.json"),
		filepath.Join(absDir, "mcp.json"),
	} {
		parsed, err := parsePluginMCPFile(realRoot, candidate, true)
		if err != nil {
			return PluginSpec{}, err
		}
		for srvName, srv := range parsed {
			mcpByName[srvName] = srv
		}
	}

	if rawMCP, ok := manifest["mcpServers"]; ok && !isJSONNull(rawMCP) {
		inlineMCP, err := parseManifestMCPField(absDir, realRoot, manifestPath, rawMCP)
		if err != nil {
			return PluginSpec{}, err
		}
		for srvName, srv := range inlineMCP {
			mcpByName[srvName] = srv
		}
	}

	var mcpServers []MCPServerSpec
	if len(mcpByName) > 0 {
		names := sortedMapKeys(mcpByName)
		mcpServers = make([]MCPServerSpec, 0, len(names))
		for _, srvName := range names {
			mcpServers = append(mcpServers, mcpByName[srvName])
		}
	}

	ruleSections, err := readPluginRuleFiles(absDir, realRoot)
	if err != nil {
		return PluginSpec{}, err
	}
	instructionSections = append(instructionSections, ruleSections...)

	return PluginSpec{
		Name:         name,
		Description:  description,
		SkillDirs:    skillDirs,
		MCPServers:   mcpServers,
		Instructions: strings.Join(instructionSections, "\n\n"),
	}, nil
}

func isJSONNull(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func ensureResolvedWithinPlugin(realRoot, target string) (string, error) {
	if err := fsutil.EnsureWithin(realRoot, target); err != nil {
		// target might be under an un-evaluated parent symlink (e.g. /var -> /private/var on macOS);
		// evaluate existing ancestors before rejecting.
		evalTarget, evalErr := evalExistingPath(target)
		if evalErr != nil {
			return "", err
		}
		if err2 := fsutil.EnsureWithin(realRoot, evalTarget); err2 != nil {
			return "", err2
		}
		return evalTarget, nil
	}
	evalTarget, err := evalExistingPath(target)
	if err != nil {
		return "", err
	}
	if err := fsutil.EnsureWithin(realRoot, evalTarget); err != nil {
		return "", err
	}
	return evalTarget, nil
}

func evalExistingPath(target string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(target); err == nil {
		return resolved, nil
	}
	parent := filepath.Dir(target)
	if resolvedParent, err := filepath.EvalSymlinks(parent); err == nil {
		return filepath.Join(resolvedParent, filepath.Base(target)), nil
	}
	return filepath.Abs(target)
}

func readPluginManifestBytes(absDir, realRoot string) (string, []byte, error) {
	candidates := []string{
		filepath.Join(absDir, "plugin.json"),
		filepath.Join(absDir, ".claude-plugin", "plugin.json"),
	}
	for _, candidate := range candidates {
		st, err := os.Lstat(candidate)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return "", nil, fmt.Errorf("avm: stat plugin manifest %q: %w", candidate, err)
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return "", nil, fmt.Errorf("avm: plugin manifest %q must not be a symlink", candidate)
		}
		if !st.Mode().IsRegular() {
			return "", nil, fmt.Errorf("avm: plugin manifest %q is not a regular file", candidate)
		}
		resolved, err := ensureResolvedWithinPlugin(realRoot, candidate)
		if err != nil {
			return "", nil, fmt.Errorf("avm: plugin manifest %q escapes plugin dir: %w", candidate, err)
		}
		data, err := os.ReadFile(resolved)
		if err != nil {
			return "", nil, fmt.Errorf("avm: read plugin manifest %q: %w", candidate, err)
		}
		return candidate, data, nil
	}
	return "", nil, fmt.Errorf("avm: plugin manifest not found in %q (expected plugin.json or .claude-plugin/plugin.json)", absDir)
}

func resolvePluginSkillDirs(absDir, realRoot, manifestPath string, rawSkills json.RawMessage) ([]string, error) {
	if isJSONNull(rawSkills) {
		defaultSkills := filepath.Join(absDir, "skills")
		info, err := os.Stat(defaultSkills)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, nil
			}
			return nil, fmt.Errorf("avm: stat plugin skills dir %q: %w", defaultSkills, err)
		}
		if !info.IsDir() {
			return nil, nil
		}
		resolved, err := ensureResolvedWithinPlugin(realRoot, defaultSkills)
		if err != nil {
			return nil, fmt.Errorf("avm: plugin skills dir %q escapes plugin root: %w", defaultSkills, err)
		}
		_ = resolved
		return []string{filepath.Clean(defaultSkills)}, nil
	}

	var relPaths []string
	var single string
	if err := json.Unmarshal(rawSkills, &single); err == nil {
		relPaths = []string{single}
	} else if errSlice := json.Unmarshal(rawSkills, &relPaths); errSlice != nil {
		return nil, fmt.Errorf("avm: plugin manifest %q field \"skills\" must be a string or string array", manifestPath)
	}

	seen := map[string]struct{}{}
	var out []string
	for _, rel := range relPaths {
		rel = strings.TrimSpace(rel)
		if rel == "" {
			continue
		}
		if filepath.IsAbs(rel) {
			return nil, fmt.Errorf("avm: plugin manifest %q skill path %q must be relative", manifestPath, rel)
		}
		candidate := filepath.Join(absDir, rel)
		if _, err := ensureResolvedWithinPlugin(realRoot, candidate); err != nil {
			return nil, fmt.Errorf("avm: plugin manifest %q skill path %q escapes plugin dir: %w", manifestPath, rel, err)
		}
		info, err := os.Stat(candidate)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("avm: stat plugin skill path %q: %w", candidate, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("avm: plugin skill path %q is not a directory", candidate)
		}
		clean := filepath.Clean(candidate)
		if _, dup := seen[clean]; !dup {
			seen[clean] = struct{}{}
			out = append(out, clean)
		}
	}
	return out, nil
}

func parseManifestMCPField(absDir, realRoot, manifestPath string, raw json.RawMessage) (map[string]MCPServerSpec, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	switch trimmed[0] {
	case '"':
		var rel string
		if err := json.Unmarshal(trimmed, &rel); err != nil {
			return nil, fmt.Errorf("avm: parse mcpServers path in %q: %w", manifestPath, err)
		}
		return loadRelativePluginMCPFile(absDir, realRoot, manifestPath, rel)
	case '[':
		var rels []string
		if err := json.Unmarshal(trimmed, &rels); err != nil {
			return nil, fmt.Errorf("avm: parse mcpServers array in %q: %w", manifestPath, err)
		}
		merged := map[string]MCPServerSpec{}
		for _, rel := range rels {
			found, err := loadRelativePluginMCPFile(absDir, realRoot, manifestPath, rel)
			if err != nil {
				return nil, err
			}
			for k, v := range found {
				merged[k] = v
			}
		}
		return merged, nil
	case '{':
		return decodeMCPServersMap(manifestPath, trimmed)
	default:
		return nil, fmt.Errorf("avm: unsupported mcpServers value in %q", manifestPath)
	}
}

func loadRelativePluginMCPFile(absDir, realRoot, manifestPath, rel string) (map[string]MCPServerSpec, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return nil, nil
	}
	if filepath.IsAbs(rel) {
		return nil, fmt.Errorf("avm: mcpServers path %q in %q must be relative", rel, manifestPath)
	}
	target := filepath.Join(absDir, rel)
	return parsePluginMCPFile(realRoot, target, false)
}

func parsePluginMCPFile(realRoot, path string, optional bool) (map[string]MCPServerSpec, error) {
	st, err := os.Lstat(path)
	if err != nil {
		if optional && errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("avm: stat plugin MCP file %q: %w", path, err)
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("avm: plugin MCP file %q must not be a symlink", path)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("avm: plugin MCP file %q is not a regular file", path)
	}
	resolved, err := ensureResolvedWithinPlugin(realRoot, path)
	if err != nil {
		return nil, fmt.Errorf("avm: plugin MCP file %q escapes plugin dir: %w", path, err)
	}
	raw, err := os.ReadFile(resolved)
	if err != nil {
		return nil, fmt.Errorf("avm: read plugin MCP file %q: %w", path, err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("avm: parse plugin MCP file %q: %w", path, err)
	}
	if serversRaw, ok := top["mcpServers"]; ok {
		if isJSONNull(serversRaw) {
			return nil, nil
		}
		return decodeMCPServersMap(path, serversRaw)
	}
	if serversRaw, ok := top["servers"]; ok {
		if isJSONNull(serversRaw) {
			return nil, nil
		}
		return decodeMCPServersMap(path, serversRaw)
	}
	return nil, nil
}

func decodeMCPServersMap(sourcePath string, raw json.RawMessage) (map[string]MCPServerSpec, error) {
	var servers map[string]map[string]any
	if err := json.Unmarshal(raw, &servers); err != nil {
		return nil, fmt.Errorf("avm: parse mcpServers object in %q: %w", sourcePath, err)
	}
	if len(servers) == 0 {
		return nil, nil
	}
	out := make(map[string]MCPServerSpec, len(servers))
	for rawName, section := range servers {
		name := strings.TrimSpace(rawName)
		if !isValidMCPServerName(name) {
			return nil, fmt.Errorf("avm: invalid MCP server name %q in %q", rawName, sourcePath)
		}
		if section == nil {
			return nil, fmt.Errorf("avm: MCP server %q in %q has null config", name, sourcePath)
		}
		out[name] = sectionToMCPServerSpec(name, section)
	}
	return out, nil
}

func readPluginRuleFiles(absDir, realRoot string) ([]string, error) {
	rulesDir := filepath.Join(absDir, "rules")
	st, err := os.Lstat(rulesDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("avm: stat plugin rules dir %q: %w", rulesDir, err)
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("avm: plugin rules dir %q must not be a symlink", rulesDir)
	}
	if !st.IsDir() {
		return nil, nil
	}
	if _, err := ensureResolvedWithinPlugin(realRoot, rulesDir); err != nil {
		return nil, fmt.Errorf("avm: plugin rules dir %q escapes plugin dir: %w", rulesDir, err)
	}
	entries, err := os.ReadDir(rulesDir)
	if err != nil {
		return nil, fmt.Errorf("avm: read plugin rules dir %q: %w", rulesDir, err)
	}

	var priority []string
	var others []string
	byName := map[string]os.DirEntry{}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || entry.IsDir() {
			continue
		}
		if !strings.HasSuffix(strings.ToLower(name), ".md") {
			continue
		}
		byName[name] = entry
		switch name {
		case "AGENTS.md", "GEMINI.md":
		default:
			others = append(others, name)
		}
	}
	for _, p := range []string{"AGENTS.md", "GEMINI.md"} {
		if _, ok := byName[p]; ok {
			priority = append(priority, p)
		}
	}
	sort.Strings(others)
	ordered := append(priority, others...)

	var sections []string
	for _, name := range ordered {
		entry := byName[name]
		if entry.Type()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("avm: plugin rule file %q must not be a symlink", filepath.Join(rulesDir, name))
		}
		p := filepath.Join(rulesDir, name)
		resolved, err := ensureResolvedWithinPlugin(realRoot, p)
		if err != nil {
			return nil, fmt.Errorf("avm: plugin rule file %q escapes plugin dir: %w", p, err)
		}
		data, err := os.ReadFile(resolved)
		if err != nil {
			return nil, fmt.Errorf("avm: read plugin rule file %q: %w", p, err)
		}
		if body := strings.TrimSpace(string(data)); body != "" {
			sections = append(sections, body)
		}
	}
	return sections, nil
}
