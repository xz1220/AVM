// Package agy implements the Antigravity (agy) RuntimeDriver. It maps
// AVM Agent semantics into a per-Agent boundary directory containing a native
// .agents/plugins/<agent>/ bundle (plugin.json, mcp_config.json, skills/, and
// rules/AGENTS.md) mounted via --add-dir without injecting synthetic
// environment variables that agy does not recognize.
package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/xz1220/agent-vm/internal/app/model"
	"github.com/xz1220/agent-vm/internal/infra/capstore"
	"github.com/xz1220/agent-vm/internal/runtime"
)

// Name is the canonical Registry key for this driver.
const Name = "agy"

// Driver is the AGY runtime adapter.
type Driver struct {
	Caps capstore.Store
}

// New returns an AGY driver bound to the given capability store.
func New(caps capstore.Store) *Driver {
	return &Driver{Caps: caps}
}

// Name reports the canonical registry key.
func (d *Driver) Name() string { return Name }

// Facts probes the agy binary and reports static capabilities and risks.
func (d *Driver) Facts(ctx context.Context) (runtime.Facts, error) {
	bin, err := exec.LookPath("agy")
	if err != nil {
		return runtime.Facts{Name: Name, Available: false}, nil
	}
	version := probeVersion(ctx, bin)
	return runtime.Facts{
		Name:       Name,
		Available:  true,
		BinaryPath: bin,
		Version:    version,
		Capabilities: []string{
			"instructions",
			"skills",
			"mcp",
			"plugins",
		},
		Risks: []runtime.Risk{
			{
				Code:    "agy.no-boundary-env",
				Message: "agy does not provide a boundary home environment variable; AVM materializes .agents/plugins/<agent>/ under the boundary directory and mounts it via --add-dir without injecting synthetic env vars.",
			},
		},
	}, nil
}

// DiscoverGlobal scans user-level skill directories and global MCP configs visible to agy.
func (d *Driver) DiscoverGlobal(ctx context.Context) ([]model.GlobalCapability, error) {
	out := []model.GlobalCapability{}
	hd, err := os.UserHomeDir()
	if err != nil || hd == "" {
		return out, nil
	}
	seen := map[string]struct{}{}
	add := func(items []model.GlobalCapability) {
		for _, item := range items {
			key := string(item.Kind) + "\x00" + item.Name + "\x00" + item.Path
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, item)
		}
	}

	roots := []string{
		filepath.Join(hd, ".agents", "skills"),
		filepath.Join(hd, ".gemini", "config", "skills"),
		filepath.Join(hd, ".gemini", "antigravity", "skills"),
	}
	for _, root := range roots {
		add(scanSkillDir(root))
	}

	// Scan current global MCP config first, then legacy antigravity path.
	for _, mcpPath := range []string{
		filepath.Join(hd, ".gemini", "config", "mcp_config.json"),
		filepath.Join(hd, ".gemini", "antigravity", "mcp_config.json"),
	} {
		add(scanMCPFromConfig(mcpPath))
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		if out[i].Name == out[j].Name {
			return out[i].Path < out[j].Path
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// ExportGlobal materializes a single global skill or MCP capability into AVM canonical bytes.
func (d *Driver) ExportGlobal(ctx context.Context, kind model.CapabilityKind, name string) (runtime.Exported, error) {
	if name == "" {
		return runtime.Exported{}, errors.New("agy: empty capability name")
	}
	candidates, err := d.DiscoverGlobal(ctx)
	if err != nil {
		return runtime.Exported{}, err
	}
	var match *model.GlobalCapability
	for i := range candidates {
		if candidates[i].Kind == kind && candidates[i].Name == name {
			match = &candidates[i]
			break
		}
	}
	if match == nil {
		return runtime.Exported{}, runtime.ErrGlobalCapabilityNotFound
	}

	switch kind {
	case model.CapabilityKindSkill:
		manifest := filepath.Join(match.Path, "SKILL.md")
		f, err := os.Open(manifest)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return runtime.Exported{}, runtime.ErrGlobalCapabilityNotFound
			}
			return runtime.Exported{}, fmt.Errorf("agy: open SKILL.md: %w", err)
		}
		return runtime.Exported{
			Capability: *match,
			Format:     model.PayloadFormatSkillMD,
			Content:    f,
			Filename:   "SKILL.md",
		}, nil
	case model.CapabilityKindMCP:
		raw, err := os.ReadFile(match.Path)
		if err != nil {
			return runtime.Exported{}, fmt.Errorf("agy: read mcp_config.json: %w", err)
		}
		cfg, err := extractAGYMCP(raw, name)
		if err != nil {
			return runtime.Exported{}, err
		}
		buf, err := json.MarshalIndent(cfg, "", "  ")
		if err != nil {
			return runtime.Exported{}, err
		}
		return runtime.Exported{
			Capability: *match,
			Format:     model.PayloadFormatMCPConfigV1,
			Content:    io.NopCloser(bytes.NewReader(buf)),
			Filename:   "mcp.json",
		}, nil
	default:
		return runtime.Exported{}, runtime.ErrGlobalCapabilityNotFound
	}
}

