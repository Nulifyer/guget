package libman

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
)

// project writes files into a temporary folder and loads its LibMan project.
func project(t *testing.T, a *Adapter, files map[string]string) ecosystem.Project {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	projects := load(t, a, root)
	if len(projects) != 1 {
		t.Fatalf("projects = %+v, want one", projects)
	}
	for _, p := range projects {
		return p
	}
	return ecosystem.Project{}
}

// addResult adds name from source; an empty source goes through
// AddDependency with the library kind.
func addResult(t *testing.T, p ecosystem.Project, name, version, source string) string {
	t.Helper()
	a := New(Options{})
	changes, err := a.AddDependencySource(context.Background(), nil, p, name, version, "library", source)
	if source == "" {
		changes, err = a.AddDependency(context.Background(), nil, p, name, version, "")
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].Path != libmanPath(p) {
		t.Fatalf("changes = %+v", changes)
	}
	return string(changes[0].After)
}

// canonical is libman.json as libman writes it: two-space indentation, LF,
// no final newline.
const canonical = `{
  "version": "3.0",
  "defaultProvider": "cdnjs",
  "libraries": [
    {
      "library": "jquery@3.7.1",
      "destination": "wwwroot/lib/jquery"
    }
  ]
}`

func TestAddDependencyWritesWhatLibmanInstallWrites(t *testing.T) {
	cases := []struct {
		name, manifest, lib, version, source, want string
	}{
		{
			// libman install bootstrap@5.3.3 --provider unpkg --destination wwwroot/lib/bootstrap
			name: "another provider", manifest: canonical, lib: "bootstrap", version: "5.3.3", source: "unpkg",
			want: `{
  "version": "3.0",
  "defaultProvider": "cdnjs",
  "libraries": [
    {
      "library": "jquery@3.7.1",
      "destination": "wwwroot/lib/jquery"
    },
    {
      "provider": "unpkg",
      "library": "bootstrap@5.3.3",
      "destination": "wwwroot/lib/bootstrap"
    }
  ]
}`,
		},
		{
			name: "default provider", manifest: canonical, lib: "@microsoft/signalr", version: "8.0.0", source: "cdnjs",
			want: strings.Replace(canonical, `"destination": "wwwroot/lib/jquery"
    }`, `"destination": "wwwroot/lib/jquery"
    },
    {
      "library": "@microsoft/signalr@8.0.0",
      "destination": "wwwroot/lib/microsoft/signalr"
    }`, 1),
		},
		{
			name: "no source means the default provider", manifest: canonical, lib: "lodash.js", version: "4.17.21", source: "",
			want: strings.Replace(canonical, `"destination": "wwwroot/lib/jquery"
    }`, `"destination": "wwwroot/lib/jquery"
    },
    {
      "library": "lodash.js@4.17.21",
      "destination": "wwwroot/lib/lodash.js"
    }`, 1),
		},
		{
			// libman init -y, then libman install jquery@3.7.1 --destination wwwroot/lib/jquery
			name: "empty libraries", manifest: "{\n  \"version\": \"3.0\",\n  \"defaultProvider\": \"cdnjs\",\n  \"libraries\": []\n}",
			lib: "jquery", version: "3.7.1", source: "cdnjs", want: canonical,
		},
		{
			// With no defaultProvider, libman install --provider makes it the default.
			name: "no default provider", manifest: "{\n  \"version\": \"1.0\",\n  \"libraries\": []\n}",
			lib: "jquery", version: "3.7.1", source: "cdnjs",
			want: "{\n  \"version\": \"1.0\",\n  \"defaultProvider\": \"cdnjs\",\n  \"libraries\": [\n    {\n      \"library\": \"jquery@3.7.1\",\n      \"destination\": \"wwwroot/lib/jquery\"\n    }\n  ]\n}",
		},
		{
			// With a defaultDestination, libman install without --destination omits it.
			name: "default destination", manifest: "{\n  \"version\": \"1.0\",\n  \"defaultProvider\": \"unpkg\",\n  \"defaultDestination\": \"wwwroot/lib\",\n  \"libraries\": [\n    {\n      \"library\": \"jquery@3.7.1\",\n      \"destination\": \"wwwroot/lib\"\n    }\n  ]\n}",
			lib: "bootstrap", version: "5.3.3", source: "unpkg",
			want: "{\n  \"version\": \"1.0\",\n  \"defaultProvider\": \"unpkg\",\n  \"defaultDestination\": \"wwwroot/lib\",\n  \"libraries\": [\n    {\n      \"library\": \"jquery@3.7.1\",\n      \"destination\": \"wwwroot/lib\"\n    },\n    {\n      \"library\": \"bootstrap@5.3.3\"\n    }\n  ]\n}",
		},
		{
			// Guget keeps the file's tabs, CRLF, comments, and trailing
			// slash; libman would rewrite them all.
			name:     "tabs, CRLF, comments, trailing slash",
			manifest: "{\r\n\t// client libraries\r\n\t\"version\": \"1.0\",\r\n\t\"defaultProvider\": \"cdnjs\",\r\n\t\"libraries\": [\r\n\t\t{\r\n\t\t\t\"library\": \"jquery@3.6.0\",\r\n\t\t\t\"destination\": \"wwwroot/lib/jquery/\"\r\n\t\t}\r\n\t]\r\n}\r\n",
			lib:      "bootstrap", version: "5.3.3", source: "jsdelivr",
			want: "{\r\n\t// client libraries\r\n\t\"version\": \"1.0\",\r\n\t\"defaultProvider\": \"cdnjs\",\r\n\t\"libraries\": [\r\n\t\t{\r\n\t\t\t\"library\": \"jquery@3.6.0\",\r\n\t\t\t\"destination\": \"wwwroot/lib/jquery/\"\r\n\t\t},\r\n\t\t{\r\n\t\t\t\"provider\": \"jsdelivr\",\r\n\t\t\t\"library\": \"bootstrap@5.3.3\",\r\n\t\t\t\"destination\": \"wwwroot/lib/bootstrap/\"\r\n\t\t}\r\n\t]\r\n}\r\n",
		},
		{
			name: "objects on one line",
			manifest: `{"defaultProvider":"cdnjs","libraries":[
  {"library":"jquery@3.4.1","destination":"wwwroot/lib/jquery"},
  {"provider":"unpkg","library":"vue@3.4.0","destination":"wwwroot/lib/vue"}
]}`,
			lib: "bootstrap", version: "5.3.3", source: "cdnjs",
			want: `{"defaultProvider":"cdnjs","libraries":[
  {"library":"jquery@3.4.1","destination":"wwwroot/lib/jquery"},
  {"provider":"unpkg","library":"vue@3.4.0","destination":"wwwroot/lib/vue"},
  {"library":"bootstrap@5.3.3","destination":"wwwroot/lib/bootstrap"}
]}`,
		},
		{
			name: "one line", manifest: `{"version":"1.0","defaultProvider":"cdnjs","libraries":[]}`,
			lib: "jquery", version: "3.7.1", source: "cdnjs",
			want: `{"version":"1.0","defaultProvider":"cdnjs","libraries":[{"library":"jquery@3.7.1","destination":"wwwroot/lib/jquery"}]}`,
		},
		{
			name: "no libraries key", manifest: "{\n  \"version\": \"1.0\"\n}",
			lib: "jquery", version: "3.7.1", source: "unpkg",
			want: "{\n  \"version\": \"1.0\",\n  \"defaultProvider\": \"unpkg\",\n  \"libraries\": [\n    {\n      \"library\": \"jquery@3.7.1\",\n      \"destination\": \"wwwroot/lib/jquery\"\n    }\n  ]\n}",
		},
		{
			name: "trailing commas", manifest: "{\n  \"defaultProvider\": \"cdnjs\",\n  \"libraries\": [\n    {\n      \"library\": \"jquery@3.7.1\",\n      \"destination\": \"wwwroot/lib/jquery\",\n    },\n  ],\n}",
			lib: "bootstrap", version: "5.3.3", source: "cdnjs",
			want: "{\n  \"defaultProvider\": \"cdnjs\",\n  \"libraries\": [\n    {\n      \"library\": \"jquery@3.7.1\",\n      \"destination\": \"wwwroot/lib/jquery\",\n    },\n    {\n      \"library\": \"bootstrap@5.3.3\",\n      \"destination\": \"wwwroot/lib/bootstrap\"\n    },\n  ],\n}",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := project(t, New(Options{}), map[string]string{"libman.json": c.manifest, "Web.csproj": "<Project/>", "wwwroot/.keep": ""})
			if got := addResult(t, p, c.lib, c.version, c.source); got != c.want {
				t.Errorf("after =\n%s\nwant\n%s", got, c.want)
			}
		})
	}
}

