package pypi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// machineAdapter is an adapter whose home and system configuration live in
// dir/home and dir/etc, with PyPI as the default index.
func machineAdapter(dir string, env map[string]string) *Adapter {
	return New(Options{
		Env:  func(key string) string { return env[key] },
		Home: filepath.Join(dir, "home"), SystemConfigDir: filepath.Join(dir, "etc"), GOOS: "linux",
	})
}

func TestProjectIndexes(t *testing.T) {
	const pypi = DefaultIndex
	const corp = "https://corp.test/simple/"
	reqs := map[string]string{"proj/requirements.txt": "corp-utils==1.0\n"}
	with := func(base map[string]string, extra map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range base {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	cases := []struct {
		name  string
		files map[string]string
		env   map[string]string
		// want is the search order the tool uses; Source is the first
		// private index in it.
		want []string
	}{
		{"plain requirements", reqs, nil, []string{pypi}},
		{"--extra-index-url", map[string]string{"proj/requirements.txt": "--extra-index-url https://corp.test/simple\ncorp-utils==1.0\n"}, nil, []string{corp, pypi}},
		{"--index-url replaces PyPI", map[string]string{"proj/requirements.txt": "-i https://corp.test/simple\ncorp-utils==1.0\n"}, nil, []string{corp}},
		{"PIP_EXTRA_INDEX_URL", reqs, map[string]string{"PIP_EXTRA_INDEX_URL": "https://corp.test/simple"}, []string{corp, pypi}},
		{"PIP_INDEX_URL", reqs, map[string]string{"PIP_INDEX_URL": "https://corp.test/simple"}, []string{corp}},
		{"user pip.conf", with(reqs, map[string]string{"home/.config/pip/pip.conf": "[global]\nextra-index-url =\n    https://corp.test/simple\n    https://other.test/simple\n"}), nil, []string{corp, "https://other.test/simple/", pypi}},
		{"legacy ~/.pip/pip.conf", with(reqs, map[string]string{"home/.pip/pip.conf": "[global]\nextra_index_url = https://corp.test/simple\n"}), nil, []string{corp, pypi}},
		{"XDG_CONFIG_HOME pip.conf", with(reqs, map[string]string{"xdg/pip/pip.conf": "[global]\nindex-url = https://corp.test/simple\n"}), map[string]string{"XDG_CONFIG_HOME": "@/xdg"}, []string{corp}},
		{"global /etc/pip.conf", with(reqs, map[string]string{"etc/pip.conf": "[install]\nextra-index-url = https://corp.test/simple\n"}), nil, []string{corp, pypi}},
		{"/etc/xdg/pip/pip.conf", with(reqs, map[string]string{"etc/xdg/pip/pip.conf": "[global]\nextra-index-url = https://corp.test/simple\n"}), nil, []string{corp, pypi}},
		{"PIP_CONFIG_FILE overrides and skips the user file", with(reqs, map[string]string{
			"home/.config/pip/pip.conf": "[global]\nextra-index-url = https://user.test/simple\n",
			"custom.conf":               "[global]\nindex-url = https://corp.test/simple\n",
		}), map[string]string{"PIP_CONFIG_FILE": "@/custom.conf"}, []string{corp}},
		{"PIP_INDEX_URL beats pip.conf", with(reqs, map[string]string{"home/.config/pip/pip.conf": "[global]\nindex-url = https://other.test/simple\n"}), map[string]string{"PIP_INDEX_URL": "https://corp.test/simple"}, []string{corp}},
		{"uv extra-index-url in [tool.uv]", map[string]string{"proj/pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"corp-utils\"]\n[tool.uv]\nextra-index-url = [\"https://corp.test/simple\"]\n"}, nil, []string{corp, pypi}},
		{"uv non-explicit index", map[string]string{"proj/pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"corp-utils\"]\n[[tool.uv.index]]\nname = \"corp\"\nurl = \"https://corp.test/simple\"\n"}, nil, []string{corp, pypi}},
		{"uv explicit index serves only pinned packages", map[string]string{"proj/pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"corp-utils\"]\n[[tool.uv.index]]\nname = \"corp\"\nurl = \"https://corp.test/simple\"\nexplicit = true\n"}, nil, []string{pypi}},
		{"uv index-url", map[string]string{"proj/pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"corp-utils\"]\n[tool.uv]\nindex-url = \"https://corp.test/simple\"\n"}, nil, []string{corp}},
		{"project uv.toml", map[string]string{"proj/pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"corp-utils\"]\n[tool.uv]\n", "proj/uv.toml": "[[index]]\nurl = \"https://corp.test/simple\"\n"}, nil, []string{corp, pypi}},
		{"user uv.toml", map[string]string{"proj/pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"corp-utils\"]\n[tool.uv]\n", "home/.config/uv/uv.toml": "extra-index-url = [\"https://corp.test/simple\"]\n"}, nil, []string{corp, pypi}},
		{"system uv.toml", map[string]string{"proj/pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"corp-utils\"]\n[tool.uv]\n", "etc/uv/uv.toml": "index-url = \"https://corp.test/simple\"\n"}, nil, []string{corp}},
		{"UV_INDEX", map[string]string{"proj/pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"corp-utils\"]\n[tool.uv]\n"}, map[string]string{"UV_INDEX": "corp=https://corp.test/simple"}, []string{corp, pypi}},
		{"poetry supplemental source", map[string]string{"proj/pyproject.toml": "[tool.poetry]\nname = \"p\"\n[tool.poetry.dependencies]\ncorp-utils = \"^1\"\n[[tool.poetry.source]]\nname = \"corp\"\nurl = \"https://corp.test/simple\"\npriority = \"supplemental\"\n"}, nil, []string{pypi, corp}},
		{"poetry primary source replaces PyPI", map[string]string{"proj/pyproject.toml": "[tool.poetry]\nname = \"p\"\n[tool.poetry.dependencies]\ncorp-utils = \"^1\"\n[[tool.poetry.source]]\nname = \"corp\"\nurl = \"https://corp.test/simple\"\n"}, nil, []string{corp}},
		{"poetry explicit source", map[string]string{"proj/pyproject.toml": "[tool.poetry]\nname = \"p\"\n[tool.poetry.dependencies]\ncorp-utils = \"^1\"\n[[tool.poetry.source]]\nname = \"corp\"\nurl = \"https://corp.test/simple\"\npriority = \"explicit\"\n"}, nil, []string{pypi}},
		{"pdm source", map[string]string{"proj/pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"corp-utils\"]\n[[tool.pdm.source]]\nname = \"corp\"\nurl = \"https://corp.test/simple\"\n", "proj/pdm.lock": ""}, nil, []string{corp, pypi}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeTree(t, tc.files)
			env := map[string]string{}
			for k, v := range tc.env {
				env[k] = strings.Replace(v, "@", dir, 1)
			}
			a := machineAdapter(dir, env)
			var manifest string
			for name := range tc.files {
				if strings.HasPrefix(name, "proj/") && !strings.HasSuffix(name, ".lock") && !strings.HasSuffix(name, "uv.toml") {
					manifest = filepath.Join(dir, filepath.FromSlash(name))
				}
			}
			projects, warnings := a.Load(filepath.Join(dir, "proj"), []string{manifest})
			if warnings = unexpected(warnings); len(warnings) > 0 || len(projects) != 1 {
				t.Fatalf("projects %d warnings %v", len(projects), warnings)
			}
			p := projects[0]
			dep := p.Dependencies[0]
			if got := a.candidates(p, dep); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("indexes = %v, want %v", got, tc.want)
			}
			wantSource := tc.want[0]
			for _, idx := range tc.want {
				if idx != pypi {
					wantSource = idx
					break
				}
			}
			if dep.Source != wantSource {
				t.Errorf("Source = %q, want %q", dep.Source, wantSource)
			}
			wantURL := ""
			if wantSource == pypi {
				wantURL = "https://pypi.org/project/corp-utils/"
			}
			if got := a.PackageURL(dep); got != wantURL {
				t.Errorf("PackageURL = %q, want %q", got, wantURL)
			}
		})
	}
}

