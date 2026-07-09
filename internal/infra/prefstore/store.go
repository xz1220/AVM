// Package prefstore persists AVM user preferences under $AVM_HOME.
package prefstore

import (
	"errors"
	"os"
	"path/filepath"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/xz1220/agent-vm/internal/app/model"
	"github.com/xz1220/agent-vm/internal/infra/fsutil"
)

// Store is the application-layer dependency for loading and saving
// sticky AVM defaults.
type Store interface {
	Load() (*model.Preferences, error)
	Save(*model.Preferences) error
	Update(func(*model.Preferences) error) error
	Path() string
}

// UpdateOp identifies which filesystem phase failed during Update.
type UpdateOp string

const (
	UpdateOpLock UpdateOp = "lock"
	UpdateOpLoad UpdateOp = "load"
	UpdateOpSave UpdateOp = "save"
)

// UpdateError wraps store I/O failures from Update while preserving the
// phase for service-layer error messages.
type UpdateError struct {
	Op  UpdateOp
	Err error
}

func (e *UpdateError) Error() string {
	if e == nil || e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

func (e *UpdateError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// FSStore stores preferences in one YAML file.
type FSStore struct {
	path string
}

// New returns a filesystem-backed preferences store.
func New(path string) *FSStore {
	return &FSStore{path: path}
}

// Path returns the backing file path.
func (s *FSStore) Path() string { return s.path }

// Load reads preferences. A missing file is treated as an empty
// preferences document.
func (s *FSStore) Load() (*model.Preferences, error) {
	if s == nil || s.path == "" {
		return emptyPreferences(), nil
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return emptyPreferences(), nil
		}
		return nil, err
	}
	if len(data) == 0 {
		return emptyPreferences(), nil
	}
	var prefs model.Preferences
	if err := yaml.Unmarshal(data, &prefs); err != nil {
		return nil, err
	}
	normalize(&prefs)
	return &prefs, nil
}

// Save atomically writes preferences with user-only permissions.
func (s *FSStore) Save(prefs *model.Preferences) error {
	if s == nil || s.path == "" {
		return errors.New("prefstore: empty path")
	}
	if prefs == nil {
		prefs = emptyPreferences()
	}
	normalize(prefs)
	data, err := yaml.Marshal(prefs)
	if err != nil {
		return err
	}
	return fsutil.AtomicWriteFile(s.path, data, 0o600)
}

// Update serializes the full read-modify-write preference mutation window.
func (s *FSStore) Update(mutate func(*model.Preferences) error) (err error) {
	if s == nil || s.path == "" {
		return &UpdateError{Op: UpdateOpSave, Err: errors.New("prefstore: empty path")}
	}
	if mutate == nil {
		return errors.New("prefstore: nil mutate")
	}

	lockPath := s.path + ".lock"
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return &UpdateError{Op: UpdateOpLock, Err: err}
	}

	processLock := preferenceProcessLock(lockPath)
	processLock.Lock()
	defer processLock.Unlock()

	lockFile, err := lockPreferenceFile(lockPath)
	if err != nil {
		return &UpdateError{Op: UpdateOpLock, Err: err}
	}
	defer func() {
		if unlockErr := unlockPreferenceFile(lockFile); err == nil && unlockErr != nil {
			err = &UpdateError{Op: UpdateOpLock, Err: unlockErr}
		}
	}()

	prefs, err := s.Load()
	if err != nil {
		return &UpdateError{Op: UpdateOpLoad, Err: err}
	}
	if err := mutate(prefs); err != nil {
		return err
	}
	if err := s.Save(prefs); err != nil {
		return &UpdateError{Op: UpdateOpSave, Err: err}
	}
	return nil
}

var (
	preferenceLocksMu sync.Mutex
	preferenceLocks   = map[string]*sync.Mutex{}
)

func preferenceProcessLock(path string) *sync.Mutex {
	preferenceLocksMu.Lock()
	defer preferenceLocksMu.Unlock()
	lock := preferenceLocks[path]
	if lock == nil {
		lock = &sync.Mutex{}
		preferenceLocks[path] = lock
	}
	return lock
}

func emptyPreferences() *model.Preferences {
	prefs := &model.Preferences{}
	normalize(prefs)
	return prefs
}

func normalize(prefs *model.Preferences) {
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
