package pypi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// writeTree writes files (slash paths relative to dir) and returns dir.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// unexpected drops the dependency-confusion warnings a project that mixes
// PyPI with a private index rightly gets.
func unexpected(warnings []string) []string {
	var out []string
	for _, w := range warnings {
		if !strings.Contains(w, "(dependency confusion)") {
			out = append(out, w)
		}
	}
	return out
}

// noNetwork fails every request, as a machine with no connection does.
type noNetwork struct{}

func (noNetwork) Do(r *http.Request) (*http.Response, error) {
	return nil, errors.New("no network: " + r.URL.Host)
}

// testAdapter reads no machine configuration: its home and system
// configuration directories do not exist. It reaches no index.
func testAdapter(env map[string]string) *Adapter {
	return New(Options{
		HTTP: noNetwork{}, Index: "https://index.test/simple/", Env: func(key string) string { return env[key] },
		Home: "/nonexistent/home", SystemConfigDir: "/nonexistent/etc", GOOS: "linux",
	})
}

// refreshOne is the single command refreshCommands returns.
func refreshOne(a *Adapter, p ecosystem.Project) (string, []string, bool) {
	cmds, ok := a.refreshCommands(p, nil)
	if !ok || len(cmds) != 1 {
		return "", nil, false
	}
	return cmds[0].Dir, cmds[0].Argv, true
}

// depRow is the part of a Dependency the tests compare.
type depRow struct {
	Name, Kind, Spec, Resolved, Source string
	Editable                           bool
	Reason                             string
}

func rows(p ecosystem.Project) []depRow {
	var out []depRow
	for _, d := range p.Dependencies {
		out = append(out, depRow{d.Name, d.Kind, d.Spec, d.Resolved, d.Source, d.Edit.Supported, d.Edit.Reason})
	}
	return out
}

