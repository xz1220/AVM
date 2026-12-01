// Package agy implements the Antigravity (agy) RuntimeDriver. It maps
// AVM Agent semantics into a per-Agent boundary directory containing
// AGENTS.md and skills/<name>/SKILL.md without injecting synthetic
// environment variables that agy does not recognize.
package agy

import (
	"context"
	"errors"
	"fmt"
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
		},
		Risks: []runtime.Risk{
			{
				Code:    "agy.no-boundary-env",
				Message: "agy does not provide a boundary home environment variable; AVM materializes AGENTS.md and skills under the boundary directory without injecting synthetic env vars.",
			},
			{
				Code:    "agy.mcp-unsupported",
				Message: "agy does not support boundary-scoped MCP server injection; declared MCP servers are reported as unsupported.",
			},
		},
	}, nil
}

// DiscoverGlobal scans user-level skill directories visible to agy.
func (d *Driver) DiscoverGlobal(ctx context.Context) ([]model.GlobalCapability, error) {
	out := []model.GlobalCapability{}
	hd, err := os.UserHomeDir()
	if err != nil || hd == "" {
		return out, nil
	}
	seen := map[string]struct{}{}
	roots := []string{
		filepath.Join(hd, ".agents", "skills"),
		filepath.Join(hd, ".gemini", "config", "skills"),
		filepath.Join(hd, ".gemini", "antigravity", "skills"),
	}
	for _, root := range roots {
		for _, item := range scanSkillDir(root) {
			key := string(item.Kind) + "\x00" + item.Name + "\x00" + item.Path
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, item)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name == out[j].Name {
			return out[i].Path < out[j].Path
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// ExportGlobal materializes a single global skill capability into AVM canonical bytes.
func (d *Driver) ExportGlobal(ctx context.Context, kind model.CapabilityKind, name string) (runtime.Exported, error) {
	if name == "" {
		return runtime.Exported{}, errors.New("agy: empty capability name")
	}
	if kind != model.CapabilityKindSkill {
		return runtime.Exported{}, runtime.ErrGlobalCapabilityNotFound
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
}

// Plan renders the Agent into AGY boundary files (AGENTS.md and skills/<name>/SKILL.md)
// and reports honest per-field mapping statuses.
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

	plan := &runtime.Plan{}

	plan.Files = append(plan.Files, runtime.ManagedFile{
		Path:     filepath.Join(bnd.StateDir, "AGENTS.md"),
		Mode:     0o600,
		Contents: []byte(renderInstructions(agent)),
	})

	skillsRoot := filepath.Join(bnd.StateDir, "skills")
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
			Note:   "rendered into AGENTS.md heading",
		},
		runtime.FieldMapping{
			Field:  "identity.description",
			Status: model.MappingNative,
			Note:   "rendered into AGENTS.md preface",
		},
	)
	if agent.Identity.Role != "" {
		plan.Mappings = append(plan.Mappings, runtime.FieldMapping{
			Field:  "identity.role",
			Status: model.MappingRenderedAsInstructions,
			Note:   "agy has no native role slot; role text concatenated into AGENTS.md.",
		})
	}
	plan.Mappings = append(plan.Mappings, runtime.FieldMapping{
		Field:  "instructions",
		Status: model.MappingNative,
		Note:   "written to <boundary>/AGENTS.md",
	})
	if len(agent.Skills) > 0 || len(sharedSkillFiles) > 0 {
		plan.Mappings = append(plan.Mappings, runtime.FieldMapping{
			Field:  "skills",
			Status: model.MappingNative,
			Note:   "materialized under <boundary>/skills/<name>/SKILL.md.",
		})
	}
	if len(agent.MCP) > 0 || len(agent.MCPServers) > 0 {
		plan.Mappings = append(plan.Mappings, runtime.FieldMapping{
			Field:  "mcp",
			Status: model.MappingUnsupported,
			Note:   "agy does not support boundary-scoped MCP injection via environment variables.",
		})
		plan.Warnings = append(plan.Warnings, model.Warning{
			Code:    "agy.mcp-unsupported",
			Message: "agy does not support isolated boundary MCP configuration; declared MCP servers are not written into the boundary.",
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
		Message: "agy does not expose a boundary home environment variable; no synthetic env vars are set.",
	})

	return plan, nil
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
			{Path: filepath.Join(root, "skills")},
		},
	}, nil
}

// LaunchSpec describes how to spawn agy without injecting nonexistent env vars.
func (d *Driver) LaunchSpec(ctx context.Context, agent *model.Agent, plan *runtime.Plan, opts runtime.LaunchOptions) (runtime.LaunchSpec, error) {
	facts, err := d.Facts(ctx)
	if err != nil {
		return runtime.LaunchSpec{}, err
	}
	if !facts.Available {
		return runtime.LaunchSpec{}, fmt.Errorf("agy: %w", runtime.ErrBinaryNotAvailable)
	}
	if _, err := d.Boundary(ctx, agent); err != nil {
		return runtime.LaunchSpec{}, err
	}
	return runtime.LaunchSpec{
		Bin:     facts.BinaryPath,
		Args:    []string{},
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
