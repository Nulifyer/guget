package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/libman"
	"github.com/nulifyer/guget/internal/edit"
	ui "github.com/nulifyer/guget/internal/ui"
)

// sharedFileRemovals are workspaces that declare one package more than once
// in a file, and the files once it is removed. gone are the files the
// removal deletes.
var sharedFileRemovals = []struct {
	name, pkg   string
	files, want map[string]string
	gone        []string
	// scope selects the targets on the command line.
	scope []string
}{
	{
		name: "npm sections", pkg: "react", scope: []string{"--all"},
		files: map[string]string{"package.json": "{\n  \"name\": \"app\",\n  \"dependencies\": {\n    \"react\": \"1.0.0\",\n    \"vue\": \"1.0.0\"\n  },\n  \"devDependencies\": {\n    \"react\": \"1.0.0\",\n    \"zod\": \"1.0.0\"\n  }\n}\n"},
		want:  map[string]string{"package.json": "{\n  \"name\": \"app\",\n  \"dependencies\": {\n    \"vue\": \"1.0.0\"\n  },\n  \"devDependencies\": {\n    \"zod\": \"1.0.0\"\n  }\n}\n"},
	},
	{
		name: "requirements two projects list", pkg: "numpy", scope: []string{"--all"},
		files: map[string]string{
			"base.txt":             "numpy==1.0 ; python_version < '3.9'\nflask==1.0\nnumpy==1.1 ; python_version >= '3.9'\n",
			"requirements.txt":     "-r base.txt\n",
			"requirements-dev.txt": "-r base.txt\nblack==1.0\n",
		},
		want: map[string]string{"base.txt": "flask==1.0\n", "requirements.txt": "-r base.txt\n", "requirements-dev.txt": "-r base.txt\nblack==1.0\n"},
	},
	{
		name: "Maven POM", pkg: "g:a", scope: []string{"--all"},
		files: map[string]string{"pom.xml": "<project>\n  <groupId>g</groupId><artifactId>x</artifactId><version>1</version>\n  <dependencies>\n    <dependency><groupId>g</groupId><artifactId>a</artifactId><version>1.0.0</version></dependency>\n    <dependency><groupId>g</groupId><artifactId>b</artifactId><version>1.0.0</version></dependency>\n    <dependency><groupId>g</groupId><artifactId>a</artifactId><version>1.0.0</version><classifier>tests</classifier></dependency>\n  </dependencies>\n</project>\n"},
		want:  map[string]string{"pom.xml": "<project>\n  <groupId>g</groupId><artifactId>x</artifactId><version>1</version>\n  <dependencies>\n    <dependency><groupId>g</groupId><artifactId>b</artifactId><version>1.0.0</version></dependency>\n  </dependencies>\n</project>\n"},
	},
	{
		name: "LibMan folders with a shared file", pkg: "jquery", scope: []string{"--all"},
		files: map[string]string{
			"libman.json":           "{\n  \"defaultProvider\": \"cdnjs\",\n  \"libraries\": [\n    {\"library\": \"jquery@3.4.1\", \"destination\": \"wwwroot/lib\", \"files\": [\"shared.js\", \"a.js\"]},\n    {\"library\": \"jquery@3.4.1\", \"destination\": \"wwwroot/lib\", \"files\": [\"shared.js\", \"b.js\"]}\n  ]\n}\n",
			"wwwroot/lib/shared.js": "s", "wwwroot/lib/a.js": "a", "wwwroot/lib/b.js": "b", "wwwroot/keep.js": "k",
		},
		want: map[string]string{"libman.json": "{\n  \"defaultProvider\": \"cdnjs\",\n  \"libraries\": []\n}\n", "wwwroot/keep.js": "k"},
		gone: []string{"wwwroot/lib/shared.js", "wwwroot/lib/a.js", "wwwroot/lib/b.js"},
	},
	{
		name: "pnpm catalog that prunes", pkg: "react", scope: []string{"--all"},
		files: map[string]string{
			"package.json":        "{\"name\": \"root\", \"private\": true, \"packageManager\": \"pnpm@10.12.1\"}\n",
			"pnpm-workspace.yaml": "packages:\n  - a\n  - b\ncatalogPrune: true\ncatalog:\n  react: 1.0.0\n  vue: 1.0.0\n",
			"a/package.json":      "{\n  \"name\": \"a\",\n  \"dependencies\": {\n    \"react\": \"catalog:\",\n    \"vue\": \"catalog:\"\n  }\n}\n",
			"b/package.json":      "{\n  \"name\": \"b\",\n  \"dependencies\": {\n    \"react\": \"catalog:\",\n    \"vue\": \"catalog:\"\n  }\n}\n",
		},
		want: map[string]string{
			"pnpm-workspace.yaml": "packages:\n  - a\n  - b\ncatalogPrune: true\ncatalog:\n  vue: 1.0.0\n",
			"a/package.json":      "{\n  \"name\": \"a\",\n  \"dependencies\": {\n    \"vue\": \"catalog:\"\n  }\n}\n",
			"b/package.json":      "{\n  \"name\": \"b\",\n  \"dependencies\": {\n    \"vue\": \"catalog:\"\n  }\n}\n",
		},
	},
}

