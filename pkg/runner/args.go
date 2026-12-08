package runner

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(bearer)\s+[A-Za-z0-9._~+/=-]{4,}`),
	regexp.MustCompile(`\bbgt_[A-Za-z0-9_-]+\b`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{12,}\b`),
	regexp.MustCompile(`\bghp_[A-Za-z0-9]{16,}\b`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{16,}\b`),
	regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`),
	regexp.MustCompile(`\bxapp-[A-Za-z0-9-]{10,}\b`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{20,}\b`),
	regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?token|auth[_-]?token|app[_-]?secret|client[_-]?secret|secret[_-]?key)\s*[:=]\s*["']?[^\s,;'"` + "`" + `]{6,}["']?`),
}

// RedactSecrets masks common bearer tokens, bgt_* single-turn tokens, API keys,
// and credential assignments inside CLI arguments or diagnostic strings.
func RedactSecrets(s string) string {
	if strings.TrimSpace(s) == "" {
		return s
	}
	out := s
	for _, pat := range secretPatterns {
		out = pat.ReplaceAllStringFunc(out, func(match string) string {
			lower := strings.ToLower(match)
			if strings.HasPrefix(lower, "bearer ") {
				return "Bearer <redacted>"
			}
			if strings.HasPrefix(match, "bgt_") {
				return "<redacted_bgt_token>"
			}
			if idx := strings.IndexAny(match, ":="); idx > 0 {
				return match[:idx+1] + "<redacted>"
			}
			return "<redacted>"
		})
	}
	return out
}

// SanitizeArgs returns a copy of args with embedded secrets redacted so arguments
// can be safely persisted in traces and logs.
func SanitizeArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = RedactSecrets(a)
	}
	return out
}

func buildCodexArgs(req Request, perm Permission, lastMsgPath string) (args, sanitized []string) {
	resumeRef := strings.TrimSpace(req.ResumeRef)
	if resumeRef != "" {
		args = append(args, "exec", "resume")
	} else {
		args = append(args, "exec")
	}
	if model := strings.TrimSpace(req.Model); model != "" {
		args = append(args, "-m", model)
	}
	if effort := strings.ToLower(strings.TrimSpace(req.Effort)); effort != "" {
		args = append(args, "-c", "model_reasoning_effort="+effort)
	}
	args = append(args, "--skip-git-repo-check")
	args = appendCodexPermissionArgs(args, perm, resumeRef != "", strings.TrimSpace(req.AttachDir))
	args = append(args, "--json")
	if len(req.LaunchArgs) > 0 {
		args = append(args, req.LaunchArgs...)
	}
	if resumeRef != "" {
		args = append(args, "-o", lastMsgPath, resumeRef, "-")
	} else {
		if wd := strings.TrimSpace(req.WorkDir); wd != "" {
			args = append(args, "-C", wd)
		}
		args = append(args, "-o", lastMsgPath, "-")
	}
	return args, SanitizeArgs(args)
}

func appendCodexPermissionArgs(args []string, perm Permission, isResume bool, attachDir string) []string {
	switch perm {
	case PermissionReadOnly:
		if isResume {
			return append(args, "-c", `sandbox_mode="read-only"`, "-c", `approval_policy="never"`)
		}
		return append(args, "-s", "read-only", "-c", `approval_policy="never"`)
	case PermissionWorkspaceWrite:
		if isResume {
			args = append(args, "-c", `sandbox_mode="workspace-write"`, "-c", `approval_policy="never"`)
			if attachDir != "" {
				args = append(args, "-c", fmt.Sprintf("sandbox_workspace_write.writable_roots=[%q]", attachDir))
			}
			return args
		}
		args = append(args, "-s", "workspace-write", "-c", `approval_policy="never"`)
		if attachDir != "" {
			args = append(args, "--add-dir", attachDir)
		}
		return args
	default:
		return append(args, "--dangerously-bypass-approvals-and-sandbox")
	}
}

