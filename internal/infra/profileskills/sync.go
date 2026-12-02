// Package profileskills provides filesystem primitives for the
// Agent/Profile-level shared skill surface under AVM boundary state.
package profileskills

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/xz1220/agent-vm/internal/infra/fsutil"
)

var skippedSkillSubdirs = map[string]struct{}{
	".git":          {},
	"node_modules":  {},
	"__pycache__":   {},
	".pytest_cache": {},
	".mypy_cache":   {},
	".ruff_cache":   {},
	".tox":          {},
	".nox":          {},
	".venv":         {},
	"venv":          {},
	".cache":        {},
	".parcel-cache": {},
	".next":         {},
	".nuxt":         {},
}

func shouldSkipSkillSubdir(dirPath, name string) bool {
	lower := strings.ToLower(name)
	if _, ok := skippedSkillSubdirs[lower]; ok {
		return true
	}
	if strings.HasPrefix(lower, ".venv") {
		return true
	}
	if _, err := os.Stat(filepath.Join(dirPath, "pyvenv.cfg")); err == nil {
		return true
	}
	return false
}

// SameSkillManifest reports whether two skill directories have byte-identical
// SKILL.md manifests.
func SameSkillManifest(a, b string) (bool, error) {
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

// CopySkillDir atomically copies a skill directory into dst. If dst already
// exists, the existing directory wins and the copy is skipped.
func CopySkillDir(src, dst string) error {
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
			if shouldSkipSkillSubdir(path, d.Name()) {
				return filepath.SkipDir
			}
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