func writeWorkspace(t *testing.T, files map[string]string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "ws")
	for name, content := range files {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	return root
}

func checkWorkspace(t *testing.T, root string, want map[string]string, gone []string) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if got := readFile(t, filepath.Join(root, filepath.FromSlash(name))); got != want[name] {
			t.Errorf("%s:\n%s\nwant:\n%s", name, got, want[name])
		}
	}
	for _, name := range gone {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(name))); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still there", name)
		}
	}
}

// loadShared gives m the projects of root, in the order the app lists them.
func loadShared(t *testing.T, m *App, root string) {
	t.Helper()
	m.eco.projects, m.projectDir = nil, root
	adapters := newEcosystemAdapters()
	tree, err := walkWorkspace(root, workspaceScanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	byAdapter, problems := loadEcosystems(root, adapters, tree, false)
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	for _, a := range adapters {
		for _, p := range byAdapter[a] {
			m.eco.projects = append(m.eco.projects, &ecoProject{adapter: a, project: p})
		}
	}
}

func refsNamed(m *App, name string) []ecoRef {
	var refs []ecoRef
	for _, p := range m.eco.projects {
		for i, d := range p.project.Dependencies {
			if d.Name == name {
				refs = append(refs, ecoRef{p, i})
			}
		}
	}
	return refs
}

// One d, and one remove, takes every declaration of a package, also when
// they share a file.
func TestRemoveTakesEveryDeclarationInOneRun(t *testing.T) {
	for _, c := range sharedFileRemovals {
		t.Run(c.name+"/tui", func(t *testing.T) {
			isolateEcosystemHome(t)
			root := writeWorkspace(t, c.files)
			m, _, _ := newActionTestApp(t, "")
			loadShared(t, m, root)
			refs := refsNamed(m, c.pkg)
			if len(refs) < 2 {
				t.Fatalf("%d declarations", len(refs))
			}
			msg := m.removeEcoPackage(c.pkg, refs)()
			if result := actionWriteResult(t, msg); result.err != nil || result.problem != "" || !strings.HasPrefix(result.summary, "✓ Removed "+c.pkg) || strings.Contains(result.summary, "again") {
				t.Errorf("err %v, problem %q, summary %q", result.err, result.problem, result.summary)
			}
			checkWorkspace(t, root, c.want, c.gone)
		})
		t.Run(c.name+"/cli", func(t *testing.T) {
			isolateEcosystemHome(t)
			root := writeWorkspace(t, c.files)
			code, stdout, stderr := runHermetic(t, append([]string{"remove", c.pkg, "--project", root}, c.scope...)...)
			if code != ExitSuccess || strings.Contains(stderr, "again") {
				t.Errorf("code %d\nstdout %s\nstderr %s", code, stdout, stderr)
			}
			checkWorkspace(t, root, c.want, c.gone)
		})
	}
}

// d on a package.json that declares the package twice, by its keys.
func TestDRemovesBothSectionsOfOneManifest(t *testing.T) {
	c := sharedFileRemovals[0]
	isolateEcosystemHome(t)
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			io.WriteString(w, `{}`)
			return
		}
		fmt.Fprintf(w, `{"name":%q,"dist-tags":{"latest":"1.0.0"},"versions":{"1.0.0":{}}}`, strings.TrimPrefix(r.URL.Path, "/"))
	}))
	t.Cleanup(registry.Close)
	t.Setenv("npm_config_registry", registry.URL+"/")
	root := writeWorkspace(t, c.files)
	g := newGoldenApp(t, root, 140, 40)
	g.selectProject("All Projects")
	g.m.focus = focusPackages
	g.m.selectPackageByName("react")
	g.handleKey("d")
	g.handle(ui.KeyPress(ui.Key{Code: 'y'}))
	g.settle()
	checkWorkspace(t, root, c.want, nil)
	if status := g.m.ctx.StatusLine; !strings.Contains(status, "Removed react") || strings.Contains(status, "again") {
		t.Errorf("status %q", status)
	}
}

