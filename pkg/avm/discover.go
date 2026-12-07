package avm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/xz1220/agent-vm/internal/app/model"
	"github.com/xz1220/agent-vm/internal/infra/capstore"
	"github.com/xz1220/agent-vm/internal/runtime"
)

type skillSource struct {
	Name       string
	Dir        string
	InlineBody []byte
	Origin     string
}

func isSafeSkillName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") {
		return false
	}
	if strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, '\x00') {
		return false
	}
	return filepath.Base(name) == name
}

func resolveDirPath(path string) (string, bool) {
	if strings.TrimSpace(path) == "" {
		return "", false
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return "", false
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved, true
	}
	return filepath.Clean(path), true
}

func hasSkillManifest(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, "SKILL.md"))
	return err == nil && info.Mode().IsRegular()
}

// scanSkillRoot scans either a single skill directory (<root>/SKILL.md) or a
// directory containing skill subdirectories (<root>/<name>/SKILL.md). Symlinks
// pointing to skill directories are followed. Strictly read-only.
func scanSkillRoot(root, origin string) []skillSource {
	resolvedRoot, ok := resolveDirPath(root)
	if !ok {
		return nil
	}
	if hasSkillManifest(resolvedRoot) {
		name := filepath.Base(filepath.Clean(root))
		if !isSafeSkillName(name) {
			return nil
		}
		return []skillSource{{
			Name:   name,
			Dir:    resolvedRoot,
			Origin: origin,
		}}
	}

	entries, err := os.ReadDir(resolvedRoot)
	if err != nil {
		return nil
	}
	var out []skillSource
	for _, entry := range entries {
		name := entry.Name()
		if !isSafeSkillName(name) {
			continue
		}
		entryDir, ok := resolveDirPath(filepath.Join(resolvedRoot, name))
		if !ok || !hasSkillManifest(entryDir) {
			continue
		}
		out = append(out, skillSource{
			Name:   name,
			Dir:    entryDir,
			Origin: origin,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// scanClaudePluginSkills scans <pluginsRoot>/<plugin>/skills/<name>/SKILL.md.
// Strictly read-only.
func scanClaudePluginSkills(pluginsRoot, origin string) []skillSource {
	resolvedRoot, ok := resolveDirPath(pluginsRoot)
	if !ok {
		return nil
	}
	entries, err := os.ReadDir(resolvedRoot)
	if err != nil {
		return nil
	}
	var out []skillSource
	for _, entry := range entries {
		name := entry.Name()
		if name == "" || strings.HasPrefix(name, ".") {
			continue
		}
		pluginDir, ok := resolveDirPath(filepath.Join(resolvedRoot, name))
		if !ok {
			continue
		}
		out = append(out, scanSkillRoot(filepath.Join(pluginDir, "skills"), origin)...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name == out[j].Name {
			return out[i].Dir < out[j].Dir
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func sameCleanPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	aa, err := filepath.Abs(a)
	if err != nil {
		aa = filepath.Clean(a)
	}
	bb, err := filepath.Abs(b)
	if err != nil {
		bb = filepath.Clean(b)
	}
	return aa == bb
}

func pathIsInside(child, parent string) bool {
	if child == "" || parent == "" {
		return false
	}
	c, err := filepath.EvalSymlinks(child)
	if err != nil {
		c, _ = filepath.Abs(child)
	}
	p, err := filepath.EvalSymlinks(parent)
	if err != nil {
		p, _ = filepath.Abs(parent)
	}
	rel, err := filepath.Rel(p, c)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// discoverGlobalSkills performs a strictly read-only scan of global skill
// locations for the target runtime. Earlier roots have lower precedence; later
// roots override earlier ones on name collision.
func discoverGlobalSkills(rt, userHome string, allowAmbientEnv bool, boundaryDir string) []skillSource {
	var out []skillSource
	addRoot := func(dir string) {
		if dir == "" || pathIsInside(dir, boundaryDir) {
			return
		}
		out = append(out, scanSkillRoot(dir, "global")...)
	}
	addClaudePlugins := func(dir string) {
		if dir == "" || pathIsInside(dir, boundaryDir) {
			return
		}
		out = append(out, scanClaudePluginSkills(dir, "global")...)
	}

	switch rt {
	case RuntimeCodex:
		if userHome != "" {
			addRoot(filepath.Join(userHome, ".agents", "skills"))
			addRoot(filepath.Join(userHome, ".codex", "skills"))
		}
		if allowAmbientEnv {
			if envHome := strings.TrimSpace(os.Getenv("CODEX_HOME")); envHome != "" && !sameCleanPath(envHome, boundaryDir) {
				addRoot(filepath.Join(envHome, "skills"))
			}
		}
	case RuntimeClaudeCode:
		if userHome != "" {
			addClaudePlugins(filepath.Join(userHome, ".claude", "plugins"))
			addRoot(filepath.Join(userHome, ".claude", "skills"))
		}
		if allowAmbientEnv {
			if envDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); envDir != "" && !sameCleanPath(envDir, boundaryDir) {
				addClaudePlugins(filepath.Join(envDir, "plugins"))
				addRoot(filepath.Join(envDir, "skills"))
			}
		}
	case RuntimeOpenCode:
		if userHome != "" {
			addRoot(filepath.Join(userHome, ".agents", "skills"))
			addRoot(filepath.Join(userHome, ".openclaw", "workspace", "skills"))
		}
		if allowAmbientEnv {
			if envDir := strings.TrimSpace(os.Getenv("OPENCLAW_STATE_DIR")); envDir != "" && !sameCleanPath(envDir, boundaryDir) {
				addRoot(filepath.Join(envDir, "workspace", "skills"))
			}
		}
	case RuntimeAGY:
		if userHome != "" {
			addRoot(filepath.Join(userHome, ".agents", "skills"))
			addRoot(filepath.Join(userHome, ".gemini", "config", "skills"))
			addRoot(filepath.Join(userHome, ".gemini", "antigravity", "skills"))
		}
	}
	return out
}

// discoverGlobalMCP performs a strictly read-only scan of global MCP server
// configurations for the target runtime.
func discoverGlobalMCP(rt, userHome string, allowAmbientEnv bool, boundaryDir string) (map[string]MCPServerSpec, []string) {
	merged := map[string]MCPServerSpec{}
	var warnings []string

	merge := func(found map[string]MCPServerSpec, warn string) {
		if warn != "" {
			warnings = append(warnings, warn)
		}
		for name, spec := range found {
			merged[name] = cloneMCPServerSpec(spec)
		}
	}

	switch rt {
	case RuntimeCodex:
		if userHome != "" {
			p := filepath.Join(userHome, ".codex", "config.toml")
			if !pathIsInside(p, boundaryDir) {
				merge(parseCodexConfigMCP(p))
			}
		}
		if allowAmbientEnv {
			if envHome := strings.TrimSpace(os.Getenv("CODEX_HOME")); envHome != "" && !sameCleanPath(envHome, boundaryDir) {
				p := filepath.Join(envHome, "config.toml")
				if !pathIsInside(p, boundaryDir) {
					merge(parseCodexConfigMCP(p))
				}
			}
		}
	case RuntimeClaudeCode:
		var paths []string
		if userHome != "" {
			paths = append(paths,
				filepath.Join(userHome, ".claude", "managed-settings.json"),
				filepath.Join(userHome, ".claude", "settings.json"),
				filepath.Join(userHome, ".claude.json"),
			)
		}
		if allowAmbientEnv {
			if envDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); envDir != "" && !sameCleanPath(envDir, boundaryDir) {
				paths = append(paths,
					filepath.Join(envDir, "managed-settings.json"),
					filepath.Join(envDir, "settings.json"),
					filepath.Join(envDir, ".claude.json"),
				)
			}
		}
		for _, p := range paths {
			if pathIsInside(p, boundaryDir) {
				continue
			}
			merge(parseJSONMCPServers(p, false))
		}
	case RuntimeOpenCode:
		var paths []string
		if userHome != "" {
			paths = append(paths, filepath.Join(userHome, ".openclaw", "openclaw.json"))
		}
		if allowAmbientEnv {
			if envDir := strings.TrimSpace(os.Getenv("OPENCLAW_STATE_DIR")); envDir != "" && !sameCleanPath(envDir, boundaryDir) {
				paths = append(paths, filepath.Join(envDir, "openclaw.json"))
			}
		}
		for _, p := range paths {
			if pathIsInside(p, boundaryDir) {
				continue
			}
			merge(parseJSONMCPServers(p, true))
		}
	case RuntimeAGY:
		if userHome != "" {
			for _, p := range []string{
				filepath.Join(userHome, ".gemini", "antigravity", "mcp_config.json"),
				filepath.Join(userHome, ".gemini", "config", "mcp_config.json"),
			} {
				if !pathIsInside(p, boundaryDir) {
					merge(parseJSONMCPServers(p, false))
				}
			}
		}
	}

	return merged, warnings
}

func parseCodexConfigMCP(path string) (map[string]MCPServerSpec, string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ""
		}
		return nil, fmt.Sprintf("could not read global codex config %q: %v", path, err)
	}
	var doc struct {
		MCPServers map[string]map[string]any `toml:"mcp_servers"`
	}
	if err := toml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Sprintf("could not parse global codex config %q: %v", path, err)
	}
	if len(doc.MCPServers) == 0 {
		return nil, ""
	}
	out := make(map[string]MCPServerSpec, len(doc.MCPServers))
	for name, section := range doc.MCPServers {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		out[name] = sectionToMCPServerSpec(name, section)
	}
	return out, ""
}

func parseJSONMCPServers(path string, nestedMCP bool) (map[string]MCPServerSpec, string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ""
		}
		return nil, fmt.Sprintf("could not read global config %q: %v", path, err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Sprintf("could not parse global config %q: %v", path, err)
	}
	var serversRaw json.RawMessage
	var ok bool
	if nestedMCP {
		mcpRaw, exists := top["mcp"]
		if !exists {
			return nil, ""
		}
		var mcpObj map[string]json.RawMessage
		if err := json.Unmarshal(mcpRaw, &mcpObj); err != nil {
			return nil, fmt.Sprintf("could not parse mcp section in %q: %v", path, err)
		}
		serversRaw, ok = mcpObj["servers"]
	} else {
		serversRaw, ok = top["mcpServers"]
	}
	if !ok || len(serversRaw) == 0 {
		return nil, ""
	}
	var servers map[string]map[string]any
	if err := json.Unmarshal(serversRaw, &servers); err != nil {
		return nil, fmt.Sprintf("could not parse mcp servers in %q: %v", path, err)
	}
	if len(servers) == 0 {
		return nil, ""
	}
	out := make(map[string]MCPServerSpec, len(servers))
	for name, section := range servers {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		out[name] = sectionToMCPServerSpec(name, section)
	}
	return out, ""
}

func sectionToMCPServerSpec(name string, section map[string]any) MCPServerSpec {
	spec := MCPServerSpec{Name: name}
	extra := map[string]any{}
	for k, v := range section {
		switch k {
		case "command":
			if s, ok := v.(string); ok {
				spec.Command = s
			} else if v != nil {
				extra[k] = v
			}
		case "args":
			if arr := anyToStringSlice(v); arr != nil {
				spec.Args = arr
			} else if v != nil {
				extra[k] = v
			}
		case "env":
			if m := anyToStringMap(v); m != nil {
				spec.Env = m
			} else if v != nil {
				extra[k] = v
			}
		default:
			extra[k] = v
		}
	}
	if len(extra) > 0 {
		spec.Extra = extra
	}
	return spec
}

func anyToStringSlice(v any) []string {
	switch tv := v.(type) {
	case []string:
		out := make([]string, len(tv))
		copy(out, tv)
		return out
	case []any:
		out := make([]string, 0, len(tv))
		for _, elem := range tv {
			s, ok := elem.(string)
			if !ok {
				return nil
			}
			out = append(out, s)
		}
		return out
	default:
		return nil
	}
}

func anyToStringMap(v any) map[string]string {
	switch tv := v.(type) {
	case map[string]string:
		out := make(map[string]string, len(tv))
		for k, val := range tv {
			out[k] = val
		}
		return out
	case map[string]any:
		out := make(map[string]string, len(tv))
		for k, val := range tv {
			s, ok := val.(string)
			if !ok {
				return nil
			}
			out[k] = s
		}
		return out
	default:
		return nil
	}
}

func cloneMCPServerSpec(spec MCPServerSpec) MCPServerSpec {
	out := MCPServerSpec{
		Name:    strings.TrimSpace(spec.Name),
		Command: spec.Command,
	}
	if len(spec.Args) > 0 {
		out.Args = append([]string(nil), spec.Args...)
	}
	if len(spec.Env) > 0 {
		out.Env = make(map[string]string, len(spec.Env))
		for k, v := range spec.Env {
			out.Env[k] = v
		}
	}
	if len(spec.Extra) > 0 {
		out.Extra = make(map[string]any, len(spec.Extra))
		for k, v := range spec.Extra {
			out.Extra[k] = v
		}
	}
	return out
}

func resolveCapstoreDir(userHome string, allowAmbientEnv bool) string {
	if allowAmbientEnv {
		if root := strings.TrimSpace(os.Getenv("AVM_HOME")); root != "" {
			return filepath.Join(root, "capabilities")
		}
	}
	if userHome != "" {
		return filepath.Join(userHome, ".avm", "capabilities")
	}
	return ""
}

// resolveCapstoreSkills reads explicit AgentSpec.Skills refs from the local AVM
// capability store (strictly read-only). Missing entries become warnings rather
// than failing standalone Materialize calls that do not use capstore.
func resolveCapstoreSkills(refs []CapabilityRef, userHome string, allowAmbientEnv bool) ([]skillSource, []string) {
	if len(refs) == 0 {
		return nil, nil
	}
	capsDir := resolveCapstoreDir(userHome, allowAmbientEnv)
	if capsDir == "" {
		return nil, []string{"capstore directory unavailable for declared skill capability refs"}
	}
	store := capstore.New(capsDir)
	var out []skillSource
	var warnings []string
	for _, ref := range refs {
		if strings.TrimSpace(ref.ID) == "" {
			continue
		}
		rec, err := store.Get(model.CapabilityID(ref.ID))
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("could not resolve skill capability %q from capstore: %v", ref.ID, err))
			continue
		}
		if !isSafeSkillName(rec.Name) {
			warnings = append(warnings, fmt.Sprintf("skipped skill capability %q with unsafe name %q", ref.ID, rec.Name))
			continue
		}
		body, err := store.ReadPayload(model.CapabilityID(ref.ID))
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("could not read skill capability %q payload: %v", ref.ID, err))
			continue
		}
		out = append(out, skillSource{
			Name:       rec.Name,
			InlineBody: body,
			Origin:     "capstore",
		})
	}
	return out, warnings
}

