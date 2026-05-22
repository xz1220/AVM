package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/xz1220/agent-vm/internal/app/model"
	"github.com/xz1220/agent-vm/internal/infra/agentstore"
	"github.com/xz1220/agent-vm/internal/infra/capstore"
	"github.com/xz1220/agent-vm/internal/infra/process"
	"github.com/xz1220/agent-vm/internal/runtime"
	"github.com/xz1220/agent-vm/internal/runtime/claudecode"
	"github.com/xz1220/agent-vm/internal/runtime/codex"
)

// fakeWriter is a stand-in for managedfile.Writer that records calls.
type fakeWriter struct {
	dryRunResult []model.DiffEntry
	dryRunErr    error
	applyErr     error
	applyCount   int
	dryRunCount  int
}

func (f *fakeWriter) DryRun(ctx context.Context, files []runtime.ManagedFile) ([]model.DiffEntry, error) {
	f.dryRunCount++
	return f.dryRunResult, f.dryRunErr
}

func (f *fakeWriter) Apply(ctx context.Context, files []runtime.ManagedFile) ([]model.DiffEntry, error) {
	f.applyCount++
	return nil, f.applyErr
}

// fakeProcess is a stand-in for process.Runner. It does not exec.
type fakeProcess struct {
	exitCode int
	err      error
	called   bool
	gotSpec  runtime.LaunchSpec
}

func (f *fakeProcess) Run(ctx context.Context, spec runtime.LaunchSpec) (process.Result, error) {
	f.called = true
	f.gotSpec = spec
	return process.Result{ExitCode: f.exitCode}, f.err
}

// fakeLog is a stand-in for runlog.Log.
type fakeLog struct {
	records []model.RunRecord
}

func (l *fakeLog) Append(rec model.RunRecord) error {
	l.records = append(l.records, rec)
	return nil
}
func (l *fakeLog) List(limit int) ([]model.RunRecord, error) {
	if limit == 0 || limit >= len(l.records) {
		return l.records, nil
	}
	return l.records[len(l.records)-limit:], nil
}

func defaultPlan() *runtime.Plan {
	return &runtime.Plan{
		Files: []runtime.ManagedFile{
			{Path: "/tmp/avm-test/managedfile", Contents: []byte("x")},
		},
		Mappings: []runtime.FieldMapping{
			{Field: "identity.name", Status: model.MappingNative},
		},
	}
}

func mkAgentInRepo(t *testing.T, repo agentstore.Repository, name string, runtimes []model.RuntimePref) {
	t.Helper()
	a := &model.Agent{
		Identity: model.Identity{Name: name},
		Runtimes: runtimes,
	}
	if err := repo.Save(a); err != nil {
		t.Fatalf("save agent: %v", err)
	}
}

func TestRunner_Preview_HappyPath(t *testing.T) {
	repo := agentstore.New(t.TempDir())
	mkAgentInRepo(t, repo, "alpha", []model.RuntimePref{{Runtime: "fake"}})
	driver := &fakeDriver{
		name: "fake",
		plan: defaultPlan(),
		bnd:  runtime.Boundary{StateDir: "/tmp/avm-state", Env: map[string]string{"FOO_HOME": "/tmp/avm-state"}},
	}
	w := &fakeWriter{dryRunResult: []model.DiffEntry{{Path: "/tmp/avm-test/managedfile", Reason: "created"}}}
	r := NewRunner(repo, registryWith(t, driver), w, &fakeProcess{}, &fakeLog{})
	pv, err := r.Preview(context.Background(), model.RunRequest{Agent: "alpha"})
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if pv.Runtime != "fake" {
		t.Fatalf("runtime=%q", pv.Runtime)
	}
	if len(pv.WritePaths) != 1 {
		t.Fatalf("WritePaths=%+v", pv.WritePaths)
	}
	if pv.Boundary.StateDir != "/tmp/avm-state" || len(pv.Boundary.EnvKeys) != 1 || pv.Boundary.EnvKeys[0] != "FOO_HOME" {
		t.Fatalf("boundary=%+v", pv.Boundary)
	}
	if len(pv.Drift) != 1 {
		t.Fatalf("drift=%+v", pv.Drift)
	}
	if w.dryRunCount != 1 || w.applyCount != 0 {
		t.Fatalf("preview should DryRun only: dryrun=%d apply=%d", w.dryRunCount, w.applyCount)
	}
}

