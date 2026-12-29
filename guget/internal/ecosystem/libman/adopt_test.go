package libman

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
	"github.com/nulifyer/guget/internal/edit"
)

// cdnFake serves every provider's file lists, hashes, and files, and
// jsDelivr's GitHub tags, from libs: provider -> "name@version" -> file ->
// content. It records each request's path.
type cdnFake struct {
	libs map[string]map[string]map[string]string
	// ghTags are jsDelivr's versions of each "owner/repo".
	ghTags map[string][]string
	// noHashes leaves the hashes out of jsDelivr's and unpkg's listings.
	noHashes bool
	mu       sync.Mutex
	asked    []string
}

func (f *cdnFake) record(r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, r.URL.Path)
}

// cdnRequests are the requests that reached a CDN provider.
func (f *cdnFake) cdnRequests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, p := range f.asked {
		if !strings.HasPrefix(p, "/npm/") && !strings.HasPrefix(p, "/osv/") {
			out = append(out, p)
		}
	}
	return out
}

// downloads are the files fetched from a CDN, not listings.
func (f *cdnFake) downloads() []string {
	var out []string
	for _, p := range f.cdnRequests() {
		if strings.HasPrefix(p, "/cdnjs-cdn/") || strings.HasPrefix(p, "/jsdelivr-cdn/") || (strings.HasPrefix(p, "/unpkg/") && !strings.HasSuffix(p, "/")) {
			out = append(out, p)
		}
	}
	return out
}

