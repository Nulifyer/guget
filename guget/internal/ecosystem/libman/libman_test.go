package libman

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
	"github.com/nulifyer/guget/internal/ecosystem/osv/osvtest"
	"github.com/nulifyer/guget/internal/updates"
)

const scenarios = "../testdata/scenarios"

func load(t *testing.T, a *Adapter, root string) map[string]ecosystem.Project {
	t.Helper()
	var files []string
	filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if d.IsDir() && (d.Name() == "wwwroot" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if !d.IsDir() && a.Wants(d.Name()) {
			files = append(files, path)
		}
		return nil
	})
	projects, warnings := a.Load(root, files)
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	out := map[string]ecosystem.Project{}
	for _, p := range projects {
		rel, _ := filepath.Rel(root, p.Manifest)
		out[filepath.ToSlash(rel)] = p
	}
	return out
}

func deps(p ecosystem.Project) map[string]ecosystem.Dependency {
	out := map[string]ecosystem.Dependency{}
	for _, d := range p.Dependencies {
		out[d.Name] = d
	}
	return out
}

func TestLoadAspnetWebLibmanAndVendored(t *testing.T) {
	root, _ := filepath.Abs(filepath.Join(scenarios, "aspnet-react"))
	projects := load(t, New(Options{}), root)
	if len(projects) != 1 {
		t.Fatalf("projects = %v, want only Web (Api has no client libraries)", projects)
	}
	web, ok := projects["Web/libman.json"]
	if !ok {
		t.Fatalf("projects = %v", projects)
	}
	got := deps(web)
	for _, want := range []struct{ name, kind, version, source string }{
		{"jquery", "library", "3.5.1", ProviderCdnjs},
		{"bootstrap", "library", "5.1.3", ProviderJsDelivr},
		{"@microsoft/signalr", "library", "6.0.0", ProviderUnpkg},
		// Copied in by the ASP.NET Core template, read from the banners.
		{"jquery", "vendored", "3.7.1", ProviderVendored},
		{"bootstrap", "vendored", "5.3.3", ProviderVendored},
		{"jquery-validation", "vendored", "1.21.0", ProviderVendored},
		{"jquery-validation-unobtrusive", "vendored", "4.0.0", ProviderVendored},
	} {
		found := false
		for _, d := range web.Dependencies {
			if d.Name == want.name && d.Kind == want.kind {
				found = true
				if d.Resolved != want.version || d.Source != want.source {
					t.Errorf("%s %s = %s from %s, want %s from %s", want.kind, want.name, d.Resolved, d.Source, want.version, want.source)
				}
				if want.kind == "vendored" && d.Edit.Supported {
					t.Errorf("vendored %s must not be editable", want.name)
				}
			}
		}
		if !found {
			t.Errorf("missing %s %s; have %v", want.kind, want.name, got)
		}
	}
	if len(web.Dependencies) != 7 {
		t.Errorf("dependencies = %d, want 7", len(web.Dependencies))
	}
}

func TestLoadStandaloneDestinationsCoverVendoredFiles(t *testing.T) {
	root := t.TempDir()
	src, _ := filepath.Abs(filepath.Join(scenarios, "standalone-libman"))
	for _, name := range []string{"StandaloneLibman.csproj", "libman.json"} {
		data, _ := os.ReadFile(filepath.Join(src, name))
		os.WriteFile(filepath.Join(root, name), data, 0o644)
	}
	// libman restored jQuery into its destination: not a vendored copy.
	os.MkdirAll(filepath.Join(root, "wwwroot", "lib", "jquery"), 0o755)
	os.WriteFile(filepath.Join(root, "wwwroot", "lib", "jquery", "jquery.js"), []byte("/*! jQuery v3.4.1 */"), 0o644)
	projects := load(t, New(Options{}), root)
	p := projects["libman.json"]
	if len(p.Dependencies) != 3 {
		t.Fatalf("dependencies = %+v, want the 3 libman libraries only", p.Dependencies)
	}
	got := deps(p)
	if got["bootstrap"].Source != ProviderUnpkg || got["font-awesome"].Source != ProviderCdnjs {
		t.Errorf("providers = %+v", got)
	}
}

