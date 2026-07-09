package service

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"

	"github.com/xz1220/agent-vm/internal/app/model"
	"github.com/xz1220/agent-vm/internal/infra/agentstore"
	"github.com/xz1220/agent-vm/internal/infra/prefstore"
	"github.com/xz1220/agent-vm/internal/runtime"
)

// PreferenceService owns sticky defaults and run-intent resolution.
type PreferenceService interface {
	Use(ctx context.Context, req model.UseProfileRequest) (*model.UseResult, error)
	View(ctx context.Context, projectPath string) (*model.PreferencesView, error)
	SetDefault(ctx context.Context, req model.SetDefaultRequest) (*model.PreferencesView, error)
	UnsetDefault(ctx context.Context, req model.UnsetDefaultRequest) (*model.PreferencesView, error)
	Explain(ctx context.Context, req model.ExplainDefaultsRequest) (*model.ResolutionExplanation, error)
	ResolveRun(ctx context.Context, intent model.RunIntent) (*model.ResolvedRunRequest, error)
	ListProfiles(ctx context.Context, req model.ListProfilesRequest) ([]model.ProfileListItem, error)
}

// PreferenceManager is the default PreferenceService.
type PreferenceManager struct {
	Repo     agentstore.Repository
	Runtimes runtime.Registry
	Store    prefstore.Store
}

func NewPreferences(repo agentstore.Repository, registry runtime.Registry, store prefstore.Store) *PreferenceManager {
	return &PreferenceManager{Repo: repo, Runtimes: registry, Store: store}
}