func TestRunner_Preview_ProjectsCodexBoundarySkillsIntoClaudeProfile(t *testing.T) {
	avmHome := t.TempDir()
	t.Setenv("AVM_HOME", avmHome)
	t.Setenv("HOME", t.TempDir())

	repo := agentstore.New(t.TempDir())
	mkAgentInRepo(t, repo, "mbti", []model.RuntimePref{{Runtime: claudecode.Name}})

	codexBoundary, err := runtime.BoundaryStateDir(codex.Name, "mbti")
	if err != nil {
		t.Fatalf("BoundaryStateDir: %v", err)
	}
	bundle := filepath.Join(codexBoundary, ".codex", "superpowers", "skills")
	writeServiceTestSkill(t, filepath.Join(bundle, "plan"), "# plan\n")
	link := filepath.Join(codexBoundary, ".agents", "skills", "superpowers")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("mkdir link parent: %v", err)
	}
	if err := os.Symlink(bundle, link); err != nil {
		t.Fatalf("symlink bundle: %v", err)
	}

	caps := capstore.New(t.TempDir())
	r := NewRunner(
		repo,
		registryWith(t, codex.New(caps), claudecode.New(caps)),
		&fakeWriter{},
		&fakeProcess{},
		&fakeLog{},
	)
	pv, err := r.Preview(context.Background(), model.RunRequest{
		Agent:   "mbti",
		Runtime: claudecode.Name,
	})
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	wantBoundary := filepath.Join(avmHome, "boundaries", "mbti", claudecode.Name)
	if pv.Boundary.StateDir != wantBoundary {
		t.Fatalf("Boundary.StateDir=%q want %q", pv.Boundary.StateDir, wantBoundary)
	}
	wantWrite := filepath.Join(wantBoundary, "skills", "plan", "SKILL.md")
	if !containsString(pv.WritePaths, wantWrite) {
		t.Fatalf("expected write path %s, got %+v", wantWrite, pv.WritePaths)
	}
	shared, _ := runtime.ProfileSharedSkillsDir("mbti")
	if _, err := os.Stat(filepath.Join(shared, "plan", "SKILL.md")); err != nil {
		t.Fatalf("expected profile shared skill promoted: %v", err)
	}
}

func TestRunner_Preview_RuntimeUnknown(t *testing.T) {
	repo := agentstore.New(t.TempDir())
	mkAgentInRepo(t, repo, "alpha", []model.RuntimePref{{Runtime: "missing"}})
	r := NewRunner(repo, runtime.NewRegistry(), &fakeWriter{}, &fakeProcess{}, &fakeLog{})
	if _, err := r.Preview(context.Background(), model.RunRequest{Agent: "alpha"}); err == nil {
		t.Fatal("expected error for missing runtime")
	}
}

func TestRunner_ResolveRuntime_MultipleRequiresFlag(t *testing.T) {
	repo := agentstore.New(t.TempDir())
	mkAgentInRepo(t, repo, "alpha", []model.RuntimePref{
		{Runtime: "a"}, {Runtime: "b"},
	})
	driver := &fakeDriver{name: "a"}
	r := NewRunner(repo, registryWith(t, driver), &fakeWriter{}, &fakeProcess{}, &fakeLog{})
	_, err := r.Preview(context.Background(), model.RunRequest{Agent: "alpha"})
	if err == nil {
		t.Fatal("expected error for multi-runtime non-interactive")
	}
}

func TestRunner_ResolveRuntime_DefaultPicksOne(t *testing.T) {
	repo := agentstore.New(t.TempDir())
	mkAgentInRepo(t, repo, "alpha", []model.RuntimePref{
		{Runtime: "a"}, {Runtime: "b", Default: true},
	})
	driver := &fakeDriver{
		name: "b",
		plan: &runtime.Plan{},
	}
	// Note: only "b" registered — selecting it via Default should work
	// since we don't need "a".
	r := NewRunner(repo, registryWith(t, driver), &fakeWriter{}, &fakeProcess{}, &fakeLog{})
	pv, err := r.Preview(context.Background(), model.RunRequest{Agent: "alpha"})
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if pv.Runtime != "b" {
		t.Fatalf("runtime=%q want b", pv.Runtime)
	}
}

func TestRunner_ResolveRuntime_ExplicitOverride(t *testing.T) {
	repo := agentstore.New(t.TempDir())
	mkAgentInRepo(t, repo, "alpha", nil)
	driver := &fakeDriver{name: "explicit", plan: &runtime.Plan{}}
	r := NewRunner(repo, registryWith(t, driver), &fakeWriter{}, &fakeProcess{}, &fakeLog{})
	pv, err := r.Preview(context.Background(), model.RunRequest{Agent: "alpha", Runtime: "explicit"})
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if pv.Runtime != "explicit" {
		t.Fatalf("runtime=%q", pv.Runtime)
	}
}