// lockedMixed is a uv project that also installs from a private index; its
// lockfile says which index served each package.
var lockedMixed = map[string]string{
	"pyproject.toml": `[project]
name = "mixed"
dependencies = ["requests>=2", "corp-utils>=1", "unlocked>=1"]

[[tool.uv.index]]
name = "corp"
url = "https://corp.test/simple"
`,
	"uv.lock": `version = 1

[[package]]
name = "requests"
version = "2.32.1"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "corp-utils"
version = "1.4.0"
source = { registry = "https://corp.test/simple" }

[[package]]
name = "mixed"
version = "0.1.0"
source = { editable = "." }
`,
}

func TestAssessKeepsPrivateNamesPrivate(t *testing.T) {
	public := &fakeIndex{t: t, hits: map[string]int{}, pages: map[string]map[string]any{
		"requests": pyPage("requests", []string{"2.32.1", "2.32.3"}),
		"unlocked": pyPage("unlocked", []string{"1.0"}),
	}}
	pubSrv := httptest.NewServer(public)
	defer pubSrv.Close()
	private := &fakeIndex{t: t, hits: map[string]int{}, pages: map[string]map[string]any{
		"corp-utils": pyPage("corp-utils", []string{"1.4.0", "1.5.0"}),
	}}
	privSrv := httptest.NewServer(private)
	defer privSrv.Close()
	osvFake := &fakeOSV{}
	osvSrv := httptest.NewServer(osvFake)
	defer osvSrv.Close()

	dir := writeTree(t, lockedMixed)
	doer := doerFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Host {
		case "pypi.org":
			return pypiAt(pubSrv).Do(req)
		case "corp.test":
			req = req.Clone(req.Context())
			req.URL.Scheme, req.URL.Host = "http", strings.TrimPrefix(privSrv.URL, "http://")
			return privSrv.Client().Do(req)
		}
		t.Errorf("unexpected request to %s", req.URL)
		return nil, http.ErrNotSupported
	})
	a := New(Options{
		HTTP: doer, OSV: osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL}),
		Env: func(string) string { return "" }, Home: filepath.Join(dir, "home"), SystemConfigDir: filepath.Join(dir, "etc"), GOOS: "linux",
	})
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml")})
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	p := projects[0]
	sources := []string{p.Dependencies[0].Source, p.Dependencies[1].Source, p.Dependencies[2].Source}
	if want := []string{DefaultIndex, "https://corp.test/simple/", "https://corp.test/simple/"}; !reflect.DeepEqual(sources, want) {
		t.Errorf("sources = %v, want %v", sources, want)
	}

	out := ecosystem.AssessAll(context.Background(), a, projects)[0]
	// requests: the lockfile proves PyPI served it, so OSV may see it.
	if out[0].AdvisoryErr != "" || latestFor(out[0]) != "2.32.3" {
		t.Errorf("requests = %+v", out[0])
	}
	// corp-utils: locked to the private index, looked up there alone.
	if out[1].AdvisoryErr != "not checked: corp.test is not PyPI" || latestFor(out[1]) != "1.5.0" || out[1].Source != "" {
		t.Errorf("corp-utils = %+v", out[1])
	}
	// unlocked: not in the lockfile, so it may be private; the private
	// index is asked first, and PyPI answered.
	if out[2].AdvisoryErr != "not checked: this project also installs from corp.test" || latestFor(out[2]) != "1.0" || out[2].Source != DefaultIndex {
		t.Errorf("unlocked = %+v", out[2])
	}
	for asked := range public.hits {
		if strings.Contains(asked, "corp-utils") {
			t.Errorf("PyPI was asked for %s", asked)
		}
	}
	if private.count("unlocked") != 1 || private.count("requests") != 0 {
		t.Errorf("private index hits: unlocked %d, requests %d", private.count("unlocked"), private.count("requests"))
	}
	if !reflect.DeepEqual(osvFake.queries, []string{"PyPI:requests@2.32.1"}) {
		t.Errorf("OSV queries = %v", osvFake.queries)
	}
}