func TestUpdateVersionRewritesLibraryOnly(t *testing.T) {
	root := t.TempDir()
	src, _ := filepath.Abs(filepath.Join(scenarios, "standalone-libman", "libman.json"))
	data, _ := os.ReadFile(src)
	os.WriteFile(filepath.Join(root, "libman.json"), data, 0o644)
	os.WriteFile(filepath.Join(root, "App.csproj"), []byte("<Project Sdk=\"Microsoft.NET.Sdk.Web\"/>"), 0o644)
	a := New(Options{})
	p := load(t, a, root)["libman.json"]
	index := -1
	for i, d := range p.Dependencies {
		if d.Name == "jquery" {
			index = i
		}
	}
	change, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, index, "3.7.1"))
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(string(data), `"jquery@3.4.1"`, `"jquery@3.7.1"`, 1); string(change.After) != want {
		t.Errorf("after =\n%s", change.After)
	}
	for _, bad := range []int{-1, len(p.Dependencies)} {
		if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, bad, "3.7.1")); err == nil {
			t.Errorf("index %d is out of range but was accepted", bad)
		}
	}
}

func TestUpdateVersionPicksDuplicateByIndex(t *testing.T) {
	root := t.TempDir()
	manifest := `{"defaultProvider":"cdnjs","libraries":[
		{"library":"jquery@3.4.1","destination":"wwwroot/lib/a"},
		{"library":"jquery@3.4.1","destination":"wwwroot/lib/b"}]}`
	os.WriteFile(filepath.Join(root, "libman.json"), []byte(manifest), 0o644)
	a := New(Options{})
	p := load(t, a, root)["libman.json"]
	if len(p.Dependencies) != 2 {
		t.Fatalf("dependencies = %+v", p.Dependencies)
	}
	change, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, 1, "3.7.1"))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(manifest, `"jquery@3.4.1","destination":"wwwroot/lib/b"`, `"jquery@3.7.1","destination":"wwwroot/lib/b"`, 1)
	if string(change.After) != want {
		t.Errorf("after =\n%s", change.After)
	}
}

