package libman

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/edit"
)

// fakeProviders serves the file lists of every provider from files, keyed by
// "name@version", and counts the requests by path.
type fakeProviders struct {
	files map[string][]string
	mu    sync.Mutex
	asked []string
}

func (f *fakeProviders) serve(t *testing.T) *Adapter {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.asked = append(f.asked, r.URL.Path+"?"+r.URL.RawQuery)
		f.mu.Unlock()
		path := r.URL.Path
		switch {
		case strings.HasPrefix(path, "/cdnjs/libraries/"):
			rest := strings.TrimPrefix(path, "/cdnjs/libraries/")
			name, version, ok := strings.Cut(rest, "/")
			if !ok {
				io.WriteString(w, `{"version":"4.0.0","versions":["3.7.1","4.0.0"],"autoupdate":{"source":"npm","target":"`+name+`"}}`)
				return
			}
			files, ok := f.files[name+"@"+version]
			if !ok {
				http.NotFound(w, r)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"files": files})
		case strings.HasPrefix(path, "/jsdelivr/v1/package/npm/") && strings.HasSuffix(path, "/flat"):
			spec := strings.TrimSuffix(strings.TrimPrefix(path, "/jsdelivr/v1/package/npm/"), "/flat")
			files, ok := f.files[spec]
			if !ok {
				http.NotFound(w, r)
				return
			}
			var list []map[string]string
			for _, file := range files {
				list = append(list, map[string]string{"name": "/" + file})
			}
			json.NewEncoder(w).Encode(map[string]any{"files": list})
		case strings.HasPrefix(path, "/unpkg/") && r.URL.RawQuery == "meta":
			spec := strings.TrimSuffix(strings.TrimPrefix(path, "/unpkg/"), "/")
			files, ok := f.files[spec]
			if !ok {
				http.NotFound(w, r)
				return
			}
			var list []map[string]string
			for _, file := range files {
				list = append(list, map[string]string{"path": "/" + file, "type": "file"})
			}
			json.NewEncoder(w).Encode(map[string]any{"path": "/", "type": "directory", "files": list})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return New(Options{CdnjsAPI: srv.URL + "/cdnjs/", JsDelivrAPI: srv.URL + "/jsdelivr/", UnpkgURL: srv.URL + "/unpkg/"})
}

func (f *fakeProviders) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

// isolateLocks keeps the owner lock files an applied plan takes out of the
// user's cache folder.
func isolateLocks(t *testing.T) {
	t.Helper()
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("HOME", cache)
	t.Setenv("LocalAppData", cache)
}

func indexOf(p ecosystem.Project, name string) int {
	return slices.IndexFunc(p.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == name && d.Kind == kindLibrary })
}

// LibMan 3.0.67 expands [Name] and [Version] in defaultDestination, and
// fileMappings put files in their own folders: none of those folders is a
// vendored copy.
func TestLoadCountsTemplatedAndMappedDestinationsAsLibMan(t *testing.T) {
	p := project(t, New(Options{}), map[string]string{
		"Web.csproj": "<Project/>",
		"libman.json": `{"defaultProvider":"cdnjs","defaultDestination":"wwwroot/lib/[Name]/[Version]","libraries":[
			{"library":"jquery@3.7.1"},
			{"provider":"unpkg","library":"@microsoft/signalr@8.0.0"},
			{"provider":"jsdelivr","library":"bootstrap@5.3.3","fileMappings":[
				{"root":"dist/js","destination":"wwwroot/lib/bootstrap-js"},
				{"root":"dist/css","files":["bootstrap.css"]}]}]}`,
		"wwwroot/lib/jquery/3.7.1/jquery.js":               "/*! jQuery v3.7.1 */",
		"wwwroot/lib/signalr/8.0.0/signalr.js":             "/*! signalr v8.0.0 */",
		"wwwroot/lib/bootstrap-js/bootstrap.js":            "/*! Bootstrap v5.3.3 */",
		"wwwroot/lib/bootstrap/5.3.3/bootstrap.css":        "/*! Bootstrap v5.3.3 */",
		"wwwroot/lib/jquery-validation/jquery.validate.js": "/*! jQuery Validation Plugin - v1.21.0 */",
	})
	var vendored []string
	for _, d := range p.Dependencies {
		if d.Kind == "vendored" {
			vendored = append(vendored, d.Name)
		}
	}
	if !slices.Equal(vendored, []string{"jquery-validation"}) {
		t.Errorf("vendored = %v, want only jquery-validation", vendored)
	}
}

