package gomod

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
)

var managerModules = map[string]fakeModule{
	"github.com/acme/lib": {
		list: []string{"v1.0.0", "v1.1.0", "v1.2.0-rc.1", "v1.2.0", "v1.3.0",
			"v1.3.1-0.20240110000000-abcdefabcdef", // pseudo-versions in a list are ignored
			"v2.0.0"},                              // another major's path
		mods: map[string]string{
			"v1.3.0": modWith("github.com/acme/lib", "\nretract (\n\tv1.2.0 // broken build\n\tv1.1.0\n)\n"),
			"v1.1.0": "module github.com/acme/lib\n\nrequire (\n\tgolang.org/x/text v0.14.0\n\tgithub.com/x/y v1.0.0 // indirect\n)\n",
		},
		times: map[string]string{"v1.3.0": "2024-03-01T00:00:00Z", "v1.0.0": "2023-01-01T00:00:00Z"},
	},
	"github.com/acme/untagged": {latest: "v0.0.0-20240102030405-abcdefabcdef"},
	"github.com/acme/gone": {
		list: []string{"v1.0.0"},
		mods: map[string]string{"v1.0.0": "// Deprecated: use github.com/acme/lib.\nmodule github.com/acme/gone\n"},
	},
}

func managerProject(t *testing.T, a *Adapter, gomod string) ecosystem.Project {
	t.Helper()
	dir := writeTree(t, map[string]string{"go.mod": gomod})
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
	if len(warnings) > 0 || len(projects) != 1 {
		t.Fatalf("Load: %v %v", projects, warnings)
	}
	return projects[0]
}

func TestPackage(t *testing.T) {
	_, srv := newFakeProxy(t, managerModules)
	a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(nil)})
	project := managerProject(t, a, "module m\n\ngo 1.21\n\nexclude github.com/acme/lib v1.0.0\n")
	info, err := a.Package(context.Background(), project, "github.com/acme/lib")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range info.Versions {
		s := v.Version
		if v.Prerelease {
			s += " pre"
		}
		if v.Deprecated != "" {
			s += " (" + v.Deprecated + ")"
		}
		if !v.Published.IsZero() {
			s += " " + v.Published.Format(time.DateOnly)
		}
		got = append(got, s)
	}
	want := []string{"v1.3.0 2024-03-01", "v1.2.0 (retracted: broken build)", "v1.2.0-rc.1 pre", "v1.1.0 (retracted by the module author)"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("versions:\ngot  %q\nwant %q", got, want)
	}
	if info.Source != strings.TrimSuffix(srv.URL, "/") || info.Repository != "" {
		t.Errorf("Source %q, Repository %q: a private proxy's module gets no repository link", info.Source, info.Repository)
	}

	untagged, err := a.Package(context.Background(), project, "github.com/acme/untagged")
	if err != nil || len(untagged.Versions) != 1 || untagged.Versions[0].Version != "v0.0.0-20240102030405-abcdefabcdef" {
		t.Errorf("untagged module: %+v, %v", untagged, err)
	}
	gone, err := a.Package(context.Background(), project, "github.com/acme/gone")
	if err != nil || gone.Deprecated != "use github.com/acme/lib." {
		t.Errorf("deprecated module: %+v, %v", gone, err)
	}
	if _, err := a.Package(context.Background(), project, "github.com/acme/missing"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("missing module: %v", err)
	}
}

