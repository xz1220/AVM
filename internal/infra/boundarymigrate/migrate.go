// Package boundarymigrate preserves runtime state from legacy boundary layouts.
package boundarymigrate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/xz1220/agent-vm/internal/runtime"
)

type Migrator struct{}

func (Migrator) Migrate(agentName, runtimeName, stateDir string) error {
	return Migrate(agentName, runtimeName, stateDir)
}

// Migrate preserves runtime state from the old boundaries/<runtime>/<agent>
// layout when the preferred boundaries/<agent>/<runtime> directory is first
// used. This is a compatibility bridge only; all new writes target stateDir.
func Migrate(agentName, runtimeName, stateDir string) error {
	if stateDir == "" {
		return nil
	}
	legacy, err := runtime.LegacyBoundaryStateDir(runtimeName, agentName)
	if err != nil {
		return err
	}
	if legacy == stateDir {
		return nil
	}
	if _, err := os.Stat(stateDir); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	info, err := os.Stat(legacy)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("legacy boundary %q is not a directory", legacy)
	}
	if err := os.MkdirAll(filepath.Dir(stateDir), 0o755); err != nil {
		return err
	}
	if err := os.Rename(legacy, stateDir); err != nil {
		return fmt.Errorf("move legacy boundary %q to %q: %w", legacy, stateDir, err)
	}
	if err := rewriteLegacyBoundarySymlinks(stateDir, legacy); err != nil {
		return fmt.Errorf("rewrite legacy boundary symlinks: %w", err)
	}
	return nil
}

func rewriteLegacyBoundarySymlinks(root, legacy string) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink == 0 {
			return nil
		}
		target, err := os.Readlink(path)
		if err != nil {
			return err
		}
		rel, ok := legacyBoundaryRel(target, legacy)
		if !ok {
			return nil
		}
		nextTarget := root
		if rel != "." {
			nextTarget = filepath.Join(root, rel)
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		if err := os.Symlink(nextTarget, path); err != nil {
			return err
		}
		return nil
	})
}

func legacyBoundaryRel(path, legacy string) (string, bool) {
	if !filepath.IsAbs(path) {
		return "", false
	}
	rel, err := filepath.Rel(filepath.Clean(legacy), filepath.Clean(path))
	if err != nil {
		return "", false
	}
	if rel == "." {
		return rel, true
	}
	if rel == "" || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", false
	}
	return rel, true
}
