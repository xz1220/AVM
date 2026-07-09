package prefstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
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

func TestStore_UpdatePropagatesMutateErrorWithoutSaving(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.yaml")
	store := New(path)
	wantErr := errors.New("mutate failed")

	err := store.Update(func(prefs *model.Preferences) error {
		prefs.ActiveProfile = "mbti"
		return wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("Update error=%v want %v", err, wantErr)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preferences file should not be saved, stat error=%v", err)
	}
}

func TestStore_UpdateSerializesConcurrentWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.yaml")
	const writers = 20

	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := 0; i < writers; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			store := New(path)
			projectPath := fmt.Sprintf("/project/%02d", i)
			err := store.Update(func(prefs *model.Preferences) error {
				prefs.Projects[projectPath] = model.ProjectPreference{
					ActiveProfile: fmt.Sprintf("profile-%02d", i),
				}
				return nil
			})
			if err != nil {
				errs <- fmt.Errorf("update %d: %w", i, err)
			}
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Error(err)
	}
	if t.Failed() {
		return
	}

	got, err := New(path).Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for i := 0; i < writers; i++ {
		projectPath := fmt.Sprintf("/project/%02d", i)
		project, ok := got.Projects[projectPath]
		if !ok {
			t.Fatalf("missing project %q in %+v", projectPath, got.Projects)
		}
		wantProfile := fmt.Sprintf("profile-%02d", i)
		if project.ActiveProfile != wantProfile {
			t.Fatalf("project %q active profile=%q want %q", projectPath, project.ActiveProfile, wantProfile)
		}
	}
}