func TestRunner_ResolveRuntime_NoRuntimes(t *testing.T) {
	repo := agentstore.New(t.TempDir())
	mkAgentInRepo(t, repo, "alpha", nil)
	r := NewRunner(repo, runtime.NewRegistry(), &fakeWriter{}, &fakeProcess{}, &fakeLog{})
	if _, err := r.Preview(context.Background(), model.RunRequest{Agent: "alpha"}); err == nil {
		t.Fatal("expected error for agent with no runtimes")
	}
}

func TestRunner_Run_AppliesAndLogs(t *testing.T) {
	repo := agentstore.New(t.TempDir())
	mkAgentInRepo(t, repo, "alpha", []model.RuntimePref{{Runtime: "fake"}})
	driver := &fakeDriver{
		name: "fake",
		plan: defaultPlan(),
		bnd:  runtime.Boundary{StateDir: "/tmp/avm-state"},
		launch: runtime.LaunchSpec{
			Bin: "/usr/bin/true",
		},
	}
	w := &fakeWriter{}
	p := &fakeProcess{exitCode: 0}
	log := &fakeLog{}
	r := NewRunner(repo, registryWith(t, driver), w, p, log)
	res, err := r.Run(context.Background(), model.RunRequest{Agent: "alpha"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !p.called {
		t.Fatal("process not called")
	}
	if w.applyCount != 1 {
		t.Fatalf("Apply called %d times", w.applyCount)
	}
	if len(log.records) != 1 || log.records[0].Agent != "alpha" {
		t.Fatalf("log=%+v", log.records)
	}
	if res.ExitCode != 0 {
		t.Fatalf("exit=%d", res.ExitCode)
	}
}

// With DriftAsk (default) and drift detected, Run must reject — this is
// the new plumbing-style gate. Caller must pass --drift to proceed.
func TestRunner_Run_DriftAskRejects(t *testing.T) {
	repo := agentstore.New(t.TempDir())
	mkAgentInRepo(t, repo, "alpha", []model.RuntimePref{{Runtime: "fake"}})
	driver := &fakeDriver{
		name:   "fake",
		plan:   defaultPlan(),
		bnd:    runtime.Boundary{StateDir: "/tmp/avm-state"},
		launch: runtime.LaunchSpec{Bin: "/usr/bin/true"},
	}
	w := &fakeWriter{
		dryRunResult: []model.DiffEntry{{Path: "/tmp/avm-test/managedfile", Reason: "updated"}},
	}
	log := &fakeLog{}
	r := NewRunner(repo, registryWith(t, driver), w, &fakeProcess{}, log)
	_, err := r.Run(context.Background(), model.RunRequest{Agent: "alpha"})
	if err == nil {
		t.Fatal("expected drift-detected error with DriftAsk")
	}
	se := AsError(err)
	if se == nil {
		t.Fatalf("want *Error, got %T %v", err, err)
	}
	if se.Code != CodeDriftDetected {
		t.Fatalf("want CodeDriftDetected, got %s", se.Code)
	}
	entries, ok := se.Details["entries"].([]model.DiffEntry)
	if !ok || len(entries) == 0 {
		t.Fatalf("want details.entries populated, got %+v", se.Details)
	}
	// Must NOT have applied or logged a run on a rejected attempt.
	if w.applyCount != 0 {
		t.Fatalf("apply should not be called when drift gate rejects, got %d", w.applyCount)
	}
	if len(log.records) != 0 {
		t.Fatalf("no run log expected on drift rejection, got %+v", log.records)
	}
}

// With DriftKeep explicitly set, Run proceeds and writes the run log.
func TestRunner_Run_DriftKeepProceeds(t *testing.T) {
	repo := agentstore.New(t.TempDir())
	mkAgentInRepo(t, repo, "alpha", []model.RuntimePref{{Runtime: "fake"}})
	driver := &fakeDriver{
		name:   "fake",
		plan:   defaultPlan(),
		bnd:    runtime.Boundary{StateDir: "/tmp/avm-state"},
		launch: runtime.LaunchSpec{Bin: "/usr/bin/true"},
	}
	w := &fakeWriter{
		dryRunResult: []model.DiffEntry{{Path: "/tmp/avm-test/managedfile", Reason: "updated"}},
	}
	log := &fakeLog{}
	r := NewRunner(repo, registryWith(t, driver), w, &fakeProcess{}, log)
	_, err := r.Run(context.Background(), model.RunRequest{
		Agent:       "alpha",
		DriftPolicy: model.DriftKeep,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(log.records) != 1 || len(log.records[0].Drift) != 1 {
		t.Fatalf("drift not recorded: %+v", log.records)
	}
}

func TestRunner_Run_ProcessErrorPropagates(t *testing.T) {
	repo := agentstore.New(t.TempDir())
	mkAgentInRepo(t, repo, "alpha", []model.RuntimePref{{Runtime: "fake"}})
	driver := &fakeDriver{
		name:   "fake",
		plan:   defaultPlan(),
		bnd:    runtime.Boundary{},
		launch: runtime.LaunchSpec{Bin: "/usr/bin/true"},
	}
	p := &fakeProcess{err: errors.New("boom")}
	log := &fakeLog{}
	r := NewRunner(repo, registryWith(t, driver), &fakeWriter{}, p, log)
	_, err := r.Run(context.Background(), model.RunRequest{Agent: "alpha"})
	if err == nil {
		t.Fatal("expected process error")
	}
	if len(log.records) != 1 {
		t.Fatalf("expected run log entry, got %+v", log.records)
	}
}

func TestMigrateLegacyBoundary_RenamesRuntimeFirstDir(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AVM_HOME", root)

	legacy := filepath.Join(root, "boundaries", "fake", "alpha")
	preferred := filepath.Join(root, "boundaries", "alpha", "fake")
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatalf("mkdir legacy boundary: %v", err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "state.txt"), []byte("kept"), 0o600); err != nil {
		t.Fatalf("write legacy state: %v", err)
	}

	err := migrateLegacyBoundary("alpha", "fake", runtime.Boundary{StateDir: preferred})
	if err != nil {
		t.Fatalf("migrateLegacyBoundary: %v", err)
	}
	if _, err := os.Stat(legacy); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy boundary should be moved, stat err=%v", err)
	}
	body, err := os.ReadFile(filepath.Join(preferred, "state.txt"))
	if err != nil {
		t.Fatalf("read migrated state: %v", err)
	}
	if string(body) != "kept" {
		t.Fatalf("state=%q want kept", string(body))
	}
}

func TestMigrateLegacyBoundary_RewritesInternalAbsoluteSymlinks(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AVM_HOME", root)

	legacy := filepath.Join(root, "boundaries", "codex", "mbti")
	preferred := filepath.Join(root, "boundaries", "mbti", "codex")
	target := filepath.Join(legacy, ".codex", "superpowers", "skills")
	link := filepath.Join(legacy, ".agents", "skills", "superpowers")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("mkdir link dir: %v", err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	err := migrateLegacyBoundary("mbti", "codex", runtime.Boundary{StateDir: preferred})
	if err != nil {
		t.Fatalf("migrateLegacyBoundary: %v", err)
	}
	migratedLink := filepath.Join(preferred, ".agents", "skills", "superpowers")
	got, err := os.Readlink(migratedLink)
	if err != nil {
		t.Fatalf("read migrated symlink: %v", err)
	}
	want := filepath.Join(preferred, ".codex", "superpowers", "skills")
	if got != want {
		t.Fatalf("symlink target=%q want %q", got, want)
	}
	if info, err := os.Stat(migratedLink); err != nil || !info.IsDir() {
		t.Fatalf("migrated symlink should resolve to directory, info=%v err=%v", info, err)
	}
}

func TestMigrateLegacyBoundary_PreservesExistingPreferredDir(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AVM_HOME", root)

	legacy := filepath.Join(root, "boundaries", "fake", "alpha")
	preferred := filepath.Join(root, "boundaries", "alpha", "fake")
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatalf("mkdir legacy boundary: %v", err)
	}
	if err := os.MkdirAll(preferred, 0o755); err != nil {
		t.Fatalf("mkdir preferred boundary: %v", err)
	}

	err := migrateLegacyBoundary("alpha", "fake", runtime.Boundary{StateDir: preferred})
	if err != nil {
		t.Fatalf("migrateLegacyBoundary: %v", err)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("legacy boundary should remain when preferred exists: %v", err)
	}
}

func writeServiceTestSkill(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir skill %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatalf("write skill %s: %v", dir, err)
	}
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}
