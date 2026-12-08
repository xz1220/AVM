package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Runner executes Codex, Claude Code, and AGY CLIs with uniform permission
// enforcement, real-time streaming callbacks, timeout control, and process-group cleanup.
type Runner struct {
	CodexBin  string
	ClaudeBin string
	AgyBin    string
}

// New constructs a default Runner that resolves CLI binaries from PATH and
// standard local installation directories unless overridden on Request.BinPath.
func New() *Runner {
	return &Runner{}
}

// Run executes req using a default Runner.
func Run(ctx context.Context, req Request) (*Result, error) {
	return (&Runner{}).Run(ctx, req)
}

// Run validates req, launches the selected CLI inside an isolated process group,
// streams stdout JSON frames into OnStep / OnSessionRef, enforces IdleTimeout and
// HardMaxTimeout, and returns a populated Result.
func (r *Runner) Run(ctx context.Context, req Request) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	engine, err := NormalizeEngine(string(req.Engine))
	if err != nil {
		return nil, err
	}
	perm, err := NormalizePermission(req.Permission)
	if err != nil {
		return nil, err
	}
	if err := ValidatePermission(engine, perm); err != nil {
		return nil, err
	}

	if ad := strings.TrimSpace(req.AttachDir); ad != "" {
		if mkErr := os.MkdirAll(ad, 0o700); mkErr != nil {
			return nil, fmt.Errorf("runner: create attach_dir: %w", mkErr)
		}
	}
	if engine == EngineAgy {
		if lp := strings.TrimSpace(req.LogFilePath); lp != "" {
			if mkErr := os.MkdirAll(filepath.Dir(lp), 0o700); mkErr != nil {
				return nil, fmt.Errorf("runner: create log file parent dir: %w", mkErr)
			}
		}
	}

	var lastMsgPath string
	var cleanupTmp func()
	if engine == EngineCodex {
		tmpDir, mkErr := os.MkdirTemp("", "avm-runner-codex-*")
		if mkErr != nil {
			return nil, fmt.Errorf("runner: create codex temp dir: %w", mkErr)
		}
		cleanupTmp = func() { _ = os.RemoveAll(tmpDir) }
		lastMsgPath = filepath.Join(tmpDir, "last_message.txt")
	} else {
		cleanupTmp = func() {}
	}
	defer cleanupTmp()

	bin := r.resolveBin(engine, req.BinPath)
	args, sanitizedArgs, stdinText := buildEngineInvocation(engine, perm, req, lastMsgPath)
	childEnv := buildChildEnv(req.Env, req.ExtraEnv)

	execCtx := ctx
	var cancel context.CancelFunc
	if req.HardMaxTimeout > 0 {
		execCtx, cancel = context.WithTimeout(ctx, req.HardMaxTimeout)
		defer cancel()
	}

	tracker := newStreamTracker(engine, req.OnStep, req.OnSessionRef)
	start := time.Now()
	outcome := runProcess(execCtx, processSpec{
		Bin:            bin,
		Args:           args,
		WorkDir:        req.WorkDir,
		StdinText:      stdinText,
		Env:            childEnv,
		MaxStdoutBytes: req.MaxStdoutBytes,
		MaxStderrBytes: req.MaxStderrBytes,
		IdleTimeout:    req.IdleTimeout,
		IsActivityLine: activityMatcherFor(engine),
		OnStdoutLine:   tracker.OnLine,
	})
	dur := time.Since(start)

	parsed, parseErr := tracker.Finalize(outcome.Stdout, lastMsgPath)
	sessionRef := firstNonEmpty(parsed.SessionRef, req.ResumeRef)
	model := firstNonEmpty(parsed.Model, req.Model)

	res := &Result{
		Reply:         parsed.Reply,
		SessionRef:    sessionRef,
		Model:         model,
		Steps:         parsed.Steps,
		Usage:         parsed.Usage,
		SanitizedArgs: sanitizedArgs,
		RawStdout:     outcome.Stdout,
		RawStderr:     outcome.Stderr,
		ExitCode:      outcome.ExitCode,
		TimedOut:      outcome.TimedOut,
		Duration:      dur,
	}

	if outcome.Err != nil {
		return res, formatRunError(engine, outcome.Err, outcome.Stdout, outcome.Stderr, tracker.ExtractError(outcome.Stdout))
	}
	if parseErr != nil {
		return res, parseErr
	}
	return res, nil
}

