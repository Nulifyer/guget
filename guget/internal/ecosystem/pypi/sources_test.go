package pypi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// hostsDoer routes requests by host to handlers, and fails the test on any
// other host.
func hostsDoer(t *testing.T, hosts map[string]http.Handler) ecosystem.HTTPDoer {
	servers := map[string]*httptest.Server{}
	for host, h := range hosts {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		servers[host] = srv
	}
	return doerFunc(func(req *http.Request) (*http.Response, error) {
		srv := servers[req.URL.Host]
		if srv == nil {
			t.Errorf("unexpected request to %s", req.URL)
			return nil, http.ErrNotSupported
		}
		req = req.Clone(req.Context())
		req.URL.Scheme, req.URL.Host = "http", strings.TrimPrefix(srv.URL, "http://")
		return srv.Client().Do(req)
	})
}

// noAdvisories is OSV answering that it knows nothing of what is asked.
var noAdvisories = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		Queries []struct{} `json:"queries"`
	}
	json.NewDecoder(r.Body).Decode(&asked)
	json.NewEncoder(w).Encode(map[string]any{"results": asked.Queries})
})

func TestPDMSources(t *testing.T) {
	const pypi = DefaultIndex
	const corp = "https://corp.test/simple/"
	const other = "https://other.test/simple/"
	project := "[project]\nname = \"p\"\ndependencies = [\"corp-utils\", \"requests\"]\n[tool.pdm]\ndistribution = false\n"
	cases := []struct {
		name  string
		files map[string]string
		env   map[string]string
		// want are the indexes for corp-utils and for requests.
		want    [2][]string
		confuse bool
	}{
		{"no sources", map[string]string{"pyproject.toml": project}, nil, [2][]string{{pypi}, {pypi}}, false},
		{"pdm.toml source", map[string]string{"pyproject.toml": project, "pdm.toml": "[pypi.corp]\nurl = \"https://corp.test/simple\"\n"}, nil,
			[2][]string{{corp, pypi}, {corp, pypi}}, true},
		{"user config source", map[string]string{"pyproject.toml": project, "home/.config/pdm/config.toml": "[pypi.corp]\nurl = \"https://corp.test/simple\"\n"}, nil,
			[2][]string{{corp, pypi}, {corp, pypi}}, true},
		{"PDM_CONFIG_FILE", map[string]string{"pyproject.toml": project, "elsewhere.toml": "[pypi.corp]\nurl = \"https://corp.test/simple\"\n"}, map[string]string{"PDM_CONFIG_FILE": "@/elsewhere.toml"},
			[2][]string{{corp, pypi}, {corp, pypi}}, true},
		{"ignore_stored_index", map[string]string{"pyproject.toml": project + "[[tool.pdm.source]]\nname = \"other\"\nurl = \"https://other.test/simple\"\n", "pdm.toml": "[pypi]\nignore_stored_index = true\n[pypi.corp]\nurl = \"https://corp.test/simple\"\n"}, nil,
			[2][]string{{other}, {other}}, false},
		{"pypi.url replaces PyPI", map[string]string{"pyproject.toml": project, "pdm.toml": "[pypi]\nurl = \"https://corp.test/simple\"\n"}, nil,
			[2][]string{{corp}, {corp}}, false},
		{"PDM_PYPI_URL", map[string]string{"pyproject.toml": project}, map[string]string{"PDM_PYPI_URL": "https://corp.test/simple"},
			[2][]string{{corp}, {corp}}, false},
		{"include_packages", map[string]string{"pyproject.toml": project + "[[tool.pdm.source]]\nname = \"corp\"\nurl = \"https://corp.test/simple\"\ninclude_packages = [\"corp_*\"]\n[[tool.pdm.source]]\nname = \"pypi\"\nurl = \"https://pypi.org/simple\"\nexclude_packages = [\"corp-*\"]\n"}, nil,
			[2][]string{{corp}, {corp, pypi}}, false},
		{"exclude_packages", map[string]string{"pyproject.toml": project + "[[tool.pdm.source]]\nname = \"corp\"\nurl = \"https://corp.test/simple\"\nexclude_packages = [\"req*\"]\n"}, nil,
			[2][]string{{corp, pypi}, {pypi}}, true},
		{"respect-source-order", map[string]string{"pyproject.toml": project + "[[tool.pdm.source]]\nname = \"corp\"\nurl = \"https://corp.test/simple\"\n[tool.pdm.resolution]\nrespect-source-order = true\n"}, nil,
			[2][]string{{corp, pypi}, {corp, pypi}}, false},
		{"${VAR} in the URL", map[string]string{"pyproject.toml": project + "[[tool.pdm.source]]\nname = \"corp\"\nurl = \"https://${CORP_HOST}/simple\"\n"}, map[string]string{"CORP_HOST": "corp.test"},
			[2][]string{{corp, pypi}, {corp, pypi}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeTree(t, tc.files)
			env := map[string]string{}
			for k, v := range tc.env {
				env[k] = strings.Replace(v, "@", dir, 1)
			}
			a := machineAdapter(dir, env)
			projects, warnings := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml")})
			if len(projects) != 1 || len(unexpected(warnings)) > 0 {
				t.Fatalf("%d projects, warnings %q", len(projects), warnings)
			}
			p := projects[0]
			if p.Tool != "pdm" {
				t.Errorf("Tool = %q", p.Tool)
			}
			for i, dep := range p.Dependencies {
				if got := a.candidates(p, dep); !reflect.DeepEqual(got, tc.want[i]) {
					t.Errorf("%s indexes = %v, want %v", dep.Name, got, tc.want[i])
				}
			}
			if got := a.indexesFor(p, "corp-other"); !reflect.DeepEqual(got, tc.want[0]) && tc.name == "include_packages" {
				t.Errorf("undeclared corp-other indexes = %v, want %v", got, tc.want[0])
			}
			if confused := confusedScope(a, p); confused != tc.confuse {
				t.Errorf("dependency confusion noted = %v, want %v: %q", confused, tc.confuse, a.rulesFor(p).confusion)
			}
			for _, cfg := range []string{"pdm.toml", ".pdm.toml"} {
				if !strings.Contains(strings.Join(p.Inputs, "\n"), filepath.Join(dir, cfg)) {
					t.Errorf("Inputs lack %s", cfg)
				}
			}
		})
	}
}