func TestAddDependencyRefuses(t *testing.T) {
	a := New(Options{})
	p := project(t, a, map[string]string{"libman.json": canonical})
	for _, c := range []struct{ name, version, kind, source, want string }{
		{"jquery", "3.6.0", "library", "unpkg", "one definition"},
		{"jquery", "3.6.0", "", "", "one definition"},
		{"local", "1.0.0", "library", "filesystem", "--provider filesystem"},
		{"lodash", "1.0.0", "library", "npm", "unknown provider"},
		{"lodash", "1.0.0", "unpkg", "", "choose it as the source"},
		{"lodash", "1.0.0", "devDependencies", "", "unknown kind"},
		{"lodash", "", "library", "cdnjs", "give a version"},
		{"lodash@4.17.21", "4.17.21", "library", "cdnjs", "without a version"},
		{"", "1.0.0", "library", "cdnjs", "no library name"},
	} {
		if _, err := a.AddDependencySource(context.Background(), nil, p, c.name, c.version, c.kind, c.source); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("AddDependencySource(%q, %q, %q, %q) = %v, want an error about %q", c.name, c.version, c.kind, c.source, err, c.want)
		}
	}
	// A project with only vendored copies has no libman.json to add to.
	vendored := project(t, a, map[string]string{"Web.csproj": "<Project/>", "wwwroot/lib/jquery/jquery.js": "/*! jQuery v3.7.1 */"})
	if _, err := a.AddDependency(context.Background(), nil, vendored, "bootstrap", "5.3.3", "library"); err == nil || !strings.Contains(err.Error(), "libman init") {
		t.Errorf("vendored-only add = %v, want a libman init hint", err)
	}
}

