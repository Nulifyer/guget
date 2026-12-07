package gomod

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/mod/module"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// writeModCache puts go.mod files where the go command keeps them in a
// module cache, and returns the cache.
func writeModCache(t *testing.T, mods map[string]string) string {
	t.Helper()
	cache := t.TempDir()
	for id, text := range mods {
		path, version, _ := strings.Cut(id, "@")
		file, err := cachedModPath(cache, module.Version{Path: path, Version: version})
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Dir(file), 0o755)
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return cache
}

// graphLines are g's requirements as `go mod graph` prints them.
func graphLines(t *testing.T, a *Adapter, project ecosystem.Project) []string {
	t.Helper()
	l, workspace, err := a.graphLoader(project)
	if err != nil {
		t.Fatal(err)
	}
	mg, err := l.moduleGraph(context.Background(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	return mg.lines()
}

func nodeSummary(g ecosystem.Graph) []string {
	var out []string
	for _, n := range g.Nodes {
		line := n.Name + "@" + n.Version
		if n.Direct {
			line = "* " + line
		}
		for _, r := range n.Requires {
			line += " -> " + g.Nodes[r.Node].Name + " " + r.Spec
		}
		out = append(out, line)
	}
	return out
}

// TestGraphFromGoModFiles builds a module's graph with no go command, from
// go.mod files in the module cache and on a proxy. a, b and local are
// pruned (go 1.21), so the graph has their requirements but not
// theirs; old has no go line, so everything below it is loaded. The main
// module replaces p with another version and local with a directory, and
// excludes x v1.0.0.
func TestGraphFromGoModFiles(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no go command to ask
	mod := func(goLine string, reqs ...string) string {
		s := "module m\n"
		if goLine != "" {
			s += "\ngo " + goLine + "\n"
		}
		for _, r := range reqs {
			s += "\nrequire " + r + "\n"
		}
		return s
	}
	proxy, srv := newFakeProxy(t, map[string]fakeModule{
		"example.com/b":      {mods: map[string]string{"v1.0.0": mod("1.21", "example.com/c v1.2.0")}},
		"example.com/c":      {mods: map[string]string{"v1.0.0": mod("1.21", "example.com/never v1.0.0"), "v1.2.0": mod("1.21", "example.com/never v1.0.0")}},
		"example.com/old":    {mods: map[string]string{"v1.0.0": mod("", "example.com/deep v1.0.0")}},
		"example.com/deep":   {mods: map[string]string{"v1.0.0": mod("1.21", "example.com/deeper v1.0.0", "example.com/x v1.0.0")}},
		"example.com/deeper": {mods: map[string]string{"v1.0.0": mod("1.21")}},
		"example.com/p":      {mods: map[string]string{"v1.0.0": mod("1.21", "example.com/wrong v1.0.0"), "v1.0.1": mod("1.21", "example.com/q v1.0.0")}},
	})
	cache := writeModCache(t, map[string]string{
		// Only the module cache has a's go.mod, and the private module's.
		"example.com/a@v1.1.0":     mod("1.21", "example.com/b v1.0.0", "example.com/c v1.0.0"),
		"corp.example/priv@v0.3.0": mod("1.22", "example.com/b v1.0.0"),
	})
	dir := writeTree(t, map[string]string{
		"go.mod": `module example.com/m

go 1.21

require (
	corp.example/priv v0.3.0
	example.com/a v1.1.0
	example.com/local v1.0.0
	example.com/old v1.0.0
	example.com/p v1.0.0
	example.com/b v1.0.0 // indirect
)

replace example.com/p v1.0.0 => example.com/p v1.0.1

replace example.com/local => ./local

exclude example.com/x v1.0.0
`,
		"local/go.mod": "module example.com/local\n\ngo 1.21\n\nrequire example.com/r v1.0.0\n",
	})
	a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(map[string]string{"GOMODCACHE": cache, "GOPRIVATE": "corp.example"})})
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	want := []string{
		"corp.example/priv@v0.3.0 example.com/b@v1.0.0",
		"example.com/a@v1.1.0 example.com/b@v1.0.0",
		"example.com/a@v1.1.0 example.com/c@v1.0.0",
		"example.com/b@v1.0.0 example.com/c@v1.2.0",
		"example.com/deep@v1.0.0 example.com/deeper@v1.0.0",
		"example.com/local@v1.0.0 example.com/r@v1.0.0",
		"example.com/m corp.example/priv@v0.3.0",
		"example.com/m example.com/a@v1.1.0",
		"example.com/m example.com/b@v1.0.0",
		"example.com/m example.com/local@v1.0.0",
		"example.com/m example.com/old@v1.0.0",
		"example.com/m example.com/p@v1.0.0",
		"example.com/old@v1.0.0 example.com/deep@v1.0.0",
		"example.com/p@v1.0.0 example.com/q@v1.0.0",
	}
	if got := graphLines(t, a, projects[0]); !reflect.DeepEqual(got, want) {
		t.Errorf("go mod graph lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, path := range []string{"/example.com/c/@v/v1.0.0.mod", "/example.com/c/@v/v1.2.0.mod", "/example.com/p/@v/v1.0.0.mod", "/corp.example/priv/@v/v0.3.0.mod"} {
		if n := proxy.hit(path); n != 0 {
			t.Errorf("fetched %s: pruned, replaced, cached, or private", path)
		}
	}

	g, err := a.Graph(context.Background(), projects[0])
	if err != nil {
		t.Fatal(err)
	}
	if g.From != "go.mod files" {
		t.Errorf("From = %q", g.From)
	}
	// c@v1.0.0 is not selected and c@v1.2.0's go.mod is pruned away, so c
	// requires nothing. Each edge keeps the version the requiring go.mod
	// names.
	wantNodes := []string{
		"* corp.example/priv@v0.3.0 -> example.com/b v1.0.0",
		"* example.com/a@v1.1.0 -> example.com/b v1.0.0 -> example.com/c v1.0.0",
		"example.com/b@v1.0.0 -> example.com/c v1.2.0",
		"example.com/c@v1.2.0",
		"example.com/deep@v1.0.0 -> example.com/deeper v1.0.0",
		"example.com/deeper@v1.0.0",
		"* example.com/local@v1.0.0 -> example.com/r v1.0.0",
		"* example.com/old@v1.0.0 -> example.com/deep v1.0.0",
		"* example.com/p@v1.0.0 -> example.com/q v1.0.0",
		"example.com/q@v1.0.0",
		"example.com/r@v1.0.0",
	}
	if got := nodeSummary(g); !reflect.DeepEqual(got, wantNodes) {
		t.Errorf("nodes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantNodes, "\n"))
	}
	if g.Nodes[0].Source != SourceDirect {
		t.Errorf("private module's Source = %q", g.Nodes[0].Source)
	}
}

// A module only version control serves must be in the module cache; guget
// says which one is missing.
func TestGraphNeedsAPrivateGoModInTheCache(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.21\n\nrequire corp.example/priv v0.3.0\n",
	})
	_, srv := newFakeProxy(t, nil)
	a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(map[string]string{"GOMODCACHE": t.TempDir(), "GOPRIVATE": "corp.example"})})
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
	_, err := a.Graph(context.Background(), projects[0])
	if err == nil || !strings.Contains(err.Error(), "corp.example/priv@v0.3.0") || !strings.Contains(err.Error(), "not in the module cache") {
		t.Errorf("err = %v", err)
	}
}