// Plan renders the Agent into native AGY plugin boundary files under
// .agents/plugins/<agent>/ (plugin.json, rules/AGENTS.md, mcp_config.json,
// and skills/<name>/SKILL.md) and reports per-field mapping statuses.
func (d *Driver) Plan(ctx context.Context, agent *model.Agent) (*runtime.Plan, error) {
	if agent == nil {
		return nil, errors.New("agy: nil agent")
	}
	if err := agent.Validate(); err != nil {
		return nil, fmt.Errorf("agy: %w", err)
	}
	bnd, err := d.Boundary(ctx, agent)
	if err != nil {
		return nil, err
	}

	mcps, err := d.resolveMCPServers(agent.MCP, agent.MCPServers)
	if err != nil {
		return nil, err
	}

	pluginDir := filepath.Join(bnd.StateDir, ".agents", "plugins", agent.Identity.Name)
	plan := &runtime.Plan{}

	manifestBytes, err := renderPluginManifestJSON(agent.Identity.Name, agent.Identity.Description)
	if err != nil {
		return nil, fmt.Errorf("agy: render plugin.json: %w", err)
	}
	plan.Files = append(plan.Files, runtime.ManagedFile{
		Path:     filepath.Join(pluginDir, "plugin.json"),
		Mode:     0o600,
		Contents: manifestBytes,
	})

	plan.Files = append(plan.Files, runtime.ManagedFile{
		Path:     filepath.Join(pluginDir, "rules", "AGENTS.md"),
		Mode:     0o600,
		Contents: []byte(renderInstructions(agent)),
	})

	mcpBytes, err := renderMCPConfigJSON(mcps)
	if err != nil {
		return nil, fmt.Errorf("agy: render mcp_config.json: %w", err)
	}
	plan.Files = append(plan.Files, runtime.ManagedFile{
		Path:     filepath.Join(pluginDir, "mcp_config.json"),
		Mode:     0o600,
		Contents: mcpBytes,
	})

	skillsRoot := filepath.Join(pluginDir, "skills")
	skillFiles, explicitSkillNames, err := d.materializeSkills(skillsRoot, agent.Skills)
	if err != nil {
		return nil, err
	}
	plan.Files = append(plan.Files, skillFiles...)

	sharedSkillFiles, err := runtime.ProfileSharedSkillFiles(agent.Identity.Name, skillsRoot, explicitSkillNames)
	if err != nil {
		return nil, fmt.Errorf("agy: profile shared skills: %w", err)
	}
	plan.Files = append(plan.Files, sharedSkillFiles...)

	plan.Mappings = append(plan.Mappings,
		runtime.FieldMapping{
			Field:  "identity.name",
			Status: model.MappingNative,
			Note:   "rendered into plugin.json and rules/AGENTS.md heading",
		},
		runtime.FieldMapping{
			Field:  "identity.description",
			Status: model.MappingNative,
			Note:   "rendered into plugin.json description and rules/AGENTS.md preface",
		},
	)
	if agent.Identity.Role != "" {
		plan.Mappings = append(plan.Mappings, runtime.FieldMapping{
			Field:  "identity.role",
			Status: model.MappingRenderedAsInstructions,
			Note:   "agy has no native role slot; role text concatenated into rules/AGENTS.md.",
		})
	}
	plan.Mappings = append(plan.Mappings, runtime.FieldMapping{
		Field:  "instructions",
		Status: model.MappingNative,
		Note:   "written to <boundary>/.agents/plugins/<agent>/rules/AGENTS.md",
	})
	if len(agent.Skills) > 0 || len(sharedSkillFiles) > 0 {
		plan.Mappings = append(plan.Mappings, runtime.FieldMapping{
			Field:  "skills",
			Status: model.MappingNative,
			Note:   "materialized under <boundary>/.agents/plugins/<agent>/skills/<name>/SKILL.md.",
		})
	}
	if len(agent.MCP) > 0 || len(agent.MCPServers) > 0 {
		plan.Mappings = append(plan.Mappings, runtime.FieldMapping{
			Field:  "mcp",
			Status: model.MappingNative,
			Note:   "rendered into <boundary>/.agents/plugins/<agent>/mcp_config.json mcpServers.",
		})
	}
	if len(agent.Runtimes) > 0 {
		plan.Mappings = append(plan.Mappings, runtime.FieldMapping{
			Field:  "runtimes",
			Status: model.MappingIgnored,
			Note:   "AVM-side preference; never written into agy boundary files.",
		})
	}

	plan.Warnings = append(plan.Warnings, model.Warning{
		Code:    "agy.no-boundary-env",
		Message: "agy does not expose a boundary home environment variable; boundary is mounted via --add-dir without synthetic env vars.",
	})

	return plan, nil
}

