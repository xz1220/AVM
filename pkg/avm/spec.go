package avm

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// Canonical runtime names recognized by AVM.
const (
	RuntimeCodex      = "codex"
	RuntimeClaudeCode = "claude-code"
	RuntimeOpenCode   = "opencode"
	RuntimeAGY        = "agy"
)

// Capability kinds recognized by CapabilityRef.
const (
	CapabilityKindSkill = "skill"
	CapabilityKindMCP   = "mcp"
)

// MappingStatus describes how an AgentSpec field is represented in a target
// runtime boundary.
type MappingStatus string

const (
	// MappingNative means the target runtime has a native slot or config file
	// for the field.
	MappingNative MappingStatus = "native"
	// MappingRenderedAsInstructions means the runtime has no native slot for
	// the field, so AVM concatenated it into the runtime's instructions file.
	MappingRenderedAsInstructions MappingStatus = "rendered_as_instructions"
	// MappingIgnored means the field is AVM-side metadata not written into the
	// runtime's native config.
	MappingIgnored MappingStatus = "ignored"
	// MappingUnsupported means the runtime cannot represent the field inside an
	// isolated boundary.
	MappingUnsupported MappingStatus = "unsupported"
)

// FieldMapping reports how a single AgentSpec field was mapped during
// Materialize.
type FieldMapping struct {
	Field  string        `yaml:"field"          json:"field"`
	Status MappingStatus `yaml:"status"         json:"status"`
	Note   string        `yaml:"note,omitempty" json:"note,omitempty"`
}

// AgentSpec is AVM's portable, runtime-neutral declarative specification for an
// Agent. It aligns with AVM's on-disk agent.yaml schema and adds fields for
// inheriting global runtime capabilities while allowing per-Agent divergence.
type AgentSpec struct {
	Identity       Identity        `yaml:"identity"                  json:"identity"`
	Instructions   Instructions    `yaml:"instructions,omitempty"    json:"instructions,omitempty"`
	InheritGlobal  bool            `yaml:"inherit_global,omitempty"  json:"inherit_global,omitempty"`
	Skills         []CapabilityRef `yaml:"skills,omitempty"          json:"skills,omitempty"`
	DisabledSkills []string        `yaml:"disabled_skills,omitempty" json:"disabled_skills,omitempty"`
	MCP            []CapabilityRef `yaml:"mcp,omitempty"             json:"mcp,omitempty"`
	MCPServers     []MCPServerSpec `yaml:"mcp_servers,omitempty"     json:"mcp_servers,omitempty"`
	DisabledMCP    []string        `yaml:"disabled_mcp,omitempty"    json:"disabled_mcp,omitempty"`
	Runtimes       []RuntimePref   `yaml:"runtimes,omitempty"        json:"runtimes,omitempty"`
}