// confusedScope reports whether Registries marks a private index of p as
// searched together with PyPI.
func confusedScope(a *Adapter, p ecosystem.Project) bool {
	marked := false
	for _, r := range a.Registries(p) {
		if strings.Contains(r.Scope, "dependency confusion") {
			if r.Public {
				return false
			}
			marked = true
		}
	}
	return marked && a.rulesFor(p).confusion != ""
}

func TestPDMSourceScope(t *testing.T) {
	dir := writeTree(t, map[string]string{"pyproject.toml": "[project]\nname = \"p\"\n[tool.pdm]\n[[tool.pdm.source]]\nname = \"corp\"\nurl = \"https://corp.test/simple\"\ninclude_packages = [\"corp-*\"]\n"})
	a := machineAdapter(dir, nil)
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml")})
	for _, r := range a.Registries(projects[0]) {
		if r.Name == "corp" && r.Scope != "packages matching corp-*" {
			t.Errorf("scope = %q", r.Scope)
		}
	}
}

func TestDetectPDMWithoutLockfile(t *testing.T) {
	for _, tc := range []struct{ pyproject, want string }{
		{"[project]\nname = \"p\"\ndependencies = [\"requests\"]\n[tool.pdm.dev-dependencies]\ntest = [\"pytest\"]\n", "pdm"},
		{"[project]\nname = \"p\"\ndependencies = [\"requests\"]\n[tool.pdm]\ndistribution = true\n", "pdm"},
		// pdm-backend's own settings do not make PDM the installer.
		{"[project]\nname = \"p\"\ndependencies = [\"requests\"]\n[tool.pdm.build]\nincludes = [\"src\"]\n[tool.pdm.version]\nsource = \"scm\"\n", "pip"},
	} {
		dir := writeTree(t, map[string]string{"pyproject.toml": tc.pyproject})
		projects, _ := machineAdapter(dir, nil).Load(dir, []string{filepath.Join(dir, "pyproject.toml")})
		if len(projects) != 1 || projects[0].Tool != tc.want {
			t.Errorf("%q: projects %+v, want tool %s", tc.pyproject, projects, tc.want)
		}
	}
}

