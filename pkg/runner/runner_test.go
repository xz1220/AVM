package runner

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeFakeCLI(t *testing.T, dir, name, script string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fake CLI scripts require POSIX sh")
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake cli %s: %v", name, err)
	}
	return p
}

// TestPhysicalIsolation_PkgAVMNeverImportsPkgRunner statically verifies the
// architectural redline: pkg/avm must remain a pure configuration/boundary layer
// with zero imports of pkg/runner, and pkg/runner must depend only on Go stdlib.
func TestPhysicalIsolation_PkgAVMNeverImportsPkgRunner(t *testing.T) {
	avmDir := filepath.Join("..", "avm")
	entries, err := os.ReadDir(avmDir)
	if err != nil {
		t.Fatalf("read pkg/avm dir: %v", err)
	}
	fset := token.NewFileSet()
	checkedAVM := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		path := filepath.Join(avmDir, entry.Name())
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		checkedAVM++
		for _, imp := range file.Imports {
			impPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("unquote import in %s: %v", path, err)
			}
			if impPath == "github.com/xz1220/agent-vm/pkg/runner" || strings.HasSuffix(impPath, "/pkg/runner") {
				t.Fatalf("architectural violation: %s imports forbidden package %q", path, impPath)
			}
		}
	}
	if checkedAVM == 0 {
		t.Fatal("expected at least one .go file in pkg/avm")
	}

	// Also ensure pkg/runner itself has zero imports of pkg/avm or third-party modules.
	runnerEntries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read pkg/runner dir: %v", err)
	}
	for _, entry := range runnerEntries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		file, err := parser.ParseFile(fset, entry.Name(), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", entry.Name(), err)
		}
		for _, imp := range file.Imports {
			impPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("unquote import in %s: %v", entry.Name(), err)
			}
			if strings.Contains(impPath, "github.com/xz1220/agent-vm") || strings.Contains(impPath, ".") {
				t.Fatalf("pkg/runner must use Go stdlib only, but %s imports %q", entry.Name(), impPath)
			}
		}
	}
}

func TestValidatePermissionAndNormalizeEngine(t *testing.T) {
	engineCases := []struct {
		raw     string
		want    Engine
		wantErr error
	}{
		{raw: "codex", want: EngineCodex},
		{raw: "CODEX", want: EngineCodex},
		{raw: "claude", want: EngineClaude},
		{raw: "claude-code", want: EngineClaude},
		{raw: "claude_code", want: EngineClaude},
		{raw: "agy", want: EngineAgy},
		{raw: "antigravity", want: EngineAgy},
		{raw: "unknown", wantErr: ErrInvalidEngine},
		{raw: "", wantErr: ErrInvalidEngine},
	}
	for _, tc := range engineCases {
		got, err := NormalizeEngine(tc.raw)
		if tc.wantErr != nil {
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("NormalizeEngine(%q) err=%v, want %v", tc.raw, err, tc.wantErr)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("NormalizeEngine(%q) = (%q, %v), want (%q, nil)", tc.raw, got, err, tc.want)
		}
	}

	permCases := []struct {
		engine  Engine
		perm    Permission
		wantErr error
	}{
		{engine: EngineCodex, perm: PermissionReadOnly},
		{engine: EngineCodex, perm: PermissionWorkspaceWrite},
		{engine: EngineCodex, perm: PermissionFull},
		{engine: EngineCodex, perm: ""},
		{engine: EngineClaude, perm: PermissionReadOnly},
		{engine: EngineClaude, perm: PermissionWorkspaceWrite},
		{engine: EngineClaude, perm: PermissionFull},
		{engine: EngineAgy, perm: PermissionWorkspaceWrite},
		{engine: EngineAgy, perm: PermissionFull},
		{engine: EngineAgy, perm: PermissionReadOnly, wantErr: ErrReadonlyUnsupported},
		{engine: EngineCodex, perm: Permission("sudo"), wantErr: ErrInvalidPermission},
		{engine: Engine("bad"), perm: PermissionFull, wantErr: ErrInvalidEngine},
	}
	for _, tc := range permCases {
		err := ValidatePermission(tc.engine, tc.perm)
		if tc.wantErr != nil {
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("ValidatePermission(%q, %q) err=%v, want %v", tc.engine, tc.perm, err, tc.wantErr)
			}
			continue
		}
		if err != nil {
			t.Fatalf("ValidatePermission(%q, %q) unexpected err: %v", tc.engine, tc.perm, err)
		}
	}

	// Verify AGY rejects readonly BEFORE launching any subprocess.
	tmp := t.TempDir()
	calledMarker := filepath.Join(tmp, "should_not_exist")
	fakeAgy := writeFakeCLI(t, tmp, "agy", fmt.Sprintf("#!/bin/sh\ntouch %q\n", calledMarker))

	res, err := Run(context.Background(), Request{
		Engine:     EngineAgy,
		BinPath:    fakeAgy,
		WorkDir:    tmp,
		Permission: PermissionReadOnly,
		Prompt:     "inspect",
	})
	if !errors.Is(err, ErrReadonlyUnsupported) {
		t.Fatalf("expected ErrReadonlyUnsupported, got res=%+v err=%v", res, err)
	}
	if _, statErr := os.Stat(calledMarker); !os.IsNotExist(statErr) {
		t.Fatalf("agy subprocess must not be started when readonly is rejected")
	}
}

