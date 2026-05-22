package runtime

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SkillDir is a discovered skill directory containing a SKILL.md
// manifest. Name is the loader-visible directory name, while Path is
// the resolved filesystem path to copy from.
type SkillDir struct {
	Name string
	Path string
}

// DiscoverSkillDirs scans runtime-native skill roots. It supports both
// root shapes AVM needs to interoperate with:
//   - <root>/<skill>/SKILL.md
//   - <root>/<bundle>/<skill>/SKILL.md
//
// Missing or unreadable roots are treated as empty discovery surfaces.
func DiscoverSkillDirs(roots []SkillRoot) ([]SkillDir, error) {
	var out []SkillDir
	for _, root := range roots {
		if strings.TrimSpace(root.Path) == "" {
			continue
		}
		resolvedRoot, ok := resolveDir(root.Path)
		if !ok {
			continue
		}
		rootName := filepath.Base(filepath.Clean(root.Path))
		if hasSkillManifest(resolvedRoot) {
			out = append(out, SkillDir{Name: rootName, Path: resolvedRoot})
			continue
		}
		entries, err := os.ReadDir(resolvedRoot)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if shouldSkipSkillEntry(entry.Name()) {
				continue
			}
			entryPath := filepath.Join(resolvedRoot, entry.Name())
			entryDir, ok := resolveDir(entryPath)
			if !ok {
				continue
			}
			if hasSkillManifest(entryDir) {
				out = append(out, SkillDir{Name: entry.Name(), Path: entryDir})
				continue
			}
			bundled, err := discoverBundledSkills(entryDir)
			if err != nil {
				continue
			}
			out = append(out, bundled...)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name == out[j].Name {
			return out[i].Path < out[j].Path
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func discoverBundledSkills(bundleDir string) ([]SkillDir, error) {
	entries, err := os.ReadDir(bundleDir)
	if err != nil {
		return nil, err
	}
	out := []SkillDir{}
	for _, entry := range entries {
		if shouldSkipSkillEntry(entry.Name()) {
			continue
		}
		childDir, ok := resolveDir(filepath.Join(bundleDir, entry.Name()))
		if !ok || !hasSkillManifest(childDir) {
			continue
		}
		out = append(out, SkillDir{Name: entry.Name(), Path: childDir})
	}
	return out, nil
}

func shouldSkipSkillEntry(name string) bool {
	return name == "" || strings.HasPrefix(name, ".")
}

func resolveDir(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return "", false
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved, true
	}
	return path, true
}

func hasSkillManifest(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, "SKILL.md"))
	return err == nil && !info.IsDir()
}

// ProfileSharedSkillFiles reads the Agent/Profile shared skill root and
// returns managed files that project those skills into a runtime-native
// target root. Skills named in skip are left to explicit Agent YAML
// refs, which keeps declared capabilities authoritative over discovered
// compatibility state.
func ProfileSharedSkillFiles(agentName, targetRoot string, skip map[string]struct{}) ([]ManagedFile, error) {
	if strings.TrimSpace(agentName) == "" || strings.TrimSpace(targetRoot) == "" {
		return nil, nil
	}
	sharedRoot, err := ProfileSharedSkillsDir(agentName)
	if err != nil {
		return nil, err
	}
	skills, err := DiscoverSkillDirs([]SkillRoot{{Path: sharedRoot}})
	if err != nil {
		return nil, err
	}
	var out []ManagedFile
	for _, skill := range skills {
		if _, exists := skip[skill.Name]; exists {
			continue
		}
		files, err := managedFilesForSkill(skill, filepath.Join(targetRoot, skill.Name))
		if err != nil {
			return nil, err
		}
		out = append(out, files...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func managedFilesForSkill(skill SkillDir, targetDir string) ([]ManagedFile, error) {
	var out []ManagedFile
	err := filepath.WalkDir(skill.Path, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == skill.Path || d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(skill.Path, path)
		if err != nil {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mode := info.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		out = append(out, ManagedFile{
			Path:     filepath.Join(targetDir, rel),
			Mode:     mode,
			Contents: body,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