func buildEngineInvocation(engine Engine, perm Permission, req Request, lastMsgPath string) (args, sanitized []string, stdinText string) {
	switch engine {
	case EngineCodex:
		args, sanitized = buildCodexArgs(req, perm, lastMsgPath)
		return args, sanitized, req.Prompt
	case EngineClaude:
		args, sanitized = buildClaudeArgs(req, perm)
		return args, sanitized, ""
	default:
		args, sanitized = buildAgyArgs(req, perm)
		return args, sanitized, ""
	}
}

func formatRunError(engine Engine, runErr error, stdout, stderr, jsonErr string) error {
	stderrDetail := truncateRunes(strings.TrimSpace(stderr), maxErrorRunes)
	jsonDetail := truncateRunes(strings.TrimSpace(jsonErr), maxErrorRunes)

	var parts []string
	if jsonDetail != "" {
		parts = append(parts, fmt.Sprintf("%s_error=%s", engine, jsonDetail))
	}
	if stderrDetail != "" {
		parts = append(parts, "stderr="+stderrDetail)
	}
	if len(parts) == 0 {
		if plain := truncateRunes(strings.TrimSpace(stdout), maxErrorRunes); plain != "" && !strings.HasPrefix(plain, "{") {
			parts = append(parts, "stdout="+plain)
		}
	}
	if len(parts) == 0 {
		return runErr
	}
	return fmt.Errorf("%w (%s)", runErr, strings.Join(parts, "; "))
}

// MergeEnv overlays extra key=value pairs onto base (a slice of "KEY=VALUE" strings)
// and returns a sorted, deduplicated environment slice.
func MergeEnv(base []string, extra map[string]string) []string {
	merged := make(map[string]string, len(base)+len(extra))
	for _, entry := range base {
		idx := strings.IndexByte(entry, '=')
		if idx <= 0 {
			continue
		}
		k := entry[:idx]
		if k == "" {
			continue
		}
		merged[k] = entry[idx+1:]
	}
	for k, v := range extra {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		merged[k] = v
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	return out
}

func buildChildEnv(env []string, extra map[string]string) []string {
	if env == nil && len(extra) == 0 {
		return nil // inherit os.Environ() directly
	}
	base := env
	if base == nil {
		base = os.Environ()
	}
	if len(extra) == 0 {
		return append([]string(nil), base...)
	}
	return MergeEnv(base, extra)
}

// ResolveBinary locates the executable for engine using explicit path, PATH lookup,
// and standard local installation locations.
func ResolveBinary(engine Engine, explicit string) string {
	canon, err := NormalizeEngine(string(engine))
	if err != nil {
		return strings.TrimSpace(explicit)
	}
	defaultName := string(canon)
	exp := strings.TrimSpace(explicit)
	if exp != "" && exp != defaultName {
		return exp
	}
	if p, err := exec.LookPath(defaultName); err == nil && p != "" {
		return p
	}
	for _, candidate := range fallbackBinaryPaths(canon) {
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate
		}
	}
	return defaultName
}

func (r *Runner) resolveBin(engine Engine, reqBin string) string {
	if s := strings.TrimSpace(reqBin); s != "" {
		return ResolveBinary(engine, s)
	}
	switch engine {
	case EngineCodex:
		return ResolveBinary(engine, r.CodexBin)
	case EngineClaude:
		return ResolveBinary(engine, r.ClaudeBin)
	default:
		return ResolveBinary(engine, r.AgyBin)
	}
}

func fallbackBinaryPaths(engine Engine) []string {
	home, _ := os.UserHomeDir()
	var paths []string
	switch engine {
	case EngineAgy:
		if home != "" {
			paths = append(paths,
				filepath.Join(home, ".gemini", "bin", "agy"),
				filepath.Join(home, ".local", "bin", "agy"),
			)
		}
		paths = append(paths,
			"/opt/homebrew/bin/agy",
			"/usr/local/bin/agy",
			"/Applications/Antigravity.app/Contents/Resources/app/bin/agy",
		)
	case EngineCodex:
		if home != "" {
			paths = append(paths, filepath.Join(home, ".local", "bin", "codex"))
		}
		paths = append(paths, "/opt/homebrew/bin/codex", "/usr/local/bin/codex")
	case EngineClaude:
		if home != "" {
			paths = append(paths, filepath.Join(home, ".local", "bin", "claude"))
		}
		paths = append(paths, "/opt/homebrew/bin/claude", "/usr/local/bin/claude")
	}
	return paths
}