func TestDestinationFollowsTheProjectsPattern(t *testing.T) {
	cases := []struct {
		libraries, name, want string
		wwwroot               bool
	}{
		{`{"library":"jquery@3.7.1","destination":"wwwroot/lib/jquery/"}`, "bootstrap", "wwwroot/lib/bootstrap/", true},
		{`{"library":"jquery@3.7.1","destination":"Scripts/vendor/jquery"}`, "@microsoft/signalr", "Scripts/vendor/microsoft/signalr", true},
		{`{"library":"@microsoft/signalr@8.0.0","destination":"js/microsoft/signalr"}`, "vue", "js/vue", true},
		{`{"library":"jquery@3.7.1","destination":"wwwroot\\lib\\jquery"}`, "@scope/pkg", `wwwroot\lib\scope\pkg`, true},
		// No library names its own folder: Visual Studio's default.
		{`{"library":"jquery@3.7.1","destination":"wwwroot/js"}`, "vue", "wwwroot/lib/vue", true},
		{``, "vue", "lib/vue", false},
		{``, "gh/owner/repo", "lib/owner/repo", false},
	}
	for _, c := range cases {
		files := map[string]string{"libman.json": `{"defaultProvider":"cdnjs","libraries":[` + c.libraries + `]}`}
		if c.wwwroot {
			files["wwwroot/.keep"] = ""
		}
		p := project(t, New(Options{}), files)
		data, _ := os.ReadFile(p.Manifest)
		doc, err := scanManifest(p.Manifest, data)
		if err != nil {
			t.Fatal(err)
		}
		if got := destinationFor(doc, filepath.Dir(p.Manifest), c.name); got != c.want {
			t.Errorf("destination for %s beside %s = %q, want %q", c.name, c.libraries, got, c.want)
		}
	}
}