// Two LibMan libraries that share a folder and an installed file: the plan
// deletes each file once.
func TestRemoveOfLibrariesSharingAFileDeletesItOnce(t *testing.T) {
	root := writeWorkspace(t, map[string]string{
		"libman.json":           "{\n  \"defaultProvider\": \"cdnjs\",\n  \"libraries\": [\n    {\"library\": \"jquery@3.4.1\", \"destination\": \"wwwroot/lib\", \"files\": [\"shared.js\", \"a.js\"]},\n    {\"library\": \"moment.js@2.0.0\", \"destination\": \"wwwroot/lib\", \"files\": [\"shared.js\", \"b.js\"]}\n  ]\n}\n",
		"wwwroot/lib/shared.js": "s", "wwwroot/lib/a.js": "a", "wwwroot/lib/b.js": "b",
	})
	m, _, _ := newActionTestApp(t, "")
	loadShared(t, m, root)
	refs := append(refsNamed(m, "jquery"), refsNamed(m, "moment.js")...)
	if _, ok := refs[0].project.adapter.(*libman.Adapter); !ok || len(refs) != 2 {
		t.Fatalf("refs = %+v", refs)
	}
	plan, err := planEcoRemove(t.Context(), refs, m.eco.projects)
	if err != nil || plan.refused > 0 {
		t.Fatalf("err %v, refused %q", err, plan.refusal)
	}
	deleted := map[string]int{}
	for _, change := range plan.changes() {
		if change.Delete {
			deleted[filepath.Base(change.Path)]++
		}
	}
	if want := map[string]int{"shared.js": 1, "a.js": 1, "b.js": 1}; !maps.Equal(deleted, want) {
		t.Errorf("deletes %v, want %v", deleted, want)
	}
	rows := map[string]int{}
	for _, row := range plan.rows {
		rows[row.Operation]++
	}
	if want := map[string]int{"remove reference": 2, "delete file": 3}; !maps.Equal(rows, want) {
		t.Errorf("rows %v, want %v", rows, want)
	}
}