func TestPoetryLockProvesPyPI(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"pyproject.toml": "[tool.poetry]\nname = \"p\"\n[tool.poetry.dependencies]\nrequests = \"^2\"\ncorp-utils = \"^1\"\n[[tool.poetry.source]]\nname = \"corp\"\nurl = \"https://corp.test/simple\"\npriority = \"supplemental\"\n",
		"poetry.lock": `[[package]]
name = "requests"
version = "2.31.0"

[[package]]
name = "corp-utils"
version = "1.0.0"

[package.source]
type = "legacy"
url = "https://corp.test/simple"
reference = "corp"
`,
	})
	a := machineAdapter(dir, nil)
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml")})
	deps := projects[0].Dependencies
	if deps[0].Source != DefaultIndex || deps[1].Source != "https://corp.test/simple/" {
		t.Errorf("sources %q %q", deps[0].Source, deps[1].Source)
	}
	if got := unchecked(deps[0], deps[0].Resolved, a.candidates(projects[0], deps[0])); got != "" {
		t.Errorf("requests unchecked: %s", got)
	}
	if got := unchecked(deps[1], deps[1].Resolved, a.candidates(projects[0], deps[1])); got != "not checked: corp.test is not PyPI" {
		t.Errorf("corp-utils: %s", got)
	}
}