const threeLibraries = `{
  "version": "3.0",
  "defaultProvider": "cdnjs",
  "libraries": [
    {
      "library": "jquery@3.7.1",
      "destination": "wwwroot/lib/jquery"
    },
    {
      "provider": "unpkg",
      "library": "bootstrap@5.3.3",
      "destination": "wwwroot/lib/bootstrap",
      "files": [
        "dist/css/bootstrap.css"
      ]
    },
    {
      "provider": "jsdelivr",
      "library": "@microsoft/signalr@8.0.0",
      "destination": "wwwroot/lib/microsoft/signalr"
    }
  ]
}`

func TestRemoveDependencyWritesWhatLibmanUninstallWrites(t *testing.T) {
	a := New(Options{})
	p := project(t, a, map[string]string{"libman.json": threeLibraries})
	index := func(name string) int {
		return slices.IndexFunc(p.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == name })
	}
	remove := func(p ecosystem.Project, i int) string {
		t.Helper()
		changes, err := a.RemoveDependency(context.Background(), nil, p, i)
		if err != nil {
			t.Fatal(err)
		}
		return string(changes[0].After)
	}
	bootstrap := `
    {
      "provider": "unpkg",
      "library": "bootstrap@5.3.3",
      "destination": "wwwroot/lib/bootstrap",
      "files": [
        "dist/css/bootstrap.css"
      ]
    },`
	if got, want := remove(p, index("bootstrap")), strings.Replace(threeLibraries, bootstrap, "", 1); got != want {
		t.Errorf("remove middle =\n%s", got)
	}
	signalr := `,
    {
      "provider": "jsdelivr",
      "library": "@microsoft/signalr@8.0.0",
      "destination": "wwwroot/lib/microsoft/signalr"
    }`
	if got, want := remove(p, index("@microsoft/signalr")), strings.Replace(threeLibraries, signalr, "", 1); got != want {
		t.Errorf("remove last =\n%s", got)
	}
	jquery := `
    {
      "library": "jquery@3.7.1",
      "destination": "wwwroot/lib/jquery"
    },`
	if got, want := remove(p, index("jquery")), strings.Replace(threeLibraries, jquery, "", 1); got != want {
		t.Errorf("remove first =\n%s", got)
	}

	// libman uninstall of the only library leaves "libraries": [].
	only := project(t, a, map[string]string{"libman.json": canonical})
	if got, want := remove(only, 0), "{\n  \"version\": \"3.0\",\n  \"defaultProvider\": \"cdnjs\",\n  \"libraries\": []\n}"; got != want {
		t.Errorf("remove only =\n%s", got)
	}
}

func TestRemoveDependencyRefuses(t *testing.T) {
	a := New(Options{})
	p := project(t, a, map[string]string{"libman.json": canonical, "Web.csproj": "<Project/>", "wwwroot/lib/bootstrap/bootstrap.js": "/*! Bootstrap v5.3.3 */"})
	vendored := slices.IndexFunc(p.Dependencies, func(d ecosystem.Dependency) bool { return d.Kind == "vendored" })
	if _, err := a.RemoveDependency(context.Background(), nil, p, vendored); err == nil || !strings.Contains(err.Error(), "delete its folder") {
		t.Errorf("vendored remove = %v", err)
	}
	if _, err := a.RemoveDependency(context.Background(), nil, p, len(p.Dependencies)); err == nil {
		t.Error("an index out of range was accepted")
	}
	// The file changed after Load: the entry is no longer what was read.
	os.WriteFile(p.Manifest, []byte(strings.Replace(canonical, "jquery@3.7.1", "jquery@3.6.0", 1)), 0o644)
	if _, err := a.RemoveDependency(context.Background(), nil, p, 0); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Errorf("stale remove = %v", err)
	}
}