func sri(algo string, data []byte) string {
	switch algo {
	case "sha256":
		sum := sha256.Sum256(data)
		return base64.StdEncoding.EncodeToString(sum[:])
	case "sha384":
		sum := sha512.Sum384(data)
		return "sha384-" + base64.StdEncoding.EncodeToString(sum[:])
	}
	sum := sha512.Sum512(data)
	return "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (f *cdnFake) serve(t *testing.T) *Adapter {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.record(r)
		path := r.URL.Path
		lib := func(provider, spec string) (map[string]string, bool) {
			files, ok := f.libs[provider][spec]
			return files, ok
		}
		switch {
		case strings.HasPrefix(path, "/npm/"), strings.HasPrefix(path, "/osv/"):
			if strings.HasPrefix(path, "/osv/") {
				var body struct{ Queries []any }
				json.NewDecoder(r.Body).Decode(&body)
				json.NewEncoder(w).Encode(map[string]any{"results": make([]map[string]any, len(body.Queries))})
				return
			}
			http.NotFound(w, r)
		case strings.HasPrefix(path, "/cdnjs/libraries/"):
			rest := strings.TrimPrefix(path, "/cdnjs/libraries/")
			name, version, ok := strings.Cut(rest, "/")
			if !ok {
				http.NotFound(w, r)
				return
			}
			files, ok := lib(ProviderCdnjs, name+"@"+version)
			if !ok {
				http.NotFound(w, r)
				return
			}
			sris := map[string]string{}
			for name, content := range files {
				if strings.HasSuffix(name, ".js") || strings.HasSuffix(name, ".css") {
					sris[name] = sri("sha512", []byte(content))
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"files": sortedKeys(files), "sri": sris})
		case strings.HasPrefix(path, "/cdnjs-cdn/"):
			parts := strings.SplitN(strings.TrimPrefix(path, "/cdnjs-cdn/"), "/", 3)
			files, ok := lib(ProviderCdnjs, parts[0]+"@"+parts[1])
			content, has := files[parts[2]]
			if !ok || !has {
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, content)
		case strings.HasPrefix(path, "/jsdelivr/v1/package/gh/") && strings.HasSuffix(path, "/flat"):
			spec := strings.TrimSuffix(strings.TrimPrefix(path, "/jsdelivr/v1/package/"), "/flat")
			f.writeFlat(w, r, spec)
		case strings.HasPrefix(path, "/jsdelivr/v1/package/gh/"):
			tags, ok := f.ghTags[strings.TrimPrefix(path, "/jsdelivr/v1/package/gh/")]
			if !ok {
				// What jsDelivr answers for a repository it cannot see.
				w.WriteHeader(http.StatusInternalServerError)
				io.WriteString(w, `{"status":502,"message":"Couldn't fetch versions."}`)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"tags": map[string]string{}, "versions": tags})
		case strings.HasPrefix(path, "/jsdelivr/v1/package/npm/") && strings.HasSuffix(path, "/flat"):
			f.writeFlat(w, r, strings.TrimSuffix(strings.TrimPrefix(path, "/jsdelivr/v1/package/npm/"), "/flat"))
		case strings.HasPrefix(path, "/jsdelivr-cdn/"):
			rest := strings.TrimPrefix(path, "/jsdelivr-cdn/")
			kind, rest, _ := strings.Cut(rest, "/")
			at := strings.Index(rest, "@")
			slash := at + strings.Index(rest[at:], "/")
			spec, file := rest[:slash], rest[slash+1:]
			if kind == "gh" {
				spec = "gh/" + spec
			}
			files, ok := lib(ProviderJsDelivr, spec)
			content, has := files[file]
			if !ok || !has {
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, content)
		case strings.HasPrefix(path, "/unpkg/") && r.URL.RawQuery == "meta":
			files, ok := lib(ProviderUnpkg, strings.TrimSuffix(strings.TrimPrefix(path, "/unpkg/"), "/"))
			if !ok {
				http.NotFound(w, r)
				return
			}
			var list []map[string]string
			for _, name := range sortedKeys(files) {
				entry := map[string]string{"path": "/" + name, "type": "file"}
				if !f.noHashes {
					entry["integrity"] = sri("sha384", []byte(files[name]))
				}
				list = append(list, entry)
			}
			json.NewEncoder(w).Encode(map[string]any{"path": "/", "type": "directory", "files": list})
		case strings.HasPrefix(path, "/unpkg/"):
			rest := strings.TrimPrefix(path, "/unpkg/")
			at := strings.Index(rest[1:], "@") + 1
			slash := at + strings.Index(rest[at:], "/")
			files, ok := lib(ProviderUnpkg, rest[:slash])
			content, has := files[rest[slash+1:]]
			if !ok || !has {
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, content)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	env := map[string]string{"npm_config_registry": srv.URL + "/npm/"}
	reg := npm.New(npm.Options{HTTP: srv.Client(), Home: t.TempDir(), OSV: osv.New(osv.Options{API: srv.URL + "/osv/"}),
		Env: func(k string) string { return env[k] }}).Registry()
	return New(Options{NPM: reg, HTTP: srv.Client(), CdnjsAPI: srv.URL + "/cdnjs/", CdnjsCDN: srv.URL + "/cdnjs-cdn/",
		JsDelivrAPI: srv.URL + "/jsdelivr/", JsDelivrCDN: srv.URL + "/jsdelivr-cdn/", UnpkgURL: srv.URL + "/unpkg/"})
}

func (f *cdnFake) writeFlat(w http.ResponseWriter, r *http.Request, spec string) {
	files, ok := f.libs[ProviderJsDelivr][spec]
	if !ok {
		http.NotFound(w, r)
		return
	}
	var list []map[string]string
	for _, name := range sortedKeys(files) {
		entry := map[string]string{"name": "/" + name}
		if !f.noHashes {
			entry["hash"] = sri("sha256", []byte(files[name]))
		}
		list = append(list, entry)
	}
	json.NewEncoder(w).Encode(map[string]any{"files": list})
}

// content is a file of a library as its provider serves it.
func content(banner, file string) string {
	return "/*! " + banner + " */\n// " + file + "\n(function(){})();\n"
}

// npmFiles is a package as jsDelivr and unpkg serve it.
func npmFiles(banner string, files ...string) map[string]string {
	out := map[string]string{"package.json": "{}", "README.md": "readme"}
	for _, f := range files {
		out[f] = content(banner, f)
	}
	return out
}