func findProject(t *testing.T, projects []ecosystem.Project, name string) ecosystem.Project {
	t.Helper()
	for _, p := range projects {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("no project %s among %d", name, len(projects))
	return ecosystem.Project{}
}

const uvRoot = `[project]
name = "acme"
version = "0.1.0"
dependencies = [
    "httpx>=0.25,<1",
    "acme-core",
]

[dependency-groups]
dev = ["pytest>=7.4", { include-group = "lint" }]
lint = ["ruff==0.1.6"]

[tool.uv.workspace]
members = ["packages/*"]
exclude = ["packages/legacy"]

[tool.uv.sources]
acme-core = { workspace = true }

[[tool.uv.index]]
name = "internal"
url = "https://user:secret@pkgs.example.com/simple"
explicit = true
`

const uvCore = `[project]
name = "acme-core"
version = "0.2.0"
dependencies = ["pydantic~=2.5", "internal-lib>=1.0"]

[tool.uv]
dev-dependencies = ["mypy>=1.7"]

[tool.uv.sources]
internal-lib = { index = "internal" }
`

const uvLock = `version = 1
requires-python = ">=3.11"

[manifest]
members = ["acme", "acme-core"]

[[package]]
name = "acme"
version = "0.1.0"
source = { virtual = "." }

[[package]]
name = "acme-core"
version = "0.2.0"
source = { editable = "packages/core" }

[[package]]
name = "httpx"
version = "0.25.2"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "internal-lib"
version = "1.0.3"
source = { registry = "https://pkgs.example.com/simple" }

[[package]]
name = "mypy"
version = "1.7.1"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "pydantic"
version = "2.5.3"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "pytest"
version = "7.4.4"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "ruff"
version = "0.1.6"
source = { registry = "https://pypi.org/simple" }
`

func TestLoadUVWorkspace(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"pyproject.toml":                 uvRoot,
		"uv.lock":                        uvLock,
		"packages/core/pyproject.toml":   uvCore,
		"packages/legacy/pyproject.toml": "[project]\nname = \"legacy\"\n",
		"packages/notes/README.md":       "not a member",
	})
	a := testAdapter(nil)
	// The walk skips packages/, so only the root manifest is handed over.
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml")})
	if len(warnings) > 0 {
		t.Fatalf("warnings: %v", warnings)
	}
	if len(projects) != 2 {
		t.Fatalf("got %d projects, want root and core: %+v", len(projects), projects)
	}
	root := findProject(t, projects, "acme")
	core := findProject(t, projects, "acme-core")
	lockPath := filepath.Join(dir, "uv.lock")
	if root.Tool != "uv" || root.Lockfile != lockPath || root.WorkspaceRoot != "" {
		t.Errorf("root = %s %s %q", root.Tool, root.Lockfile, root.WorkspaceRoot)
	}
	if core.Tool != "uv" || core.Lockfile != lockPath || core.WorkspaceRoot != filepath.Join(dir, "pyproject.toml") {
		t.Errorf("core = %s %s %q", core.Tool, core.Lockfile, core.WorkspaceRoot)
	}
	pypi := DefaultIndex // uv.lock records that PyPI served these
	wantRoot := []depRow{
		{"httpx", "dependencies", ">=0.25,<1", "0.25.2", pypi, true, ""},
		{"acme-core", "dependencies", "", "0.2.0", "", false, "workspace member"},
		{"pytest", "dev", ">=7.4", "7.4.4", pypi, true, ""},
		{"ruff", "lint", "==0.1.6", "0.1.6", pypi, true, ""},
	}
	if got := rows(root); !reflect.DeepEqual(got, wantRoot) {
		t.Errorf("root deps:\n got %+v\nwant %+v", got, wantRoot)
	}
	wantCore := []depRow{
		{"pydantic", "dependencies", "~=2.5", "2.5.3", pypi, true, ""},
		{"internal-lib", "dependencies", ">=1.0", "1.0.3", "https://pkgs.example.com/simple/", true, ""},
		{"mypy", "dev", ">=1.7", "1.7.1", pypi, true, ""},
	}
	if got := rows(core); !reflect.DeepEqual(got, wantCore) {
		t.Errorf("core deps:\n got %+v\nwant %+v", got, wantCore)
	}
	if auth := a.authorization(context.Background(), "https://pkgs.example.com/simple/"); auth != "Basic dXNlcjpzZWNyZXQ=" {
		t.Errorf("credentials for the internal index = %q", auth)
	}
	for _, p := range projects {
		if p.Dependencies[0].VersionOwner != p.Manifest {
			t.Errorf("%s: VersionOwner %s", p.Name, p.Dependencies[0].VersionOwner)
		}
	}
	dirOut, argv, ok := refreshOne(a, core)
	if !ok || dirOut != dir || !reflect.DeepEqual(argv, []string{"uv", "lock"}) {
		t.Errorf("refreshCommands(core) = %s %v %v", dirOut, argv, ok)
	}

	// Handed the member as well (a walk that does not skip packages/), the
	// result is the same, without duplicates.
	again, _ := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml"), filepath.Join(dir, "packages/core/pyproject.toml")})
	if len(again) != 2 {
		t.Errorf("got %d projects when the member is walked too", len(again))
	}

	// Loaded from inside the member, the workspace above still applies.
	inner, _ := a.Load(filepath.Join(dir, "packages", "core"), []string{filepath.Join(dir, "packages/core/pyproject.toml")})
	if len(inner) != 1 || inner[0].WorkspaceRoot != filepath.Join(dir, "pyproject.toml") || inner[0].Dependencies[0].Resolved != "2.5.3" {
		t.Errorf("member loaded alone: %+v", inner)
	}
}

func TestLoadUVIndexFromEnvironment(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"pyproject.toml": "[project]\nname = \"x\"\ndependencies = [\"rich\"]\n\n[[tool.uv.index]]\nname = \"corp\"\nurl = \"https://corp.test/simple\"\ndefault = true\n",
	})
	files := []string{filepath.Join(dir, "pyproject.toml")}
	projects, _ := testAdapter(nil).Load(dir, files)
	if got := projects[0].Dependencies[0].Source; got != "https://corp.test/simple/" {
		t.Errorf("default index from pyproject = %q", got)
	}
	projects, _ = testAdapter(map[string]string{"UV_DEFAULT_INDEX": "https://env.test/simple"}).Load(dir, files)
	if got := projects[0].Dependencies[0].Source; got != "https://env.test/simple/" {
		t.Errorf("UV_DEFAULT_INDEX = %q", got)
	}
	if projects[0].Tool != "uv" || projects[0].Lockfile != "" {
		t.Errorf("tool %s lock %q", projects[0].Tool, projects[0].Lockfile)
	}
	if _, _, ok := refreshOne(testAdapter(nil), projects[0]); ok {
		t.Error("RefreshCommand without a lockfile")
	}
}