// TestGraphWorkspaceLoadsMovedVersions follows modload's workspace mode:
// every requirement of a workspace module is loaded, and lib, whose
// selected v1.2.0 is higher than a asks for, is loaded again with its
// requirements followed. go.work's replace wins.
func TestGraphWorkspaceLoadsMovedVersions(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	mod := func(reqs ...string) string {
		s := "module m\n\ngo 1.21\n"
		for _, r := range reqs {
			s += "\nrequire " + r + "\n"
		}
		return s
	}
	_, srv := newFakeProxy(t, map[string]fakeModule{
		"example.com/lib":   {mods: map[string]string{"v1.0.0": mod("example.com/dep v1.0.0"), "v1.2.0": mod("example.com/dep v1.1.0", "example.com/extra v1.0.0")}},
		"example.com/dep":   {mods: map[string]string{"v1.0.0": mod(), "v1.1.0": mod()}},
		"example.com/extra": {mods: map[string]string{"v1.0.0": mod("example.com/wrong v1.0.0")}},
	})
	dir := writeTree(t, map[string]string{
		"go.work":     "go 1.21\n\nuse (\n\t./a\n\t./b\n)\n\nreplace example.com/extra v1.0.0 => ./fork\n",
		"a/go.mod":    "module example.com/a\n\ngo 1.21\n\nrequire example.com/lib v1.0.0\n\nreplace example.com/extra => example.com/extra v9.9.9\n",
		"b/go.mod":    "module example.com/b\n\ngo 1.21\n\nrequire example.com/lib v1.2.0\n",
		"fork/go.mod": "module example.com/extra\n\ngo 1.21\n\nrequire example.com/z v1.0.0\n",
	})
	a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(map[string]string{"GOMODCACHE": t.TempDir()})})
	project := ecosystem.Project{Manifest: filepath.Join(dir, "go.work")}
	want := []string{
		"example.com/a example.com/lib@v1.0.0",
		"example.com/b example.com/lib@v1.2.0",
		"example.com/extra@v1.0.0 example.com/z@v1.0.0",
		"example.com/lib@v1.0.0 example.com/dep@v1.0.0",
		"example.com/lib@v1.2.0 example.com/dep@v1.1.0",
		"example.com/lib@v1.2.0 example.com/extra@v1.0.0",
	}
	if got := graphLines(t, a, project); !reflect.DeepEqual(got, want) {
		t.Errorf("go mod graph lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	g, err := a.Graph(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	wantNodes := []string{
		"example.com/dep@v1.1.0",
		"example.com/extra@v1.0.0 -> example.com/z v1.0.0",
		"* example.com/lib@v1.2.0 -> example.com/dep v1.1.0 -> example.com/extra v1.0.0",
		"example.com/z@v1.0.0",
	}
	if got := nodeSummary(g); !reflect.DeepEqual(got, wantNodes) {
		t.Errorf("nodes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantNodes, "\n"))
	}
}

// A go.mod that `go mod tidy` would change, whose root is lower than the
// version the graph selects, is read as the go command reads it: the root
// moves up and its requirements are loaded.
func TestGraphRaisesAnUntidyRoot(t *testing.T) {
	mod := func(reqs ...string) string {
		s := "module m\n\ngo 1.21\n"
		for _, r := range reqs {
			s += "\nrequire " + r + "\n"
		}
		return s
	}
	_, srv := newFakeProxy(t, map[string]fakeModule{
		"example.com/a": {mods: map[string]string{"v1.0.0": mod("example.com/b v1.2.0")}},
		"example.com/b": {mods: map[string]string{"v1.0.0": mod(), "v1.2.0": mod("example.com/c v1.0.0")}},
	})
	dir := writeTree(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.21\n\nrequire (\n\texample.com/a v1.0.0\n\texample.com/b v1.0.0\n)\n",
	})
	a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(map[string]string{"GOMODCACHE": t.TempDir()})})
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
	g, err := a.Graph(context.Background(), projects[0])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"* example.com/a@v1.0.0 -> example.com/b v1.2.0", "* example.com/b@v1.2.0 -> example.com/c v1.0.0", "example.com/c@v1.0.0"}
	if got := nodeSummary(g); !reflect.DeepEqual(got, want) {
		t.Errorf("nodes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestGoAtLeast(t *testing.T) {
	for v, want := range map[string]bool{"1.17": true, "1.16": false, "1.21.0": true, "1.22rc1": true, "1.9": false, "2.0": true, "": false, "1": false} {
		if got := goAtLeast(v, 1, 17); got != want {
			t.Errorf("goAtLeast(%q) = %v", v, got)
		}
	}
}