func TestExpandPDMURL(t *testing.T) {
	env := map[string]string{"USER": "a@b", "PASS": "p/w:d", "HOST": "corp.test"}
	get := func(k string) string { return env[k] }
	for in, want := range map[string]string{
		"https://${USER}:${PASS}@${HOST}/simple": "https://a%40b:p%2Fw%3Ad@corp.test/simple",
		"https://${MISSING}@corp.test/simple":    "https://@corp.test/simple",
		"file:///${PROJECT_ROOT}/wheels":         "file:///proj/wheels",
		"https://corp.test/${HOST}/simple":       "https://corp.test/corp.test/simple",
	} {
		if got := expandPDMURL(in, "/proj", get); got != want {
			t.Errorf("expandPDMURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPDMPatterns(t *testing.T) {
	for _, tc := range []struct {
		pattern, name string
		want          bool
	}{
		{"corp-*", "corp-utils", true},
		{"corp_*", "corp-utils", true},
		{"Corp.Utils", "corp-utils", true},
		{"corp-?tils", "corp-utils", true},
		// PDM turns "!" into "-" before matching, so a negated class matches
		// neither way.
		{"corp-[!x]tils", "corp-utils", false},
		{"other", "corp-utils", false},
	} {
		if got := pdmPatternMatches(tc.pattern, tc.name); got != tc.want {
			t.Errorf("pdmPatternMatches(%q, %q) = %v", tc.pattern, tc.name, got)
		}
	}
}

// pageOf is a PEP 691 page with one wheel per version.
func pageOf(name string, versions ...string) string {
	var files []string
	for _, v := range versions {
		files = append(files, fmt.Sprintf(`{"filename":"%s-%s-py3-none-any.whl","url":"x","hashes":{}}`, wheelName(name), v))
	}
	return fmt.Sprintf(`{"meta":{"api-version":"1.0"},"name":%q,"files":[%s]}`, name, strings.Join(files, ","))
}

// jsonPages serves JSON project pages by normalized name, and records the
// names asked for.
type jsonPages struct {
	pages map[string]string
	mu    sync.Mutex
	names []string
}

// asked is the names asked for so far.
func (j *jsonPages) asked() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]string(nil), j.names...)
}

func (j *jsonPages) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := strings.Trim(strings.TrimPrefix(r.URL.Path, "/simple/"), "/")
	j.mu.Lock()
	j.names = append(j.names, name)
	j.mu.Unlock()
	page, ok := j.pages[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", simpleJSON)
	fmt.Fprint(w, page)
}

// uv's unsafe strategies merge the versions of every private index; PyPI is
// asked only for a package no private index has.
func TestUVIndexStrategy(t *testing.T) {
	for _, tc := range []struct {
		strategy, env string
		latest        string
		confuse       bool
	}{
		{"", "", "1.0", false},
		{"first-index", "", "1.0", false},
		{"unsafe-best-match", "", "2.0", true},
		{"", "unsafe-first-match", "2.0", true},
	} {
		t.Run(tc.strategy+tc.env, func(t *testing.T) {
			corp := &jsonPages{pages: map[string]string{"corp-utils": pageOf("corp-utils", "0.9", "1.0")}}
			other := &jsonPages{pages: map[string]string{"corp-utils": pageOf("corp-utils", "2.0")}}
			pypi := &jsonPages{pages: map[string]string{"corp-utils": pageOf("corp-utils", "9.9"), "requests": pageOf("requests", "2.32.0")}}
			doer := hostsDoer(t, map[string]http.Handler{"corp.test": corp, "other.test": other, "pypi.org": pypi})
			cfg := "[project]\nname = \"p\"\ndependencies = [\"corp-utils\", \"requests\"]\n" +
				"[[tool.uv.index]]\nname = \"corp\"\nurl = \"https://corp.test/simple\"\n" +
				"[[tool.uv.index]]\nname = \"other\"\nurl = \"https://other.test/simple\"\n"
			if tc.strategy != "" {
				cfg += "[tool.uv]\nindex-strategy = \"" + tc.strategy + "\"\n"
			}
			dir := writeTree(t, map[string]string{"pyproject.toml": cfg})
			env := map[string]string{"UV_INDEX_STRATEGY": tc.env}
			a := New(Options{HTTP: doer, OSV: osv.New(osv.Options{HTTP: doer}), Env: func(k string) string { return env[k] }, Home: filepath.Join(dir, "home"), GOOS: "linux"})
			projects, warnings := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml")})
			if confused := confusedScope(a, projects[0]); confused != tc.confuse || len(warnings) > 0 {
				t.Errorf("warnings %q, confusion %q, want confusion %v", warnings, a.rulesFor(projects[0]).confusion, tc.confuse)
			}
			got := ecosystem.AssessAll(context.Background(), a, projects)[0]
			if latestFor(got[0]) != tc.latest || got[0].Err != "" {
				t.Errorf("corp-utils = %+v, want latest %s", got[0], tc.latest)
			}
			if latestFor(got[1]) != "2.32.0" {
				t.Errorf("requests = %+v", got[1])
			}
			for _, name := range pypi.asked() {
				if name == "corp-utils" {
					t.Errorf("PyPI was asked about corp-utils")
				}
			}
		})
	}
}

