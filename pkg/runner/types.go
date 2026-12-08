package runner

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Engine identifies a supported local coding-agent CLI backend.
type Engine string

const (
	// EngineCodex invokes the local `codex` CLI (`codex exec` / `codex exec resume`).
	EngineCodex Engine = "codex"
	// EngineClaude invokes the local `claude` CLI (`claude -p --output-format stream-json`).
	EngineClaude Engine = "claude"
	// EngineAgy invokes the local `agy` CLI (`agy --output-format stream-json`).
	EngineAgy Engine = "agy"
)

// Permission specifies the host-enforced execution permission level passed to the CLI.
type Permission string

const (
	// PermissionReadOnly restricts the CLI to read-only inspection without writes.
	PermissionReadOnly Permission = "readonly"
	// PermissionWorkspaceWrite confines writes to WorkDir (and AttachDir when set).
	PermissionWorkspaceWrite Permission = "workspace_write"
	// PermissionFull runs with approvals and sandbox restrictions disabled.
	PermissionFull Permission = "full"
)

// StepType classifies a normalized streaming step emitted by a CLI run.
type StepType string

const (
	StepTypeTool          StepType = "tool"
	StepTypeAgentResponse StepType = "agent_response"
	StepTypeStatus        StepType = "status"
	StepTypeError         StepType = "error"
)

// StepState indicates whether a step is currently executing or finished.
type StepState string

const (
	StepStateActive StepState = "active"
	StepStateDone   StepState = "done"
)

var (
	// ErrInvalidEngine is returned when an unknown or empty engine is requested.
	ErrInvalidEngine = errors.New("runner: invalid engine")
	// ErrInvalidPermission is returned when an unknown permission mode is requested.
	ErrInvalidPermission = errors.New("runner: invalid permission mode")
	// ErrReadonlyUnsupported is returned before process launch when an engine cannot
	// enforce PermissionReadOnly (for example AGY).
	ErrReadonlyUnsupported = errors.New("runner: engine cannot host-enforce readonly permission")
	// ErrStdoutLimitExceeded is returned when a child process exceeds MaxStdoutBytes.
	ErrStdoutLimitExceeded = errors.New("runner: stdout size limit exceeded")
)

// NormalizeEngine canonicalizes an engine name or common alias
// ("claude-code" / "claude_code" -> EngineClaude, "antigravity" -> EngineAgy).
func NormalizeEngine(raw string) (Engine, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "codex":
		return EngineCodex, nil
	case "claude", "claude-code", "claude_code":
		return EngineClaude, nil
	case "agy", "antigravity":
		return EngineAgy, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrInvalidEngine, raw)
	}
}

// NormalizePermission canonicalizes a permission value. An empty value defaults
// to PermissionFull.
func NormalizePermission(raw Permission) (Permission, error) {
	switch Permission(strings.ToLower(strings.TrimSpace(string(raw)))) {
	case "", PermissionFull:
		return PermissionFull, nil
	case PermissionReadOnly:
		return PermissionReadOnly, nil
	case PermissionWorkspaceWrite:
		return PermissionWorkspaceWrite, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrInvalidPermission, raw)
	}
}

// ValidatePermission checks whether engine supports perm prior to launching any subprocess.
// AGY cannot host-enforce PermissionReadOnly and is rejected with ErrReadonlyUnsupported.
func ValidatePermission(engine Engine, perm Permission) error {
	canon, err := NormalizeEngine(string(engine))
	if err != nil {
		return err
	}
	normPerm, err := NormalizePermission(perm)
	if err != nil {
		return err
	}
	if canon == EngineAgy && normPerm == PermissionReadOnly {
		return fmt.Errorf("%w: engine %q", ErrReadonlyUnsupported, canon)
	}
	return nil
}

// Step represents a normalized real-time execution step observed on a CLI's JSON stream.
type Step struct {
	Index       int       `json:"index"`
	Type        StepType  `json:"type"`
	State       StepState `json:"state"`
	ToolName    string    `json:"tool_name,omitempty"`
	Summary     string    `json:"summary,omitempty"`
	Input       string    `json:"input,omitempty"`
	Output      string    `json:"output,omitempty"`
	IsError     bool      `json:"is_error,omitempty"`
	DurationSec float64   `json:"duration_sec,omitempty"`
	Timestamp   time.Time `json:"timestamp"`
}