// templateCDN serves the four libraries the ASP.NET Core MVC template
// copies into wwwroot/lib: npm's layout from jsDelivr and unpkg, cdnjs's
// own layout from cdnjs, which knows jquery-validation as jquery-validate.
func templateCDN() *cdnFake {
	bootstrap := npmFiles("Bootstrap  v5.3.3", "dist/css/bootstrap.css", "dist/css/bootstrap.min.css", "dist/js/bootstrap.bundle.js", "dist/js/bootstrap.bundle.min.js", "LICENSE")
	jquery := npmFiles("jQuery v3.7.1", "dist/jquery.js", "dist/jquery.min.js", "dist/jquery.min.map", "LICENSE.txt")
	validation := npmFiles("jQuery Validation Plugin - v1.21.0", "dist/jquery.validate.js", "dist/jquery.validate.min.js", "dist/additional-methods.js", "LICENSE.md")
	unobtrusive := npmFiles("@version v4.0.0", "dist/jquery.validate.unobtrusive.js", "dist/jquery.validate.unobtrusive.min.js", "LICENSE.txt")
	npmLibs := map[string]map[string]string{
		"bootstrap@5.3.3": bootstrap, "jquery@3.7.1": jquery, "jquery-validation@1.21.0": validation,
		"jquery-validation-unobtrusive@4.0.0": unobtrusive,
	}
	return &cdnFake{libs: map[string]map[string]map[string]string{
		ProviderCdnjs: {
			"bootstrap@5.3.3":        {"css/bootstrap.css": content("Bootstrap  v5.3.3", "css/bootstrap.css"), "js/bootstrap.bundle.js": content("Bootstrap  v5.3.3", "js/bootstrap.bundle.js")},
			"jquery@3.7.1":           {"jquery.js": content("jQuery v3.7.1", "jquery.js"), "jquery.min.js": content("jQuery v3.7.1", "jquery.min.js")},
			"jquery-validate@1.21.0": {"jquery.validate.js": content("jQuery Validation Plugin - v1.21.0", "jquery.validate.js")},
			"jquery-validation-unobtrusive@4.0.0": {
				"jquery.validate.unobtrusive.js": content("@version v4.0.0", "jquery.validate.unobtrusive.js"),
			},
		},
		ProviderJsDelivr: npmLibs,
		ProviderUnpkg:    npmLibs,
	}}
}

// templateFiles are the four libraries as the template copies them: a
// subset of each npm package.
func templateFiles(cdn *cdnFake) map[string]string {
	out := map[string]string{"Web.csproj": `<Project Sdk="Microsoft.NET.Sdk.Web"/>`}
	keep := map[string][]string{
		"bootstrap@5.3.3":                     {"dist/css/bootstrap.css", "dist/css/bootstrap.min.css", "dist/js/bootstrap.bundle.js", "LICENSE"},
		"jquery@3.7.1":                        {"dist/jquery.js", "dist/jquery.min.js", "dist/jquery.min.map", "LICENSE.txt"},
		"jquery-validation@1.21.0":            {"dist/jquery.validate.js", "dist/additional-methods.js", "LICENSE.md"},
		"jquery-validation-unobtrusive@4.0.0": {"dist/jquery.validate.unobtrusive.js", "dist/jquery.validate.unobtrusive.min.js", "LICENSE.txt"},
	}
	for spec, files := range keep {
		name, _ := splitLibrary(spec)
		for _, f := range files {
			out["wwwroot/lib/"+name+"/"+f] = cdn.libs[ProviderUnpkg][spec][f]
		}
	}
	return out
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// loadOne loads the one project in root, as the workspace walk hands the
// adapter its files.
func loadOne(t *testing.T, a *Adapter, root string) ecosystem.Project {
	t.Helper()
	var files []string
	for _, name := range []string{"Web.csproj", "libman.json"} {
		if _, err := os.Stat(filepath.Join(root, name)); err == nil {
			files = append(files, filepath.Join(root, name))
		}
	}
	projects, warnings := a.Load(root, files)
	if len(warnings) > 0 || len(projects) != 1 {
		t.Fatalf("projects %+v warnings %v", projects, warnings)
	}
	return projects[0]
}

func depIndex(t *testing.T, p ecosystem.Project, name string) int {
	t.Helper()
	i := slices.IndexFunc(p.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == name })
	if i < 0 {
		t.Fatalf("no %s in %+v", name, p.Dependencies)
	}
	return i
}

