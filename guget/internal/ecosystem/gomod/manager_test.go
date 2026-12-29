package gomod

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/updates"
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
	if _, err := a.Package(context.Background(), project, "github.com/acme/missing"); !errors.Is(err, ecosystem.ErrPackageNotFound) || !strings.Contains(err.Error(), "not found") {
		t.Errorf("missing module: %v", err)
	}
	// With "direct" next in GOPROXY the module's own repository may have it.
	a = New(Options{HTTP: srv.Client(), Proxy: srv.URL + ",direct", Env: envOf(nil)})
	if _, err := a.Package(context.Background(), managerProject(t, a, "module m\n"), "github.com/acme/missing"); err == nil || errors.Is(err, ecosystem.ErrPackageNotFound) {
		t.Errorf("missing module with direct: %v", err)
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

// TestAssessAdd checks what add chooses from: versions judged by the go
// line, without reading every go.mod, retracted versions left out, and
// +incompatible ones left out of a module that has a go.mod.
func TestAssessAdd(t *testing.T) {
	const path = "github.com/acme/grown"
	lib := fakeModule{list: []string{"v2.0.0+incompatible"}, mods: map[string]string{}}
	for minor := range 60 {
		v, goLine := fmt.Sprintf("v1.%d.0", minor), "1.20"
		if minor > 23 {
			goLine = "1.30"
		}
		lib.list = append(lib.list, v)
		lib.mods[v] = "module " + path + "\n\ngo " + goLine + "\n"
	}
	lib.mods["v1.59.0"] += "\nretract v1.23.0 // broken\n"
	proxy, srv := newFakeProxy(t, map[string]fakeModule{path: lib})
	a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(nil)})
	for _, tt := range []struct{ gomod, want string }{
		{"module m\n\ngo 1.21\n", "v1.22.0"},
		{"module m\n\ngo 1.30\n", "v1.59.0"},
		{"module m\n", "v1.59.0"},
		{"module m\n\ngo 1.16\n", ""},
	} {
		project := managerProject(t, a, tt.gomod)
		info, err := a.Package(context.Background(), project, path)
		if err != nil {
			t.Fatal(err)
		}
		got := updates.Choose(updates.Input{V: a.Versioning(), Versions: a.AssessAdd(context.Background(), project, path, "", info)}, updates.CompatibleStable)
		if got.Update != tt.want {
			t.Errorf("%q: add takes %q, want %q", tt.gomod, got.Update, tt.want)
		}
	}
	proxy.mu.Lock()
	defer proxy.mu.Unlock()
	reads := 0
	for _, v := range lib.list {
		reads += proxy.hits["/"+path+"/@v/"+v+".mod"]
	}
	if reads > 2*maxCompatProbes {
		t.Errorf("read %d go.mod files for two searches", reads)
	}
}

// TestAddWithoutARelease checks that add takes what go get takes of a
// module with no release: its newest prerelease, or with no tags its
// newest commit's pseudo-version, when the project's go line fits it.
func TestAddWithoutARelease(t *testing.T) {
	const untagged, pre, pseudo = "github.com/acme/untagged", "github.com/acme/pre", "v0.0.0-20240102030405-0123456789ab"
	mod := func(path string) string { return "module " + path + "\n\ngo 1.21\n" }
	_, srv := newFakeProxy(t, map[string]fakeModule{
		untagged: {latest: pseudo, mods: map[string]string{pseudo: mod(untagged)}},
		pre:      {list: []string{"v0.1.0-rc.1", "v0.1.0-rc.2"}, mods: map[string]string{"v0.1.0-rc.1": mod(pre), "v0.1.0-rc.2": mod(pre)}},
	})
	a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(nil)})
	for _, tt := range []struct{ path, goLine, want, latest string }{
		{untagged, "1.21", pseudo, pseudo},
		{untagged, "1.20", "", pseudo},
		{pre, "1.21", "v0.1.0-rc.2", "v0.1.0-rc.2"},
	} {
		project := managerProject(t, a, "module m\n\ngo "+tt.goLine+"\n")
		info, err := a.Package(context.Background(), project, tt.path)
		if err != nil {
			t.Fatal(err)
		}
		versions := a.AssessAdd(context.Background(), project, tt.path, "", info)
		got := model.ChooseAdd(a, []*ecosystem.Assessment{{Versions: versions, Recommended: info.Recommended}}, updates.CompatibleStable, nil)
		if got.Update != tt.want || got.Latest != tt.latest {
			t.Errorf("%s under go %s: add takes %q of %q, want %q of %q", tt.path, tt.goLine, got.Update, got.Latest, tt.want, tt.latest)
		}
	}
}
