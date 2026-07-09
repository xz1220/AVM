package service

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/xz1220/agent-vm/internal/app/model"
	"github.com/xz1220/agent-vm/internal/infra/agentstore"
	"github.com/xz1220/agent-vm/internal/infra/prefstore"
	"github.com/xz1220/agent-vm/internal/runtime"
)

func newPreferenceServiceTest(t *testing.T) (*PreferenceManager, agentstore.Repository) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("AVM_HOME", home)
	repo := agentstore.New(filepath.Join(home, "agents"))
	reg := runtime.NewRegistry()
	for _, name := range []string{"codex", "claude-code"} {
		if err := reg.Register(&fakeDriver{name: name, plan: &runtime.Plan{}}); err != nil {
			t.Fatalf("register %s: %v", name, err)
		}
	}
	store := prefstore.New(filepath.Join(home, "preferences.yaml"))
	return NewPreferences(repo, reg, store), repo
}

func savePreferenceTestAgent(t *testing.T, repo agentstore.Repository, name string, runtimes []model.RuntimePref) {
	t.Helper()
	if err := repo.Save(&model.Agent{
		Identity: model.Identity{Name: name, Description: "desc"},
		Runtimes: runtimes,
	}); err != nil {
		t.Fatalf("save agent: %v", err)
	}
}

func TestPreferences_UsePersistsAndResolveRun(t *testing.T) {
	svc, repo := newPreferenceServiceTest(t)
	savePreferenceTestAgent(t, repo, "mbti", []model.RuntimePref{{Runtime: "codex"}, {Runtime: "claude-code"}})

	res, err := svc.Use(context.Background(), model.UseProfileRequest{
		Profile:     "mbti",
		Runtime:     "claude-code",
		DriftPolicy: model.DriftDiscard,
	})
	if err != nil {
		t.Fatalf("Use: %v", err)
	}
	if res.Resolution == nil || res.Resolution.Runtime.Value != "claude-code" {
		t.Fatalf("unexpected use result: %+v", res)
	}

	resolved, err := svc.ResolveRun(context.Background(), model.RunIntent{})
	if err != nil {
		t.Fatalf("ResolveRun: %v", err)
	}
	if resolved.Request.Agent != "mbti" || resolved.Request.Runtime != "claude-code" || resolved.Request.DriftPolicy != model.DriftDiscard {
		t.Fatalf("unexpected run request: %+v", resolved.Request)
	}
	if resolved.Resolution.Profile.Source != model.ResolutionSourceUserPreference {
		t.Fatalf("profile source=%q", resolved.Resolution.Profile.Source)
	}
}

func TestPreferences_ResolveRunExplicitOverridesPreferences(t *testing.T) {
	svc, repo := newPreferenceServiceTest(t)
	savePreferenceTestAgent(t, repo, "mbti", []model.RuntimePref{{Runtime: "codex"}, {Runtime: "claude-code"}})
	if _, err := svc.Use(context.Background(), model.UseProfileRequest{
		Profile: "mbti",
		Runtime: "claude-code",
	}); err != nil {
		t.Fatalf("Use: %v", err)
	}

	resolved, err := svc.ResolveRun(context.Background(), model.RunIntent{
		Agent:       "mbti",
		Runtime:     "codex",
		DriftPolicy: model.DriftKeep,
	})
	if err != nil {
		t.Fatalf("ResolveRun: %v", err)
	}
	if resolved.Request.Runtime != "codex" || resolved.Resolution.Runtime.Source != model.ResolutionSourceCLI {
		t.Fatalf("runtime did not use CLI override: %+v", resolved)
	}
	if resolved.Request.DriftPolicy != model.DriftKeep || resolved.Resolution.Drift.Source != model.ResolutionSourceCLI {
		t.Fatalf("drift did not use CLI override: %+v", resolved)
	}
}

func TestPreferences_ProjectScopeOverridesUserScope(t *testing.T) {
	svc, repo := newPreferenceServiceTest(t)
	savePreferenceTestAgent(t, repo, "mbti", []model.RuntimePref{{Runtime: "codex"}, {Runtime: "claude-code"}})
	project := t.TempDir()
	if _, err := svc.Use(context.Background(), model.UseProfileRequest{
		Profile: "mbti",
		Runtime: "codex",
	}); err != nil {
		t.Fatalf("Use user: %v", err)
	}
	if _, err := svc.Use(context.Background(), model.UseProfileRequest{
		Profile:     "mbti",
		Runtime:     "claude-code",
		Scope:       model.PreferenceScopeProject,
		ProjectPath: project,
	}); err != nil {
		t.Fatalf("Use project: %v", err)
	}

	resolved, err := svc.ResolveRun(context.Background(), model.RunIntent{ProjectPath: project})
	if err != nil {
		t.Fatalf("ResolveRun: %v", err)
	}
	if resolved.Request.Runtime != "claude-code" || resolved.Resolution.Runtime.Source != model.ResolutionSourceProjectProfile {
		t.Fatalf("project preference did not win: %+v", resolved)
	}
	wantProject, err := canonicalProjectPath(project)
	if err != nil {
		t.Fatalf("canonicalProjectPath: %v", err)
	}
	if resolved.Request.ProjectPath != wantProject {
		t.Fatalf("ProjectPath=%q want %q", resolved.Request.ProjectPath, wantProject)
	}
}

func TestPreferences_AmbiguousRuntimeReturnsSuggestedCommand(t *testing.T) {
	svc, repo := newPreferenceServiceTest(t)
	savePreferenceTestAgent(t, repo, "mbti", []model.RuntimePref{{Runtime: "codex"}, {Runtime: "claude-code"}})

	_, err := svc.ResolveRun(context.Background(), model.RunIntent{Agent: "mbti"})
	if err == nil {
		t.Fatal("expected ambiguous runtime error")
	}
	se := AsError(err)
	if se == nil || se.Code != CodeRuntimeAmbiguous {
		t.Fatalf("expected RUNTIME_AMBIGUOUS, got %T %v", err, err)
	}
	if se.Details["suggested_command"] == "" {
		t.Fatalf("missing suggested command: %+v", se.Details)
	}
}

func TestPreferences_ListProfilesMarksActiveAndRuntimeNeeded(t *testing.T) {
	svc, repo := newPreferenceServiceTest(t)
	savePreferenceTestAgent(t, repo, "active", []model.RuntimePref{{Runtime: "codex"}})
	savePreferenceTestAgent(t, repo, "needs-runtime", []model.RuntimePref{{Runtime: "codex"}, {Runtime: "claude-code"}})
	if _, err := svc.Use(context.Background(), model.UseProfileRequest{Profile: "active"}); err != nil {
		t.Fatalf("Use: %v", err)
	}

	items, err := svc.ListProfiles(context.Background(), model.ListProfilesRequest{})
	if err != nil {
		t.Fatalf("ListProfiles: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("items=%+v", items)
	}
	if !items[0].Active || items[0].Runtime != "codex" {
		t.Fatalf("active item=%+v", items[0])
	}
	if !items[1].RuntimeNeeded {
		t.Fatalf("needs-runtime item=%+v", items[1])
	}
}