func TestUncheckedReasons(t *testing.T) {
	cases := []struct {
		dep  ecosystem.Dependency
		idx  []string
		want string
	}{
		{ecosystem.Dependency{Name: "x", Resolved: "1.0"}, nil, "not checked: not installed from an index"},
		{ecosystem.Dependency{Name: "x", Source: DefaultIndex}, []string{DefaultIndex}, ecosystem.NoVersion},
		{ecosystem.Dependency{Name: "x", Source: DefaultIndex, Resolved: "abc"}, []string{DefaultIndex}, `not checked: "abc" is not a PEP 440 version`},
		{ecosystem.Dependency{Name: "x", Source: DefaultIndex, Resolved: "1.0"}, []string{DefaultIndex}, ""},
		{ecosystem.Dependency{Name: "x", Source: "https://m.test/simple/", Resolved: "1.0"}, []string{"https://m.test/simple/", DefaultIndex}, "not checked: this project also installs from m.test"},
	}
	for _, tc := range cases {
		if got := unchecked(tc.dep, tc.dep.Resolved, tc.idx); got != tc.want {
			t.Errorf("unchecked(%+v) = %q, want %q", tc.dep, got, tc.want)
		}
	}
}

func TestCompileCommand(t *testing.T) {
	dir := t.TempDir()
	manifest, lockfile := filepath.Join(dir, "requirements.in"), filepath.Join(dir, "requirements.txt")
	cases := []struct {
		header []string
		want   []string // nil: refused
	}{
		{[]string{"pip-compile", "--generate-hashes", "--output-file=requirements.txt", "--upgrade", "requirements.in"},
			[]string{"pip-compile", "--generate-hashes", "--output-file=requirements.txt", "requirements.in"}},
		{[]string{"pip-compile", "requirements.in"}, []string{"pip-compile", "requirements.in"}},
		{[]string{"pip-compile", "-P", "django", "--resolver", "backtracking", "-o", "./requirements.txt", "./requirements.in"},
			[]string{"pip-compile", "--resolver=backtracking", "-o", "./requirements.txt", "./requirements.in"}},
		{[]string{"uv", "pip", "compile", "requirements.in", "--universal", "--python-version", "3.12", "-o", "requirements.txt"},
			[]string{"uv", "pip", "compile", "requirements.in", "--universal", "--python-version=3.12", "-o", "requirements.txt"}},
		{[]string{"uv", "pip", "compile", "requirements.in"}, []string{"uv", "pip", "compile", "requirements.in", "-o", "requirements.txt"}},
		{[]string{"pip-compile", "--index-url=https://mirror.test/simple", "requirements.in"},
			[]string{"pip-compile", "--index-url=https://mirror.test/simple", "requirements.in"}},
		{[]string{"pip-compile", "-i", "https://mirror.test/simple", "requirements.in"},
			[]string{"pip-compile", "-i", "https://mirror.test/simple", "requirements.in"}},
		{[]string{"pip-compile", "--output-file=" + lockfile, manifest}, []string{"pip-compile", "--output-file=" + lockfile, manifest}},
		{[]string{"pip-compile", "--output-file=/elsewhere/requirements.txt", "requirements.in"}, nil},
		{[]string{"pip-compile", "--output-file=../requirements.txt", "requirements.in"}, nil},
		{[]string{"pip-compile", "other.in"}, nil},
		{[]string{"pip-compile", "requirements.in", "constraints.in"}, nil},
		{[]string{"pip-compile", "--pip-args", "--no-deps", "requirements.in"}, nil},
		{[]string{"pip-compile", "-c", "constraints.txt", "requirements.in"}, nil},
		{[]string{"pip-compile", "--index-url=https://u:****@mirror.test/simple", "requirements.in"}, nil},
		{[]string{"pip-compile", "--extra=$(rm -rf ~)", "requirements.in"}, nil},
		{[]string{"pip-compile", "--generate-hashes=yes", "requirements.in"}, nil},
		{[]string{"pip-compile", "--", "requirements.in"}, nil},
		{[]string{"pip-compile", "--constraint=constraints.txt", "requirements.in"}, nil},
		{[]string{"rm", "-rf", "/"}, nil},
		{nil, nil},
	}
	for _, tc := range cases {
		gotDir, got, ok := compileCommand(tc.header, manifest, lockfile)
		if ok != (tc.want != nil) || !reflect.DeepEqual(got, tc.want) || ok && gotDir != dir {
			t.Errorf("compileCommand(%q) = %s %q, %v; want %q", tc.header, gotDir, got, ok, tc.want)
		}
	}
}