type resolvedMCP struct {
	Name string
	Spec model.MCPServerSpec
}

func (d *Driver) resolveMCPServers(refs []model.CapabilityRef, inline []model.MCPServerSpec) ([]resolvedMCP, error) {
	byName := map[string]model.MCPServerSpec{}
	if len(refs) > 0 {
		if d.Caps == nil {
			return nil, errors.New("agy: capability store not configured")
		}
		seenRefs := map[string]struct{}{}
		for _, ref := range refs {
			rec, err := d.Caps.Get(ref.ID)
			if err != nil {
				return nil, fmt.Errorf("agy: mcp %s: %w", ref.ID, err)
			}
			if _, dup := seenRefs[rec.Name]; dup {
				return nil, fmt.Errorf("agy: agent has multiple MCPs named %q; pick one", rec.Name)
			}
			seenRefs[rec.Name] = struct{}{}
			body, err := d.Caps.ReadPayload(ref.ID)
			if err != nil {
				return nil, fmt.Errorf("agy: read mcp %s payload: %w", ref.ID, err)
			}
			var cfg runtime.MCPConfigV1
			if err := json.Unmarshal(body, &cfg); err != nil {
				return nil, fmt.Errorf("agy: parse mcp_config_v1 for %s: %w", rec.Name, err)
			}
			name := rec.Name
			if name == "" {
				name = cfg.Name
			}
			byName[name] = model.MCPServerSpec{
				Name:    name,
				Command: cfg.Command,
				Args:    cfg.Args,
				Env:     cfg.Env,
				Extra:   cfg.Extra,
			}
		}
	}
	for i, srv := range inline {
		name := strings.TrimSpace(srv.Name)
		if name == "" {
			return nil, fmt.Errorf("agy: mcp_servers[%d] has empty name", i)
		}
		srvCopy := srv
		srvCopy.Name = name
		byName[name] = srvCopy
	}
	if len(byName) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]resolvedMCP, 0, len(names))
	for _, name := range names {
		out = append(out, resolvedMCP{Name: name, Spec: byName[name]})
	}
	return out, nil
}