// pip searches every index together: versions of two private indexes are
// merged, and PyPI is not asked about a package they have.
func TestPipMergesPrivateIndexes(t *testing.T) {
	corp := &jsonPages{pages: map[string]string{"corp-utils": pageOf("corp-utils", "1.0")}}
	other := &jsonPages{pages: map[string]string{"corp-utils": pageOf("corp-utils", "1.5")}}
	pypi := &jsonPages{pages: map[string]string{"corp-utils": pageOf("corp-utils", "9.9")}}
	doer := hostsDoer(t, map[string]http.Handler{"corp.test": corp, "other.test": other, "pypi.org": pypi})
	dir := writeTree(t, map[string]string{"requirements.txt": "--extra-index-url https://corp.test/simple\n--extra-index-url https://other.test/simple\ncorp-utils>=1\n"})
	a := New(Options{HTTP: doer, OSV: osv.New(osv.Options{HTTP: doer}), Env: noEnv, Home: filepath.Join(dir, "home"), GOOS: "linux"})
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "requirements.txt")})
	if c := a.rulesFor(projects[0]).confusion; len(warnings) > 0 || !strings.Contains(c, "PyPI and corp.test, other.test") {
		t.Errorf("warnings = %q, confusion %q", warnings, c)
	}
	got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
	if latestFor(got) != "1.5" || wantedFor(projects[0].Dependencies[0].EffectiveSpec, got) != "1.5" {
		t.Errorf("Assess = %+v", got)
	}
	if len(pypi.asked()) > 0 {
		t.Errorf("PyPI was asked about %q", pypi.asked())
	}
	info, err := a.Package(context.Background(), projects[0], "corp-utils")
	if err != nil || len(info.Versions) != 2 {
		t.Errorf("Package = %+v, %v", info, err)
	}
}

// A uv flat index is one HTML page listing files; guget reads it once and
// takes a project's files from it, naming no package to the server.
func TestUVFlatIndex(t *testing.T) {
	var asked []string
	flat := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		if r.URL.Path != "/wheels/index.html" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html><body>
<a href="corp_utils-1.0-py3-none-any.whl">corp_utils-1.0-py3-none-any.whl</a>
<a href="corp_utils-1.2-py3-none-any.whl" data-requires-python="&gt;=3.8">corp_utils-1.2-py3-none-any.whl</a>
<a href="corp-utils-tools-3.0.tar.gz">corp-utils-tools-3.0.tar.gz</a>
<a href="other-9.0.tar.gz">other-9.0.tar.gz</a>
</body></html>`)
	})
	pypi := &jsonPages{pages: map[string]string{"requests": pageOf("requests", "2.32.0")}}
	doer := hostsDoer(t, map[string]http.Handler{"corp.test": flat, "pypi.org": pypi})
	dir := writeTree(t, map[string]string{"pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"corp-utils\", \"corp-utils-tools\", \"requests\"]\n" +
		"[[tool.uv.index]]\nname = \"wheels\"\nurl = \"https://corp.test/wheels/index.html\"\nformat = \"flat\"\n"})
	a := New(Options{HTTP: doer, OSV: osv.New(osv.Options{HTTP: doer}), Env: noEnv, Home: filepath.Join(dir, "home"), GOOS: "linux"})
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml")})
	got := ecosystem.AssessAll(context.Background(), a, projects)[0]
	if latestFor(got[0]) != "1.2" || latestFor(got[1]) != "3.0" || latestFor(got[2]) != "2.32.0" {
		t.Errorf("Assess = %+v", got)
	}
	if !reflect.DeepEqual(asked, []string{"/wheels/index.html"}) {
		t.Errorf("flat index asked for %q", asked)
	}
	for _, name := range pypi.asked() {
		if strings.HasPrefix(name, "corp") {
			t.Errorf("PyPI asked about %s", name)
		}
	}
}

func TestDistName(t *testing.T) {
	for file, want := range map[string]string{
		"corp_utils-1.0-py3-none-any.whl": "corp-utils",
		"corp-utils-tools-3.0.tar.gz":     "corp-utils-tools",
		"Foo.Bar-2.0rc1.zip":              "foo-bar",
		"nothing.txt":                     "",
	} {
		if got := distName(file); got != want {
			t.Errorf("distName(%q) = %q, want %q", file, got, want)
		}
	}
}