func TestAuditFailureIsAnAdvisoryError(t *testing.T) {
	cdnjs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"version":"3.7.1","versions":["3.4.1","3.7.1"]}`)
	}))
	defer cdnjs.Close()
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r) // no bulk advisory endpoint
	}))
	defer registry.Close()
	var osvCalls int
	osvAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		osvCalls++
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer osvAPI.Close()
	shared := osv.New(osv.Options{API: osvAPI.URL})
	reg := npm.New(npm.Options{Home: t.TempDir(), OSV: shared, Env: func(k string) string {
		if k == "npm_config_registry" {
			return registry.URL
		}
		return ""
	}}).Registry()
	a := New(Options{NPM: reg, CdnjsAPI: cdnjs.URL + "/"})
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "libman.json"), []byte(`{"defaultProvider":"cdnjs","libraries":[{"library":"jquery@3.4.1","destination":"wwwroot/lib/jquery"}]}`), 0o644)
	p := load(t, a, root)["libman.json"]
	got := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0][0]
	if got.Err != "" || got.AdvisoryErr == "" || latestFor(got) != "3.7.1" {
		t.Errorf("jquery = %+v; want AdvisoryErr with the versions intact", got)
	}
	if osvCalls == 0 {
		t.Error("the shared OSV client from npm.Options was not used")
	}
}

func TestAssessUsesCdnjsAndNpm(t *testing.T) {
	var cdnjsCalls, npmCalls int
	cdnjs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnjsCalls++
		switch r.URL.Path {
		case "/libraries/jquery":
			io.WriteString(w, `{"version":"3.7.1","versions":["3.4.1","3.5.1","3.7.1","4.0.0-beta","3.7.1.1"]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer cdnjs.Close()
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		npmCalls++
		switch r.URL.Path {
		case "/-/npm/v1/security/advisories/bulk":
			io.WriteString(w, `{"jquery":[{"title":"XSS in jQuery.htmlPrefilter","url":"https://github.com/advisories/GHSA-gxr4-xjj5-5px2","severity":"moderate","vulnerable_versions":">=1.2.0 <3.5.0"}]}`)
		case "/bootstrap":
			io.WriteString(w, `{"dist-tags":{"latest":"5.3.8"},"versions":{"4.6.2":{"deprecated":"upgrade"},"5.3.8":{}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer registry.Close()
	reg := npm.New(npm.Options{Home: t.TempDir(), Env: func(k string) string {
		if k == "npm_config_registry" {
			return registry.URL
		}
		return ""
	}}).Registry()
	a := New(Options{NPM: reg, CdnjsAPI: cdnjs.URL + "/"})
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "libman.json"), []byte(`{"defaultProvider":"cdnjs","libraries":[
		{"library":"jquery@3.4.1","destination":"wwwroot/lib/jquery"},
		{"provider":"unpkg","library":"bootstrap@4.6.2","destination":"wwwroot/lib/bootstrap"}]}`), 0o644)
	p := load(t, a, root)["libman.json"]
	results := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0]
	jq, bs := results[0], results[1]
	if latestFor(jq) != "3.7.1" || len(jq.Advisories) != 1 || jq.Err != "" {
		t.Errorf("jquery = %+v", jq)
	}
	if latestFor(bs) != "5.3.8" || len(bs.Advisories) != 0 || bs.Err != "" {
		t.Errorf("bootstrap = %+v", bs)
	}
	// Every version the provider lists, newest first; cdnjs's four-part
	// versions, which node-semver cannot read, come last.
	if got := versionList(jq.Versions); got != "4.0.0-beta(pre) 3.7.1 3.5.1 3.4.1 3.7.1.1" {
		t.Errorf("jquery Versions = %s", got)
	}
	if got := versionList(bs.Versions); got != "5.3.8 4.6.2(deprecated)" {
		t.Errorf("bootstrap Versions = %s", got)
	}
	if cdnjsCalls != 1 || npmCalls != 2 {
		t.Errorf("calls: cdnjs %d npm %d, want 1 and 2", cdnjsCalls, npmCalls)
	}
}

// versionList writes versions as "4.0.0-beta(pre) 3.7.1 3.4.1(deprecated)".
func versionList(versions []ecosystem.PublishedVersion) string {
	var parts []string
	for _, v := range versions {
		s := v.Version
		switch {
		case v.Unlisted:
			s += "(unlisted)"
		case v.Prerelease:
			s += "(pre)"
		case v.Deprecated != "":
			s += "(deprecated)"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " ")
}

func TestAdvisoryNameMapsCdnjsAliases(t *testing.T) {
	cases := []struct {
		dep     ecosystem.Dependency
		npmName string // what cdnjs's autoupdate names
		want    string
	}{
		{ecosystem.Dependency{Name: "twitter-bootstrap", Source: ProviderCdnjs}, "", "bootstrap"},
		{ecosystem.Dependency{Name: "jquery-validate", Source: ProviderCdnjs}, "", "jquery-validation"},
		{ecosystem.Dependency{Name: "jquery", Source: ProviderCdnjs}, "", "jquery"},
		// cdnjs's autoupdate wins over the built-in names.
		{ecosystem.Dependency{Name: "select2", Source: ProviderCdnjs}, "select2", "select2"},
		{ecosystem.Dependency{Name: "font-awesome", Source: ProviderCdnjs}, "@fortawesome/fontawesome-free", "@fortawesome/fontawesome-free"},
		{ecosystem.Dependency{Name: "twitter-bootstrap", Source: ProviderCdnjs}, "bootstrap", "bootstrap"},
		// jsDelivr and unpkg use npm names already.
		{ecosystem.Dependency{Name: "twitter-bootstrap", Source: ProviderJsDelivr}, "", "twitter-bootstrap"},
	}
	for _, c := range cases {
		if got := advisoryName(c.dep, c.npmName); got != c.want {
			t.Errorf("advisoryName(%s via %s) = %q, want %q", c.dep.Name, c.dep.Source, got, c.want)
		}
	}
}

// libman update takes the version the provider marks as current, and so does
// u: codemirror published 6.65.7, which is CodeMirror 5, above its
// latest tag.
func TestUpdatesStopAtTheProvidersCurrentVersion(t *testing.T) {
	cdnjs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"version":"6.0.2","versions":["6.0.1","6.0.2","6.65.7"]}`)
	}))
	defer cdnjs.Close()
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/codemirror" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"dist-tags":{"latest":"6.0.2"},"versions":{"6.0.1":{},"6.0.2":{},"6.65.7":{}}}`)
	}))
	defer registry.Close()
	reg := npm.New(npm.Options{Home: t.TempDir(), OSV: osvtest.New(t).Client, Env: func(k string) string {
		if k == "npm_config_registry" {
			return registry.URL
		}
		return ""
	}}).Registry()
	a := New(Options{NPM: reg, CdnjsAPI: cdnjs.URL + "/"})
	for _, provider := range []string{"cdnjs", "jsdelivr", "unpkg"} {
		root := t.TempDir()
		os.WriteFile(filepath.Join(root, "libman.json"), []byte(`{"defaultProvider":"`+provider+`","libraries":[{"library":"codemirror@6.0.1","destination":"lib"}]}`), 0o644)
		p := load(t, a, root)["libman.json"]
		r := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0][0]
		offer := updates.Choose(updates.Input{V: a.Versioning(), Versions: r.Versions, Recommended: r.Recommended, PastSpec: a.Info().UpdatePastSpec,
			Floors: []updates.Floor{{Version: "6.0.1", Spec: p.Dependencies[0].EffectiveSpec}}}, updates.CompatibleStable)
		if offer.Update != "6.0.2" || offer.LatestUpdate != "6.0.2" {
			t.Errorf("%s: u %q, a %q, want 6.0.2 for both", provider, offer.Update, offer.LatestUpdate)
		}
	}
}