// A vendored copy's refusal names the folder to delete, wherever its banner
// file sits and whether or not it has one.
func TestRemoveDependencyVendoredNamesItsFolder(t *testing.T) {
	a := New(Options{})
	p := project(t, a, map[string]string{
		"Web.csproj": "<Project/>",
		"wwwroot/lib/bootstrap/dist/js/bootstrap.js": "/*! Bootstrap v5.3.3 */",
		"wwwroot/lib/plain/readme.txt":               "no banner",
	})
	dir := filepath.Dir(p.Manifest)
	for _, name := range []string{"bootstrap", "plain"} {
		i := slices.IndexFunc(p.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == name })
		if i < 0 {
			t.Fatalf("no vendored %s in %+v", name, p.Dependencies)
		}
		_, err := a.RemoveDependency(context.Background(), nil, p, i)
		want := " in " + filepath.Join(dir, "wwwroot", "lib", name) + " with no"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s remove = %v, want it to name %s", name, err, filepath.Join(dir, "wwwroot", "lib", name))
		}
	}
}

// LibMan reads libman.json with Json.NET, which accepts comments and
// trailing commas; libman restore succeeds on such a file.
func TestLoadAcceptsCommentsAndTrailingCommas(t *testing.T) {
	p := project(t, New(Options{}), map[string]string{"libman.json": "\xEF\xBB\xBF{\n  // comment\n  \"defaultProvider\": \"cdnjs\", /* block */\n  \"libraries\": [\n    {\n      \"library\": \"jquery@3.7.1\",\n      \"destination\": \"lib/jquery\",\n    },\n  ]\n}"})
	if len(p.Dependencies) != 1 || p.Dependencies[0].Name != "jquery" || p.Dependencies[0].Source != ProviderCdnjs {
		t.Errorf("dependencies = %+v", p.Dependencies)
	}
}

func TestStripJSONCKeepsStrings(t *testing.T) {
	in := `{"a": "// not a comment", "b": "/* nor this */", "c": "x,]", "d": [1, 2,], /* gone */ "e": "\"//"} // end`
	want := `{"a": "// not a comment", "b": "/* nor this */", "c": "x,]", "d": [1, 2],   "e": "\"//"}  `
	if got := string(stripJSONC([]byte(in))); got != want {
		t.Errorf("stripJSONC =\n%q\nwant\n%q", got, want)
	}
}

