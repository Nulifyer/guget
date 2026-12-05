package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// restoreWorkspace has two projects consuming one central file, a library
// referenced by one of them, and an unrelated project with its own props.
func restoreWorkspace(t *testing.T) (root string, projects map[string]*msbuild.ParsedProject) {
	t.Helper()
	root = t.TempDir()
	mustWriteFile(t, filepath.Join(root, "Directory.Packages.props"), `<Project>`+testCPMOn+`<ItemGroup><PackageVersion Include="Shared" Version="1.0.0" /></ItemGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "Directory.Build.props"), `<Project><PropertyGroup><RestorePackagesWithLockFile>true</RestorePackagesWithLockFile><RestoreLockedMode>true</RestoreLockedMode></PropertyGroup></Project>`)
	paths := map[string]string{
		"Lib":  writeCLIProject(t, root, "Lib", `<Project><ItemGroup><PackageReference Include="Shared" /></ItemGroup></Project>`),
		"App":  writeCLIProject(t, root, "App", `<Project><ItemGroup><ProjectReference Include="../Lib/Lib.csproj" /></ItemGroup></Project>`),
		"Tool": writeCLIProject(t, root, "Tool", `<Project><ItemGroup><PackageReference Include="Shared" /></ItemGroup></Project>`),
	}
	mustWriteFile(t, filepath.Join(root, "Lib", "packages.lock.json"), `{}`)
	mustWriteFile(t, filepath.Join(root, "App", "packages.lock.json"), `{}`)
	projects = map[string]*msbuild.ParsedProject{}
	for name, path := range paths {
		project, err := msbuild.ParseCsproj(path)
		if err != nil {
			t.Fatal(err)
		}
		projects[name] = project
	}
	return root, projects
}

func stepNames(steps []nuget.RestoreStep) []string {
	var names []string
	for _, step := range steps {
		name := strings.TrimSuffix(step.Project.FileName, ".csproj")
		if step.ForceEvaluate {
			name += "!"
		}
		names = append(names, name)
	}
	return names
}

func TestRestorePlanCoversConsumersOfChangedSharedFile(t *testing.T) {
	root, projects := restoreWorkspace(t)
	workspace := []*msbuild.ParsedProject{projects["App"], projects["Tool"], projects["Lib"]}
	steps := nuget.PlanRestore(workspace, []*msbuild.ParsedProject{projects["Tool"]}, []string{filepath.Join(root, "Directory.Packages.props")})
	// Lib before App, which references it; Tool has no lock file.
	if got := stepNames(steps); !slices.Equal(got, []string{"Lib!", "App!", "Tool"}) {
		t.Fatalf("steps = %v", got)
	}
	if !slices.Contains(steps[0].Args, "--force-evaluate") || steps[0].Args[1] != projects["Lib"].FilePath {
		t.Fatalf("args = %v", steps[0].Args)
	}
	// Lib was not asked for, so its step says why it is restored; Tool was.
	if steps[0].Requested || !strings.Contains(steps[0].Reason, "uses changed") || !steps[2].Requested {
		t.Fatalf("steps = %+v", steps)
	}
}

func TestRestorePlanFollowsProjectReferencesFromEditedProject(t *testing.T) {
	_, projects := restoreWorkspace(t)
	workspace := []*msbuild.ParsedProject{projects["App"], projects["Tool"], projects["Lib"]}
	steps := nuget.PlanRestore(workspace, []*msbuild.ParsedProject{projects["Lib"]}, []string{projects["Lib"].FilePath})
	if got := stepNames(steps); !slices.Equal(got, []string{"Lib!", "App!"}) {
		t.Fatalf("steps = %v", got)
	}
}

func TestRestorePlanWithoutEditsRestoresOnlyRequestedProjects(t *testing.T) {
	_, projects := restoreWorkspace(t)
	workspace := []*msbuild.ParsedProject{projects["App"], projects["Tool"], projects["Lib"]}
	// A plain restore must not regenerate a valid locked lock file.
	if got := stepNames(nuget.PlanRestore(workspace, []*msbuild.ParsedProject{projects["App"]}, nil)); !slices.Equal(got, []string{"App"}) {
		t.Fatalf("steps = %v", got)
	}
}

func TestRestorePlanForceEvaluateFollowsLockedMode(t *testing.T) {
	for _, test := range []struct {
		name     string
		props    string
		lockFile bool
		want     bool
	}{
		{name: "locked with lock file", props: `<RestoreLockedMode>true</RestoreLockedMode>`, lockFile: true, want: true},
		{name: "locked without lock file", props: `<RestoreLockedMode>true</RestoreLockedMode>`},
		{name: "not locked", props: `<RestorePackagesWithLockFile>true</RestorePackagesWithLockFile>`, lockFile: true},
		{name: "locked mode undecidable", props: `<RestoreLockedMode Condition="'$(ContinuousIntegrationBuild)' == 'true'">true</RestoreLockedMode>`, lockFile: true, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			path := writeCLIProject(t, root, "App", `<Project><PropertyGroup>`+test.props+`</PropertyGroup></Project>`)
			if test.lockFile {
				mustWriteFile(t, filepath.Join(root, "App", "packages.lock.json"), `{}`)
			}
			t.Setenv("ContinuousIntegrationBuild", "")
			os.Unsetenv("ContinuousIntegrationBuild")
			project, err := msbuild.ParseCsproj(path)
			if err != nil {
				t.Fatal(err)
			}
			steps := nuget.PlanRestore([]*msbuild.ParsedProject{project}, []*msbuild.ParsedProject{project}, []string{path})
			if len(steps) != 1 || steps[0].ForceEvaluate != test.want {
				t.Fatalf("steps = %+v", steps)
			}
		})
	}
}

// A lock file created after the project was read, such as by a restore, is
// found by the restore worker just before it runs, so the affected
// locked-mode project regenerates it instead of failing with NU1004. Planning
// itself still uses the existence recorded by the scan.
func TestRestoreWorkersRecheckLockFilesCreatedAfterTheScan(t *testing.T) {
	root, projects := restoreWorkspace(t)
	tool := projects["Tool"]
	if tool.LockFile.Exists {
		t.Fatal("Tool must have no lock file when read")
	}
	mustWriteFile(t, filepath.Join(root, "Tool", "packages.lock.json"), `{}`)
	workspace := []*msbuild.ParsedProject{projects["App"], projects["Lib"], tool}
	changed := []string{filepath.Join(root, "Directory.Packages.props")}
	steps := nuget.PlanRestore(workspace, nil, changed)
	if got := stepNames(steps); !slices.Equal(got, []string{"Lib!", "App!", "Tool"}) {
		t.Fatalf("planning consulted the disk: %v", got)
	}

	t.Run("CLI", func(t *testing.T) {
		var stderr bytes.Buffer
		var commands []string
		runtime := cliRuntime{stdout: io.Discard, stderr: &stderr, runCommand: func(_ context.Context, _ string, args []string, _ io.Reader, _, _ io.Writer) error {
			commands = append(commands, strings.Join(args, " "))
			return nil
		}}
		if _, code := runtime.restoreProjects(context.Background(), steps, false); code != ExitSuccess {
			t.Fatalf("code = %d", code)
		}
		if len(commands) != 3 || commands[2] != "restore "+tool.FilePath+" --force-evaluate" {
			t.Fatalf("commands = %q", commands)
		}
		if !strings.Contains(stderr.String(), tool.FilePath+": locked-mode lock file is regenerated") {
			t.Fatalf("stderr = %s", stderr.String())
		}
	})
	t.Run("TUI", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir()) // the restores fail; the arguments are counted first
		planned := adapterRestore(t, root, workspace, workspace, changed)
		result, ok := runRestoreSteps(context.Background(), planned, changed, 0, func(int, string, string) {})().(restoreResultMsg)
		if !ok || result.projects != 3 || result.regenerated != 3 {
			t.Fatalf("result = %+v", result)
		}
	})
	if steps[2].ForceEvaluate || slices.Contains(steps[2].Args, "--force-evaluate") {
		t.Fatal("the worker changed the planned step")
	}
	// Not in locked mode, or not affected by an edit: no change.
	unaffected := nuget.RestoreStep{Project: tool, Args: []string{"restore", tool.FilePath}}
	if got := unaffected.WithCurrentLockFile(); got.ForceEvaluate {
		t.Fatal("an unaffected project regenerated its lock file")
	}
	unlocked := *tool
	unlocked.LockFile.LockedMode = msbuild.LockSettingFalse
	if got := (nuget.RestoreStep{Project: &unlocked, Args: []string{"restore"}, Reason: "changed"}).WithCurrentLockFile(); got.ForceEvaluate {
		t.Fatal("a project outside locked mode regenerated its lock file")
	}
}

// The TUI plans restores on its event loop, so planning uses the lock-file
// existence recorded when the project was read instead of asking the disk.
func TestRestorePlanUsesLockFileExistenceFromTheScan(t *testing.T) {
	root, projects := restoreWorkspace(t)
	lib := projects["Lib"]
	if !lib.LockFile.Exists || projects["Tool"].LockFile.Exists {
		t.Fatalf("scan recorded Lib=%v Tool=%v", lib.LockFile.Exists, projects["Tool"].LockFile.Exists)
	}
	if err := os.Remove(filepath.Join(root, "Lib", "packages.lock.json")); err != nil {
		t.Fatal(err)
	}
	adapter, loaded := loadNuGetAdapter(t, root, []*msbuild.ParsedProject{projects["App"], lib, projects["Tool"]})
	m := NewApp(t.TempDir(), &workspaceSnapshot{}, nil, BuiltFlags{})
	var selected *ecoProject
	for _, p := range loaded {
		m.eco.projects = append(m.eco.projects, &ecoProject{adapter: adapter, project: p})
		if p.Manifest == lib.FilePath {
			selected = m.eco.projects[len(m.eco.projects)-1]
		}
	}
	m.pendingRestoreChanges = []string{lib.FilePath}
	if effect := m.startRestore([]*ecoProject{selected}); effect == nil || m.restoringProjects != 2 {
		t.Fatalf("restore planned %d projects", m.restoringProjects)
	}
	steps := adapterRestore(t, root, []*msbuild.ParsedProject{projects["App"], lib, projects["Tool"]}, []*msbuild.ParsedProject{lib}, m.pendingRestoreChanges)
	if len(steps) == 0 || steps[0].Manifests[0] != lib.FilePath || !steps[0].Regenerates {
		t.Fatalf("planning consulted the disk instead of the scan: %+v", steps)
	}
}

// loadNuGetAdapter loads workspace through the NuGet adapter as the TUI
// does, from the projects as the scan read them.
func loadNuGetAdapter(t *testing.T, root string, workspace []*msbuild.ParsedProject) (*nuget.Adapter, []ecosystem.Project) {
	t.Helper()
	adapter := nuget.New(nuget.Options{})
	adapter.UseParsed(nil, workspace...)
	files := make([]string, len(workspace))
	for i, p := range workspace {
		files[i] = p.FilePath
	}
	loaded, warnings := adapter.Load(root, files)
	if len(warnings) > 0 {
		t.Fatalf("load warnings: %v", warnings)
	}
	return adapter, loaded
}

// adapterRestore is the adapter's restore plan for requested after the
// edits of changed, as the TUI's r and R ask for it.
func adapterRestore(t *testing.T, root string, workspace, requested []*msbuild.ParsedProject, changed []string) []ecosystem.RestoreStep {
	t.Helper()
	adapter, loaded := loadNuGetAdapter(t, root, workspace)
	req := ecosystem.RestoreRequest{Projects: loaded, Changed: changed}
	for i, p := range loaded {
		for _, r := range requested {
			if p.Manifest == r.FilePath {
				req.Requested = append(req.Requested, i)
			}
		}
	}
	return adapter.Restore(req)
}

// restoreProjects runs a NuGet restore plan (nuget.PlanRestore) as the CLI runs
// the NuGet adapter's steps, for tests that plan without loading a
// workspace.
func (r *cliRuntime) restoreProjects(ctx context.Context, steps []nuget.RestoreStep, interactive bool) ([]restoreRow, ExitCode) {
	contract := nuget.RestoreSteps(steps)
	plan := make([]cliRestoreStep, len(steps))
	for i, step := range steps {
		name := step.Project.FileName
		if name == "" {
			name = filepath.Base(step.Project.FilePath)
		}
		project := ecosystem.Project{Ecosystem: ecosystem.NuGet, Manifest: step.Project.FilePath, Name: name}
		plan[i] = cliRestoreStep{RestoreStep: contract[i], project: project, requested: step.Requested}
	}
	return r.runRestorePlan(ctx, plan, interactive)
}

func TestTUIRestoreKeepsUnrestoredEditsUntilARestoreSucceeds(t *testing.T) {
	_, projects := restoreWorkspace(t)
	m := NewApp(t.TempDir(), &workspaceSnapshot{}, nil, BuiltFlags{})
	changed := []string{projects["Lib"].FilePath}
	m.ctx.Saving = true
	m.HandleEvent(writeResultMsg{changed: changed, written: 1})
	if !slices.Equal(m.pendingRestoreChanges, changed) {
		t.Fatalf("pending = %v", m.pendingRestoreChanges)
	}
	m.HandleEvent(restoreResultMsg{err: errTestRestore, covered: changed})
	if len(m.pendingRestoreChanges) != 1 {
		t.Fatal("a failed restore must keep the edits pending")
	}
	m.HandleEvent(restoreResultMsg{covered: changed})
	if len(m.pendingRestoreChanges) != 0 {
		t.Fatalf("pending after success = %v", m.pendingRestoreChanges)
	}
}

var errTestRestore = &testError{"restore failed"}

type testError struct{ message string }

func (e *testError) Error() string { return e.message }