const poetryManifest = `[tool.poetry]
name = "poetry-app"
version = "1.0.0"

[tool.poetry.dependencies]
python = "^3.10"
requests = "^2.28"
Django = { version = ">=4.2,<5.0", extras = ["argon2"] }
mylib = { path = "../mylib", develop = true }
gitdep = { git = "https://github.com/x/y.git", tag = "v1" }
numpy = [
  { version = "^1.24", python = "<3.12" },
  { version = "^1.26", python = ">=3.12" },
]
private-pkg = { version = "^3.1", source = "corp" }

[tool.poetry.dependencies.attrs]
version = "~23.1"

[tool.poetry.group.test.dependencies]
pytest = "~7.4"

[tool.poetry.dev-dependencies]
black = "23.1.0"

[[tool.poetry.source]]
name = "corp"
url = "https://corp.example.com/simple/"
priority = "supplemental"
`

const poetryLock = `# This file is automatically @generated by Poetry 1.8.3 and should not be changed by hand.

[[package]]
name = "attrs"
version = "23.1.0"
description = "Classes Without Boilerplate"
optional = false
python-versions = ">=3.7"
files = []

[[package]]
name = "black"
version = "23.1.0"

[[package]]
name = "django"
version = "4.2.7"

[[package]]
name = "numpy"
version = "1.24.4"

[[package]]
name = "numpy"
version = "1.26.2"

[[package]]
name = "private-pkg"
source = { type = "legacy", url = "https://corp.example.com/simple", reference = "corp" }
version = "3.1.4"

[[package]]
name = "pytest"
version = "7.4.3"

[[package]]
name = "requests"
version = "2.31.0"

[metadata]
lock-version = "2.0"
python-versions = "^3.10"
content-hash = "abc"
`

func TestLoadPoetry(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"app/pyproject.toml": poetryManifest,
		"app/poetry.lock":    poetryLock,
	})
	a := testAdapter(nil)
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "app/pyproject.toml")})
	if len(warnings) > 0 || len(projects) != 1 {
		t.Fatalf("projects %d, warnings %v", len(projects), warnings)
	}
	p := projects[0]
	if p.Name != "poetry-app" || p.Tool != "poetry" || p.Lockfile != filepath.Join(dir, "app/poetry.lock") {
		t.Errorf("project %s %s %s", p.Name, p.Tool, p.Lockfile)
	}
	pypi := DefaultIndex // poetry.lock records no source for PyPI packages
	want := []depRow{
		{"requests", "dependencies", "^2.28", "2.31.0", pypi, true, ""},
		{"Django", "dependencies", ">=4.2,<5.0", "4.2.7", pypi, true, ""},
		{"mylib", "dependencies", "", "", "", false, "path dependency"},
		{"gitdep", "dependencies", "", "", "", false, "git dependency"},
		{"numpy", "dependencies", "^1.24 || ^1.26", "1.26.2", pypi, false, "declared with several constraints"},
		{"private-pkg", "dependencies", "^3.1", "3.1.4", "https://corp.example.com/simple/", true, ""},
		{"attrs", "dependencies", "~23.1", "23.1.0", pypi, true, ""},
		{"pytest", "test", "~7.4", "7.4.3", pypi, true, ""},
		{"black", "dev", "23.1.0", "23.1.0", pypi, true, ""},
	}
	if got := rows(p); !reflect.DeepEqual(got, want) {
		t.Errorf("deps:\n got %+v\nwant %+v", got, want)
	}
	dirOut, argv, ok := refreshOne(a, p)
	if !ok || dirOut != filepath.Join(dir, "app") || !reflect.DeepEqual(argv, []string{"poetry", "lock", "--no-update"}) {
		t.Errorf("RefreshCommand = %s %v %v", dirOut, argv, ok)
	}
	lock2 := strings.Replace(poetryLock, "Poetry 1.8.3", "Poetry 2.1.1", 1)
	if err := os.WriteFile(p.Lockfile, []byte(lock2), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, argv, _ := refreshOne(a, p); !reflect.DeepEqual(argv, []string{"poetry", "lock"}) {
		t.Errorf("Poetry 2 RefreshCommand = %v", argv)
	}
}