func renderPluginManifestJSON(name, description string) ([]byte, error) {
	doc := struct {
		Name        string `json:"name"`
		Version     string `json:"version"`
		Description string `json:"description,omitempty"`
	}{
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

func renderMCPConfigJSON(mcps []resolvedMCP) ([]byte, error) {
	servers := make(map[string]map[string]any, len(mcps))
	for _, item := range mcps {
		obj := map[string]any{}
		for k, v := range item.Spec.Extra {
			if k == "type" {
				continue
			}
			obj[k] = v
		}
		if _, hasHeaders := obj["headers"]; !hasHeaders {
			if hdrs, hasHTTPHeaders := obj["http_headers"]; hasHTTPHeaders {
				obj["headers"] = hdrs
				delete(obj, "http_headers")
			}
		}
		if item.Spec.Command != "" {
			obj["command"] = item.Spec.Command
		}
		if len(item.Spec.Args) > 0 {
			obj["args"] = append([]string(nil), item.Spec.Args...)
		}
		if len(item.Spec.Env) > 0 {
			envCopy := make(map[string]string, len(item.Spec.Env))
			for k, v := range item.Spec.Env {
				envCopy[k] = v
			}
			obj["env"] = envCopy
		}
		servers[item.Name] = obj
	}
	body, err := json.MarshalIndent(map[string]any{"mcpServers": servers}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

func (d *Driver) materializeSkills(skillsRoot string, refs []model.CapabilityRef) ([]runtime.ManagedFile, map[string]struct{}, error) {
	seen := map[string]struct{}{}
	if len(refs) == 0 {
		return nil, seen, nil
	}
	if d.Caps == nil {
		return nil, seen, errors.New("agy: capability store not configured")
	}
	out := make([]runtime.ManagedFile, 0, len(refs))
	for _, ref := range refs {
		rec, err := d.Caps.Get(ref.ID)
		if err != nil {
			return nil, seen, fmt.Errorf("agy: skill %s: %w", ref.ID, err)
		}
		if _, dup := seen[rec.Name]; dup {
			return nil, seen, fmt.Errorf("agy: agent has multiple skills named %q; pick one", rec.Name)
		}
		seen[rec.Name] = struct{}{}
		body, err := d.Caps.ReadPayload(ref.ID)
		if err != nil {
			return nil, seen, fmt.Errorf("agy: read skill %s payload: %w", ref.ID, err)
		}
		out = append(out, runtime.ManagedFile{
			Path:     filepath.Join(skillsRoot, rec.Name, "SKILL.md"),
			Mode:     0o644,
			Contents: body,
		})
	}
	return out, seen, nil
}

// Boundary returns the per-Agent AGY boundary directory without synthetic env vars.
func (d *Driver) Boundary(ctx context.Context, agent *model.Agent) (runtime.Boundary, error) {
	if agent == nil {
		return runtime.Boundary{}, errors.New("agy: nil agent")
	}
	if agent.Identity.Name == "" {
		return runtime.Boundary{}, errors.New("agy: agent identity.name required")
	}
	root, err := runtime.BoundaryStateDir(Name, agent.Identity.Name)
	if err != nil {
		return runtime.Boundary{}, err
	}
	return runtime.Boundary{
		StateDir: root,
		Env:      map[string]string{},
		SkillRoots: []runtime.SkillRoot{
			{Path: filepath.Join(root, ".agents", "plugins", agent.Identity.Name, "skills")},
		},
	}, nil
}

// LaunchSpec describes how to spawn agy with --add-dir pointing to the Agent boundary.
func (d *Driver) LaunchSpec(ctx context.Context, agent *model.Agent, plan *runtime.Plan, opts runtime.LaunchOptions) (runtime.LaunchSpec, error) {
	facts, err := d.Facts(ctx)
	if err != nil {
		return runtime.LaunchSpec{}, err
	}
	if !facts.Available {
		return runtime.LaunchSpec{}, fmt.Errorf("agy: %w", runtime.ErrBinaryNotAvailable)
	}
	bnd, err := d.Boundary(ctx, agent)
	if err != nil {
		return runtime.LaunchSpec{}, err
	}
	return runtime.LaunchSpec{
		Bin:     facts.BinaryPath,
		Args:    []string{"--add-dir", bnd.StateDir},
		Env:     map[string]string{},
		Workdir: opts.ProjectDir,
		Stdin:   true,
	}, nil
}

func scanSkillDir(root string) []model.GlobalCapability {
	out := []model.GlobalCapability{}
	entries, err := os.ReadDir(root)
	if err != nil {
		return out
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		skillDir := filepath.Join(root, name)
		info, err := os.Stat(skillDir)
		if err != nil || !info.IsDir() {
			continue
		}
		manifest := filepath.Join(skillDir, "SKILL.md")
		if _, err := os.Stat(manifest); err != nil {
			continue
		}
		out = append(out, model.GlobalCapability{
			Runtime: Name,
			Kind:    model.CapabilityKindSkill,
			Name:    name,
			Path:    skillDir,
			Version: readSkillVersion(manifest),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func scanMCPFromConfig(path string) []model.GlobalCapability {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var top struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &top); err != nil || len(top.MCPServers) == 0 {
		return nil
	}
	out := make([]model.GlobalCapability, 0, len(top.MCPServers))
	for name := range top.MCPServers {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			continue
		}
		out = append(out, model.GlobalCapability{
			Runtime: Name,
			Kind:    model.CapabilityKindMCP,
			Name:    trimmed,
			Path:    path,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func extractAGYMCP(raw []byte, name string) (runtime.MCPConfigV1, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return runtime.MCPConfigV1{}, fmt.Errorf("agy: parse mcp_config.json: %w", err)
	}
	serversRaw, ok := top["mcpServers"]
	if !ok {
		return runtime.MCPConfigV1{}, runtime.ErrGlobalCapabilityNotFound
	}
	var servers map[string]map[string]any
	if err := json.Unmarshal(serversRaw, &servers); err != nil {
		return runtime.MCPConfigV1{}, fmt.Errorf("agy: parse mcpServers: %w", err)
	}
	section, ok := servers[name]
	if !ok {
		return runtime.MCPConfigV1{}, runtime.ErrGlobalCapabilityNotFound
	}
	out := runtime.MCPConfigV1{Kind: string(model.CapabilityKindMCP), Name: name}
	extra := map[string]any{}
	for k, v := range section {
		switch k {
		case "command":
			if s, ok := v.(string); ok {
				out.Command = s
			} else if v != nil {
				extra[k] = v
			}
		case "args":
			if a := jsonSliceToStrings(v); a != nil {
				out.Args = a
			} else if v != nil {
				extra[k] = v
			}
		case "env":
			if m := jsonMapToStrings(v); m != nil {
				out.Env = m
			} else if v != nil {
				extra[k] = v
			}
		default:
			extra[k] = v
		}
	}
	if len(extra) > 0 {
		out.Extra = extra
	}
	return out, nil
}

func jsonSliceToStrings(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, e := range arr {
		s, ok := e.(string)
		if !ok {
			return nil
		}
		out = append(out, s)
	}
	return out
}

func jsonMapToStrings(v any) map[string]string {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, val := range m {
		s, ok := val.(string)
		if !ok {
			return nil
		}
		out[k] = s
	}
	return out
}

func readSkillVersion(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if len(b) < 4 || string(b[:3]) != "---" {
		return ""
	}
	rest := string(b[3:])
	end := strings.Index(rest, "\n---")
	if end < 0 {
		end = len(rest)
	}
	for _, line := range strings.Split(rest[:end], "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "version:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "version:"))
		}
	}
	return ""
}

func renderInstructions(a *model.Agent) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", a.Identity.Name)
	if a.Identity.Description != "" {
		fmt.Fprintf(&b, "%s\n\n", a.Identity.Description)
	}
	if a.Identity.Role != "" {
		fmt.Fprintf(&b, "Role: %s\n\n", a.Identity.Role)
	}
	if a.Instructions.System != "" {
		b.WriteString(a.Instructions.System)
		b.WriteString("\n\n")
	}
	if a.Instructions.Inline != "" {
		b.WriteString(a.Instructions.Inline)
		b.WriteString("\n\n")
	}
	for _, f := range a.Instructions.Files {
		fmt.Fprintf(&b, "<!-- include: %s -->\n", f)
	}
	return b.String()
}

func probeVersion(ctx context.Context, bin string) string {
	if ctx == nil {
		ctx = context.Background()
	}
	subCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(subCtx, bin, "--version")
	cmd.Stdin = nil
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