func (s *PreferenceManager) Use(ctx context.Context, req model.UseProfileRequest) (*model.UseResult, error) {
	if req.Profile == "" {
		return nil, MissingInputError("profile", "pass a profile name")
	}
	if err := s.ensureAgent(req.Profile); err != nil {
		return nil, err
	}
	scope, err := normalizeScope(req.Scope)
	if err != nil {
		return nil, err
	}
	if req.Runtime != "" {
		if err := s.ensureRuntime(req.Runtime); err != nil {
			return nil, err
		}
	}
	if err := validateDrift(req.DriftPolicy); err != nil {
		return nil, err
	}
	projectPath, err := canonicalProjectPath(req.ProjectPath)
	if err != nil {
		return nil, err
	}
	if err := requireProjectPath(scope, projectPath); err != nil {
		return nil, err
	}
	if err := s.updatePreferences(func(prefs *model.Preferences) error {
		switch scope {
		case model.PreferenceScopeProject:
			project := projectPreference(prefs, projectPath)
			project.ActiveProfile = req.Profile
			if req.Runtime != "" || req.DriftPolicy != "" {
				pp := project.Profiles[req.Profile]
				if req.Runtime != "" {
					pp.Runtime = req.Runtime
				}
				if req.DriftPolicy != "" {
					pp.Drift = req.DriftPolicy
				}
				project.Profiles[req.Profile] = pp
			}
			prefs.Projects[projectPath] = project
		default:
			prefs.ActiveProfile = req.Profile
			if req.Runtime != "" || req.DriftPolicy != "" {
				pp := prefs.Profiles[req.Profile]
				if req.Runtime != "" {
					pp.Runtime = req.Runtime
				}
				if req.DriftPolicy != "" {
					pp.Drift = req.DriftPolicy
				}
				prefs.Profiles[req.Profile] = pp
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}

	result := &model.UseResult{
		ActiveProfile: req.Profile,
		Scope:         scope,
		ProjectPath:   projectPath,
		Next:          "avm run",
	}
	resolved, err := s.ResolveRun(ctx, model.RunIntent{Agent: req.Profile, ProjectPath: projectPath})
	if err == nil {
		result.Resolution = &resolved.Resolution
		return result, nil
	}
	se := AsError(err)
	if se == nil {
		return nil, err
	}
	if cmd, _ := se.Details["suggested_command"].(string); cmd != "" {
		result.SuggestedCommand = cmd
	}
	return result, nil
}

func (s *PreferenceManager) View(ctx context.Context, projectPath string) (*model.PreferencesView, error) {
	_ = ctx
	prefs, err := s.load()
	if err != nil {
		return nil, err
	}
	projectPath, err = canonicalProjectPath(projectPath)
	if err != nil {
		return nil, err
	}
	return &model.PreferencesView{
		Path:        s.storePath(),
		ProjectPath: projectPath,
		Preferences: *prefs,
	}, nil
}

func (s *PreferenceManager) SetDefault(ctx context.Context, req model.SetDefaultRequest) (*model.PreferencesView, error) {
	scope, err := normalizeScope(req.Scope)
	if err != nil {
		return nil, err
	}
	if req.Value == "" {
		return nil, MissingInputError("value", "pass the default value")
	}
	projectPath, err := canonicalProjectPath(req.ProjectPath)
	if err != nil {
		return nil, err
	}
	if err := requireProjectPath(scope, projectPath); err != nil {
		return nil, err
	}
	if req.Profile != "" {
		if err := s.ensureAgent(req.Profile); err != nil {
			return nil, err
		}
	}
	if err := s.updatePreferences(func(prefs *model.Preferences) error {
		switch req.Field {
		case model.DefaultsFieldProfile:
			if req.Profile != "" {
				return NewError(CodeValidation,
					"--profile is not valid when setting the active profile",
					map[string]any{"field": string(req.Field)})
			}
			if err := s.ensureAgent(req.Value); err != nil {
				return err
			}
			setActiveProfile(prefs, scope, projectPath, req.Value)
		case model.DefaultsFieldRuntime:
			if err := s.ensureRuntime(req.Value); err != nil {
				return err
			}
			setRuntimePreference(prefs, scope, projectPath, req.Profile, req.Value)
		case model.DefaultsFieldDrift:
			policy := model.DriftPolicy(req.Value)
			if err := validateDrift(policy); err != nil {
				return err
			}
			setDriftPreference(prefs, scope, projectPath, req.Profile, policy)
		default:
			return unknownDefaultField(req.Field)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return s.View(ctx, projectPath)
}

func (s *PreferenceManager) UnsetDefault(ctx context.Context, req model.UnsetDefaultRequest) (*model.PreferencesView, error) {
	scope, err := normalizeScope(req.Scope)
	if err != nil {
		return nil, err
	}
	projectPath, err := canonicalProjectPath(req.ProjectPath)
	if err != nil {
		return nil, err
	}
	if err := requireProjectPath(scope, projectPath); err != nil {
		return nil, err
	}
	if req.Profile != "" {
		if err := s.ensureAgent(req.Profile); err != nil {
			return nil, err
		}
	}
	if err := s.updatePreferences(func(prefs *model.Preferences) error {
		switch req.Field {
		case model.DefaultsFieldProfile:
			setActiveProfile(prefs, scope, projectPath, "")
		case model.DefaultsFieldRuntime:
			setRuntimePreference(prefs, scope, projectPath, req.Profile, "")
		case model.DefaultsFieldDrift:
			setDriftPreference(prefs, scope, projectPath, req.Profile, "")
		default:
			return unknownDefaultField(req.Field)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return s.View(ctx, projectPath)
}

func (s *PreferenceManager) Explain(ctx context.Context, req model.ExplainDefaultsRequest) (*model.ResolutionExplanation, error) {
	intent := model.RunIntent{
		Agent:       req.Profile,
		Runtime:     req.Runtime,
		DriftPolicy: req.DriftPolicy,
		ProjectPath: req.ProjectPath,
	}
	out := &model.ResolutionExplanation{Intent: intent}
	resolved, err := s.ResolveRun(ctx, intent)
	if err == nil {
		out.Resolution = &resolved.Resolution
		return out, nil
	}
	se := AsError(err)
	if se == nil {
		return nil, err
	}
	if cmd, _ := se.Details["suggested_command"].(string); cmd != "" {
		out.SuggestedCommand = cmd
		return out, nil
	}
	return nil, err
}

func (s *PreferenceManager) ResolveRun(ctx context.Context, intent model.RunIntent) (*model.ResolvedRunRequest, error) {
	_ = ctx
	prefs, err := s.load()
	if err != nil {
		return nil, err
	}
	projectPath, err := canonicalProjectPath(intent.ProjectPath)
	if err != nil {
		return nil, err
	}
	project := prefs.Projects[projectPath]

	profile, profileSource, err := s.resolveProfile(intent.Agent, prefs, project)
	if err != nil {
		return nil, err
	}
	agent, err := s.getAgent(profile)
	if err != nil {
		return nil, err
	}
	runtimeName, runtimeSource, err := s.resolveRuntime(intent.Runtime, prefs, project, profile, agent)
	if err != nil {
		return nil, err
	}
	drift, driftSource, err := resolveDrift(intent.DriftPolicy, prefs, project, profile)
	if err != nil {
		return nil, err
	}
	return &model.ResolvedRunRequest{
		Request: model.RunRequest{
			Agent:       profile,
			Runtime:     runtimeName,
			DriftPolicy: drift,
			ProjectPath: projectPath,
		},
		Resolution: model.RunResolution{
			Profile: model.ResolvedValue{Value: profile, Source: profileSource},
			Runtime: model.ResolvedValue{Value: runtimeName, Source: runtimeSource},
			Drift:   model.ResolvedValue{Value: string(drift), Source: driftSource},
		},
	}, nil
}

func (s *PreferenceManager) ListProfiles(ctx context.Context, req model.ListProfilesRequest) ([]model.ProfileListItem, error) {
	_ = ctx
	if s.Repo == nil {
		return nil, errors.New("preferences: missing repository")
	}
	summaries, err := s.Repo.List()
	if err != nil {
		return nil, WrapError(CodeIOFailure, err, "list agents: "+err.Error(), nil)
	}
	prefs, err := s.load()
	if err != nil {
		return nil, err
	}
	projectPath, err := canonicalProjectPath(req.ProjectPath)
	if err != nil {
		return nil, err
	}
	project := prefs.Projects[projectPath]
	active, _, _ := s.resolveProfile("", prefs, project)

	items := make([]model.ProfileListItem, 0, len(summaries))
	for _, summary := range summaries {
		agent, err := s.getAgent(summary.Name)
		if err != nil {
			return nil, err
		}
		item := model.ProfileListItem{
			Name:        summary.Name,
			Description: summary.Description,
			Active:      summary.Name == active,
			SkillCount:  countProfileSkills(agent),
		}
		if rt, src, err := s.resolveRuntime("", prefs, project, summary.Name, agent); err == nil {
			item.Runtime = rt
			item.RuntimeSource = src
		} else if se := AsError(err); se != nil && (se.Code == CodeRuntimeAmbiguous || se.Code == CodeRuntimeMissing) {
			item.RuntimeNeeded = true
		} else {
			return nil, err
		}
		if drift, src, err := resolveDrift("", prefs, project, summary.Name); err == nil {
			item.DriftPolicy = drift
			item.DriftSource = src
		} else {
			return nil, err
		}
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return items, nil
}

func (s *PreferenceManager) resolveProfile(explicit string, prefs *model.Preferences, project model.ProjectPreference) (string, model.ResolutionSource, error) {
	if explicit != "" {
		if err := s.ensureAgent(explicit); err != nil {
			return "", "", err
		}
		return explicit, model.ResolutionSourceCLI, nil
	}
	if project.ActiveProfile != "" {
		if err := s.ensureAgent(project.ActiveProfile); err != nil {
			return "", "", err
		}
		return project.ActiveProfile, model.ResolutionSourceProjectPreference, nil
	}
	if prefs.ActiveProfile != "" {
		if err := s.ensureAgent(prefs.ActiveProfile); err != nil {
			return "", "", err
		}
		return prefs.ActiveProfile, model.ResolutionSourceUserPreference, nil
	}
	return "", "", NewError(CodeMissingInput,
		"missing required input: profile; pass a profile or choose one with avm use",
		map[string]any{
			"field":             "profile",
			"hint":              "pass a profile or choose one with avm use",
			"suggested_command": "avm use <profile>",
		})
}

func (s *PreferenceManager) resolveRuntime(explicit string, prefs *model.Preferences, project model.ProjectPreference, profile string, agent *model.Agent) (string, model.ResolutionSource, error) {
	if explicit != "" {
		return s.selectRuntime(explicit, model.ResolutionSourceCLI)
	}
	if pp, ok := project.Profiles[profile]; ok && pp.Runtime != "" {
		return s.selectRuntime(pp.Runtime, model.ResolutionSourceProjectProfile)
	}
	if project.DefaultRuntime != "" {
		return s.selectRuntime(project.DefaultRuntime, model.ResolutionSourceProjectPreference)
	}
	if pp, ok := prefs.Profiles[profile]; ok && pp.Runtime != "" {
		return s.selectRuntime(pp.Runtime, model.ResolutionSourceProfilePreference)
	}
	if prefs.DefaultRuntime != "" {
		return s.selectRuntime(prefs.DefaultRuntime, model.ResolutionSourceUserPreference)
	}
	var def string
	count := 0
	for _, pref := range agent.Runtimes {
		if pref.Default {
			def = pref.Runtime
			count++
		}
	}
	if count == 1 {
		return s.selectRuntime(def, model.ResolutionSourceAgentDefault)
	}
	if len(agent.Runtimes) == 1 {
		return s.selectRuntime(agent.Runtimes[0].Runtime, model.ResolutionSourceSingleRuntime)
	}
	if len(agent.Runtimes) == 0 {
		registered := registeredRuntimeNames(s.Runtimes)
		if len(registered) == 1 {
			return s.selectRuntime(registered[0], model.ResolutionSourceSingleInstalled)
		}
		return "", "", NewError(CodeRuntimeMissing,
			fmt.Sprintf("agent %q has no runtimes configured; choose one with avm use", profile),
			map[string]any{
				"agent":             profile,
				"suggested_command": fmt.Sprintf("avm use %s --runtime <runtime>", profile),
			})
	}
	options := make([]string, 0, len(agent.Runtimes))
	for _, pref := range agent.Runtimes {
		options = append(options, pref.Runtime)
	}
	sort.Strings(options)
	suggested := fmt.Sprintf("avm use %s --runtime %s", profile, options[0])
	return "", "", NewError(CodeRuntimeAmbiguous,
		fmt.Sprintf("agent %q has multiple runtimes; choose one with %s", profile, suggested),
		map[string]any{
			"agent":             profile,
			"runtimes":          options,
			"suggested_command": suggested,
		})
}

func (s *PreferenceManager) selectRuntime(name string, source model.ResolutionSource) (string, model.ResolutionSource, error) {
	if err := s.ensureRuntime(name); err != nil {
		return "", "", err
	}
	return name, source, nil
}

func resolveDrift(explicit model.DriftPolicy, prefs *model.Preferences, project model.ProjectPreference, profile string) (model.DriftPolicy, model.ResolutionSource, error) {
	if explicit != "" {
		if err := validateDrift(explicit); err != nil {
			return "", "", err
		}
		return explicit, model.ResolutionSourceCLI, nil
	}
	if pp, ok := project.Profiles[profile]; ok && pp.Drift != "" {
		return pp.Drift, model.ResolutionSourceProjectProfile, nil
	}
	if project.DefaultDrift != "" {
		return project.DefaultDrift, model.ResolutionSourceProjectPreference, nil
	}
	if pp, ok := prefs.Profiles[profile]; ok && pp.Drift != "" {
		return pp.Drift, model.ResolutionSourceProfilePreference, nil
	}
	if prefs.DefaultDrift != "" {
		return prefs.DefaultDrift, model.ResolutionSourceUserPreference, nil
	}
	return model.DriftAsk, model.ResolutionSourceDefault, nil
}

func (s *PreferenceManager) load() (*model.Preferences, error) {
	if s.Store == nil {
		return &model.Preferences{Version: 1, Profiles: map[string]model.ProfilePreference{}, Projects: map[string]model.ProjectPreference{}}, nil
	}
	prefs, err := s.Store.Load()
	if err != nil {
		return nil, WrapError(CodeIOFailure, err, "load preferences: "+err.Error(), nil)
	}
	ensurePreferenceMaps(prefs)
	return prefs, nil
}

func (s *PreferenceManager) updatePreferences(mutate func(*model.Preferences) error) error {
	if s.Store == nil {
		prefs := &model.Preferences{Version: 1, Profiles: map[string]model.ProfilePreference{}, Projects: map[string]model.ProjectPreference{}}
		ensurePreferenceMaps(prefs)
		return mutate(prefs)
	}
	var mutateErr error
	err := s.Store.Update(func(prefs *model.Preferences) error {
		ensurePreferenceMaps(prefs)
		mutateErr = mutate(prefs)
		if mutateErr != nil {
			return mutateErr
		}
		ensurePreferenceMaps(prefs)
		return nil
	})
	if err == nil {
		return nil
	}
	if mutateErr != nil && errors.Is(err, mutateErr) {
		return err
	}
	var updateErr *prefstore.UpdateError
	if errors.As(err, &updateErr) {
		cause := updateErr.Unwrap()
		if cause == nil {
			cause = err
		}
		switch updateErr.Op {
		case prefstore.UpdateOpLoad:
			return WrapError(CodeIOFailure, err, "load preferences: "+cause.Error(), nil)
		case prefstore.UpdateOpSave:
			return WrapError(CodeIOFailure, err, "save preferences: "+cause.Error(), nil)
		case prefstore.UpdateOpLock:
			return WrapError(CodeIOFailure, err, "lock preferences: "+cause.Error(), nil)
		}
	}
	return WrapError(CodeIOFailure, err, "save preferences: "+err.Error(), nil)
}

func (s *PreferenceManager) storePath() string {
	if s.Store == nil {
		return ""
	}
	return s.Store.Path()
}

func (s *PreferenceManager) getAgent(name string) (*model.Agent, error) {
	if s.Repo == nil {
		return nil, errors.New("preferences: missing repository")
	}
	agent, err := s.Repo.Get(name)
	if err != nil {
		if errors.Is(err, agentstore.ErrNotFound) {
			return nil, AgentNotFoundError(name, err)
		}
		return nil, WrapError(CodeIOFailure, err, "load agent: "+err.Error(),
			map[string]any{"name": name})
	}
	return agent, nil
}

func (s *PreferenceManager) ensureAgent(name string) error {
	_, err := s.getAgent(name)
	return err
}

func (s *PreferenceManager) ensureRuntime(name string) error {
	if s.Runtimes == nil {
		return nil
	}
	if _, err := s.Runtimes.Resolve(name); err != nil {
		return WrapError(CodeRuntimeNotFound, err,
			fmt.Sprintf("runtime %q not registered", name),
			map[string]any{"runtime": name})
	}
	return nil
}

func normalizeScope(scope model.PreferenceScope) (model.PreferenceScope, error) {
	if scope == "" {
		return model.PreferenceScopeUser, nil
	}
	switch scope {
	case model.PreferenceScopeUser, model.PreferenceScopeProject:
		return scope, nil
	default:
		return "", NewError(CodeValidation,
			fmt.Sprintf("unknown preference scope %q", scope),
			map[string]any{"scope": string(scope)})
	}
}

func validateDrift(policy model.DriftPolicy) error {
	switch policy {
	case model.DriftAsk, model.DriftKeep, model.DriftMerge, model.DriftDiscard:
		return nil
	default:
		return NewError(CodeValidation,
			fmt.Sprintf("unknown drift policy %q", policy),
			map[string]any{"drift_policy": string(policy)})
	}
}

func requireProjectPath(scope model.PreferenceScope, projectPath string) error {
	if scope != model.PreferenceScopeProject || projectPath != "" {
		return nil
	}
	return MissingInputError("project_path", "project scope requires a project path")
}

func unknownDefaultField(field model.DefaultsField) error {
	return NewError(CodeValidation,
		fmt.Sprintf("unknown defaults field %q", field),
		map[string]any{"field": string(field)})
}

func canonicalProjectPath(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	return filepath.Clean(abs), nil
}

func projectPreference(prefs *model.Preferences, projectPath string) model.ProjectPreference {
	ensurePreferenceMaps(prefs)
	project := prefs.Projects[projectPath]
	if project.Profiles == nil {
		project.Profiles = map[string]model.ProfilePreference{}
	}
	return project
}

func setActiveProfile(prefs *model.Preferences, scope model.PreferenceScope, projectPath, value string) {
	if scope == model.PreferenceScopeProject {
		project := projectPreference(prefs, projectPath)
		project.ActiveProfile = value
		prefs.Projects[projectPath] = project
		return
	}
	prefs.ActiveProfile = value
}

func setRuntimePreference(prefs *model.Preferences, scope model.PreferenceScope, projectPath, profile, value string) {
	if scope == model.PreferenceScopeProject {
		project := projectPreference(prefs, projectPath)
		if profile == "" {
			project.DefaultRuntime = value
		} else {
			pp := project.Profiles[profile]
			pp.Runtime = value
			project.Profiles[profile] = pp
		}
		prefs.Projects[projectPath] = project
		return
	}
	if profile == "" {
		prefs.DefaultRuntime = value
		return
	}
	pp := prefs.Profiles[profile]
	pp.Runtime = value
	prefs.Profiles[profile] = pp
}

func setDriftPreference(prefs *model.Preferences, scope model.PreferenceScope, projectPath, profile string, value model.DriftPolicy) {
	if scope == model.PreferenceScopeProject {
		project := projectPreference(prefs, projectPath)
		if profile == "" {
			project.DefaultDrift = value
		} else {
			pp := project.Profiles[profile]
			pp.Drift = value
			project.Profiles[profile] = pp
		}
		prefs.Projects[projectPath] = project
		return
	}
	if profile == "" {
		prefs.DefaultDrift = value
		return
	}
	pp := prefs.Profiles[profile]
	pp.Drift = value
	prefs.Profiles[profile] = pp
}

func ensurePreferenceMaps(prefs *model.Preferences) {
	if prefs.Version == 0 {
		prefs.Version = 1
	}
	if prefs.Profiles == nil {
		prefs.Profiles = map[string]model.ProfilePreference{}
	}
	if prefs.Projects == nil {
		prefs.Projects = map[string]model.ProjectPreference{}
	}
	for key, project := range prefs.Projects {
		if project.Profiles == nil {
			project.Profiles = map[string]model.ProfilePreference{}
			prefs.Projects[key] = project
		}
	}
}

func registeredRuntimeNames(reg runtime.Registry) []string {
	if reg == nil {
		return nil
	}
	infos := reg.List()
	out := make([]string, 0, len(infos))
	for _, info := range infos {
		out = append(out, info.Name)
	}
	sort.Strings(out)
	return out
}

func countProfileSkills(agent *model.Agent) int {
	if agent == nil {
		return 0
	}
	count := len(agent.Skills)
	shared, err := runtime.ProfileSharedSkillsDir(agent.Identity.Name)
	if err != nil {
		return count
	}
	skills, err := runtime.DiscoverSkillDirs([]runtime.SkillRoot{{Path: shared}})
	if err != nil {
		return count
	}
	return count + len(skills)
}
