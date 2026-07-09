package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xz1220/agent-vm/internal/app/model"
)

func TestTopLevelList_UsesPreferenceService(t *testing.T) {
	prefs := &fakePreferences{listResp: []model.ProfileListItem{
		{Name: "mbti", Active: true, Runtime: "claude-code", SkillCount: 14, DriftPolicy: model.DriftDiscard},
	}}
	deps := newTestDeps(nil, nil, nil, nil, nil)
	deps.Services.Preferences = prefs
	out, _, err := runCmd(t, deps, "list")
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if !strings.Contains(out, "mbti") || !strings.Contains(out, "claude-code") || !strings.Contains(out, "14 skills") {
		t.Fatalf("unexpected output: %q", out)
	}
}

func TestUse_PassesFlagsToPreferenceService(t *testing.T) {
	prefs := &fakePreferences{}
	deps := newTestDeps(nil, nil, nil, nil, nil)
	deps.Services.Preferences = prefs
	out, _, err := runCmd(t, deps, "use", "mbti", "--runtime", "claude-code", "--drift", "discard")
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if prefs.lastUse.Profile != "mbti" || prefs.lastUse.Runtime != "claude-code" || prefs.lastUse.DriftPolicy != model.DriftDiscard {
		t.Fatalf("unexpected use request: %+v", prefs.lastUse)
	}
	if !strings.Contains(out, "Active profile: mbti") || !strings.Contains(out, "Next: avm run") {
		t.Fatalf("unexpected output: %q", out)
	}
}

func TestDefaultsSet_JSON(t *testing.T) {
	prefs := &fakePreferences{}
	deps := newTestDeps(nil, nil, nil, nil, nil)
	deps.Services.Preferences = prefs
	out, _, err := runCmd(t, deps, "--json", "defaults", "set", "runtime", "claude-code", "--profile", "mbti")
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if prefs.lastSet.Field != model.DefaultsFieldRuntime || prefs.lastSet.Value != "claude-code" || prefs.lastSet.Profile != "mbti" {
		t.Fatalf("unexpected set request: %+v", prefs.lastSet)
	}
	var got model.PreferencesView
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, out)
	}
}

func TestRunWithoutProfileUsesResolvedPreferences(t *testing.T) {
	prefs := &fakePreferences{activeProfile: "mbti"}
	runner := &fakeRunner{preview: &model.RunPreview{Agent: "mbti", Runtime: "claude-code"}}
	deps := newTestDeps(nil, nil, runner, nil, nil)
	deps.Services.Preferences = prefs
	out, _, err := runCmd(t, deps, "run", "--preview", "--runtime", "claude-code")
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if prefs.lastIntent.Agent != "" || prefs.lastIntent.Runtime != "" {
		t.Fatalf("presentation should not resolve run intent: %+v", prefs.lastIntent)
	}
	if runner.lastIntent.Agent != "" || runner.lastIntent.Runtime != "claude-code" {
		t.Fatalf("unexpected run intent: %+v", runner.lastIntent)
	}
	if !strings.Contains(out, "Agent:") || !strings.Contains(out, "from user_preferences") {
		t.Fatalf("unexpected output: %q", out)
	}
}