func TestLoadPoetryPrimarySourceAndPDM(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"poetry/pyproject.toml": "[tool.poetry]\nname = \"p\"\n[tool.poetry.dependencies]\nrich = \"^13\"\n[[tool.poetry.source]]\nname = \"mirror\"\nurl = \"https://mirror.test/simple\"\npriority = \"primary\"\n",
		"pdm/pyproject.toml":    "[project]\nname = \"d\"\ndependencies = [\"rich>=13\"]\n[[tool.pdm.source]]\nname = \"pypi\"\nurl = \"https://pdm-mirror.test/simple\"\n",
		"pdm/pdm.lock":          "[metadata]\ngroups = [\"default\"]\n\n[[package]]\nname = \"rich\"\nversion = \"13.7.0\"\n",
	})
	a := testAdapter(nil)
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "poetry/pyproject.toml"), filepath.Join(dir, "pdm/pyproject.toml")})
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	d := findProject(t, projects, "d")
	if d.Tool != "pdm" || d.Dependencies[0].Source != "https://pdm-mirror.test/simple/" || d.Dependencies[0].Resolved != "13.7.0" {
		t.Errorf("pdm project: %s %+v", d.Tool, d.Dependencies)
	}
	if _, argv, ok := refreshOne(a, d); !ok || !reflect.DeepEqual(argv, []string{"pdm", "lock", "--update-reuse"}) {
		t.Errorf("pdm RefreshCommand = %v", argv)
	}
	p := findProject(t, projects, "p")
	if p.Tool != "poetry" || p.Dependencies[0].Source != "https://mirror.test/simple/" {
		t.Errorf("poetry project: %s %+v", p.Tool, p.Dependencies)
	}
}

const requirementsTxt = "# Production pins\r\n" +
	"--index-url https://${PIP_USER}:${PIP_TOKEN}@mirror.example.com/simple\r\n" +
	"-r requirements-dev.txt\r\n" +
	"-e .\r\n" +
	"requests==2.31.0  # pinned\r\n" +
	"flask>=2.0 ; python_version >= \"3.8\"\r\n" +
	"urllib3==1.26.18 \\\r\n" +
	"    --hash=sha256:abc \\\r\n" +
	"    --hash=sha256:def\r\n" +
	"git+https://github.com/psf/black.git@main#egg=black\r\n" +
	"./wheels/foo-1.0-py3-none-any.whl\r\n" +
	"Django\r\n" +
	"gunicorn \\\r\n" +
	"  ==21.2.0\r\n" +
	"===garbage\r\n"

func TestLoadRequirements(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"requirements.txt":     requirementsTxt,
		"requirements-dev.txt": "pytest>=7\n",
	})
	a := testAdapter(map[string]string{"PIP_USER": "u", "PIP_TOKEN": "t", "PIP_INDEX_URL": "https://ignored.test/simple/"})
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "requirements.txt"), filepath.Join(dir, "requirements-dev.txt")})
	if len(warnings) != 1 || !strings.Contains(warnings[0], "line 15") {
		t.Errorf("warnings = %v", warnings)
	}
	if len(projects) != 2 {
		t.Fatalf("got %d projects", len(projects))
	}
	main := findProject(t, projects, "requirements.txt")
	if main.Tool != "pip" || main.Lockfile != "" || main.Manifest != filepath.Join(dir, "requirements.txt") {
		t.Errorf("project %+v", main)
	}
	mirror := "https://mirror.example.com/simple/"
	want := []depRow{
		// From -r requirements-dev.txt, which comes before the rest.
		{"pytest", "dependencies", ">=7", "", mirror, true, ""},
		{"requests", "dependencies", "==2.31.0", "2.31.0", mirror, true, ""},
		{"flask", "dependencies", ">=2.0", "", mirror, true, ""},
		{"urllib3", "dependencies", "==1.26.18", "1.26.18", mirror, false, "hashes pin this version; regenerate the file to change it"},
		{"black", "dependencies", "", "", "", false, "VCS dependency"},
		{"foo", "dependencies", "", "", "", false, "path dependency"},
		{"Django", "dependencies", "", "", mirror, false, "no version is specified"},
		{"gunicorn", "dependencies", "==21.2.0", "21.2.0", mirror, true, ""},
	}
	if got := rows(main); !reflect.DeepEqual(got, want) {
		t.Errorf("deps:\n got %+v\nwant %+v", got, want)
	}
	if owner := main.Dependencies[0].VersionOwner; owner != filepath.Join(dir, "requirements-dev.txt") {
		t.Errorf("pytest is owned by %s", owner)
	}
	if owner := main.Dependencies[1].VersionOwner; owner != main.Manifest {
		t.Errorf("requests is owned by %s", owner)
	}
	if !slices.Contains(main.Inputs, filepath.Join(dir, "requirements-dev.txt")) {
		t.Errorf("inputs %v miss the included file", main.Inputs)
	}
	if a.authorization(context.Background(), mirror) != "Basic dTp0" {
		t.Errorf("credentials = %q", a.authorization(context.Background(), mirror))
	}
	dev := findProject(t, projects, "requirements-dev.txt")
	if dev.Dependencies[0].Source != "https://ignored.test/simple/" {
		t.Errorf("PIP_INDEX_URL not applied: %q", dev.Dependencies[0].Source)
	}
	if _, _, ok := refreshOne(a, main); ok {
		t.Error("plain requirements file has a refresh command")
	}
}