func applyAll(t *testing.T, changes []edit.Change) {
	t.Helper()
	plan, err := edit.NewPlan(changes...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.ApplyContext(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Opening the template's project reads the folders' banners and sends no
// folder name to a CDN; offering to adopt reads nothing more.
func TestOpeningVendoredLibrariesAsksNoCDN(t *testing.T) {
	isolateLocks(t)
	cdn := templateCDN()
	a := cdn.serve(t)
	root := writeTree(t, templateFiles(cdn))
	p := loadOne(t, a, root)
	ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})
	for i, dep := range p.Dependencies {
		offer, ok := a.AdoptOffer(p, i)
		if !ok || offer.Version == "" || offer.Detail == "" {
			t.Errorf("%s: offer %+v %v", dep.Name, offer, ok)
		}
	}
	if asked := cdn.cdnRequests(); len(asked) > 0 {
		t.Fatalf("opening asked the CDNs: %v", asked)
	}
}

// All four template libraries are adopted one by one: the first creates
// libman.json with its provider as the default, each entry names exactly
// the files on disk in npm's layout, and the result loads as ordinary
// managed libraries with no vendored copy left.
func TestAdoptTheTemplatesFourLibraries(t *testing.T) {
	isolateLocks(t)
	cdn := templateCDN()
	a := cdn.serve(t)
	root := writeTree(t, templateFiles(cdn))
	for _, name := range []string{"jquery", "bootstrap", "jquery-validation", "jquery-validation-unobtrusive"} {
		p := loadOne(t, a, root)
		adoption, err := a.Adopt(context.Background(), p, depIndex(t, p, name), "")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if adoption.Source != ProviderJsDelivr || len(adoption.Notes) > 0 {
			t.Errorf("%s: %+v", name, adoption)
		}
		if name == "jquery" && adoption.Question != "Add jquery 3.7.1 to libman.json from jsdelivr? The files stay as they are." {
			t.Errorf("question = %q", adoption.Question)
		}
		applyAll(t, adoption.Changes)
	}
	if downloads := cdn.downloads(); len(downloads) > 0 {
		t.Errorf("jsDelivr's hashes should have spared every download: %v", downloads)
	}
	got := readFile(t, filepath.Join(root, "libman.json"))
	want := `{
  "version": "1.0",
  "defaultProvider": "jsdelivr",
  "libraries": [
    {
      "library": "jquery@3.7.1",
      "destination": "wwwroot/lib/jquery",
      "files": [
        "LICENSE.txt",
        "dist/jquery.js",
        "dist/jquery.min.js",
        "dist/jquery.min.map"
      ]
    },
    {
      "library": "bootstrap@5.3.3",
      "destination": "wwwroot/lib/bootstrap",
      "files": [
        "LICENSE",
        "dist/css/bootstrap.css",
        "dist/css/bootstrap.min.css",
        "dist/js/bootstrap.bundle.js"
      ]
    },
    {
      "library": "jquery-validation@1.21.0",
      "destination": "wwwroot/lib/jquery-validation",
      "files": [
        "LICENSE.md",
        "dist/additional-methods.js",
        "dist/jquery.validate.js"
      ]
    },
    {
      "library": "jquery-validation-unobtrusive@4.0.0",
      "destination": "wwwroot/lib/jquery-validation-unobtrusive",
      "files": [
        "LICENSE.txt",
        "dist/jquery.validate.unobtrusive.js",
        "dist/jquery.validate.unobtrusive.min.js"
      ]
    }
  ]
}`
	if got != want {
		t.Fatalf("libman.json:\n%s\nwant:\n%s", got, want)
	}
	p := loadOne(t, a, root)
	for _, dep := range p.Dependencies {
		if dep.Kind != kindLibrary || !dep.Edit.Supported || dep.Source != ProviderJsDelivr {
			t.Errorf("after adopting: %+v", dep)
		}
	}
	if len(p.Dependencies) != 4 {
		t.Fatalf("dependencies = %+v", p.Dependencies)
	}
}

// An existing libman.json keeps its layout: the entry copies the others'
// style, names a provider that is not the default, and fills in no default.
func TestAdoptIntoAnExistingManifest(t *testing.T) {
	isolateLocks(t)
	cdn := templateCDN()
	a := cdn.serve(t)
	files := templateFiles(cdn)
	files["libman.json"] = "{\r\n\t\"version\": \"1.0\",\r\n\t\"defaultProvider\": \"cdnjs\",\r\n\t\"libraries\": [\r\n\t\t{\r\n\t\t\t\"library\": \"lodash.js@4.17.21\",\r\n\t\t\t\"destination\": \"wwwroot/lib/lodash.js/\"\r\n\t\t}\r\n\t]\r\n}\r\n"
	root := writeTree(t, files)
	p := loadOne(t, a, root)
	adoption, err := a.Adopt(context.Background(), p, depIndex(t, p, "jquery-validation"), "")
	if err != nil {
		t.Fatal(err)
	}
	// cdnjs, the default, has no jquery-validation; jsDelivr comes next.
	if adoption.Source != ProviderJsDelivr {
		t.Fatalf("source = %s", adoption.Source)
	}
	applyAll(t, adoption.Changes)
	got := readFile(t, filepath.Join(root, "libman.json"))
	want := "{\r\n\t\"version\": \"1.0\",\r\n\t\"defaultProvider\": \"cdnjs\",\r\n\t\"libraries\": [\r\n\t\t{\r\n\t\t\t\"library\": \"lodash.js@4.17.21\",\r\n\t\t\t\"destination\": \"wwwroot/lib/lodash.js/\"\r\n\t\t},\r\n" +
		"\t\t{\r\n\t\t\t\"provider\": \"jsdelivr\",\r\n\t\t\t\"library\": \"jquery-validation@1.21.0\",\r\n\t\t\t\"destination\": \"wwwroot/lib/jquery-validation/\",\r\n\t\t\t\"files\": [\r\n" +
		"\t\t\t\t\"LICENSE.md\",\r\n\t\t\t\t\"dist/additional-methods.js\",\r\n\t\t\t\t\"dist/jquery.validate.js\"\r\n\t\t\t]\r\n\t\t}\r\n\t]\r\n}\r\n"
	if got != want {
		t.Fatalf("libman.json:\n%q\nwant:\n%q", got, want)
	}
}

// With unpkg the default, a tie between jsDelivr and unpkg goes to unpkg.
// A one-line manifest gets a one-line entry.
func TestAdoptPrefersTheDefaultProviderWhenTied(t *testing.T) {
	isolateLocks(t)
	cdn := templateCDN()
	a := cdn.serve(t)
	files := templateFiles(cdn)
	files["libman.json"] = `{"defaultProvider": "unpkg", "libraries": []}`
	root := writeTree(t, files)
	p := loadOne(t, a, root)
	adoption, err := a.Adopt(context.Background(), p, depIndex(t, p, "jquery"), "")
	if err != nil || adoption.Source != ProviderUnpkg {
		t.Fatalf("adoption %+v, %v", adoption, err)
	}
	applyAll(t, adoption.Changes)
	if got, want := readFile(t, filepath.Join(root, "libman.json")), `{"defaultProvider": "unpkg", "libraries": [{"library": "jquery@3.7.1","destination": "wwwroot/lib/jquery","files": ["LICENSE.txt", "dist/jquery.js", "dist/jquery.min.js", "dist/jquery.min.map"]}]}`; got != want {
		t.Fatalf("libman.json:\n%s\nwant:\n%s", got, want)
	}
}

// cdnjs's layout wins when the folder has it: the files sit at the root.
func TestAdoptPicksTheProviderWhoseLayoutMatches(t *testing.T) {
	isolateLocks(t)
	cdn := templateCDN()
	a := cdn.serve(t)
	root := writeTree(t, map[string]string{
		"Web.csproj":                       "<Project/>",
		"wwwroot/lib/jquery/jquery.js":     content("jQuery v3.7.1", "jquery.js"),
		"wwwroot/lib/jquery/jquery.min.js": content("jQuery v3.7.1", "jquery.min.js"),
	})
	p := loadOne(t, a, root)
	adoption, err := a.Adopt(context.Background(), p, 0, "")
	if err != nil || adoption.Source != ProviderCdnjs {
		t.Fatalf("adoption %+v, %v", adoption, err)
	}
	if downloads := cdn.downloads(); len(downloads) > 0 {
		t.Errorf("cdnjs's SRI hashes should have spared every download: %v", downloads)
	}
}

// A renamed folder, or files no provider has, is refused naming them.
func TestAdoptRefusesARenamedFolderOrAHandMadeBundle(t *testing.T) {
	isolateLocks(t)
	cdn := templateCDN()
	a := cdn.serve(t)
	root := writeTree(t, map[string]string{
		"Web.csproj":                           "<Project/>",
		"wwwroot/lib/jq/dist/jquery.js":        content("jQuery v3.7.1", "dist/jquery.js"),
		"wwwroot/lib/jquery/dist/jquery.js":    content("jQuery v3.7.1", "dist/jquery.js"),
		"wwwroot/lib/jquery/dist/bundle.js":    "/* both */",
		"wwwroot/lib/jquery/dist/bootstrap.js": "/* another library */",
	})
	p := loadOne(t, a, root)
	_, err := a.Adopt(context.Background(), p, depIndex(t, p, "jq"), "")
	if err == nil || !strings.Contains(err.Error(), "no provider has jq 3.7.1") || !strings.Contains(err.Error(), "/ searches") {
		t.Fatalf("renamed folder: %v", err)
	}
	_, err = a.Adopt(context.Background(), p, depIndex(t, p, "jquery"), "")
	if err == nil || !strings.Contains(err.Error(), "dist/bootstrap.js, dist/bundle.js") {
		t.Fatalf("bundle: %v", err)
	}
}

// An edited file is refused, naming it; a file that differs only in line
// endings is accepted, and the result says so.
func TestAdoptRefusesAnEditAndIgnoresLineEndings(t *testing.T) {
	isolateLocks(t)
	for _, hashes := range []bool{true, false} {
		cdn := templateCDN()
		cdn.noHashes = !hashes
		a := cdn.serve(t)
		files := templateFiles(cdn)
		files["wwwroot/lib/jquery/dist/jquery.js"] += "// a local fix\n"
		files["wwwroot/lib/bootstrap/dist/css/bootstrap.css"] = strings.ReplaceAll(files["wwwroot/lib/bootstrap/dist/css/bootstrap.css"], "\n", "\r\n")
		root := writeTree(t, files)
		p := loadOne(t, a, root)
		_, err := a.Adopt(context.Background(), p, depIndex(t, p, "jquery"), "")
		if err == nil || !strings.Contains(err.Error(), "differs from jquery 3.7.1 on jsdelivr in dist/jquery.js;") || !strings.Contains(err.Error(), "overwrite") {
			t.Fatalf("hashes %v: edited: %v", hashes, err)
		}
		adoption, err := a.Adopt(context.Background(), p, depIndex(t, p, "bootstrap"), "")
		if err != nil || len(adoption.Notes) != 1 || !strings.Contains(adoption.Notes[0], "dist/css/bootstrap.css differ from jsdelivr's only in line endings") {
			t.Fatalf("hashes %v: line endings: %+v %v", hashes, adoption, err)
		}
		if hashes {
			// Only the edited file is fetched, from each provider that has
			// the layout: the line endings show against the hash.
			for _, d := range cdn.downloads() {
				if !strings.HasSuffix(d, "/dist/jquery.js") {
					t.Errorf("downloaded %s", d)
				}
			}
		}
	}
}

// Without a banner there is no version to offer; a chosen one is checked
// like the banner's.
func TestAdoptWithoutABannerNeedsAVersion(t *testing.T) {
	isolateLocks(t)
	cdn := templateCDN()
	a := cdn.serve(t)
	root := writeTree(t, map[string]string{
		"Web.csproj":                     "<Project/>",
		"wwwroot/lib/jquery/LICENSE.txt": cdn.libs[ProviderUnpkg]["jquery@3.7.1"]["LICENSE.txt"],
		"wwwroot/lib/jquery/README.md":   "readme",
	})
	p := loadOne(t, a, root)
	offer, ok := a.AdoptOffer(p, 0)
	if !ok || offer.Version != "" || !strings.Contains(offer.Detail, "v chooses one") {
		t.Fatalf("offer %+v %v", offer, ok)
	}
	if _, err := a.Adopt(context.Background(), p, 0, ""); err == nil || !strings.Contains(err.Error(), "choose one") {
		t.Fatalf("no version: %v", err)
	}
	if len(cdn.cdnRequests()) > 0 {
		t.Fatalf("asked the CDNs without a version: %v", cdn.cdnRequests())
	}
	adoption, err := a.Adopt(context.Background(), p, 0, "3.7.1")
	if err != nil || adoption.Version != "3.7.1" {
		t.Fatalf("adoption %+v, %v", adoption, err)
	}
}

// A libraries entry with no version gets the installed files' version,
// once they prove to be that version's.
func TestAdoptAVersionlessEntry(t *testing.T) {
	isolateLocks(t)
	cdn := templateCDN()
	a := cdn.serve(t)
	manifest := `{
  "version": "1.0",
  "defaultProvider": "cdnjs",
  "libraries": [
    { "library": "jquery", "destination": "wwwroot/lib/jquery/", "files": ["jquery.js", "jquery.min.js"] }
  ]
}`
	files := map[string]string{
		"Web.csproj":                       "<Project/>",
		"libman.json":                      manifest,
		"wwwroot/lib/jquery/jquery.js":     content("jQuery v3.7.1", "jquery.js"),
		"wwwroot/lib/jquery/jquery.min.js": content("jQuery v3.7.1", "jquery.min.js"),
	}
	root := writeTree(t, files)
	p := loadOne(t, a, root)
	dep := p.Dependencies[0]
	if dep.Edit.Supported || dep.Resolved != "3.7.1" || dep.Spec != "" {
		t.Fatalf("loaded %+v", dep)
	}
	offer, ok := a.AdoptOffer(p, 0)
	if !ok || offer.Version != "3.7.1" {
		t.Fatalf("offer %+v %v", offer, ok)
	}
	ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})
	before := len(cdn.cdnRequests())
	adoption, err := a.Adopt(context.Background(), p, 0, "")
	if err != nil || adoption.Question != "Write jquery@3.7.1 into libman.json? The files stay as they are." {
		t.Fatalf("adoption %+v, %v", adoption, err)
	}
	if len(cdn.cdnRequests()) == before {
		t.Fatal("the files were not checked")
	}
	applyAll(t, adoption.Changes)
	if got := readFile(t, filepath.Join(root, "libman.json")); got != strings.Replace(manifest, `"jquery"`, `"jquery@3.7.1"`, 1) {
		t.Fatalf("libman.json:\n%s", got)
	}
	if p := loadOne(t, a, root); !p.Dependencies[0].Edit.Supported {
		t.Fatalf("after: %+v", p.Dependencies[0])
	}

	// An edited installed file refuses.
	files["wwwroot/lib/jquery/jquery.min.js"] = "/*! jQuery v3.7.1 */ edited"
	root = writeTree(t, files)
	p = loadOne(t, a, root)
	if _, err := a.Adopt(context.Background(), p, 0, ""); err == nil || !strings.Contains(err.Error(), "jquery.min.js") {
		t.Fatalf("edited: %v", err)
	}
}

