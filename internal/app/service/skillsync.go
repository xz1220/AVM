package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/xz1220/agent-vm/internal/app/model"
	"github.com/xz1220/agent-vm/internal/infra/profileskills"
	"github.com/xz1220/agent-vm/internal/runtime"
)

// SkillSync promotes runtime-boundary skills into the profile shared skill
// surface before a run.
type SkillSync interface {
	Sync(ctx context.Context, agent *model.Agent) ([]model.Warning, error)
}

// ProfileSkillSyncer owns cross-runtime profile skill promotion policy.
type ProfileSkillSyncer struct {
	Runtimes runtime.Registry
}

// Sync promotes runtime-boundary skills for the Agent/Profile into the
// shared cross-runtime skill root. It preserves existing shared skills:
// a discovered duplicate with different SKILL.md content is reported as
// a warning and skipped.
func (s ProfileSkillSyncer) Sync(ctx context.Context, agent *model.Agent) ([]model.Warning, error) {
	if agent == nil {
		return nil, errors.New("profileskills: nil agent")
	}
	if s.Runtimes == nil || agent.Identity.Name == "" {
		return nil, nil
	}
	sharedRoot, err := runtime.ProfileSharedSkillsDir(agent.Identity.Name)
	if err != nil {
		return nil, err
	}

	roots, warnings := s.profileSkillRoots(ctx, agent)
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
			same, err := profileskills.SameSkillManifest(current.Path, skill.Path)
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
		if err := profileskills.CopySkillDir(skill.Path, dst); err != nil {
			return warnings, fmt.Errorf("promote profile skill %q: %w", skill.Name, err)
		}
		byName[skill.Name] = runtime.SkillDir{Name: skill.Name, Path: dst}
	}
	return warnings, nil
}

func (s ProfileSkillSyncer) profileSkillRoots(ctx context.Context, agent *model.Agent) ([]runtime.SkillRoot, []model.Warning) {
	var roots []runtime.SkillRoot
	var warnings []model.Warning
	for _, info := range s.Runtimes.List() {
		drv, err := s.Runtimes.Resolve(info.Name)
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

func pathIsSameOrUnder(child, parent string) bool {
	rel, err := filepath.Rel(filepath.Clean(parent), filepath.Clean(child))
	if err != nil {
		return false
	}
	return rel == "." || (rel != "" && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}
