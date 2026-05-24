package prefstore

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/xz1220/agent-vm/internal/app/model"
)

func TestStore_LoadMissingReturnsEmptyPreferences(t *testing.T) {
	store := New(filepath.Join(t.TempDir(), "preferences.yaml"))
	prefs, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if prefs.Version != 1 {
		t.Fatalf("Version=%d want 1", prefs.Version)
	}
	if prefs.Profiles == nil || prefs.Projects == nil {
		t.Fatalf("maps should be initialized: %+v", prefs)
	}
}

func TestStore_SaveLoadRoundTripAndMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.yaml")
	store := New(path)
	want := &model.Preferences{
		ActiveProfile: "mbti",
		Profiles: map[string]model.ProfilePreference{
			"mbti": {Runtime: "claude-code", Drift: model.DriftDiscard},
		},
	}
	if err := store.Save(want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode=%o want 600", info.Mode().Perm())
	}
	got, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.ActiveProfile != "mbti" || got.Profiles["mbti"].Runtime != "claude-code" {
		t.Fatalf("unexpected preferences: %+v", got)
	}
}