func TestSearchUsesTheDefaultProvidersSearch(t *testing.T) {
	var cdnjsQuery, npmQuery string
	cdnjs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnjsQuery = r.URL.RawQuery
		io.WriteString(w, `{"results":[{"name":"jquery-validate","description":"Validation","version":"1.21.0"},{"name":"jquery","description":"jQuery","version":"3.7.1"}],"total":2}`)
	}))
	defer cdnjs.Close()
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/-/v1/search" {
			http.NotFound(w, r)
			return
		}
		npmQuery = r.URL.RawQuery
		io.WriteString(w, `{"objects":[{"package":{"name":"vue","version":"3.5.0","description":"Vue"},"downloads":{"monthly":1234}}]}`)
	}))
	defer registry.Close()
	a := New(Options{CdnjsAPI: cdnjs.URL + "/", NPMSearchAPI: registry.URL + "/"})

	p := project(t, a, map[string]string{"libman.json": canonical})
	got, err := a.Search(context.Background(), p, "jquery", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "jquery" || got[0].Latest != "3.7.1" || got[0].Source != cdnjs.URL+"/" {
		t.Errorf("cdnjs results = %+v, want the exact match first", got)
	}
	if !strings.Contains(cdnjsQuery, "search=jquery") || !strings.Contains(cdnjsQuery, "limit=5") {
		t.Errorf("cdnjs query = %s", cdnjsQuery)
	}

	unpkg := project(t, a, map[string]string{"libman.json": `{"defaultProvider":"unpkg","libraries":[]}`})
	got, err = a.Search(context.Background(), unpkg, "vue", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "vue" || got[0].Downloads != 1234 || got[0].Source != registry.URL+"/" {
		t.Errorf("npm results = %+v", got)
	}
	if !strings.Contains(npmQuery, "text=vue") || !strings.Contains(npmQuery, "size=3") {
		t.Errorf("npm query = %s", npmQuery)
	}
	if _, err := a.Search(context.Background(), p, "  ", 5); err == nil {
		t.Error("an empty query was accepted")
	}
}

func TestPackageAsksEachProvider(t *testing.T) {
	cdnjs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/libraries/jquery" || !strings.Contains(r.URL.Query().Get("fields"), "versions") {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"name":"jquery","description":"JavaScript library for DOM operations","version":"3.7.1",
			"versions":["3.6.0","3.10.0-rc.1","3.7.1","1.12.4.1","3.10.0"],"homepage":"https://jquery.com/",
			"repository":{"type":"git","url":"git+https://github.com/jquery/jquery.git"},"license":"MIT","author":{"name":"OpenJS Foundation"}}`)
	}))
	defer cdnjs.Close()
	jsdelivr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/package/npm/@scope/lib":
			io.WriteString(w, `{"tags":{"latest":"2.0.0"},"versions":["2.0.0","1.0.0"]}`)
		case "/v1/package/gh/owner/repo":
			io.WriteString(w, `{"versions":[{"version":"1.1.0"},{"version":"1.0.0"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer jsdelivr.Close()
	var npmAsked []string
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		npmAsked = append(npmAsked, r.URL.Path)
		switch r.URL.Path {
		case "/@scope/lib":
			io.WriteString(w, `{"dist-tags":{"latest":"2.0.0"},"versions":{"1.0.0":{"deprecated":"use 2"},"2.0.0":{}}}`)
		case "/bootstrap":
			io.WriteString(w, `{"dist-tags":{"latest":"5.3.3"},"versions":{"5.3.3":{},"4.6.2":{}}}`)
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
	a := New(Options{NPM: reg, CdnjsAPI: cdnjs.URL + "/", JsDelivrAPI: jsdelivr.URL + "/"})
	p := project(t, a, map[string]string{"libman.json": `{"defaultProvider":"cdnjs","libraries":[
		{"provider":"jsdelivr","library":"@scope/lib@1.0.0","destination":"lib/scope"},
		{"provider":"unpkg","library":"bootstrap@4.6.2","destination":"lib/bootstrap"},
		{"provider":"filesystem","library":"local/widget.js","destination":"lib/widget"}]}`})
	ctx := context.Background()

	info, err := a.Package(ctx, p, "jquery") // not declared: the default provider
	if err != nil {
		t.Fatal(err)
	}
	var versions []string
	for _, v := range info.Versions {
		versions = append(versions, v.Version)
	}
	if want := []string{"3.10.0", "3.10.0-rc.1", "3.7.1", "3.6.0", "1.12.4.1"}; !slices.Equal(versions, want) {
		t.Errorf("cdnjs versions = %v, want %v", versions, want)
	}
	if !info.Versions[1].Prerelease || info.Versions[0].Prerelease {
		t.Errorf("prerelease flags = %+v", info.Versions[:2])
	}
	if info.Repository != "https://github.com/jquery/jquery" || info.License != "MIT" || info.Homepage != "https://jquery.com/" ||
		!slices.Equal(info.Authors, []string{"OpenJS Foundation"}) || info.Source != cdnjs.URL+"/" || info.Description == "" {
		t.Errorf("cdnjs info = %+v", info)
	}

	// Not declared, so the default provider, which has no such name.
	if _, err := a.Package(ctx, p, "@other/lib"); err == nil || !strings.Contains(err.Error(), "jsdelivr and unpkg serve npm's") {
		t.Errorf("a scoped name asked of cdnjs: %v", err)
	}
	if _, err := a.Package(ctx, p, "nosuch"); err == nil || strings.Contains(err.Error(), "scoped") {
		t.Errorf("a plain name cdnjs does not have: %v", err)
	}

	info, err = a.Package(ctx, p, "@scope/lib")
	if err != nil {
		t.Fatal(err)
	}
	if info.Source != jsdelivr.URL+"/" || len(info.Versions) != 2 || info.Versions[1].Deprecated != "use 2" {
		t.Errorf("jsdelivr info = %+v", info)
	}
	// A GitHub library would come from jsDelivr only if declared there.
	gh := project(t, a, map[string]string{"libman.json": `{"defaultProvider":"jsdelivr","libraries":[]}`})
	if info, err := a.Package(ctx, gh, "gh/owner/repo"); err != nil || len(info.Versions) != 2 || info.Versions[0].Version != "1.1.0" {
		t.Errorf("gh info = %+v, %v", info, err)
	}

	info, err = a.Package(ctx, p, "bootstrap")
	if err != nil {
		t.Fatal(err)
	}
	if info.Source != registry.URL+"/" || len(info.Versions) != 2 || info.Versions[0].Version != "5.3.3" {
		t.Errorf("unpkg info = %+v", info)
	}

	if _, err := a.Package(ctx, p, "local/widget.js"); err == nil || !strings.Contains(err.Error(), "filesystem") {
		t.Errorf("filesystem Package = %v", err)
	}
}

func TestGraphRegistriesKindsAndDependencies(t *testing.T) {
	a := New(Options{})
	p := project(t, a, map[string]string{
		"libman.json": `{"defaultProvider":"jsdelivr","libraries":[
			{"provider":"filesystem","library":"local/widget.js","destination":"wwwroot/vendor"},
			{"library":"vue@3.4.0","destination":"wwwroot/lib/vue"},
			{"provider":"cdnjs","library":"jquery@3.7.1","destination":"wwwroot/lib/jquery"}]}`,
		"Web.csproj":                         "<Project/>",
		"wwwroot/lib/bootstrap/bootstrap.js": "/*! Bootstrap v5.3.3 */",
	})
	g, err := a.Graph(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	var nodes []string
	for _, n := range g.Nodes {
		if !n.Direct || len(n.Requires) != 0 {
			t.Errorf("node %+v should be direct with no edges", n)
		}
		nodes = append(nodes, n.Name+"@"+n.Version)
	}
	if want := []string{"local/widget.js@", "vue@3.4.0", "jquery@3.7.1", "bootstrap@5.3.3"}; !slices.Equal(nodes, want) || g.From != "libman.json and wwwroot/lib" {
		t.Errorf("graph = %v from %q", nodes, g.From)
	}

	var regs []string
	for _, r := range a.Registries(p) {
		regs = append(regs, r.Name)
		if r.ConfiguredIn != p.Manifest || r.URL == "" || r.Public == (r.Name == ProviderFileSystem) {
			t.Errorf("registry %+v", r)
		}
	}
	if want := []string{"jsdelivr", "cdnjs", "filesystem"}; !slices.Equal(regs, want) {
		t.Errorf("registries = %v, want %v", regs, want)
	}

	if got, want := ecosystem.PlaceKinds(a.AddPlaces(p)), []string{"library"}; !slices.Equal(got, want) {
		t.Errorf("AddPlaces = %v, want %v", got, want)
	}
	if got, want := a.AddSources(p), []string{"jsdelivr", "cdnjs", "unpkg"}; !slices.Equal(got, want) {
		t.Errorf("AddSources = %v, want %v", got, want)
	}
	fs := project(t, a, map[string]string{"libman.json": `{"defaultProvider":"filesystem","libraries":[]}`})
	if got, want := a.AddSources(fs), []string{"cdnjs", "jsdelivr", "unpkg"}; !slices.Equal(got, want) {
		t.Errorf("AddSources with a filesystem default = %v, want %v", got, want)
	}

	cmds, ok := a.refreshCommands(p, nil)
	if !ok || len(cmds) != 1 || cmds[0].Dir != filepath.Dir(p.Manifest) || strings.Join(cmds[0].Argv, " ") != "libman restore" {
		t.Errorf("refreshCommands = %+v, %v", cmds, ok)
	}
	vendoredOnly := project(t, a, map[string]string{"Web.csproj": "<Project/>", "wwwroot/lib/jquery/jquery.js": "/*! jQuery v3.7.1 */"})
	if cmds, ok := a.refreshCommands(vendoredOnly, nil); ok {
		t.Errorf("refreshCommands for vendored copies = %+v, want none", cmds)
	}

	deps, err := a.Dependencies(context.Background(), p, "jquery", "3.7.1")
	if err != nil || deps == nil || len(deps) != 0 {
		t.Errorf("Dependencies = %v, %v; want an empty list", deps, err)
	}
}

func TestRepositoryURL(t *testing.T) {
	for in, want := range map[string]string{
		`"https://github.com/a/b"`:                        "https://github.com/a/b",
		`{"type":"git","url":"git://github.com/a/b.git"}`: "https://github.com/a/b",
		`{"url":"git+ssh://git@github.com/a/b.git"}`:      "https://github.com/a/b",
		`"git@github.com:a/b.git"`:                        "https://github.com/a/b",
		`"github:a/b"`:                                    "https://github.com/a/b",
		`"a/b"`:                                           "https://github.com/a/b",
		`{"type":"git","url":"ssh://git@gitlab.com/a/b"}`: "https://gitlab.com/a/b",
		`null`: "",
		`{"type":"git","url":"https://example.com/x.git"}`:    "https://example.com/x",
		`{"type":"svn","url":"svn://example.com/repo/trunk"}`: "",
	} {
		if got := repositoryURL([]byte(in)); got != want {
			t.Errorf("repositoryURL(%s) = %q, want %q", in, got, want)
		}
	}
}

func TestSourcesPickTheProvider(t *testing.T) {
	var asked []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		switch r.URL.Path {
		case "/cdnjs/libraries":
			io.WriteString(w, `{"results":[{"name":"vue","version":"3.5.0"}]}`)
		case "/npm/-/v1/search":
			io.WriteString(w, `{"objects":[{"package":{"name":"vue","version":"3.5.0"}}]}`)
		case "/cdnjs/libraries/vue":
			io.WriteString(w, `{"name":"vue","version":"3.5.0","versions":["3.5.0"]}`)
		case "/jsdelivr/v1/package/npm/vue":
			io.WriteString(w, `{"tags":{"latest":"3.5.0"},"versions":["3.5.0","3.4.0"]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	a := New(Options{CdnjsAPI: server.URL + "/cdnjs/", JsDelivrAPI: server.URL + "/jsdelivr/", NPMSearchAPI: server.URL + "/npm/"})
	// vue is declared from cdnjs, the default.
	p := project(t, a, map[string]string{"libman.json": `{"version":"3.0","defaultProvider":"cdnjs","libraries":[{"library":"vue@3.4.0","destination":"lib/vue"}]}`})
	ctx := context.Background()

	if _, err := a.SearchSource(ctx, p, "unpkg", "vue", 5); err != nil || asked[len(asked)-1] != "/npm/-/v1/search" {
		t.Errorf("SearchSource unpkg asked %v: %v", asked, err)
	}
	if _, err := a.SearchSource(ctx, p, "", "vue", 5); err != nil || asked[len(asked)-1] != "/cdnjs/libraries" {
		t.Errorf("SearchSource default asked %v: %v", asked, err)
	}
	if info, err := a.PackageSource(ctx, p, "jsdelivr", "vue"); err != nil || len(info.Versions) != 2 || info.Source != server.URL+"/jsdelivr/" {
		t.Errorf("PackageSource jsdelivr = %+v, %v", info, err)
	}
	if info, err := a.PackageSource(ctx, p, "", "vue"); err != nil || len(info.Versions) != 1 || info.Source != server.URL+"/cdnjs/" {
		t.Errorf("PackageSource default = %+v, %v", info, err)
	}
	for _, source := range []string{"filesystem", "npm"} {
		if _, err := a.SearchSource(ctx, p, source, "vue", 5); err == nil {
			t.Errorf("SearchSource %s was accepted", source)
		}
		if _, err := a.PackageSource(ctx, p, source, "vue"); err == nil {
			t.Errorf("PackageSource %s was accepted", source)
		}
	}
}