// resolveCapstoreMCP reads explicit AgentSpec.MCP refs from the local AVM
// capability store (strictly read-only).
func resolveCapstoreMCP(refs []CapabilityRef, userHome string, allowAmbientEnv bool) ([]MCPServerSpec, []string) {
	if len(refs) == 0 {
		return nil, nil
	}
	capsDir := resolveCapstoreDir(userHome, allowAmbientEnv)
	if capsDir == "" {
		return nil, []string{"capstore directory unavailable for declared MCP capability refs"}
	}
	store := capstore.New(capsDir)
	var out []MCPServerSpec
	var warnings []string
	for _, ref := range refs {
		if strings.TrimSpace(ref.ID) == "" {
			continue
		}
		rec, err := store.Get(model.CapabilityID(ref.ID))
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("could not resolve MCP capability %q from capstore: %v", ref.ID, err))
			continue
		}
		body, err := store.ReadPayload(model.CapabilityID(ref.ID))
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("could not read MCP capability %q payload: %v", ref.ID, err))
			continue
		}
		var cfg runtime.MCPConfigV1
		if err := json.Unmarshal(body, &cfg); err != nil {
			warnings = append(warnings, fmt.Sprintf("could not parse MCP capability %q payload: %v", ref.ID, err))
			continue
		}
		name := strings.TrimSpace(rec.Name)
		if name == "" {
			name = strings.TrimSpace(cfg.Name)
		}
		if name == "" {
			continue
		}
		out = append(out, MCPServerSpec{
			Name:    name,
			Command: cfg.Command,
			Args:    cfg.Args,
			Env:     cfg.Env,
			Extra:   cfg.Extra,
		})
	}
	return out, warnings
}