// Identity is the user-facing identity of an Agent.
type Identity struct {
	Name        string `yaml:"name"                  json:"name"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	Role        string `yaml:"role,omitempty"        json:"role,omitempty"`
}

// Instructions captures system/developer instructions and referenced files.
// Relative paths in Files are resolved against MaterializeOptions.AgentDir.
type Instructions struct {
	System string   `yaml:"system,omitempty" json:"system,omitempty"`
	Files  []string `yaml:"files,omitempty"  json:"files,omitempty"`
	Inline string   `yaml:"inline,omitempty" json:"inline,omitempty"`
}

// CapabilityRef references a capability stored in an AVM capability store.
type CapabilityRef struct {
	ID   string `yaml:"id"   json:"id"`
	Kind string `yaml:"kind" json:"kind"`
}

// MCPServerSpec declaratively configures an MCP server directly inside
// agent.yaml without requiring a prior interactive capability bootstrap.
// When an MCPServerSpec shares a Name with an inherited global MCP server, the
// inline spec overrides the inherited definition.
type MCPServerSpec struct {
	Name    string            `yaml:"name"              json:"name"`
	Command string            `yaml:"command,omitempty" json:"command,omitempty"`
	Args    []string          `yaml:"args,omitempty"    json:"args,omitempty"`
	Env     map[string]string `yaml:"env,omitempty"     json:"env,omitempty"`
	Extra   map[string]any    `yaml:"extra,omitempty"   json:"extra,omitempty"`
}

// PluginSpec declaratively represents an open-standard Agent Plugins 1.0 bundle
// (plugin.json + mcp.json + skills/ + optional rules/instructions).
type PluginSpec struct {
	Name         string          `yaml:"name"                   json:"name"`
	Description  string          `yaml:"description,omitempty"  json:"description,omitempty"`
	SkillDirs    []string        `yaml:"skill_dirs,omitempty"   json:"skill_dirs,omitempty"`
	MCPServers   []MCPServerSpec `yaml:"mcp_servers,omitempty"  json:"mcp_servers,omitempty"`
	Instructions string          `yaml:"instructions,omitempty" json:"instructions,omitempty"`
}

// RuntimePref expresses which runtimes an Agent prefers together with optional
// per-runtime model and reasoning effort hints.
type RuntimePref struct {
	Runtime string `yaml:"runtime"           json:"runtime"`
	Model   string `yaml:"model,omitempty"   json:"model,omitempty"`
	Effort  string `yaml:"effort,omitempty"  json:"effort,omitempty"`
	Default bool   `yaml:"default,omitempty" json:"default,omitempty"`
}

// NormalizeRuntime canonicalizes a runtime name or alias.
// For example, "claude" and "claude_code" normalize to "claude-code".
// Unknown non-empty names are returned trimmed and lowercased.
func NormalizeRuntime(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case RuntimeCodex:
		return RuntimeCodex
	case RuntimeClaudeCode, "claude", "claude_code":
		return RuntimeClaudeCode
	case RuntimeOpenCode, "openclaw":
		return RuntimeOpenCode
	case RuntimeAGY, "antigravity":
		return RuntimeAGY
	default:
		return strings.ToLower(strings.TrimSpace(name))
	}
}

// LoadAgentFile reads a YAML Agent specification file from path and parses it
// into an AgentSpec.
func LoadAgentFile(path string) (AgentSpec, error) {
	if strings.TrimSpace(path) == "" {
		return AgentSpec{}, errors.New("avm: empty agent file path")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return AgentSpec{}, fmt.Errorf("avm: read agent file %q: %w", path, err)
	}
	spec, err := ParseAgentYAML(data)
	if err != nil {
		return AgentSpec{}, fmt.Errorf("avm: parse agent file %q: %w", path, err)
	}
	return spec, nil
}

// ParseAgentYAML unmarshals YAML bytes into an AgentSpec.
func ParseAgentYAML(data []byte) (AgentSpec, error) {
	var spec AgentSpec
	if err := yaml.Unmarshal(data, &spec); err != nil {
		return AgentSpec{}, fmt.Errorf("avm: unmarshal agent yaml: %w", err)
	}
	return spec, nil
}

// MarshalAgentYAML serializes an AgentSpec into YAML bytes.
func MarshalAgentYAML(spec AgentSpec) ([]byte, error) {
	data, err := yaml.Marshal(spec)
	if err != nil {
		return nil, fmt.Errorf("avm: marshal agent yaml: %w", err)
	}
	return data, nil
}

// DefaultRuntime returns the canonical name of the AgentSpec's preferred
// runtime: the unique entry marked Default, or the sole entry when only one
// runtime is configured. It returns "" if ambiguous or none are configured.
func (s AgentSpec) DefaultRuntime() string {
	if len(s.Runtimes) == 0 {
		return ""
	}
	if len(s.Runtimes) == 1 {
		return NormalizeRuntime(s.Runtimes[0].Runtime)
	}
	var chosen string
	count := 0
	for _, pref := range s.Runtimes {
		if pref.Default {
			chosen = NormalizeRuntime(pref.Runtime)
			count++
		}
	}
	if count == 1 {
		return chosen
	}
	return ""
}

// PreferenceFor returns the RuntimePref matching runtimeName (after
// normalization), if present in AgentSpec.Runtimes.
func (s AgentSpec) PreferenceFor(runtimeName string) (RuntimePref, bool) {
	want := NormalizeRuntime(runtimeName)
	for _, pref := range s.Runtimes {
		if NormalizeRuntime(pref.Runtime) == want {
			return pref, true
		}
	}
	return RuntimePref{}, false
}