func TestExpandDestination(t *testing.T) {
	for _, c := range []struct{ template, name, version, want string }{
		{"wwwroot/lib/[Name]", "jquery", "3.7.1", "wwwroot/lib/jquery"},
		{"lib/[Name]@[Version]/", "@microsoft/signalr", "8.0.0", "lib/signalr@8.0.0/"},
		{"wwwroot/lib", "jquery", "3.7.1", "wwwroot/lib"},
		{"", "jquery", "3.7.1", ""},
	} {
		if got := expandDestination(c.template, c.name, c.version); got != c.want {
			t.Errorf("expandDestination(%q, %s@%s) = %q, want %q", c.template, c.name, c.version, got, c.want)
		}
	}
}

func TestExpandFilesFollowsLibMan(t *testing.T) {
	library := []string{"jquery.js", "jquery.min.js", "dist/jquery.js", "dist/jquery.min.js", "dist/.hidden.js", "src/core.js", "README.md"}
	for _, c := range []struct {
		filters, want []string
	}{
		{[]string{"**"}, []string{"jquery.js", "jquery.min.js", "dist/jquery.js", "dist/jquery.min.js", "src/core.js", "README.md"}},
		{[]string{"*.js"}, []string{"jquery.js", "jquery.min.js"}},
		{[]string{"dist/**/*.min.js"}, []string{"dist/jquery.min.js"}},
		{[]string{"dist/*", "!dist/*.min.js"}, []string{"dist/jquery.js"}},
		{[]string{"dist/.*"}, []string{"dist/.hidden.js"}},
		{[]string{"{dist,src}/*.js"}, []string{"dist/jquery.js", "dist/jquery.min.js", "src/core.js"}},
		// A literal file is kept whether or not the library has it; a glob
		// matching nothing adds nothing.
		{[]string{"missing.js", "*.map"}, []string{"missing.js"}},
		{[]string{"jquery.js", "!jquery.js"}, nil},
	} {
		if got := expandFiles(c.filters, library); !slices.Equal(got, c.want) {
			t.Errorf("expandFiles(%q) = %q, want %q", c.filters, got, c.want)
		}
	}
}

func TestUpdateVersionRefusesFilesTheVersionLacks(t *testing.T) {
	f := &fakeProviders{files: map[string][]string{
		"jquery@3.7.1":    {"jquery.js", "jquery.slim.js", "jquery.min.js"},
		"jquery@4.0.0":    {"jquery.js", "jquery.min.js", "dist/jquery.slim.js"},
		"bootstrap@5.3.3": {"dist/css/bootstrap.css", "dist/js/bootstrap.js"},
		"bootstrap@6.0.0": {"dist/css/bootstrap.css"},
		"vue@3.5.0":       {"dist/vue.global.js"},
	}}
	a := f.serve(t)
	p := project(t, a, map[string]string{"libman.json": `{"defaultProvider":"cdnjs","libraries":[
		{"library":"jquery@3.6.0","destination":"lib/jquery","files":["jquery.js","jquery.slim.js","*.map"]},
		{"provider":"unpkg","library":"bootstrap@5.3.2","destination":"lib/bootstrap","fileMappings":[{"root":"dist","files":["js/bootstrap.js"]}]},
		{"provider":"jsdelivr","library":"vue@3.4.0","destination":"lib/vue","files":["dist/vue.global.min.js"]},
		{"library":"lodash.js@4.17.20","destination":"lib/lodash"}]}`})
	jquery, bootstrap, vue, lodash := indexOf(p, "jquery"), indexOf(p, "bootstrap"), indexOf(p, "vue"), indexOf(p, "lodash.js")

	// A glob matching nothing (*.map) is skipped, as LibMan skips it.
	if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, jquery, "3.7.1")); err != nil {
		t.Errorf("jquery 3.7.1 has every file: %v", err)
	}
	_, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, jquery, "4.0.0"))
	if err == nil || !strings.Contains(err.Error(), "does not have jquery.slim.js") || !strings.Contains(err.Error(), "dist/jquery.slim.js, jquery.js") {
		t.Errorf("jquery 4.0.0 lacks jquery.slim.js: %v", err)
	}
	// A fileMappings file is checked below its root.
	if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, bootstrap, "5.3.3")); err != nil {
		t.Errorf("bootstrap 5.3.3: %v", err)
	}
	if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, bootstrap, "6.0.0")); err == nil || !strings.Contains(err.Error(), "dist/js/bootstrap.js") {
		t.Errorf("bootstrap 6.0.0 lacks dist/js/bootstrap.js: %v", err)
	}
	// jsDelivr minifies on request, so the .min file is there.
	if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, vue, "3.5.0")); err != nil {
		t.Errorf("vue 3.5.0: %v", err)
	}
	// A library naming no file asks no provider.
	before := len(f.requests())
	if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, lodash, "4.17.21")); err != nil {
		t.Errorf("lodash: %v", err)
	}
	if after := f.requests(); len(after) != before {
		t.Errorf("updating a library with every file asked %v", after[before:])
	}
	// A version the provider does not know cannot be checked.
	if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, jquery, "9.9.9")); err == nil || !strings.Contains(err.Error(), "couldn't check") {
		t.Errorf("unknown version: %v", err)
	}
}

