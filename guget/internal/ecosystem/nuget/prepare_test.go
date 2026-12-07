package nuget

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// countingMSBuild answers dotnet msbuild -getItem for projects that each
// declare A 1.0.0 themselves, counting the evaluations of each project and
// how many ran at once.
type countingMSBuild struct {
	mu            sync.Mutex
	calls         map[string]int
	running, peak int
}

func (c *countingMSBuild) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	project := args[1]
	c.mu.Lock()
	c.calls[project]++
	c.running++
	c.peak = max(c.peak, c.running)
	c.mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	c.mu.Lock()
	c.running--
	c.mu.Unlock()
	path, _ := json.Marshal(project)
	return []byte(`{"Properties":{"TargetFramework":"net8.0"},"Items":{"PackageReference":[{"Identity":"A","Version":"1.0.0","DefiningProjectFullPath":` + string(path) + `}]}}`), nil
}

func (c *countingMSBuild) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, calls := range c.calls {
		n += calls
	}
	return n
}

// evaluatedProjects writes projects that static evaluation cannot settle
// (a Choose), each declaring A 1.0.0.
func evaluatedProjects(t *testing.T, names ...string) (string, []string) {
	t.Helper()
	root := t.TempDir()
	var paths []string
	for _, name := range names {
		path := filepath.Join(root, name, name+".csproj")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		project := `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>` +
			`<Choose><When Condition="'$(Flavor)' == 'x'"><PropertyGroup><Extra>true</Extra></PropertyGroup></When></Choose>` +
			`<ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`
		if err := os.WriteFile(path, []byte(project), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	return root, paths
}

// An update of one package in several projects that need MSBuild evaluates
// each project once, side by side, instead of one after another.
func TestUpdateOfSeveralProjectsEvaluatesThemTogether(t *testing.T) {
	_, paths := evaluatedProjects(t, "One", "Two", "Three")
	var targets []MutationTarget
	for _, path := range paths {
		project, err := msbuild.ParseCsproj(path)
		if err != nil {
			t.Fatal(err)
		}
		if CanEditLiteralDeclaration(project, "A") {
			t.Fatal("fixture must need MSBuild evaluation")
		}
		targets = append(targets, MutationTarget{Project: project})
	}
	runner := &countingMSBuild{calls: map[string]int{}}
	plan, _, _, err := PlanPackageMutation("update", "A", "2.0.0", targets, MutationOptions{StaticOwnership: true, Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes()) != len(paths) {
		t.Fatalf("plan changes %d files", len(plan.Changes()))
	}
	for _, path := range paths {
		if runner.calls[path] != 1 {
			t.Fatalf("evaluations: %v", runner.calls)
		}
	}
	if runtime.NumCPU() > 1 && runner.peak < 2 {
		t.Fatalf("the evaluations ran one at a time")
	}
}

// The TUI plans each declaration of a multi-project update with its own
// UpdateVersion call. PrepareUpdates evaluates their projects together
// first, and the calls under the same plan cache reuse those evaluations.
func TestPrepareUpdatesEvaluatesEachProjectOnceForTheTUI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData"))
	t.Setenv("DOTNET_CLI_HOME", home)
	t.Setenv("NUGET_COMMON_APPLICATION_DATA", t.TempDir())
	root, paths := evaluatedProjects(t, "One", "Two", "Three")
	runner := &countingMSBuild{calls: map[string]int{}}
	adapter := New(Options{Runner: runner})
	projects, warnings := adapter.Load(root, paths)
	if len(warnings) != 0 || len(projects) != len(paths) {
		t.Fatalf("loaded %d projects: %v", len(projects), warnings)
	}
	var refs []ecosystem.DependencyRef
	for _, project := range projects {
		for i, dep := range project.Dependencies {
			if strings.EqualFold(dep.Name, "A") {
				refs = append(refs, ecosystem.DependencyRef{Project: project, Dep: i})
			}
		}
	}
	ctx := ecosystem.WithPlanCache(context.Background())
	adapter.PrepareUpdates(ctx, refs)
	if runner.total() != len(paths) {
		t.Fatalf("prepared evaluations: %v", runner.calls)
	}
	if runtime.NumCPU() > 1 && runner.peak < 2 {
		t.Fatalf("the evaluations ran one at a time")
	}
	for _, ref := range refs {
		update, err := adapter.UpdateVersion(ctx, ref.Project, ref.Dep, "2.0.0")
		if err != nil {
			t.Fatal(err)
		}
		var written []string
		for _, change := range update.Changes {
			if !change.ReadOnly {
				written = append(written, string(change.After))
			}
		}
		if len(written) != 1 || !strings.Contains(written[0], `Version="2.0.0"`) {
			t.Fatalf("update writes %d files", len(written))
		}
	}
	if runner.total() != len(paths) {
		t.Fatalf("UpdateVersion evaluated again: %v", runner.calls)
	}
}

// Under a cache kept across updates, a project is evaluated once while
// the files static evaluation read are unchanged, and again once one of
// them changes.
func TestKeptPlanCacheEvaluatesAProjectOncePerRevision(t *testing.T) {
	_, paths := evaluatedProjects(t, "One")
	path := paths[0]
	runner := &countingMSBuild{calls: map[string]int{}}
	kept := ecosystem.NewKeptPlanCache()
	plan := func() {
		t.Helper()
		project, err := msbuild.ParseCsproj(path)
		if err != nil {
			t.Fatal(err)
		}
		ctx := ecosystem.WithKeptPlanCache(context.Background(), kept)
		if _, _, _, err := PlanPackageMutation("update", "A", "2.0.0", []MutationTarget{{Project: project}}, MutationOptions{Context: ctx, StaticOwnership: true, Runner: runner}); err != nil {
			t.Fatal(err)
		}
	}
	plan()
	plan()
	if runner.calls[path] != 1 {
		t.Fatalf("evaluations of the unchanged project: %d", runner.calls[path])
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	plan()
	if runner.calls[path] != 2 {
		t.Fatalf("evaluations after the project changed: %d", runner.calls[path])
	}
}