// pip-compile given no input reads the first of requirements.in, setup.py,
// pyproject.toml, and setup.cfg in its directory, and writes
// requirements.txt there; an output in a folder ran one folder up.
func TestCompileRunDefaults(t *testing.T) {
	dir := writeTree(t, map[string]string{"pyproject.toml": "", "setup.cfg": "", "reqs/requirements-dev.txt": ""})
	lockfile := filepath.Join(dir, "requirements.txt")
	run, ok := readCompileRun([]string{"pip-compile", "--extra=dev"}, lockfile)
	if !ok || run.dir != dir || run.input != filepath.Join(dir, "pyproject.toml") || run.arg != "" {
		t.Errorf("default input: %+v %v", run, ok)
	}
	if _, ok := readCompileRun([]string{"pip-compile"}, filepath.Join(dir, "dev.txt")); ok {
		t.Error("default output read as dev.txt")
	}
	sub := filepath.Join(dir, "reqs", "requirements-dev.txt")
	run, ok = readCompileRun([]string{"pip-compile", "--output-file=reqs/requirements-dev.txt", "pyproject.toml"}, sub)
	if !ok || run.dir != dir || run.input != filepath.Join(dir, "pyproject.toml") {
		t.Errorf("output in a folder: %+v %v", run, ok)
	}
	if _, ok := readCompileRun([]string{"pip-compile", "--output-file=other/requirements-dev.txt", "pyproject.toml"}, sub); ok {
		t.Error("an output elsewhere read as this file")
	}
	// pip-compile writes options as --name=value: one guget does not know
	// still leaves the input and output readable.
	run, ok = readCompileRun([]string{"pip-compile", "--constraint=requirements.txt", "--extra=dev", "--output-file=reqs/requirements-dev.txt"}, sub)
	if !ok || !run.unknown || run.input != filepath.Join(dir, "pyproject.toml") {
		t.Errorf("an unknown option: %+v %v", run, ok)
	}
}

