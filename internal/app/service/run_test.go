package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xz1220/agent-vm/internal/app/model"
	"github.com/xz1220/agent-vm/internal/infra/agentstore"
	"github.com/xz1220/agent-vm/internal/infra/process"
	"github.com/xz1220/agent-vm/internal/runtime"
)

// fakeWriter is a stand-in for managedfile.Writer that records calls.
type fakeWriter struct {
	dryRunResult []model.DiffEntry
	dryRunErr    error
	applyErr     error
	appliedFiles []runtime.ManagedFile
	applyCount   int
	dryRunCount  int
}

func (f *fakeWriter) DryRun(ctx context.Context, files []runtime.ManagedFile) ([]model.DiffEntry, error) {
	f.dryRunCount++
	return f.dryRunResult, f.dryRunErr
}

func (f *fakeWriter) Apply(ctx context.Context, files []runtime.ManagedFile) ([]model.DiffEntry, error) {
	f.applyCount++
	f.appliedFiles = append([]runtime.ManagedFile(nil), files...)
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

func TestRunner_PreviewDoesNotSyncProfileSkills_RunDoes(t *testing.T) {
	avmHome := t.TempDir()
	t.Setenv("AVM_HOME", avmHome)
	t.Setenv("HOME", t.TempDir())

	repo := agentstore.New(t.TempDir())
	mkAgentInRepo(t, repo, "mbti", []model.RuntimePref{{Runtime: "fake-a"}})

	boundaryA := filepath.Join(avmHome, "boundaries", "mbti", "fake-a")
	boundaryB := filepath.Join(avmHome, "boundaries", "mbti", "fake-b")
	writeServiceTestSkill(t, filepath.Join(boundaryA, "skills", "plan"), "# plan a\n")
	writeServiceTestSkill(t, filepath.Join(boundaryB, "skills", "plan"), "# plan b\n")

	driverA := &fakeDriver{
		name:   "fake-a",
		plan:   &runtime.Plan{},
		bnd:    runtime.Boundary{StateDir: boundaryA, SkillRoots: []runtime.SkillRoot{{Path: filepath.Join(boundaryA, "skills")}}},
		launch: runtime.LaunchSpec{Bin: "/usr/bin/true"},
	}
	driverB := &fakeDriver{
		name:   "fake-b",
		plan:   &runtime.Plan{},
		bnd:    runtime.Boundary{StateDir: boundaryB, SkillRoots: []runtime.SkillRoot{{Path: filepath.Join(boundaryB, "skills")}}},
		launch: runtime.LaunchSpec{Bin: "/usr/bin/true"},
	}
	r := NewRunner(repo, registryWith(t, driverA, driverB), &fakeWriter{}, &fakeProcess{}, &fakeLog{})

	shared, err := runtime.ProfileSharedSkillsDir("mbti")
	if err != nil {
		t.Fatalf("ProfileSharedSkillsDir: %v", err)
	}
	pv, err := r.Preview(context.Background(), model.RunRequest{
		Agent:   "mbti",
		Runtime: "fake-a",
	})
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if pv.Boundary.StateDir != boundaryA {
		t.Fatalf("Boundary.StateDir=%q want %q", pv.Boundary.StateDir, boundaryA)
	}
	if len(pv.Warnings) != 0 {
		t.Fatalf("preview warnings=%+v, want none", pv.Warnings)
	}
	if _, err := os.Stat(shared); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preview should not create shared skills dir, stat err=%v", err)
	}

	res, err := r.Run(context.Background(), model.RunRequest{
		Agent:   "mbti",
		Runtime: "fake-a",
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(shared, "plan", "SKILL.md")); err != nil {
		t.Fatalf("run should sync shared skill: %v", err)
	}
	if !containsWarningCode(res.Preview.Warnings, "profile-skill-conflict") {
		t.Fatalf("run preview warnings=%+v, want profile-skill-conflict", res.Preview.Warnings)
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

func TestApplyDriftPolicy(t *testing.T) {
	files := []runtime.ManagedFile{
		{Path: "/managed/updated", Contents: []byte("updated")},
		{Path: "/managed/created", Contents: []byte("created")},
		{Path: "/managed/unchanged", Contents: []byte("unchanged")},
	}
	drift := []model.DiffEntry{
		{Path: "/managed/updated", Reason: "updated"},
		{Path: "/managed/created", Reason: "created"},
	}

	tests := []struct {
		name      string
		policy    model.DriftPolicy
		wantPaths []string
		wantCode  string
	}{
		{
			name:      "discard applies every planned file",
			policy:    model.DriftDiscard,
			wantPaths: []string{"/managed/updated", "/managed/created", "/managed/unchanged"},
		},
		{
			name:      "keep excludes only updated drift paths",
			policy:    model.DriftKeep,
			wantPaths: []string{"/managed/created", "/managed/unchanged"},
		},
		{
			name:     "ask rejects detected drift",
			policy:   model.DriftAsk,
			wantCode: CodeDriftDetected,
		},
		{
			name:     "merge rejects until implemented",
			policy:   model.DriftMerge,
			wantCode: CodeDriftMergeUnsupported,
		},
		{
			name:     "unknown policy rejects",
			policy:   model.DriftPolicy("bogus"),
			wantCode: CodeValidation,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := applyDriftPolicy(files, drift, model.RunRequest{DriftPolicy: tt.policy}, "alpha", "fake")
			if tt.wantCode != "" {
				if err == nil {
					t.Fatalf("expected %s error", tt.wantCode)
				}
				se := AsError(err)
				if se == nil || se.Code != tt.wantCode {
					t.Fatalf("want code %s, got %T %v", tt.wantCode, err, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("applyDriftPolicy: %v", err)
			}
			if gotPaths := managedFilePaths(got); !equalStrings(gotPaths, tt.wantPaths) {
				t.Fatalf("paths=%+v want %+v", gotPaths, tt.wantPaths)
			}
		})
	}
}

// With DriftKeep explicitly set, Run proceeds but does not overwrite files
// whose existing managed contents were updated by the user.
func TestRunner_Run_DriftKeepSkipsUpdatedFiles(t *testing.T) {
	repo := agentstore.New(t.TempDir())
	mkAgentInRepo(t, repo, "alpha", []model.RuntimePref{{Runtime: "fake"}})
	driver := &fakeDriver{
		name: "fake",
		plan: &runtime.Plan{
			Files: []runtime.ManagedFile{
				{Path: "/tmp/avm-test/updated", Contents: []byte("updated")},
				{Path: "/tmp/avm-test/created", Contents: []byte("created")},
				{Path: "/tmp/avm-test/unchanged", Contents: []byte("unchanged")},
			},
		},
		bnd:    runtime.Boundary{StateDir: "/tmp/avm-state"},
		launch: runtime.LaunchSpec{Bin: "/usr/bin/true"},
	}
	w := &fakeWriter{
		dryRunResult: []model.DiffEntry{
			{Path: "/tmp/avm-test/updated", Reason: "updated"},
			{Path: "/tmp/avm-test/created", Reason: "created"},
		},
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
	if w.applyCount != 1 {
		t.Fatalf("Apply called %d times", w.applyCount)
	}
	wantApplied := []string{"/tmp/avm-test/created", "/tmp/avm-test/unchanged"}
	if gotApplied := managedFilePaths(w.appliedFiles); !equalStrings(gotApplied, wantApplied) {
		t.Fatalf("applied paths=%+v want %+v", gotApplied, wantApplied)
	}
	if len(log.records) != 1 || len(log.records[0].Drift) != 2 {
		t.Fatalf("drift not recorded: %+v", log.records)
	}
}

func TestRunner_Run_DriftMergeRejects(t *testing.T) {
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
	p := &fakeProcess{}
	log := &fakeLog{}
	r := NewRunner(repo, registryWith(t, driver), w, p, log)
	_, err := r.Run(context.Background(), model.RunRequest{
		Agent:       "alpha",
		DriftPolicy: model.DriftMerge,
	})
	if err == nil {
		t.Fatal("expected merge unsupported error")
	}
	se := AsError(err)
	if se == nil {
		t.Fatalf("want *Error, got %T %v", err, err)
	}
	if se.Code != CodeDriftMergeUnsupported {
		t.Fatalf("want CodeDriftMergeUnsupported, got %s", se.Code)
	}
	if !strings.Contains(se.Message, "merge-back into the Agent is not yet implemented") ||
		!strings.Contains(se.Message, "--drift keep") ||
		!strings.Contains(se.Message, "--drift discard") {
		t.Fatalf("unexpected message: %q", se.Message)
	}
	if se.Details["agent"] != "alpha" || se.Details["runtime"] != "fake" || se.Details["suggested_command"] == "" {
		t.Fatalf("missing merge error details: %+v", se.Details)
	}
	if w.applyCount != 0 {
		t.Fatalf("apply should not be called on merge rejection, got %d", w.applyCount)
	}
	if p.called {
		t.Fatal("process should not launch on merge rejection")
	}
	if len(log.records) != 0 {
		t.Fatalf("no run log expected on merge rejection, got %+v", log.records)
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

func containsWarningCode(items []model.Warning, want string) bool {
	for _, item := range items {
		if item.Code == want {
			return true
		}
	}
	return false
}

func managedFilePaths(files []runtime.ManagedFile) []string {
	paths := make([]string, 0, len(files))
	for _, file := range files {
		paths = append(paths, file.Path)
	}
	return paths
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