func TestLoadPipTools(t *testing.T) {
	compiled := `#
# This file is autogenerated by pip-compile with Python 3.12
# by the following command:
#
#    pip-compile --generate-hashes --output-file=requirements.txt --upgrade requirements.in
#
django==4.2.7 \
    --hash=sha256:aaa
    # via -r requirements.in
asgiref==3.7.2 \
    --hash=sha256:bbb
    # via django
`
	dir := writeTree(t, map[string]string{
		"requirements.in":  "django>=4.2,<5\n",
		"requirements.txt": compiled,
	})
	a := testAdapter(nil)
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "requirements.in"), filepath.Join(dir, "requirements.txt")})
	if len(warnings) > 0 || len(projects) != 1 {
		t.Fatalf("projects %+v warnings %v", projects, warnings)
	}
	p := projects[0]
	if p.Name != "requirements.in" || p.Tool != "pip-tools" || p.Lockfile != filepath.Join(dir, "requirements.txt") {
		t.Errorf("project %s %s %s", p.Name, p.Tool, p.Lockfile)
	}
	if d := p.Dependencies[0]; d.Resolved != "4.2.7" || !d.Edit.Supported {
		t.Errorf("dep %+v", d)
	}
	dirOut, argv, ok := refreshOne(a, p)
	want := []string{"pip-compile", "--generate-hashes", "--output-file=requirements.txt", "requirements.in"}
	if !ok || dirOut != dir || !reflect.DeepEqual(argv, want) {
		t.Errorf("RefreshCommand = %s %v %v", dirOut, argv, ok)
	}
}

func TestLoadSetuptoolsDynamicAndSkips(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"lib/pyproject.toml": `[project]
name = "lib"
dynamic = ["dependencies", "optional-dependencies"]

[tool.setuptools.dynamic]
dependencies = { file = ["requirements.txt"] }
optional-dependencies.test = { file = ["requirements-test.txt"] }
`,
		"lib/requirements.txt":      "attrs>=23\n",
		"lib/requirements-test.txt": "pytest>=7\n",
		"tools/pyproject.toml":      "[tool.ruff]\nline-length = 100\n",
		"broken/pyproject.toml":     "[project\nname = ",
	})
	files := []string{
		filepath.Join(dir, "broken/pyproject.toml"),
		filepath.Join(dir, "lib/pyproject.toml"),
		filepath.Join(dir, "lib/requirements-test.txt"),
		filepath.Join(dir, "lib/requirements.txt"),
		filepath.Join(dir, "tools/pyproject.toml"),
	}
	projects, warnings := testAdapter(nil).Load(dir, files)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "broken") {
		t.Errorf("warnings = %v", warnings)
	}
	if len(projects) != 1 {
		t.Fatalf("got %d projects: %+v", len(projects), projects)
	}
	p := projects[0]
	if p.Tool != "pip" || len(p.Dependencies) != 2 {
		t.Fatalf("project %+v", p)
	}
	if d := p.Dependencies[0]; d.Name != "attrs" || d.Kind != "dependencies" || d.VersionOwner != filepath.Join(dir, "lib/requirements.txt") {
		t.Errorf("dynamic dependency %+v", d)
	}
	if d := p.Dependencies[1]; d.Name != "pytest" || d.Kind != "optional" || d.VersionOwner != filepath.Join(dir, "lib/requirements-test.txt") {
		t.Errorf("dynamic optional dependency %+v", d)
	}
}
