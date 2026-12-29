package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/gomod"
	"github.com/nulifyer/guget/internal/edit"
)

// goEditModule loads a Go module whose go.mod requires example.com/lib,
// which no code imports, and has a go.sum.
func goEditModule(t *testing.T) (string, *ecoProject) {
	t.Helper()
	serveGoModules(t, map[string]string{"lib@v1.0.0": "module example.com/lib\n", "lib@v1.1.0": "module example.com/lib\n", "new@v1.2.0": "module example.com/new\n"},
		map[string]string{"lib": "v1.1.0", "new": "v1.2.0"})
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

// refreshesOf is steps as the CLI runs them.
func refreshesOf(steps []cliRestoreStep) []lockfileRefresh {
	out := make([]lockfileRefresh, len(steps))
	for i, s := range steps {
		out[i] = s.refresh()
	}
	return out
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

// The restore after an edit is planned from go.mod as written: go mod tidy
// drops a requirement no code imports, so go get must fetch the version
// the update wrote, not the one the project loaded with.
func TestGoRestoreAfterAnUpdateGetsTheWrittenVersion(t *testing.T) {
	root, p := goEditModule(t)
	pending := pendingChanges{}
	for i, dep := range p.project.Dependencies {
		if dep.Name == "example.com/lib" {
			pending.add(p, i)
		}
	}
	mustWriteFile(t, p.project.Manifest, "module example.com/app\n\ngo 1.22\n\nrequire example.com/lib v1.1.0 // indirect\n")
	steps := restoreRefreshes(asWritten(root, []*ecoProject{p}, []*ecoProject{p}), pending, nil)
	if got := goGets(steps); got != "go get example.com/lib@v1.1.0" {
		t.Errorf("go get = %q, want the written version; steps %v", got, steps)
	}
}

// r after an add fetches the module guget declared with go get, so go mod
// tidy does not take it out again.
func TestGoRestoreKeyGetsTheNewModule(t *testing.T) {
	root, p := goEditModule(t)
	changes, err := p.adapter.(*gomod.Adapter).AddDependency(context.Background(), nil, p.project, "example.com/new", "v1.2.0", "")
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
	steps := restoreRefreshes(asWritten(root, []*ecoProject{p}, []*ecoProject{p}), pending, nil)
	if got := goGets(steps); got != "go get example.com/new@v1.2.0" {
		t.Errorf("go get = %q; steps %v", got, steps)
	}
	if data, _ := os.ReadFile(p.project.Manifest); !strings.Contains(string(data), "example.com/new v1.2.0") {
		t.Errorf("go.mod:\n%s", data)
	}
}

// add --restore plans the install from go.mod as written, with the added
// module marked edited, so the restore's go mod tidy is followed by the go
// get that keeps it.
func TestGoRestoreAfterAnAddGetsTheNewModule(t *testing.T) {
	root, p := goEditModule(t)
	changes, err := p.adapter.(*gomod.Adapter).AddDependency(context.Background(), nil, p.project, "example.com/new", "v1.2.0", "")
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
	all, targets := restoreAsWritten(root, []*ecoProject{p}, []*ecoProject{p})
	steps := planEcoRestoreEdited(all, targets, nil, pending, nil)
	if got := goGets(refreshesOf(steps)); got != "go get example.com/new@v1.2.0" {
		t.Errorf("go get = %q; steps %+v", got, steps)
	}
	// The plan from the project as loaded has no go get.
	if got := goGets(refreshesOf(planEcoRestoreEdited([]*ecoProject{p}, []*ecoProject{p}, nil, nil, nil))); got != "" {
		t.Errorf("as loaded: go get = %q", got)
	}
}

// goAddProject is a Go module, with main.go as code, whose proxy knows
// example.com/new v1.2.0 and nothing else.
func goAddProject(t *testing.T, code string) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/example.com/new/@v/list":
			fmt.Fprint(w, "v1.2.0\n")
		case "/example.com/new/@v/v1.2.0.info", "/example.com/new/@latest":
			fmt.Fprint(w, `{"Version":"v1.2.0","Time":"2026-01-01T00:00:00Z"}`)
		case "/example.com/new/@v/v1.2.0.mod":
			fmt.Fprint(w, "module example.com/new\n\ngo 1.22\n")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(proxy.Close)
	t.Setenv("GOPROXY", proxy.URL)
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOENV", "off")
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "go.mod"), "module example.com/app\n\ngo 1.22\n\nrequire example.com/lib v1.0.0 // indirect\n")
	mustWriteFile(t, filepath.Join(root, "go.sum"), "")
	mustWriteFile(t, filepath.Join(root, "main.go"), code)
	return root
}

// guget add on a Go module with --restore keeps the module it added: the
// restore it runs includes the go get the module needs.
func TestGoAddWithRestoreKeepsTheModule(t *testing.T) {
	root := goAddProject(t, "package main\n\nfunc main() {}\n")
	var ran []string
	runtime := &cliRuntime{refresh: func(_ context.Context, step lockfileRefresh, _ io.Writer) error {
		for _, c := range step.commands {
			ran = append(ran, strings.Join(c.Argv, " "))
		}
		return nil
	}}
	code, stdout, stderr := runCLIWith(t, runtime, "add", "example.com/new", "--version", "v1.2.0", "--file", "go.mod", "--restore", "--project", root, "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	if !slices.Contains(ran, "go get example.com/new@v1.2.0") {
		t.Errorf("commands %q, want the go get of the added module", ran)
	}
}

// Without --restore, a later guget restore runs go mod tidy, which drops a
// module nothing imports: the warning says so instead of recommending it. A
// module the code imports stays, and gets the usual warning.
func TestGoAddWarnsThatALaterRestoreDropsAnUnimportedModule(t *testing.T) {
	const later = "or run guget restore --file go.mod later"
	for _, c := range []struct{ name, code, want, restore string }{
		{"unimported", "package main\n\nfunc main() {}\n",
			"go.sum is behind: import example.com/new, then run guget restore --file go.mod, which drops a module no package needs; add --restore keeps it", ""},
		{"imported", "package main\n\nimport _ \"example.com/new/sub\"\n\nfunc main() {}\n",
			"Guget runs no package manager; to bring go.sum up to date, pass --restore, " + later, "guget restore --file go.mod"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := goAddProject(t, c.code)
			code, stdout, stderr := runHermetic(t, "add", "example.com/new", "--version", "v1.2.0", "--file", "go.mod", "--project", root, "--format", "json")
			if code != ExitSuccess {
				t.Fatalf("exit %d: %s", code, stderr)
			}
			doc := decodePlan(t, stdout)
			if !slices.Contains(doc.Warnings, c.want) {
				t.Errorf("warnings %q, want %q", doc.Warnings, c.want)
			}
			if rows := doc.LockfilesBehind; len(rows) != 1 || rows[0].Restore != c.restore {
				t.Errorf("lockfilesBehind %+v, want one with restore %q", rows, c.restore)
			}
			if c.name == "unimported" && strings.Contains(stderr, later) {
				t.Errorf("stderr recommends the restore:\n%s", stderr)
			}
		})
	}
}