func buildClaudeArgs(req Request, perm Permission) (args, sanitized []string) {
	args = []string{"-p", "--output-format", "stream-json", "--verbose"}
	switch perm {
	case PermissionReadOnly:
		args = append(args, "--permission-mode", "plan", "--tools", "Read,Glob,Grep")
	case PermissionWorkspaceWrite:
		args = append(args, "--permission-mode", "acceptEdits")
		if ad := strings.TrimSpace(req.AttachDir); ad != "" {
			args = append(args, "--add-dir", ad)
		}
	default:
		args = append(args, "--dangerously-skip-permissions")
	}

	sanitized = append([]string(nil), args...)
	if len(req.LaunchArgs) > 0 {
		args = append(args, req.LaunchArgs...)
		sanitized = append(sanitized, SanitizeArgs(req.LaunchArgs)...)
	}
	if model := strings.TrimSpace(req.Model); model != "" {
		args = append(args, "--model", model)
		sanitized = append(sanitized, "--model", model)
	}
	if effort := strings.ToLower(strings.TrimSpace(req.Effort)); effort != "" {
		args = append(args, "--effort", effort)
		sanitized = append(sanitized, "--effort", effort)
	}
	if inst := strings.TrimSpace(req.AppendSystemPrompt); inst != "" {
		args = append(args, "--append-system-prompt", inst)
		sanitized = append(sanitized, "--append-system-prompt", fmt.Sprintf("<system_prompt:%d chars>", len([]rune(inst))))
	}
	if ref := strings.TrimSpace(req.ResumeRef); ref != "" {
		args = append(args, "--resume", ref)
		sanitized = append(sanitized, "--resume", ref)
	}
	args = append(args, "--", req.Prompt)
	sanitized = append(sanitized, "--", fmt.Sprintf("<prompt:%d chars>", len([]rune(req.Prompt))))
	return args, sanitized
}

func buildAgyArgs(req Request, perm Permission) (args, sanitized []string) {
	baseArgs := []string{"--output-format", "stream-json"}
	if !hasFlag(req.LaunchArgs, "--settings") {
		baseArgs = append(baseArgs, "--settings", "{}")
	}
	baseArgs = append(baseArgs, "--disable-slash-commands")
	if perm == PermissionWorkspaceWrite {
		baseArgs = append(baseArgs, "--sandbox")
		if wd := strings.TrimSpace(req.WorkDir); wd != "" {
			baseArgs = appendAddDirDedup(baseArgs, wd)
		}
		if ad := strings.TrimSpace(req.AttachDir); ad != "" {
			baseArgs = appendAddDirDedup(baseArgs, ad)
		}
	}
	if len(req.LaunchArgs) > 0 {
		baseArgs = appendLaunchArgsDedupAddDir(baseArgs, req.LaunchArgs)
	}
	baseArgs = append(baseArgs, "--dangerously-skip-permissions")
	if lp := strings.TrimSpace(req.LogFilePath); lp != "" {
		baseArgs = append(baseArgs, "--log-file", lp)
	}
	if model := strings.TrimSpace(req.Model); model != "" {
		baseArgs = append(baseArgs, "--model", model)
	}
	if effort := strings.ToLower(strings.TrimSpace(req.Effort)); effort != "" {
		baseArgs = append(baseArgs, "--effort", effort)
	}
	if ref := strings.TrimSpace(req.ResumeRef); ref != "" {
		baseArgs = append(baseArgs, "--conversation", ref)
	}

	args = append(append([]string(nil), baseArgs...), "-p", req.Prompt)
	sanitized = append(SanitizeArgs(baseArgs), "-p", fmt.Sprintf("<prompt:%d chars>", len([]rune(req.Prompt))))
	return args, sanitized
}

func hasFlag(args []string, flagName string) bool {
	prefix := flagName + "="
	for _, a := range args {
		if a == flagName || strings.HasPrefix(a, prefix) {
			return true
		}
	}
	return false
}

func hasAddDir(args []string, dir string) bool {
	target := filepath.Clean(strings.TrimSpace(dir))
	if target == "" || target == "." {
		return false
	}
	for i := 0; i < len(args); i++ {
		if args[i] == "--add-dir" && i+1 < len(args) {
			if filepath.Clean(strings.TrimSpace(args[i+1])) == target {
				return true
			}
			i++
			continue
		}
		if strings.HasPrefix(args[i], "--add-dir=") {
			val := strings.TrimPrefix(args[i], "--add-dir=")
			if filepath.Clean(strings.TrimSpace(val)) == target {
				return true
			}
		}
	}
	return false
}

func appendAddDirDedup(base []string, dir string) []string {
	d := strings.TrimSpace(dir)
	if d == "" || hasAddDir(base, d) {
		return base
	}
	return append(base, "--add-dir", d)
}

func appendLaunchArgsDedupAddDir(base, extra []string) []string {
	out := base
	for i := 0; i < len(extra); i++ {
		if extra[i] == "--add-dir" && i+1 < len(extra) {
			dir := extra[i+1]
			i++
			out = appendAddDirDedup(out, dir)
			continue
		}
		if strings.HasPrefix(extra[i], "--add-dir=") {
			dir := strings.TrimPrefix(extra[i], "--add-dir=")
			out = appendAddDirDedup(out, dir)
			continue
		}
		out = append(out, extra[i])
	}
	return out
}