func TestAssessFetchesTheLatestFileList(t *testing.T) {
	f := &fakeProviders{files: map[string][]string{"jquery@4.0.0": {"jquery.js"}}}
	a := f.serve(t)
	p := project(t, a, map[string]string{"libman.json": `{"defaultProvider":"cdnjs","libraries":[
		{"library":"jquery@3.7.1","destination":"lib/jquery","files":["jquery.js"]},
		{"library":"lodash.js@4.17.20","destination":"lib/lodash"}]}`})
	if got := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0]; latestFor(got[0]) != "4.0.0" {
		t.Fatalf("assessments = %+v", got)
	}
	asked := f.requests()
	if !slices.Contains(asked, "/cdnjs/libraries/jquery/4.0.0?fields=files,sri") || slices.Contains(asked, "/cdnjs/libraries/lodash.js/4.0.0?fields=files,sri") {
		t.Errorf("requests = %v; want jquery 4.0.0's files only", asked)
	}
	if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, 0, "4.0.0")); err != nil {
		t.Fatal(err)
	}
	if again := f.requests(); len(again) != len(asked) {
		t.Errorf("UpdateVersion asked again: %v", again[len(asked):])
	}
}

func TestAssessUsesCdnjsAutoupdateForAdvisories(t *testing.T) {
	cdnjs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/libraries/font-awesome":
			io.WriteString(w, `{"version":"6.5.0","autoupdate":{"source":"npm","target":"@fortawesome/fontawesome-free"}}`)
		case "/libraries/twitter-bootstrap":
			io.WriteString(w, `{"version":"5.3.3","autoupdate":{"source":"git","target":"git://github.com/twbs/bootstrap.git"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer cdnjs.Close()
	var mu sync.Mutex
	var asked map[string][]string
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/-/npm/v1/security/advisories/bulk" {
			mu.Lock()
			json.NewDecoder(r.Body).Decode(&asked)
			mu.Unlock()
			io.WriteString(w, `{}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer registry.Close()
	reg := npm.New(npm.Options{Home: t.TempDir(), Env: func(k string) string {
		if k == "npm_config_registry" {
			return registry.URL
		}
		return ""
	}}).Registry()
	a := New(Options{NPM: reg, CdnjsAPI: cdnjs.URL + "/"})
	p := project(t, a, map[string]string{"libman.json": `{"defaultProvider":"cdnjs","libraries":[
		{"library":"font-awesome@5.15.4","destination":"lib/fa"},
		{"library":"twitter-bootstrap@4.6.2","destination":"lib/bs"}]}`})
	for _, got := range ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0] {
		if got.Err != "" || got.AdvisoryErr != "" {
			t.Errorf("assessment = %+v", got)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	// font-awesome by cdnjs's npm source; twitter-bootstrap, which cdnjs
	// takes from git, by the built-in name.
	if len(asked) != 2 || asked["@fortawesome/fontawesome-free"] == nil || asked["bootstrap"] == nil {
		t.Errorf("advisories asked for %v", asked)
	}
}

func TestRemoveDependencyDeletesTheFilesLibmanInstalled(t *testing.T) {
	isolateLocks(t)
	f := &fakeProviders{files: map[string][]string{
		"jquery@3.7.1":    {"jquery.js", "jquery.min.js", "src/core.js"},
		"bootstrap@5.3.3": {"dist/js/bootstrap.js", "dist/css/bootstrap.css", "README.md"},
	}}
	a := f.serve(t)
	manifest := `{"defaultProvider":"cdnjs","defaultDestination":"wwwroot/lib/[Name]","libraries":[
		{"library":"jquery@3.7.1"},
		{"provider":"jsdelivr","library":"bootstrap@5.3.3","fileMappings":[
			{"root":"dist/js","destination":"wwwroot/lib/bootstrap/js"},
			{"root":"dist","files":["css/*.css"]}]},
		{"library":"lodash.js@4.17.21","files":["lodash.js"]}]}`
	p := project(t, a, map[string]string{
		"libman.json":                             manifest,
		"wwwroot/lib/jquery/jquery.js":            "x",
		"wwwroot/lib/jquery/jquery.min.js":        "x",
		"wwwroot/lib/jquery/src/core.js":          "x",
		"wwwroot/lib/jquery/mine.js":              "not from jquery",
		"wwwroot/lib/bootstrap/js/bootstrap.js":   "x",
		"wwwroot/lib/bootstrap/css/bootstrap.css": "x",
		"wwwroot/lib/lodash.js/lodash.js":         "x",
	})
	root := filepath.Dir(p.Manifest)
	remove := func(name string) []string {
		t.Helper()
		changes, err := a.RemoveDependency(context.Background(), nil, p, indexOf(p, name))
		if err != nil {
			t.Fatal(err)
		}
		if changes[0].Path != p.Manifest || changes[0].Delete {
			t.Fatalf("first change = %s, want the libman.json edit", changes[0].Path)
		}
		var deleted []string
		for _, c := range changes[1:] {
			if !c.Delete || c.PruneUnder != root {
				t.Errorf("change %s is not a deletion pruned under the project", c.Path)
			}
			rel, _ := filepath.Rel(root, c.Path)
			deleted = append(deleted, filepath.ToSlash(rel))
		}
		return deleted
	}
	// Every file of jquery LibMan installs; a file it did not stays.
	if got, want := remove("jquery"), []string{"wwwroot/lib/jquery/jquery.js", "wwwroot/lib/jquery/jquery.min.js", "wwwroot/lib/jquery/src/core.js"}; !slices.Equal(got, want) {
		t.Errorf("jquery deletes %v, want %v", got, want)
	}
	if got, want := remove("bootstrap"), []string{"wwwroot/lib/bootstrap/js/bootstrap.js", "wwwroot/lib/bootstrap/css/bootstrap.css"}; !slices.Equal(got, want) {
		t.Errorf("bootstrap deletes %v, want %v", got, want)
	}
	// Literal files need no file list.
	before := len(f.requests())
	if got, want := remove("lodash.js"), []string{"wwwroot/lib/lodash.js/lodash.js"}; !slices.Equal(got, want) {
		t.Errorf("lodash deletes %v, want %v", got, want)
	}
	if after := f.requests(); len(after) != before {
		t.Errorf("removing literal files asked %v", after[before:])
	}

	changes, err := a.RemoveDependency(context.Background(), nil, p, indexOf(p, "jquery"))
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
	if _, err := os.Stat(filepath.Join(root, "wwwroot", "lib", "jquery", "src")); !os.IsNotExist(err) {
		t.Errorf("the emptied src folder is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "wwwroot", "lib", "jquery", "mine.js")); err != nil {
		t.Errorf("a file jquery did not install was deleted: %v", err)
	}
}

func TestRemoveDependencyWithoutFilesOnDiskAsksNoProvider(t *testing.T) {
	f := &fakeProviders{}
	a := f.serve(t)
	p := project(t, a, map[string]string{"libman.json": `{"defaultProvider":"cdnjs","libraries":[{"library":"jquery@3.7.1","destination":"wwwroot/lib/jquery"}]}`})
	changes, err := a.RemoveDependency(context.Background(), nil, p, 0)
	if err != nil || len(changes) != 1 {
		t.Fatalf("changes = %d, %v; want the libman.json edit alone", len(changes), err)
	}
	if asked := f.requests(); len(asked) != 0 {
		t.Errorf("requests = %v", asked)
	}
}

func TestRemoveDependencyRefusesWhenTheFilesCannotBeListed(t *testing.T) {
	f := &fakeProviders{} // knows no library
	a := f.serve(t)
	p := project(t, a, map[string]string{
		"libman.json":                  `{"defaultProvider":"cdnjs","libraries":[{"library":"jquery@3.7.1","destination":"wwwroot/lib/jquery"}]}`,
		"wwwroot/lib/jquery/jquery.js": "x",
	})
	if _, err := a.RemoveDependency(context.Background(), nil, p, 0); err == nil || !strings.Contains(err.Error(), "couldn't list the files of jquery 3.7.1") {
		t.Errorf("RemoveDependency = %v", err)
	}
}

func TestRemoveDependencyDeletesFilesystemLibraryFiles(t *testing.T) {
	isolateLocks(t)
	a := New(Options{})
	p := project(t, a, map[string]string{
		"libman.json": `{"defaultProvider":"filesystem","libraries":[
			{"library":"vendor/widgets/","destination":"wwwroot/widgets"},
			{"library":"vendor/one.js","destination":"wwwroot/one","files":["renamed.js"]}]}`,
		"vendor/widgets/a.js":      "a",
		"vendor/widgets/sub/b.js":  "b",
		"wwwroot/widgets/a.js":     "a",
		"wwwroot/widgets/sub/b.js": "b, copied by hand",
		"vendor/one.js":            "one",
		"wwwroot/one/renamed.js":   "one",
	})
	root := filepath.Dir(p.Manifest)
	for name, want := range map[string]string{"vendor/widgets/": "wwwroot/widgets/a.js", "vendor/one.js": "wwwroot/one/renamed.js"} {
		changes, err := a.RemoveDependency(context.Background(), nil, p, indexOf(p, name))
		if err != nil {
			t.Fatal(err)
		}
		if len(changes) != 2 || changes[1].Path != filepath.Join(root, filepath.FromSlash(want)) {
			t.Errorf("%s: changes = %d, want the edit and %s", name, len(changes), want)
		}
	}
}