func TestBuildArgs_ThreeEnginesAndPermissions(t *testing.T) {
	// Codex fresh readonly
	args, _ := buildCodexArgs(Request{
		WorkDir: "/repo",
		Model:   "gpt-5.4",
		Effort:  "HIGH",
	}, PermissionReadOnly, "/tmp/last.txt")
	got := strings.Join(args, " ")
	for _, want := range []string{
		"exec -m gpt-5.4 -c model_reasoning_effort=high --skip-git-repo-check",
		`-s read-only -c approval_policy="never"`,
		"--json",
		"-C /repo -o /tmp/last.txt -",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("codex readonly args missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "--dangerously-bypass-approvals-and-sandbox") {
		t.Fatalf("codex readonly must not pass danger flag: %s", got)
	}

	// Codex resume workspace_write + AttachDir
	args, _ = buildCodexArgs(Request{
		WorkDir:   "/repo",
		AttachDir: "/tmp/attach",
		ResumeRef: "th_99",
	}, PermissionWorkspaceWrite, "/tmp/last.txt")
	got = strings.Join(args, " ")
	for _, want := range []string{
		"exec resume",
		`-c sandbox_mode="workspace-write" -c approval_policy="never"`,
		`-c sandbox_workspace_write.writable_roots=["/tmp/attach"]`,
		"-o /tmp/last.txt th_99 -",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("codex resume workspace_write args missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "-C /repo") {
		t.Fatalf("codex resume must not pass -C: %s", got)
	}

	// Codex fresh workspace_write + AttachDir
	args, _ = buildCodexArgs(Request{
		WorkDir:   "/repo",
		AttachDir: "/tmp/attach",
	}, PermissionWorkspaceWrite, "/tmp/last.txt")
	got = strings.Join(args, " ")
	if !strings.Contains(got, "-s workspace-write") || !strings.Contains(got, "--add-dir /tmp/attach") {
		t.Fatalf("codex fresh workspace_write args unexpected: %s", got)
	}

	// Codex full
	args, _ = buildCodexArgs(Request{WorkDir: "/repo"}, PermissionFull, "/tmp/last.txt")
	if !strings.Contains(strings.Join(args, " "), "--dangerously-bypass-approvals-and-sandbox") {
		t.Fatalf("codex full args missing bypass flag: %v", args)
	}

	// Claude readonly
	args, sanitized := buildClaudeArgs(Request{
		Model:              "claude-sonnet-4-6",
		Effort:             "medium",
		AppendSystemPrompt: "Secret system instructions",
		ResumeRef:          "cl_sess_1",
		Prompt:             "Secret user prompt body",
		LaunchArgs:         []string{"--mcp-config", "/tmp/mcp.json", "--plugin-dir", "/tmp/plug"},
	}, PermissionReadOnly)
	got = strings.Join(args, " ")
	for _, want := range []string{
		"-p --output-format stream-json --verbose",
		"--permission-mode plan --tools Read,Glob,Grep",
		"--mcp-config /tmp/mcp.json --plugin-dir /tmp/plug",
		"--model claude-sonnet-4-6 --effort medium",
		"--append-system-prompt Secret system instructions",
		"--resume cl_sess_1 -- Secret user prompt body",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("claude readonly args missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "--dangerously-skip-permissions") {
		t.Fatalf("claude readonly must omit --dangerously-skip-permissions: %s", got)
	}
	gotSan := strings.Join(sanitized, " ")
	if strings.Contains(gotSan, "Secret user prompt body") || strings.Contains(gotSan, "Secret system instructions") {
		t.Fatalf("claude sanitized args leaked prompt/system prompt: %s", gotSan)
	}
	if !strings.Contains(gotSan, "<prompt:") || !strings.Contains(gotSan, "<system_prompt:") {
		t.Fatalf("claude sanitized args missing redaction markers: %s", gotSan)
	}

	// Claude workspace_write + AttachDir
	args, _ = buildClaudeArgs(Request{AttachDir: "/tmp/att", Prompt: "edit"}, PermissionWorkspaceWrite)
	got = strings.Join(args, " ")
	if !strings.Contains(got, "--permission-mode acceptEdits --add-dir /tmp/att") {
		t.Fatalf("claude workspace_write args unexpected: %s", got)
	}

	// Claude full
	args, _ = buildClaudeArgs(Request{Prompt: "go"}, PermissionFull)
	if !strings.Contains(strings.Join(args, " "), "--dangerously-skip-permissions") {
		t.Fatalf("claude full args missing skip permissions flag: %v", args)
	}
}

func TestBuildAgyArgs_DedupAddDirAndLogFile(t *testing.T) {
	args, sanitized := buildAgyArgs(Request{
		WorkDir:     "/tmp/work/",
		AttachDir:   "/tmp/attach",
		LogFilePath: "/tmp/logs/agy.log",
		Model:       "gemini-4-neon",
		Effort:      "high",
		ResumeRef:   "conv_1",
		Prompt:      "do work",
		LaunchArgs: []string{
			"--add-dir", "/tmp/work",
			"--add-dir=/tmp/attach/",
			"--add-dir", "/tmp/avm-base",
			"--add-dir", "/tmp/avm-base/",
			"--add-dir=/tmp/avm-run",
		},
	}, PermissionWorkspaceWrite)

	joined := strings.Join(args, " ")
	for _, dir := range []string{"/tmp/work", "/tmp/attach", "/tmp/avm-base", "/tmp/avm-run"} {
		count := 0
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--add-dir" && filepath.Clean(args[i+1]) == dir {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("expected --add-dir %s exactly once, got %d in: %s", dir, count, joined)
		}
	}
	for _, want := range []string{
		"--output-format stream-json",
		"--settings {}",
		"--disable-slash-commands",
		"--sandbox",
		"--dangerously-skip-permissions",
		"--log-file /tmp/logs/agy.log",
		"--model gemini-4-neon",
		"--effort high",
		"--conversation conv_1",
		"-p do work",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("agy args missing %q:\n%s", want, joined)
		}
	}
	sanJoined := strings.Join(sanitized, " ")
	if strings.Contains(sanJoined, "do work") || !strings.Contains(sanJoined, "-p <prompt:7 chars>") {
		t.Fatalf("agy sanitized args did not mask prompt: %s", sanJoined)
	}
}

func TestSanitizeArgs_RedactsTokensAndSecrets(t *testing.T) {
	bgtTok := "bgt_0123456789abcdef0123456789abcdef"
	bearerTok := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.payload.sig"
	skTok := "sk-proj-1234567890abcdef123456"

	rawArgs := []string{
		"-c", `mcp_servers.bgtasks={url = "http://127.0.0.1:7749/mcp", http_headers = {Authorization = "Bearer ` + bgtTok + `"}}`,
		"--header", "Authorization: Bearer " + bearerTok,
		"--raw-bgt", "token=" + bgtTok,
		"--key", skTok,
		"--cfg", "api_key=supersecretvalue999",
		"--safe", "/tmp/workspace",
	}

	san := SanitizeArgs(rawArgs)
	joined := strings.Join(san, " ")

	for _, secret := range []string{bgtTok, bearerTok, skTok, "supersecretvalue999"} {
		if strings.Contains(joined, secret) {
			t.Fatalf("SanitizeArgs leaked secret %q in:\n%s", secret, joined)
		}
	}
	if !strings.Contains(joined, "--safe /tmp/workspace") {
		t.Fatalf("SanitizeArgs corrupted non-secret arg: %s", joined)
	}
	// Original slice must not be mutated.
	if !strings.Contains(rawArgs[1], bgtTok) {
		t.Fatalf("SanitizeArgs mutated original slice")
	}
}

func TestEnv_CompleteSliceAndExtraEnvOverlay(t *testing.T) {
	tmp := t.TempDir()
	envOut := filepath.Join(tmp, "env.txt")
	fakeAgy := writeFakeCLI(t, tmp, "agy", fmt.Sprintf(`#!/bin/sh
env > %q
printf '{"event":"result","result":{"conversation_id":"c_env","status":"SUCCESS","response":"ok"}}\n'
`, envOut))

	t.Setenv("HOST_ONLY_SECRET_TOKEN", "must_not_leak_when_env_set")

	// 1. Complete Env slice + ExtraEnv overlay: must NOT contain host secret, MUST contain ExtraEnv override.
	_, err := Run(context.Background(), Request{
		Engine:  EngineAgy,
		BinPath: fakeAgy,
		WorkDir: tmp,
		Env:     []string{"PATH=" + os.Getenv("PATH"), "KEEP_ME=from_env", "OVERRIDE_ME=old"},
		ExtraEnv: map[string]string{
			"OVERRIDE_ME": "new_from_extra",
			"BOUNDARY_X":  "/tmp/bound",
		},
		Prompt: "hi",
	})
	if err != nil {
		t.Fatalf("complete env run failed: %v", err)
	}
	gotEnvBytes, _ := os.ReadFile(envOut)
	gotEnv := string(gotEnvBytes)
	if strings.Contains(gotEnv, "HOST_ONLY_SECRET_TOKEN") {
		t.Fatalf("complete Env slice leaked host env var:\n%s", gotEnv)
	}
	for _, want := range []string{"KEEP_ME=from_env", "OVERRIDE_ME=new_from_extra", "BOUNDARY_X=/tmp/bound"} {
		if !strings.Contains(gotEnv, want) {
			t.Fatalf("expected %q in child env:\n%s", want, gotEnv)
		}
	}

	// 2. Env == nil + ExtraEnv overlay: inherits host env and overlays ExtraEnv.
	_, err = Run(context.Background(), Request{
		Engine:   EngineAgy,
		BinPath:  fakeAgy,
		WorkDir:  tmp,
		ExtraEnv: map[string]string{"OVERLAY_ONLY": "yes"},
		Prompt:   "hi",
	})
	if err != nil {
		t.Fatalf("overlay env run failed: %v", err)
	}
	gotEnvBytes2, _ := os.ReadFile(envOut)
	gotEnv2 := string(gotEnvBytes2)
	if !strings.Contains(gotEnv2, "HOST_ONLY_SECRET_TOKEN=must_not_leak_when_env_set") || !strings.Contains(gotEnv2, "OVERLAY_ONLY=yes") {
		t.Fatalf("overlay mode missing expected vars:\n%s", gotEnv2)
	}
}

func TestAgyStream_RealTimeStepsUsageSessionRefAndLogFile(t *testing.T) {
	tmp := t.TempDir()
	logPath := filepath.Join(tmp, "logs", "agy.log")
	fakeAgy := writeFakeCLI(t, tmp, "agy", `#!/bin/sh
prev=""
for a in "$@"; do
  if [ "$prev" = "--log-file" ]; then
    echo "agy debug log" > "$a"
  fi
  prev="$a"
done
printf '{"event":"init","conversation_id":"agy_conv_1","init":{"model":"Gemini 4 Neon (High)"}}\n'
printf '{"event":"step_update","step_update":{"conversation_id":"agy_conv_1","step_index":1,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"cmd":"go test"}}}}\n'
printf '{"event":"step_update","step_update":{"conversation_id":"agy_conv_1","step_index":1,"state":"DONE","step_type":"tool","tool_name":"run_command","duration_seconds":0.42,"tool_info":{"name":"run_command","parameters":{"cmd":"go test"},"output":"PASS"}}}\n'
printf '{"event":"step_update","step_update":{"conversation_id":"agy_conv_1","step_index":2,"state":"DONE","step_type":"agent_response","text":"All tests passed","usage":{"input_tokens":800,"output_tokens":40,"thinking_tokens":15,"cache_read_tokens":200,"total_tokens":840}}}\n'
printf '{"event":"result","result":{"conversation_id":"agy_conv_1","status":"SUCCESS","response":"FINAL_AGY_REPLY","usage":{"input_tokens":1200,"output_tokens":80,"thinking_tokens":30,"cache_read_tokens":500,"total_tokens":1280}}}\n'
`)

	var (
		mu       sync.Mutex
		live     []Step
		seenRefs []string
	)
	res, err := Run(context.Background(), Request{
		Engine:      EngineAgy,
		BinPath:     fakeAgy,
		WorkDir:     tmp,
		LogFilePath: logPath,
		Prompt:      "run tests",
		OnStep: func(s Step) {
			mu.Lock()
			live = append(live, s)
			mu.Unlock()
		},
		OnSessionRef: func(ref string) {
			mu.Lock()
			seenRefs = append(seenRefs, ref)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("agy run failed: %v", err)
	}
	if res.Reply != "FINAL_AGY_REPLY" || res.SessionRef != "agy_conv_1" || res.Model != "Gemini 4 Neon (High)" {
		t.Fatalf("unexpected agy result: %+v", res)
	}
	if res.ExitCode != 0 || res.TimedOut {
		t.Fatalf("unexpected exit/timeout: exit=%d timedOut=%v", res.ExitCode, res.TimedOut)
	}
	if len(seenRefs) != 1 || seenRefs[0] != "agy_conv_1" {
		t.Fatalf("expected OnSessionRef called once with agy_conv_1, got %v", seenRefs)
	}
	if res.Usage == nil || res.Usage.InputTokens != 1200 || res.Usage.OutputTokens != 80 || res.Usage.ThinkingTokens != 30 || res.Usage.CacheReadTokens != 500 || res.Usage.TotalTokens != 1280 {
		t.Fatalf("unexpected usage: %+v", res.Usage)
	}
	// OnStep must have seen both ACTIVE and DONE for tool step 1.
	sawActive, sawDone := false, false
	for _, s := range live {
		if s.Type == StepTypeTool && s.ToolName == "run_command" {
			if s.State == StepStateActive {
				sawActive = true
			}
			if s.State == StepStateDone && s.DurationSec == 0.42 && s.Output == "PASS" {
				sawDone = true
			}
		}
	}
	if !sawActive || !sawDone {
		t.Fatalf("expected live OnStep active+done for run_command, got %+v", live)
	}
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("expected agy log file created at %s: %v", logPath, err)
	}
}

func TestCodexStream_RealTimeStepsUsageLastMessageAndFallback(t *testing.T) {
	tmp := t.TempDir()
	stdinCapture := filepath.Join(tmp, "stdin.txt")
	fakeCodex := writeFakeCLI(t, tmp, "codex", fmt.Sprintf(`#!/bin/sh
cat > %q
last_msg=""
prev=""
for a in "$@"; do
  if [ "$prev" = "-o" ]; then
    last_msg="$a"
  fi
  prev="$a"
done
printf '{"type":"thread.started","thread_id":"th_codex_42"}\n'
printf '{"type":"item.started","item":{"id":"it_1","type":"command_execution","command":"go vet ./..." }}\n'
printf '{"type":"item.completed","item":{"id":"it_1","type":"command_execution","command":"go vet ./...","aggregated_output":"clean","exit_code":0}}\n'
printf '{"type":"item.completed","item":{"id":"it_2","type":"file_change","status":"completed","changes":[{"path":"main.go","kind":"update"}]}}\n'
printf '{"type":"item.completed","item":{"id":"it_3","type":"mcp_tool_call","server":"bgtasks","tool":"bg_task_create","arguments":{"title":"t"},"result":{"ok":true}}}\n'
printf '{"type":"item.completed","item":{"id":"it_4","type":"agent_message","text":"message from stdout"}}\n'
printf '{"type":"turn.completed","usage":{"input_tokens":500,"cached_input_tokens":120,"output_tokens":75}}\n'
if [ -n "$last_msg" ]; then
  printf 'FINAL_FROM_LAST_MESSAGE_FILE' > "$last_msg"
fi
`, stdinCapture))

	var live []Step
	var seenRef string
	res, err := Run(context.Background(), Request{
		Engine:  EngineCodex,
		BinPath: fakeCodex,
		WorkDir: tmp,
		Prompt:  "check via stdin",
		OnStep: func(s Step) {
			live = append(live, s)
		},
		OnSessionRef: func(ref string) {
			seenRef = ref
		},
	})
	if err != nil {
		t.Fatalf("codex run failed: %v", err)
	}
	if res.Reply != "FINAL_FROM_LAST_MESSAGE_FILE" {
		t.Fatalf("expected reply from -o last_message.txt, got %q", res.Reply)
	}
	if res.SessionRef != "th_codex_42" || seenRef != "th_codex_42" {
		t.Fatalf("expected thread_id th_codex_42, got res=%q cb=%q", res.SessionRef, seenRef)
	}
	if res.Usage == nil || res.Usage.InputTokens != 500 || res.Usage.OutputTokens != 75 || res.Usage.CacheReadTokens != 120 || res.Usage.TotalTokens != 575 {
		t.Fatalf("unexpected codex usage: %+v", res.Usage)
	}
	stdinBytes, _ := os.ReadFile(stdinCapture)
	if string(stdinBytes) != "check via stdin" {
		t.Fatalf("expected prompt delivered on stdin, got %q", string(stdinBytes))
	}
	// Verify live active->done tool transition + mcp tool naming.
	var sawShellActive, sawShellDone, sawMCP bool
	for _, s := range live {
		if s.ToolName == "shell" && s.State == StepStateActive {
			sawShellActive = true
		}
		if s.ToolName == "shell" && s.State == StepStateDone && s.Output == "clean" {
			sawShellDone = true
		}
		if s.ToolName == "bgtasks.bg_task_create" && s.State == StepStateDone {
			sawMCP = true
		}
	}
	if !sawShellActive || !sawShellDone || !sawMCP {
		t.Fatalf("missing expected codex live steps: %+v", live)
	}

	// Fallback to stdout agent_message when -o file is not written.
	fakeCodexNoFile := writeFakeCLI(t, tmp, "codex-nofile", `#!/bin/sh
printf '{"type":"thread.started","thread_id":"th_fallback"}\n'
printf '{"type":"item.completed","item":{"id":"it_1","type":"agent_message","text":"fallback reply from stdout"}}\n'
`)
	res2, err := Run(context.Background(), Request{
		Engine:  EngineCodex,
		BinPath: fakeCodexNoFile,
		WorkDir: tmp,
		Prompt:  "hi",
	})
	if err != nil {
		t.Fatalf("codex fallback failed: %v", err)
	}
	if res2.Reply != "fallback reply from stdout" {
		t.Fatalf("expected fallback reply, got %q", res2.Reply)
	}
}

func TestClaudeStream_RealTimeStepsUsageAndSessionRef(t *testing.T) {
	tmp := t.TempDir()
	argsOut := filepath.Join(tmp, "claude_args.txt")
	fakeClaude := writeFakeCLI(t, tmp, "claude", fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$@" > %q
printf '{"type":"system","subtype":"init","session_id":"cl_stream_7","model":"claude-sonnet-4-6"}\n'
printf '{"type":"assistant","session_id":"cl_stream_7","message":{"id":"msg_1","model":"claude-sonnet-4-6","role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"ls -la"}}],"usage":{"input_tokens":300,"output_tokens":40,"cache_read_input_tokens":50}}}\n'
printf '{"type":"user","session_id":"cl_stream_7","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"file1.go\\nfile2.go","is_error":false}]}}\n'
printf '{"type":"assistant","session_id":"cl_stream_7","message":{"id":"msg_2","model":"claude-sonnet-4-6","role":"assistant","content":[{"type":"text","text":"Listed files successfully."}]}}\n'
printf '{"type":"result","subtype":"success","is_error":false,"session_id":"cl_stream_7","result":"FINAL_CLAUDE_REPLY","usage":{"input_tokens":900,"output_tokens":110,"cache_read_input_tokens":200}}\n'
`, argsOut))

	var live []Step
	var seenRef string
	res, err := Run(context.Background(), Request{
		Engine:  EngineClaude,
		BinPath: fakeClaude,
		WorkDir: tmp,
		Prompt:  "list files",
		OnStep: func(s Step) {
			live = append(live, s)
		},
		OnSessionRef: func(ref string) {
			seenRef = ref
		},
	})
	if err != nil {
		t.Fatalf("claude run failed: %v", err)
	}
	if res.Reply != "FINAL_CLAUDE_REPLY" || res.SessionRef != "cl_stream_7" || seenRef != "cl_stream_7" {
		t.Fatalf("unexpected claude result: res=%+v seenRef=%q", res, seenRef)
	}
	if res.Model != "claude-sonnet-4-6" {
		t.Fatalf("expected model claude-sonnet-4-6, got %q", res.Model)
	}
	if res.Usage == nil || res.Usage.InputTokens != 900 || res.Usage.OutputTokens != 110 || res.Usage.CacheReadTokens != 200 || res.Usage.TotalTokens != 1010 {
		t.Fatalf("unexpected claude usage: %+v", res.Usage)
	}

	var sawBashActive, sawBashDone, sawText bool
	for _, s := range live {
		if s.Type == StepTypeTool && s.ToolName == "Bash" && s.State == StepStateActive {
			sawBashActive = true
		}
		if s.Type == StepTypeTool && s.ToolName == "Bash" && s.State == StepStateDone && strings.Contains(s.Output, "file1.go") {
			sawBashDone = true
		}
		if s.Type == StepTypeAgentResponse && s.Summary == "Listed files successfully." {
			sawText = true
		}
	}
	if !sawBashActive || !sawBashDone || !sawText {
		t.Fatalf("missing expected claude live steps: %+v", live)
	}

	argsBytes, _ := os.ReadFile(argsOut)
	if !strings.Contains(string(argsBytes), "--output-format\nstream-json\n--verbose\n") {
		t.Fatalf("expected --output-format stream-json --verbose, got:\n%s", string(argsBytes))
	}
}

func TestIdleTimeout_ExtendsOnStreamingActivityAndKillsStalled(t *testing.T) {
	tmp := t.TempDir()

	// 1. Active streaming extends idle timeout beyond 450ms and completes successfully.
	activeBin := writeFakeCLI(t, tmp, "agy-active", `#!/bin/sh
printf '{"event":"init","conversation_id":"agy_ext_1","init":{"model":"test-model"}}\n'
for i in 1 2 3 4; do
  sleep 0.2
  printf '{"event":"step_update","step_update":{"conversation_id":"agy_ext_1","step_index":%d,"state":"DONE","step_type":"tool","tool_name":"tick_%d","duration_seconds":0.2}}\n' "$i" "$i"
done
printf '{"event":"result","result":{"conversation_id":"agy_ext_1","status":"SUCCESS","response":"EXTENDED_SUCCESS"}}\n'
`)
	res, err := Run(context.Background(), Request{
		Engine:         EngineAgy,
		BinPath:        activeBin,
		WorkDir:        tmp,
		Prompt:         "long active",
		IdleTimeout:    550 * time.Millisecond,
		HardMaxTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("expected active streaming run to succeed past IdleTimeout, got err=%v", err)
	}
	if res.Reply != "EXTENDED_SUCCESS" || res.TimedOut {
		t.Fatalf("unexpected result: %+v", res)
	}

	// 2. Stalled process is killed by IdleTimeout well before HardMaxTimeout, preserving partial SessionRef/Steps/Usage.
	stalledBin := writeFakeCLI(t, tmp, "agy-stalled", `#!/bin/sh
printf '{"event":"init","conversation_id":"agy_stall_9","init":{"model":"test-model"}}\n'
printf '{"event":"step_update","step_update":{"conversation_id":"agy_stall_9","step_index":1,"state":"DONE","step_type":"tool","tool_name":"slow_step","duration_seconds":0.1}}\n'
printf '{"event":"step_update","step_update":{"conversation_id":"agy_stall_9","step_index":2,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":300,"output_tokens":20,"total_tokens":320}}}\n'
sleep 10
`)
	start := time.Now()
	res2, err2 := Run(context.Background(), Request{
		Engine:         EngineAgy,
		BinPath:        stalledBin,
		WorkDir:        tmp,
		Prompt:         "stall",
		IdleTimeout:    450 * time.Millisecond,
		HardMaxTimeout: 10 * time.Second,
	})
	elapsed := time.Since(start)
	if !errors.Is(err2, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded on idle timeout, got %v", err2)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("expected idle timeout well below 10s hard cap, took %v", elapsed)
	}
	if res2 == nil || !res2.TimedOut || res2.SessionRef != "agy_stall_9" {
		t.Fatalf("expected TimedOut=true and recovered SessionRef agy_stall_9, got %+v", res2)
	}
	if res2.Usage == nil || res2.Usage.TotalTokens != 320 {
		t.Fatalf("expected partial usage TotalTokens=320 recovered on idle timeout, got %+v", res2.Usage)
	}
}

func TestHardMaxTimeout_CapsInfiniteActivity(t *testing.T) {
	tmp := t.TempDir()
	loopBin := writeFakeCLI(t, tmp, "codex-loop", `#!/bin/sh
printf '{"type":"thread.started","thread_id":"th_loop_1"}\n'
i=1
while true; do
  printf '{"type":"item.started","item":{"id":"cmd_%d","type":"command_execution","command":"tick"}}\n' "$i"
  i=$((i+1))
  sleep 0.12
done
`)

	start := time.Now()
	res, err := Run(context.Background(), Request{
		Engine:         EngineCodex,
		BinPath:        loopBin,
		WorkDir:        tmp,
		Prompt:         "loop forever",
		IdleTimeout:    400 * time.Millisecond,
		HardMaxTimeout: 900 * time.Millisecond,
	})
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded on HardMaxTimeout, got %v", err)
	}
	if res == nil || !res.TimedOut || res.SessionRef != "th_loop_1" {
		t.Fatalf("expected TimedOut=true and recovered thread_id th_loop_1, got %+v", res)
	}
	if elapsed < 700*time.Millisecond || elapsed > 4*time.Second {
		t.Fatalf("expected HardMaxTimeout around 900ms, got %v", elapsed)
	}
	if len(res.Steps) == 0 {
		t.Fatalf("expected partial streaming steps recovered on HardMaxTimeout")
	}
}

func TestEmptyStderr_ExtractsStructuredJSONErrorAcrossEngines(t *testing.T) {
	tmp := t.TempDir()
	longDetail := "QUOTA_EXCEEDED: " + strings.Repeat("X", 500)

	cases := []struct {
		name     string
		engine   Engine
		script   string
		wantSub  string
		wantRef  string
		checkLen bool
	}{
		{
			name:     "agy error in stdout json with empty stderr",
			engine:   EngineAgy,
			script:   fmt.Sprintf("#!/bin/sh\nprintf '{\"event\":\"result\",\"result\":{\"conversation_id\":\"agy_e1\",\"status\":\"ERROR\",\"error\":%q}}\\n'\nexit 1\n", longDetail),
			wantSub:  "QUOTA_EXCEEDED",
			wantRef:  "agy_e1",
			checkLen: true,
		},
		{
			name:    "codex turn.failed in stdout json with empty stderr",
			engine:  EngineCodex,
			script:  "#!/bin/sh\nprintf '{\"type\":\"thread.started\",\"thread_id\":\"th_e2\"}\\n{\"type\":\"turn.failed\",\"error\":{\"message\":\"rate limit exceeded on gpt-5.4\"}}\\n'\nexit 1\n",
			wantSub: "rate limit exceeded on gpt-5.4",
			wantRef: "th_e2",
		},
		{
			name:    "claude is_error in stdout json with empty stderr",
			engine:  EngineClaude,
			script:  "#!/bin/sh\nprintf '{\"type\":\"result\",\"subtype\":\"error_during_execution\",\"is_error\":true,\"session_id\":\"cl_e3\",\"result\":\"anthropic overloaded\"}\\n'\nexit 1\n",
			wantSub: "anthropic overloaded",
			wantRef: "cl_e3",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin := writeFakeCLI(t, tmp, string(tc.engine)+"-err", tc.script)
			res, err := Run(context.Background(), Request{
				Engine:  tc.engine,
				BinPath: bin,
				WorkDir: tmp,
				Prompt:  "fail",
			})
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if res == nil || res.ExitCode != 1 || res.RawStderr != "" {
				t.Fatalf("expected ExitCode=1 and empty stderr, got %+v", res)
			}
			if res.SessionRef != tc.wantRef {
				t.Fatalf("expected recovered SessionRef %q, got %q", tc.wantRef, res.SessionRef)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("expected extracted structured error containing %q, got: %v", tc.wantSub, err)
			}
			if tc.checkLen && len([]rune(err.Error())) > 420 {
				t.Fatalf("expected extracted error to be truncated, got len=%d: %v", len([]rune(err.Error())), err)
			}
		})
	}
}

func TestStdoutLimitExceeded(t *testing.T) {
	tmp := t.TempDir()
	flood := writeFakeCLI(t, tmp, "flood", "#!/bin/sh\nwhile true; do printf 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA'; done\n")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res, err := Run(ctx, Request{
		Engine:         EngineAgy,
		BinPath:        flood,
		WorkDir:        tmp,
		Prompt:         "flood",
		MaxStdoutBytes: 1024,
	})
	if !errors.Is(err, ErrStdoutLimitExceeded) {
		t.Fatalf("expected ErrStdoutLimitExceeded, got res=%+v err=%v", res, err)
	}
}