// Usage captures normalized token consumption reported by a CLI run.
type Usage struct {
	InputTokens     int64 `json:"input_tokens,omitempty"`
	OutputTokens    int64 `json:"output_tokens,omitempty"`
	ThinkingTokens  int64 `json:"thinking_tokens,omitempty"`
	CacheReadTokens int64 `json:"cache_read_tokens,omitempty"`
	TotalTokens     int64 `json:"total_tokens,omitempty"`
}

// Request configures a single CLI execution.
type Request struct {
	// Engine selects the target CLI (EngineCodex, EngineClaude, or EngineAgy).
	Engine Engine
	// BinPath optionally overrides the CLI binary path. When empty, Runner resolves
	// the binary via PATH and standard local installation directories.
	BinPath string
	// WorkDir is the working directory for the child process (and writable workspace
	// root when Permission is PermissionWorkspaceWrite).
	WorkDir string
	// AttachDir is an optional extra writable directory granted alongside WorkDir
	// under PermissionWorkspaceWrite.
	AttachDir string
	// Permission controls host-enforced CLI permission flags (defaults to PermissionFull).
	Permission Permission
	// Model optionally selects a model ID passed to the CLI.
	Model string
	// Effort optionally sets reasoning effort (e.g. low, medium, high).
	Effort string
	// ResumeRef optionally resumes an existing CLI session/conversation/thread ID.
	ResumeRef string
	// Prompt is the user/task prompt delivered to the CLI.
	Prompt string
	// AppendSystemPrompt optionally appends system instructions (used by Claude Code
	// via --append-system-prompt).
	AppendSystemPrompt string
	// LaunchArgs carries extra CLI arguments (such as AVM PreparedBoundary.LaunchArgs
	// or PreparedRun.LaunchArgs). For AGY, duplicate --add-dir entries are automatically
	// deduplicated against WorkDir, AttachDir, and earlier flags.
	LaunchArgs []string
	// Env sets the child environment slice. When non-nil, it is used as the complete
	// base environment (standard os/exec.Cmd.Env semantics, preventing host secret
	// leakage). When nil, os.Environ() is inherited as the base.
	Env []string
	// ExtraEnv optionally overlays key=value entries onto Env (or os.Environ() when
	// Env is nil), e.g. AVM PreparedBoundary.Env or PreparedRun.Env.
	ExtraEnv map[string]string
	// IdleTimeout aborts the run if no structured streaming output arrives for this
	// duration. Every valid streaming event resets the idle timer. Zero disables idle timeout.
	IdleTimeout time.Duration
	// HardMaxTimeout enforces an absolute wall-clock ceiling for the run even when
	// streaming activity keeps resetting IdleTimeout. Zero defers to ctx deadline.
	HardMaxTimeout time.Duration
	// LogFilePath optionally specifies a log file path passed to AGY via --log-file.
	LogFilePath string
	// MaxStdoutBytes caps captured stdout bytes (0 uses DefaultMaxStdoutBytes; <0 unlimited).
	MaxStdoutBytes int
	// MaxStderrBytes caps captured stderr bytes (0 uses DefaultMaxStderrBytes; <0 unlimited).
	MaxStderrBytes int
	// OnStep is invoked synchronously in stream order whenever a step event is parsed.
	OnStep func(Step)
	// OnSessionRef is invoked as soon as a session/thread/conversation ID is observed
	// on the stream (at most once per distinct ref).
	OnSessionRef func(sessionRef string)
}

// Result captures the outcome, parsed reply, streaming telemetry, and raw diagnostics
// of a CLI execution. Even when Run returns a non-nil error after process launch
// (timeout, cancellation, non-zero exit, or parse error), Result is populated with
// any partial SessionRef, Steps, Usage, SanitizedArgs, RawStdout, RawStderr, ExitCode,
// TimedOut, and Duration recovered before termination.
type Result struct {
	Reply         string        `json:"reply,omitempty"`
	SessionRef    string        `json:"session_ref,omitempty"`
	Model         string        `json:"model,omitempty"`
	Steps         []Step        `json:"steps,omitempty"`
	Usage         *Usage        `json:"usage,omitempty"`
	SanitizedArgs []string      `json:"sanitized_args,omitempty"`
	RawStdout     string        `json:"raw_stdout,omitempty"`
	RawStderr     string        `json:"raw_stderr,omitempty"`
	ExitCode      int           `json:"exit_code"`
	TimedOut      bool          `json:"timed_out,omitempty"`
	Duration      time.Duration `json:"duration"`
}