// jsDelivr GitHub libraries list their tags through jsDelivr and update
// like other libraries; a repository jsDelivr cannot see is not found.
func TestJsDelivrGitHubLibraries(t *testing.T) {
	isolateLocks(t)
	cdn := &cdnFake{
		ghTags: map[string][]string{"twbs/bootstrap": {"5.3.3", "5.3.2", "6.0.0-alpha.1"}},
		libs: map[string]map[string]map[string]string{ProviderJsDelivr: {
			"gh/twbs/bootstrap@5.3.3": {"dist/css/bootstrap.css": "a"},
		}},
	}
	a := cdn.serve(t)
	root := writeTree(t, map[string]string{
		"Web.csproj": "<Project/>",
		"libman.json": `{"defaultProvider":"jsdelivr","libraries":[
			{"library":"gh/twbs/bootstrap@5.3.2","destination":"wwwroot/lib/bootstrap","files":["dist/css/bootstrap.css"]},
			{"library":"gh/acme/private-widgets@1.0.0","destination":"wwwroot/lib/widgets"}]}`,
	})
	p := loadOne(t, a, root)
	if !p.Dependencies[0].Edit.Supported {
		t.Fatalf("gh library is read-only: %+v", p.Dependencies[0])
	}
	results := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0]
	if got := versionList(results[0].Versions); got != "6.0.0-alpha.1(pre) 5.3.3 5.3.2" || results[0].Err != "" {
		t.Fatalf("versions %q err %q", got, results[0].Err)
	}
	if !strings.HasPrefix(results[1].Err, "jsDelivr has no GitHub repository acme/private-widgets (it answered 500)") || !strings.Contains(results[1].Err, "private") {
		t.Fatalf("private repository: %q", results[1].Err)
	}
	if !strings.HasPrefix(results[0].AdvisoryErr, ecosystem.NotChecked) {
		t.Errorf("advisories: %q", results[0].AdvisoryErr)
	}
	info, err := a.Package(context.Background(), p, "gh/twbs/bootstrap")
	if err != nil || len(info.Versions) != 3 {
		t.Fatalf("package %+v, %v", info, err)
	}
	change, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, 0, "5.3.3"))
	if err != nil || !strings.Contains(string(change.After), `"gh/twbs/bootstrap@5.3.3"`) {
		t.Fatalf("update %v: %s", err, change.After)
	}
}

