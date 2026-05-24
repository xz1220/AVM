package model

// PreferenceScope describes where a sticky AVM preference applies.
type PreferenceScope string

const (
	PreferenceScopeUser    PreferenceScope = "user"
	PreferenceScopeProject PreferenceScope = "project"
)

// Preferences is the on-disk AVM preferences document stored under
// $AVM_HOME. It intentionally stores project-scoped values by canonical
// project path instead of writing AVM state into the project directory.
type Preferences struct {
	Version        int                          `yaml:"version,omitempty" json:"version,omitempty"`
	ActiveProfile  string                       `yaml:"active_profile,omitempty" json:"active_profile,omitempty"`
	DefaultRuntime string                       `yaml:"default_runtime,omitempty" json:"default_runtime,omitempty"`
	DefaultDrift   DriftPolicy                  `yaml:"default_drift,omitempty" json:"default_drift,omitempty"`
	Profiles       map[string]ProfilePreference `yaml:"profiles,omitempty" json:"profiles,omitempty"`
	Projects       map[string]ProjectPreference `yaml:"projects,omitempty" json:"projects,omitempty"`
}

// ProfilePreference stores defaults for one profile.
type ProfilePreference struct {
	Runtime string      `yaml:"runtime,omitempty" json:"runtime,omitempty"`
	Drift   DriftPolicy `yaml:"drift,omitempty" json:"drift,omitempty"`
}

// ProjectPreference stores defaults that apply when AVM is invoked from
// a specific project path.
type ProjectPreference struct {
	ActiveProfile  string                       `yaml:"active_profile,omitempty" json:"active_profile,omitempty"`
	DefaultRuntime string                       `yaml:"default_runtime,omitempty" json:"default_runtime,omitempty"`
	DefaultDrift   DriftPolicy                  `yaml:"default_drift,omitempty" json:"default_drift,omitempty"`
	Profiles       map[string]ProfilePreference `yaml:"profiles,omitempty" json:"profiles,omitempty"`
}

// ResolutionSource tells callers why a value was selected.
type ResolutionSource string

const (
	ResolutionSourceCLI               ResolutionSource = "cli"
	ResolutionSourceProjectPreference ResolutionSource = "project_preferences"
	ResolutionSourceProjectProfile    ResolutionSource = "project_profile_preferences"
	ResolutionSourceProfilePreference ResolutionSource = "profile_preferences"
	ResolutionSourceUserPreference    ResolutionSource = "user_preferences"
	ResolutionSourceAgentDefault      ResolutionSource = "agent_default"
	ResolutionSourceSingleRuntime     ResolutionSource = "single_configured_runtime"
	ResolutionSourceSingleInstalled   ResolutionSource = "single_registered_runtime"
	ResolutionSourceDefault           ResolutionSource = "default"
)

// ResolvedValue is a value plus the source that selected it.
type ResolvedValue struct {
	Value  string           `json:"value"`
	Source ResolutionSource `json:"source"`
}

// RunIntent captures the user's raw run intent before sticky defaults
// are applied.
type RunIntent struct {
	Agent       string      `json:"agent,omitempty"`
	Runtime     string      `json:"runtime,omitempty"`
	DriftPolicy DriftPolicy `json:"drift_policy,omitempty"`
	ProjectPath string      `json:"project_path,omitempty"`
}

// RunResolution explains the resolved profile/runtime/drift values for
// a run request.
type RunResolution struct {
	Profile ResolvedValue `json:"profile"`
	Runtime ResolvedValue `json:"runtime"`
	Drift   ResolvedValue `json:"drift"`
}

// ResolvedRunRequest is the bridge between user intent and RunService.
type ResolvedRunRequest struct {
	Request    RunRequest    `json:"request"`
	Resolution RunResolution `json:"resolution"`
}

// UseProfileRequest updates sticky active-profile preferences.
type UseProfileRequest struct {
	Profile     string          `json:"profile"`
	Runtime     string          `json:"runtime,omitempty"`
	DriftPolicy DriftPolicy     `json:"drift_policy,omitempty"`
	Scope       PreferenceScope `json:"scope,omitempty"`
	ProjectPath string          `json:"project_path,omitempty"`
}

// UseResult describes the saved preference and the next run resolution
// when it can be computed.
type UseResult struct {
	ActiveProfile    string          `json:"active_profile"`
	Scope            PreferenceScope `json:"scope"`
	ProjectPath      string          `json:"project_path,omitempty"`
	Resolution       *RunResolution  `json:"resolution,omitempty"`
	SuggestedCommand string          `json:"suggested_command,omitempty"`
	Next             string          `json:"next,omitempty"`
}

// DefaultsField names a sticky default dimension.
type DefaultsField string

const (
	DefaultsFieldProfile DefaultsField = "profile"
	DefaultsFieldRuntime DefaultsField = "runtime"
	DefaultsFieldDrift   DefaultsField = "drift"
)

// SetDefaultRequest sets one sticky default value.
type SetDefaultRequest struct {
	Field       DefaultsField   `json:"field"`
	Value       string          `json:"value"`
	Profile     string          `json:"profile,omitempty"`
	Scope       PreferenceScope `json:"scope,omitempty"`
	ProjectPath string          `json:"project_path,omitempty"`
}

// UnsetDefaultRequest clears one sticky default value.
type UnsetDefaultRequest struct {
	Field       DefaultsField   `json:"field"`
	Profile     string          `json:"profile,omitempty"`
	Scope       PreferenceScope `json:"scope,omitempty"`
	ProjectPath string          `json:"project_path,omitempty"`
}

// PreferencesView is the JSON payload for `avm defaults`.
type PreferencesView struct {
	Path        string      `json:"path,omitempty"`
	ProjectPath string      `json:"project_path,omitempty"`
	Preferences Preferences `json:"preferences"`
}

// ExplainDefaultsRequest scopes `avm defaults explain`.
type ExplainDefaultsRequest struct {
	Profile     string      `json:"profile,omitempty"`
	Runtime     string      `json:"runtime,omitempty"`
	DriftPolicy DriftPolicy `json:"drift_policy,omitempty"`
	ProjectPath string      `json:"project_path,omitempty"`
}

// ResolutionExplanation is the JSON payload for `avm defaults explain`.
type ResolutionExplanation struct {
	Intent           RunIntent      `json:"intent"`
	Resolution       *RunResolution `json:"resolution,omitempty"`
	SuggestedCommand string         `json:"suggested_command,omitempty"`
}

// ListProfilesRequest scopes the daily `avm list` command.
type ListProfilesRequest struct {
	ProjectPath string `json:"project_path,omitempty"`
}

// ProfileListItem is the daily profile-list projection.
type ProfileListItem struct {
	Name          string           `json:"name"`
	Description   string           `json:"description,omitempty"`
	Active        bool             `json:"active,omitempty"`
	Runtime       string           `json:"runtime,omitempty"`
	RuntimeSource ResolutionSource `json:"runtime_source,omitempty"`
	DriftPolicy   DriftPolicy      `json:"drift_policy,omitempty"`
	DriftSource   ResolutionSource `json:"drift_source,omitempty"`
	SkillCount    int              `json:"skill_count"`
	RuntimeNeeded bool             `json:"runtime_needed,omitempty"`
}