func TestPackageRepositoryOnlyFromPublicProxy(t *testing.T) {
	_, srv := newFakeProxy(t, managerModules)
	a := New(Options{HTTP: mirror(srv), Env: envOf(nil)})
	info, err := a.Package(context.Background(), ecosystem.Project{Manifest: filepath.Join(t.TempDir(), "go.mod")}, "github.com/acme/lib")
	if err != nil {
		t.Fatal(err)
	}
	if info.Repository != "https://github.com/acme/lib" || info.Source != "https://proxy.golang.org" {
		t.Errorf("Repository %q, Source %q", info.Repository, info.Source)
	}
	for path, want := range map[string]string{
		"github.com/a/b/v3":      "https://github.com/a/b",
		"github.com/a/b/sub/x":   "https://github.com/a/b",
		"gitlab.com/g/p":         "https://gitlab.com/g/p",
		"golang.org/x/text":      "",
		"github.com/onlyowner":   "",
		"example.com/corp/thing": "",
	} {
		if got := repositoryURL(path); got != want {
			t.Errorf("repositoryURL(%s) = %q, want %q", path, got, want)
		}
	}
}

func TestSearch(t *testing.T) {
	p, srv := newFakeProxy(t, managerModules)
	siteFake, site := newFakePkgsite(t, nil, nil)
	a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, PkgSite: site.URL, Env: envOf(map[string]string{"GOPRIVATE": "corp.example/*"})})
	project := managerProject(t, a, "module m\n")
	ctx := context.Background()

	results, err := a.Search(ctx, project, "  github.com/acme/lib ", 5)
	if err != nil || len(results) != 1 {
		t.Fatalf("Search = %v, %v", results, err)
	}
	// v1.3.0 is the newest release; v2.0.0 belongs to /v2.
	if r := results[0]; r.Name != "github.com/acme/lib" || r.Latest != "v1.3.0" || r.Source != srv.URL {
		t.Errorf("result %+v", r)
	}
	if results, err := a.Search(ctx, project, "github.com/acme/missing", 5); err != nil || len(results) != 0 {
		t.Errorf("unknown path: %v, %v", results, err)
	}
	if results, err := a.Search(ctx, project, "", 5); err != nil || len(results) != 0 {
		t.Errorf("empty query: %v, %v", results, err)
	}
	// Without GOSUMDB and the public proxy, nothing is known public.
	if _, err := a.Search(ctx, project, "yaml parser", 5); err == nil || !strings.Contains(err.Error(), "is not the public Go proxy") {
		t.Errorf("keyword query: %v", err)
	}
	if heard := siteFake.requests(); len(heard) > 0 {
		t.Errorf("pkg.go.dev heard %q", heard)
	}
	before := p.requests()
	_, err = a.Search(ctx, project, "corp.example/secret", 5)
	if err == nil || err.Error() != "corp.example/secret: private module (GOPRIVATE); guget does not fetch it" {
		t.Errorf("private module: %v", err)
	}
	if _, err := a.Package(ctx, project, "corp.example/secret"); err == nil || !strings.Contains(err.Error(), "private module (GOPRIVATE)") {
		t.Errorf("Package of a private module: %v", err)
	}
	if _, err := a.Dependencies(ctx, project, "corp.example/secret", "v1.0.0"); err == nil || !strings.Contains(err.Error(), "private module (GOPRIVATE)") {
		t.Errorf("Dependencies of a private module: %v", err)
	}
	if p.requests() != before {
		t.Errorf("a private module path reached the proxy: %v", p.hits)
	}

	off := New(Options{HTTP: srv.Client(), Env: envOf(map[string]string{"GOPROXY": "off"})})
	if _, err := off.Search(ctx, project, "github.com/acme/lib", 5); err == nil || !strings.Contains(err.Error(), "GOPROXY=off") {
		t.Errorf("GOPROXY=off: %v", err)
	}
}