// The ASP.NET Core templates ship jQuery's and Bootstrap's licence files
// changed: such a file is left out of "files", so LibMan never writes it,
// and the result says so. A folder of nothing else is refused.
func TestAdoptLeavesOutAChangedLicence(t *testing.T) {
	isolateLocks(t)
	cdn := templateCDN()
	a := cdn.serve(t)
	files := templateFiles(cdn)
	files["wwwroot/lib/jquery/LICENSE.txt"] = "\r\n" + strings.ReplaceAll(files["wwwroot/lib/jquery/LICENSE.txt"], "\n", "\r\n")
	files["wwwroot/lib/bootstrap/LICENSE"] = "Copyright (c) 2011-2021 Twitter, Inc."
	files["wwwroot/lib/only-licence/LICENSE"] = "changed"
	cdn.libs[ProviderJsDelivr]["only-licence@1.0.0"] = map[string]string{"LICENSE": "original", "index.js": "x"}
	root := writeTree(t, files)
	p := loadOne(t, a, root)
	adoption, err := a.Adopt(context.Background(), p, depIndex(t, p, "jquery"), "")
	if err != nil || len(adoption.Notes) != 1 || adoption.Notes[0] != "LICENSE.txt differs from jsdelivr's copy, so libman.json leaves it out and it stays as it is" {
		t.Fatalf("adoption %+v, %v", adoption, err)
	}
	if after := string(adoption.Changes[0].After); strings.Contains(after, "LICENSE.txt") || !strings.Contains(after, "dist/jquery.js") {
		t.Fatalf("libman.json:\n%s", after)
	}
	if _, err := a.Adopt(context.Background(), p, depIndex(t, p, "bootstrap"), ""); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if _, err := a.Adopt(context.Background(), p, depIndex(t, p, "only-licence"), "1.0.0"); err == nil || !strings.Contains(err.Error(), "holds only LICENSE") {
		t.Fatalf("only a licence: %v", err)
	}
}