func TestInfoRoleAndInputs(t *testing.T) {
	a := testAdapter(nil)
	if info := a.Info(); info.DisplayName != "Python" || info.Registries["pypi.org"] != "pypi" {
		t.Errorf("Info = %+v", info)
	}
	for name := range map[string]bool{"pyproject.toml": true, "requirements-dev.txt": true, "dev-requirements.txt": true, "requirements.in": true} {
		matched := false
		for _, glob := range a.Info().Manifests {
			if ok, _ := filepath.Match(glob, name); ok {
				matched = true
			}
		}
		if !matched || !a.Wants(name) {
			t.Errorf("%s: matched %v, Wants %v", name, matched, a.Wants(name))
		}
	}
	dir := writeTree(t, map[string]string{
		"pyproject.toml": "[build-system]\nrequires = [\"hatchling>=1.18\"]\nbuild-backend = \"hatchling.build\"\n\n" +
			"[project]\nname = \"p\"\ndependencies = [\"a\"]\noptional-dependencies.x = [\"b\"]\n[dependency-groups]\ntest = [\"c\"]\nlint = [\"d\"]\n",
		"poetry/pyproject.toml": "[tool.poetry]\nname = \"q\"\n[tool.poetry.dependencies]\nrich = \"^13\"\n",
	})
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml"), filepath.Join(dir, "poetry/pyproject.toml")})
	p := findProject(t, projects, "p")
	var kinds []string
	var roles []ecosystem.Role
	for _, d := range p.Dependencies {
		kinds = append(kinds, d.Kind)
		roles = append(roles, d.Role)
	}
	if want := []string{"build-system", "dependencies", "optional", "test", "lint"}; !reflect.DeepEqual(kinds, want) {
		t.Errorf("kinds = %v", kinds)
	}
	if want := []ecosystem.Role{ecosystem.RoleBuild, ecosystem.RoleRuntime, ecosystem.RoleOptional, ecosystem.RoleDev, ecosystem.RoleDev}; !reflect.DeepEqual(roles, want) {
		t.Errorf("roles = %v", roles)
	}
	if !p.Dependencies[0].Edit.Supported || p.Dependencies[0].Spec != ">=1.18" {
		t.Errorf("build requirement %+v", p.Dependencies[0])
	}
	change, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, 0, "1.25"))
	if err != nil || !strings.Contains(string(change.After), `requires = ["hatchling>=1.25"]`) {
		t.Errorf("build requirement edit: %v", err)
	}
	// Poetry reads neither pip's nor uv's configuration: only its own
	// config.toml and auth.toml, and .netrc, for credentials.
	poetryInputs := map[string]bool{
		filepath.Join("/nonexistent/home", ".config", "pypoetry", "config.toml"): true,
		filepath.Join("/nonexistent/home", ".config", "pypoetry", "auth.toml"):   true,
		filepath.Join("/nonexistent/home", ".netrc"):                             true,
	}
	for _, in := range findProject(t, projects, "q").Inputs {
		if strings.HasPrefix(filepath.ToSlash(in), "/nonexistent/") && !poetryInputs[in] {
			t.Errorf("poetry project watches %s", in)
		}
	}
	for _, want := range []string{filepath.Join(dir, "pyproject.toml"), filepath.Join(dir, "uv.lock"), filepath.Join(dir, "uv.toml"), filepath.Join("/nonexistent/home", ".config", "pip", "pip.conf"), filepath.Join("/nonexistent/etc", "pip.conf")} {
		found := false
		for _, in := range p.Inputs {
			found = found || in == want
		}
		if !found {
			t.Errorf("Inputs lacks %s: %v", want, p.Inputs)
		}
	}
}

// On Windows pip reads pip.ini: %ProgramData%\pip, the legacy %HOME%\pip,
// then %APPDATA%\pip, later files overriding earlier ones.
func TestWindowsPipConfigLocations(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"proj/requirements.txt":     "corp-utils==1.0\n",
		"programdata/pip/pip.ini":   "[global]\nindex-url = https://machine.test/simple\n",
		"appdata/pip/pip.ini":       "[global]\nindex-url = https://corp.test/simple\n",
		"home/.config/pip/pip.conf": "[global]\nindex-url = https://ignored.test/simple\n",
	})
	env := map[string]string{"APPDATA": filepath.Join(dir, "appdata"), "ProgramData": filepath.Join(dir, "programdata")}
	a := New(Options{
		Env: func(key string) string { return env[key] }, Home: filepath.Join(dir, "home"),
		SystemConfigDir: filepath.Join(dir, "etc"), GOOS: "windows",
	})
	want := []string{
		filepath.Join(dir, "programdata", "pip", "pip.ini"),
		filepath.Join(dir, "home", "pip", "pip.ini"),
		filepath.Join(dir, "appdata", "pip", "pip.ini"),
	}
	if got := a.pipConfigFiles(); !reflect.DeepEqual(got, want) {
		t.Errorf("pipConfigFiles = %v, want %v", got, want)
	}
	projects, warnings := a.Load(filepath.Join(dir, "proj"), []string{filepath.Join(dir, "proj", "requirements.txt")})
	if len(warnings) > 0 || len(projects) != 1 {
		t.Fatalf("projects %d warnings %v", len(projects), warnings)
	}
	if got := a.candidates(projects[0], projects[0].Dependencies[0]); !reflect.DeepEqual(got, []string{"https://corp.test/simple/"}) {
		t.Errorf("indexes = %v, want the APPDATA pip.ini index", got)
	}
}