// add writes to every target that shares a file in one run, with the shared
// entry once and one row for each file an add changes.
func TestAddToTargetsSharingAFile(t *testing.T) {
	for _, c := range []struct {
		name, pkg   string
		targets     []string
		kind        string
		files, want map[string]string
	}{
		{
			name: "pnpm catalog", pkg: "zod", targets: []string{"a/package.json", "b/package.json"}, kind: "dependencies",
			files: map[string]string{
				"package.json":        "{\"name\": \"root\", \"private\": true, \"packageManager\": \"pnpm@10.12.1\"}\n",
				"pnpm-workspace.yaml": "packages:\n  - a\n  - b\ncatalogMode: strict\ncatalog:\n  vue: 1.0.0\n",
				"a/package.json":      "{\n  \"name\": \"a\",\n  \"dependencies\": {\n    \"vue\": \"catalog:\"\n  }\n}\n",
				"b/package.json":      "{\n  \"name\": \"b\",\n  \"dependencies\": {\n    \"vue\": \"catalog:\"\n  }\n}\n",
			},
			want: map[string]string{
				"pnpm-workspace.yaml": "packages:\n  - a\n  - b\ncatalogMode: strict\ncatalog:\n  vue: 1.0.0\n  zod: ^0.6.9\n",
				"a/package.json":      "{\n  \"name\": \"a\",\n  \"dependencies\": {\n    \"vue\": \"catalog:\",\n    \"zod\": \"catalog:\"\n  }\n}\n",
				"b/package.json":      "{\n  \"name\": \"b\",\n  \"dependencies\": {\n    \"vue\": \"catalog:\",\n    \"zod\": \"catalog:\"\n  }\n}\n",
			},
		},
		{
			name: "Gradle catalog", pkg: "com.f:extra", targets: []string{"a/build.gradle", "b/build.gradle"}, kind: "implementation",
			files: map[string]string{
				"settings.gradle":           "include 'a', 'b'\n",
				"gradle/libs.versions.toml": "[libraries]\ncore = \"com.f:core:1.0.0\"\n",
				"a/build.gradle":            "dependencies {\n    implementation libs.core\n}\n",
				"b/build.gradle":            "dependencies {\n    implementation libs.core\n}\n",
			},
			want: map[string]string{
				"a/build.gradle": "dependencies {\n    implementation libs.core\n    implementation libs.extra\n}\n",
				"b/build.gradle": "dependencies {\n    implementation libs.core\n    implementation libs.extra\n}\n",
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			isolateEcosystemHome(t)
			resetEcosystemsAfter(t)
			useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
				if pm, ok := a.(ecosystem.PackageManager); ok {
					return publishedManager{pm}
				}
				return a
			})
			root := writeWorkspace(t, c.files)
			args := []string{"add", c.pkg, "--project", root, "--version", "0.6.9", "--kind", c.kind, "--format", "json"}
			for _, target := range c.targets {
				args = append(args, "--file", target)
			}
			code, stdout, stderr := runHermetic(t, args...)
			if code != ExitSuccess || strings.Contains(stderr, "again") {
				t.Fatalf("code %d: %s", code, stderr)
			}
			if plan := decodePlan(t, stdout); len(plan.Changes) != 3 || len(plan.Changed) != 3 {
				t.Errorf("rows %+v, changed %v", plan.Changes, plan.Changed)
			}
			checkWorkspace(t, root, c.want, nil)
			if c.name == "Gradle catalog" {
				if got := readFile(t, filepath.Join(root, "gradle", "libs.versions.toml")); strings.Count(got, "com.f:extra") != 1 {
					t.Errorf("libs.versions.toml:\n%s", got)
				}
			}
		})
	}
}

// Two targets that need one entry at different versions: the second is
// counted as refused with the conflict's text, and the plan keeps the first.
func TestAddsOfOneEntryAtTwoVersions(t *testing.T) {
	isolateEcosystemHome(t)
	root := writeWorkspace(t, map[string]string{
		"package.json":        "{\"name\": \"root\", \"private\": true, \"packageManager\": \"pnpm@10.12.1\"}\n",
		"pnpm-workspace.yaml": "packages:\n  - a\n  - b\ncatalogMode: strict\ncatalog:\n  vue: 1.0.0\n",
		"a/package.json":      "{\n  \"name\": \"a\"\n}\n",
		"b/package.json":      "{\n  \"name\": \"b\"\n}\n",
	})
	m, _, _ := newActionTestApp(t, "")
	loadShared(t, m, root)
	var plan ecoChangePlan
	add := func(manifest, version string) error {
		for _, p := range m.eco.projects {
			if p.project.Manifest != filepath.Join(root, filepath.FromSlash(manifest)) {
				continue
			}
			err := plan.addTo(p, func(pending []edit.Change) ([]edit.Change, error) {
				return p.adapter.(ecosystem.PackageManager).AddDependency(context.Background(), pending, p.project, "zod", version, "dependencies")
			}, "add reference", "zod", version)
			if err != nil {
				plan.refuse(p, err, err.Error())
			}
			return err
		}
		t.Fatalf("no project %s", manifest)
		return nil
	}
	if err := add("a/package.json", "3.0.0"); err != nil {
		t.Fatal(err)
	}
	before, rows := plan.changes(), len(plan.rows)
	err := add("b/package.json", "4.0.0")
	const want = "catalog.zod in pnpm-workspace.yaml is already being set to ^3.0.0 and cannot also be set to ^4.0.0"
	var conflict *ecosystem.PendingConflictError
	if !errors.As(err, &conflict) || err.Error() != want || plan.refused != 1 || plan.refusal != want {
		t.Errorf("err %v, refused %d %q", err, plan.refused, plan.refusal)
	}
	if after := plan.changes(); len(plan.rows) != rows || !slices.EqualFunc(before, after, edit.Change.Same) {
		t.Errorf("the refused add changed the plan: %+v", after)
	}
	if err := add("b/package.json", "3.0.0"); err != nil || len(plan.changes()) != 3 {
		t.Errorf("the same version: %v, %d changes", err, len(plan.changes()))
	}
}