func TestDependencies(t *testing.T) {
	_, srv := newFakeProxy(t, managerModules)
	a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(nil)})
	got, err := a.Dependencies(context.Background(), ecosystem.Project{}, "github.com/acme/lib", "v1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	want := []ecosystem.DeclaredDependency{
		{Name: "golang.org/x/text", Spec: "v0.14.0", Kind: "require"},
		{Name: "github.com/x/y", Spec: "v1.0.0", Kind: "indirect"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	if _, err := a.Dependencies(context.Background(), ecosystem.Project{}, "github.com/acme/lib", "v2.0.0"); err == nil {
		t.Error("a v2 version of a v1 path was accepted")
	}
	if _, err := a.Dependencies(context.Background(), ecosystem.Project{}, "github.com/acme/lib", "v9.9.9-nope"); err == nil {
		t.Error("an unknown version was accepted")
	}
}

func TestRegistries(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".netrc"), []byte("machine goproxy.corp.example login u password p\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(envFile, []byte("GOPRIVATE=corp.example/*\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	type reg struct {
		Name, URL, Scope, ConfiguredIn string
		Public, Authenticated          bool
	}
	summarize := func(regs []ecosystem.Registry) []reg {
		var out []reg
		for _, r := range regs {
			out = append(out, reg{r.Name, r.URL, r.Scope, r.ConfiguredIn, r.Public, r.Authenticated})
		}
		return out
	}
	tests := []struct {
		name string
		env  map[string]string
		want []reg
	}{
		{"default", nil, []reg{
			{"", "https://proxy.golang.org", "all", "", true, false},
			{"direct", "direct", "modules the entries before it do not serve", "", false, false},
		}},
		{"corporate proxy and GOPRIVATE", map[string]string{
			"GOPROXY": "https://goproxy.corp.example/go,https://user:secret@other.example|https://proxy.golang.org,off",
			"HOME":    home, "USERPROFILE": home, "GOENV": envFile,
		}, []reg{
			{"", "https://proxy.golang.org", "modules the entries before it do not serve except GOPRIVATE=corp.example/*", "GOPROXY", true, false},
			{"", "https://goproxy.corp.example/go", "all except GOPRIVATE=corp.example/*", "GOPROXY", false, true},
			{"", "https://other.example", "modules the entries before it do not serve except GOPRIVATE=corp.example/*", "GOPROXY", false, true},
			{"off", "off", "none: GOPROXY=off fetches nothing", "GOPROXY", false, false},
			{"direct", "direct", "GOPRIVATE=corp.example/*", envFile, false, false},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := New(Options{Env: envOf(tt.env)})
			got := summarize(a.Registries(ecosystem.Project{}))
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got\n%+v\nwant\n%+v", got, tt.want)
			}
			for _, r := range a.Registries(ecosystem.Project{}) {
				if strings.Contains(r.URL, "secret") {
					t.Errorf("credentials in %s", r.URL)
				}
			}
		})
	}
}

func TestAddPlaces(t *testing.T) {
	a := testAdapter(nil)
	if got := ecosystem.PlaceKinds(a.AddPlaces(ecosystem.Project{Manifest: "/x/go.mod"})); !reflect.DeepEqual(got, []string{"require"}) {
		t.Errorf("go.mod: %v", got)
	}
	if got := ecosystem.PlaceKinds(a.AddPlaces(ecosystem.Project{Manifest: "/x/go.work"})); got != nil {
		t.Errorf("go.work: %v", got)
	}
}

func TestGraph(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.21\n\nrequire (\n\texample.com/a v1.1.0\n\texample.com/b v1.0.0 // indirect\n)\n",
	})
	output := `example.com/m example.com/a@v1.1.0
example.com/m example.com/b@v1.0.0
example.com/m go@1.21
go@1.21 toolchain@go1.21
example.com/a@v1.1.0 example.com/b@v1.0.0
example.com/a@v1.1.0 example.com/c@v1.0.0
example.com/a@v1.1.0 go@1.21
example.com/b@v1.0.0 example.com/c@v1.2.0
example.com/c@v1.0.0 example.com/d@v0.1.0
example.com/c@v1.2.0 example.com/a@v1.0.0
`
	var ran ecosystem.Command
	a := New(Options{Env: envOf(nil), Run: func(_ context.Context, c ecosystem.Command) ([]byte, error) {
		ran = c
		return []byte(output), nil
	}})
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
	graph, err := a.Graph(context.Background(), projects[0])
	if err != nil {
		t.Fatal(err)
	}
	if ran.Dir != dir || strings.Join(ran.Argv, " ") != "go mod graph" ||
		!reflect.DeepEqual(ran.Env, []string{"GOTOOLCHAIN=local", "GOWORK=off", "GOFLAGS=-mod=mod"}) {
		t.Errorf("ran %+v", ran)
	}
	type node struct {
		id       string
		direct   bool
		requires []string
	}
	var got []node
	for _, n := range graph.Nodes {
		g := node{id: n.Name + "@" + n.Version, direct: n.Direct}
		for _, j := range n.Requires {
			g.requires = append(g.requires, graph.Nodes[j.Node].Name+" "+j.Spec)
		}
		got = append(got, g)
	}
	// c@v1.0.0 is not selected, so d, which only it needs, is still in the
	// build list but nothing selected requires it. Each edge keeps the
	// version the requiring go.mod names: a asks for c v1.0.0, and b's
	// v1.2.0 is selected.
	want := []node{
		{"example.com/a@v1.1.0", true, []string{"example.com/b v1.0.0", "example.com/c v1.0.0"}},
		{"example.com/b@v1.0.0", false, []string{"example.com/c v1.2.0"}},
		{"example.com/c@v1.2.0", false, []string{"example.com/a v1.0.0"}},
		{"example.com/d@v0.1.0", false, nil},
	}
	if !reflect.DeepEqual(got, want) || graph.From != "go mod graph" {
		t.Errorf("graph %q:\ngot  %+v\nwant %+v", graph.From, got, want)
	}

	failing := New(Options{Env: envOf(nil), Run: func(context.Context, ecosystem.Command) ([]byte, error) {
		return nil, errors.New("go is not installed or not on PATH")
	}})
	if _, err := failing.Graph(context.Background(), projects[0]); err == nil || !strings.Contains(err.Error(), "go is not installed") {
		t.Errorf("failing go: %v", err)
	}
	if _, err := parseGraph([]byte("one two three\n"), nil); err == nil {
		t.Error("a malformed line was accepted")
	}
}

func TestGraphWorkspace(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"go.work":  "go 1.21\n\nuse ./a\n",
		"a/go.mod": "module example.com/a\n\nrequire example.com/x v1.0.0\n",
	})
	var ran ecosystem.Command
	a := New(Options{Env: envOf(nil), Run: func(_ context.Context, c ecosystem.Command) ([]byte, error) {
		ran = c
		return []byte("example.com/a example.com/x@v1.0.0\n"), nil
	}})
	graph, err := a.Graph(context.Background(), ecosystem.Project{Manifest: filepath.Join(dir, "go.work")})
	if err != nil {
		t.Fatal(err)
	}
	if ran.Dir != dir || !reflect.DeepEqual(ran.Env, []string{"GOTOOLCHAIN=local"}) {
		t.Errorf("ran %+v: the workspace graph runs in workspace mode, without -mod=mod", ran)
	}
	if len(graph.Nodes) != 1 || !graph.Nodes[0].Direct {
		t.Errorf("nodes %+v", graph.Nodes)
	}
}

func TestAssessPseudoUpgrade(t *testing.T) {
	_, srv := newFakeProxy(t, map[string]fakeModule{
		"github.com/acme/head": {
			list:   []string{"v1.0.0"},
			latest: "v1.0.1-0.20240301000000-bbbbbbbbbbbb",
		},
	})
	a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(nil)})
	project := managerProject(t, a, "module m\n\nrequire github.com/acme/head v1.0.1-0.20240101000000-aaaaaaaaaaaa\n")
	res := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0][0]
	current := project.Dependencies[0].Resolved
	if o := offerAt(current, res); res.Err != "" || o.Latest != "v1.0.1-0.20240301000000-bbbbbbbbbbbb" || o.Candidate != o.Latest {
		t.Errorf("a pseudo-version that no tag reaches is offered @latest, as go list -m -u does: %+v", res)
	}
}
