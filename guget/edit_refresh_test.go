package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/gomod"
	"github.com/nulifyer/guget/internal/edit"
)

// goEditModule loads a Go module whose go.mod requires example.com/lib,
// which no code imports, and has a go.sum.
func goEditModule(t *testing.T) (string, *ecoProject) {
	t.Helper()
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "go.mod"), "module example.com/app\n\ngo 1.22\n\nrequire example.com/lib v1.0.0 // indirect\n")
	mustWriteFile(t, filepath.Join(root, "go.sum"), "")
	mustWriteFile(t, filepath.Join(root, "main.go"), "package main\n\nfunc main() {}\n")
	adapter := gomod.New(gomod.Options{})
	projects, warnings := adapter.Load(root, []string{filepath.Join(root, "go.mod")})
	if len(projects) != 1 || len(warnings) > 0 {
		t.Fatalf("projects %+v, warnings %q", projects, warnings)
	}
	return root, &ecoProject{adapter: adapter, project: projects[0]}
}

// goGets is the go get command line of steps, or "".
func goGets(steps []lockfileRefresh) string {
	for _, step := range steps {
		for _, c := range step.commands {
			if len(c.Argv) > 1 && c.Argv[0] == "go" && c.Argv[1] == "get" {
				return strings.Join(c.Argv, " ")
			}
		}
	}
	return ""
}

// The lockfile update after an edit is planned from go.mod as written: go
// mod tidy drops a requirement no code imports, so go get must fetch the
// version the update wrote, not the one the project loaded with.
func TestGoLockfileUpdateAfterAnUpdateGetsTheWrittenVersion(t *testing.T) {
	root, p := goEditModule(t)
	pending := pendingChanges{}
	for i, dep := range p.project.Dependencies {
		if dep.Name == "example.com/lib" {
			pending.add(p, i)
		}
	}
	mustWriteFile(t, p.project.Manifest, "module example.com/app\n\ngo 1.22\n\nrequire example.com/lib v1.1.0 // indirect\n")
	steps := editRefreshesAsWritten(root, []*ecoProject{p}, []*ecoProject{p}, pending)
	if got := goGets(steps); got != "go get example.com/lib@v1.1.0" {
		t.Errorf("go get = %q, want the written version; steps %v", got, steps)
	}
}

// After an add, the module guget declared is fetched with go get, so go
// mod tidy does not take it out again.
func TestGoLockfileUpdateAfterAnAddGetsTheNewModule(t *testing.T) {
	root, p := goEditModule(t)
	changes, err := p.adapter.(*gomod.Adapter).AddDependency(context.Background(), p.project, "example.com/new", "v1.2.0", "")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := edit.NewPlan(changes...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.ApplyContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	pending := pendingChanges{}
	pending.addName(p.project.Manifest, "example.com/new", gomod.KindRequire)
	steps := editRefreshesAsWritten(root, []*ecoProject{p}, []*ecoProject{p}, pending)
	if got := goGets(steps); got != "go get example.com/new@v1.2.0" {
		t.Errorf("go get = %q; steps %v", got, steps)
	}
	if data, _ := os.ReadFile(p.project.Manifest); !strings.Contains(string(data), "example.com/new v1.2.0") {
		t.Errorf("go.mod:\n%s", data)
	}
}
