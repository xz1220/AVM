// Package profileskills manages the Agent/Profile-level shared skill
// surface under AVM boundary state.
package profileskills

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/xz1220/agent-vm/internal/app/model"
	"github.com/xz1220/agent-vm/internal/infra/fsutil"
	"github.com/xz1220/agent-vm/internal/runtime"
)

// Sync promotes runtime-boundary skills for the Agent/Profile into the
// shared cross-runtime skill root. It preserves existing shared skills:
// a discovered duplicate with different SKILL.md content is reported as
// a warning and skipped.
func Sync(ctx context.Context, agent *model.Agent, registry runtime.Registry) ([]model.Warning, error) {
	if agent == nil {
		return nil, errors.New("profileskills: nil agent")
	}
	if registry == nil || agent.Identity.Name == "" {
		return nil, nil
	}
	sharedRoot, err := runtime.ProfileSharedSkillsDir(agent.Identity.Name)
	if err != nil {
		return nil, err
	}

	roots, warnings := profileSkillRoots(ctx, agent, registry)
	discovered, err := runtime.DiscoverSkillDirs(roots)
	if err != nil {
		return warnings, err
	}
	existing, err := runtime.DiscoverSkillDirs([]runtime.SkillRoot{{Path: sharedRoot}})
	if err != nil {
		return warnings, err
	}
	sharedReal := sharedRoot
	if real, err := filepath.EvalSymlinks(sharedRoot); err == nil {
		sharedReal = real
	}
	byName := map[string]runtime.SkillDir{}
	for _, skill := range existing {
		if _, ok := byName[skill.Name]; !ok {
			byName[skill.Name] = skill
		}
	}

	for _, skill := range discovered {
		if err := ctx.Err(); err != nil {
			return warnings, err
		}
		if pathIsSameOrUnder(skill.Path, sharedReal) {
			continue
		}
		if current, exists := byName[skill.Name]; exists {
			same, err := sameSkillManifest(current.Path, skill.Path)
			if err != nil {
				return warnings, err
			}
			if !same {
				warnings = append(warnings, model.Warning{
					Code:    "profile-skill-conflict",
					Message: fmt.Sprintf("Profile shared skill %q already exists; kept the existing shared copy and skipped a different runtime-boundary copy.", skill.Name),
				})
			}
			continue
		}
		dst := filepath.Join(sharedRoot, skill.Name)
		if err := copySkillDir(skill.Path, dst); err != nil {
			return warnings, fmt.Errorf("promote profile skill %q: %w", skill.Name, err)
		}
		byName[skill.Name] = runtime.SkillDir{Name: skill.Name, Path: dst}
	}
	return warnings, nil
}

func profileSkillRoots(ctx context.Context, agent *model.Agent, registry runtime.Registry) ([]runtime.SkillRoot, []model.Warning) {
	var roots []runtime.SkillRoot
	var warnings []model.Warning
	for _, info := range registry.List() {
		drv, err := registry.Resolve(info.Name)
		if err != nil {
			continue
		}
		bnd, err := drv.Boundary(ctx, agent)
		if err != nil {
			warnings = append(warnings, model.Warning{
				Code:    "profile-skill-boundary-scan-failed",
				Message: fmt.Sprintf("Could not inspect %q boundary skill roots for profile shared skill sync.", info.Name),
			})
			continue
		}
		roots = append(roots, bnd.SkillRoots...)
		if bnd.StateDir == "" {
			continue
		}
		legacy, err := runtime.LegacyBoundaryStateDir(info.Name, agent.Identity.Name)
		if err != nil || legacy == bnd.StateDir {
			continue
		}
		for _, root := range bnd.SkillRoots {
			rel, ok := relInside(bnd.StateDir, root.Path)
			if !ok {
				continue
			}
			roots = append(roots, runtime.SkillRoot{Path: filepath.Join(legacy, rel)})
		}
	}
	return roots, warnings
}

func relInside(parent, child string) (string, bool) {
	rel, err := filepath.Rel(filepath.Clean(parent), filepath.Clean(child))
	if err != nil {
		return "", false
	}
	if rel == "." || rel == "" || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", false
	}
	return rel, true
}

func sameSkillManifest(a, b string) (bool, error) {
	left, err := os.ReadFile(filepath.Join(a, "SKILL.md"))
	if err != nil {
		return false, err
	}
	right, err := os.ReadFile(filepath.Join(b, "SKILL.md"))
	if err != nil {
		return false, err
	}
	return bytes.Equal(left, right), nil
}

func copySkillDir(src, dst string) error {
	if _, err := os.Stat(dst); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(dst)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	if err := fsutil.EnsureWithin(parent, dst); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(parent, "."+filepath.Base(dst)+".tmp-*")
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(tmp)
		}
	}()
	if err := copyDirContents(src, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil
		}
		return err
	}
	keep = true
	return nil
}

func copyDirContents(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dst, rel)
		if err := fsutil.EnsureWithin(dst, target); err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			mode := info.Mode().Perm()
			if mode == 0 {
				mode = 0o755
			}
			return os.MkdirAll(target, mode)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mode := info.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		return fsutil.AtomicWriteFile(target, body, mode)
	})
}

func pathIsSameOrUnder(child, parent string) bool {
	rel, err := filepath.Rel(filepath.Clean(parent), filepath.Clean(child))
	if err != nil {
		return false
	}
	return rel == "." || (rel != "" && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}
