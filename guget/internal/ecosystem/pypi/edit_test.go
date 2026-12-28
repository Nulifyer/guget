package pypi

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

const editPEP621 = "# top comment\r\n" +
	"[project]\r\n" +
	"name = \"edit-me\"\r\n" +
	"dependencies = [\r\n" +
	"    \"requests[socks] >= 2.31 , <3 ; python_version >= '3.8'\",  # keep\r\n" +
	"    'httpx==0.25.2',\r\n" +
	"    \"rich\",\r\n" +
	"    \"esc\\u0061pe>=1.0\",\r\n" +
	"]\r\n" +
	"\r\n" +
	"[project.optional-dependencies]\r\n" +
	"docs = [\"sphinx~=7.2\"]\r\n" +
	"\r\n" +
	"[dependency-groups]\r\n" +
	"dev = [\"pytest>=7.4\", {include-group = \"lint\"}]\r\n" +
	"lint = [\"\"\"ruff==0.1.6\"\"\"]\r\n" +
	"\r\n" +
	"[tool.uv]\r\n" +
	"dev-dependencies = [\"mypy (>=1.7)\"]\r\n"

const editPoetry = `[tool.poetry]
name = "poetry-edit"

[tool.poetry.dependencies]
python = "^3.10"
requests = "^2.28"   # http
Django = { version = ">=4.2,<5.0", extras = ["argon2"] }
"zope.interface" = "6.0"

[tool.poetry.dependencies.attrs]
version = '~23.1'

[tool.poetry.group.test.dependencies]
pytest = "~7.4"
`

const editRequirements = "# pins\r\n" +
	"requests[socks]==2.31.0 ; python_version >= \"3.8\"  # keep me\r\n" +
	"flask >= 2.0, <3\r\n" +
	"gunicorn \\\r\n" +
	"  ==21.2.0\r\n" +
	"urllib3==1.26.18 --hash=sha256:abc\r\n"

func TestUpdateVersionPreservesBytes(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"pep621/pyproject.toml": editPEP621,
		"poetry/pyproject.toml": editPoetry,
		"reqs/requirements.txt": editRequirements,
	})
	cases := []struct {
		file, name, version string
		old, new            string // the only bytes that may change
	}{
		{"pep621/pyproject.toml", "requests", "2.32.3", ">= 2.31 ,", ">= 2.32.3 ,"},
		{"pep621/pyproject.toml", "httpx", "0.27.0", "'httpx==0.25.2'", "'httpx==0.27.0'"},
		// A hold keeps how many release numbers it names.
		{"pep621/pyproject.toml", "sphinx", "7.3.7", "sphinx~=7.2", "sphinx~=7.3"},
		{"pep621/pyproject.toml", "pytest", "8.0", "pytest>=7.4", "pytest>=8.0"},
		{"pep621/pyproject.toml", "ruff", "0.4.1", "ruff==0.1.6", "ruff==0.4.1"},
		{"pep621/pyproject.toml", "mypy", "1.10.0", "(>=1.7)", "(>=1.10.0)"},
		{"poetry/pyproject.toml", "requests", "2.32.3", `"^2.28"   # http`, `"^2.32.3"   # http`},
		{"poetry/pyproject.toml", "django", "4.2.11", `">=4.2,<5.0"`, `">=4.2.11,<5.0"`},
		{"poetry/pyproject.toml", "zope-interface", "6.4", `"6.0"`, `"6.4"`},
		{"poetry/pyproject.toml", "attrs", "23.2.0", `'~23.1'`, `'~23.2'`},
		{"poetry/pyproject.toml", "pytest", "8.1.0", `"~7.4"`, `"~8.1"`},
		{"reqs/requirements.txt", "requests", "2.32.3", "==2.31.0 ;", "==2.32.3 ;"},
		{"reqs/requirements.txt", "Flask", "2.3.3", ">= 2.0, <3", ">= 2.3.3, <3"},
		{"reqs/requirements.txt", "gunicorn", "22.0.0", "==21.2.0", "==22.0.0"},
	}
	a := testAdapter(nil)
	for _, tc := range cases {
		path := filepath.Join(dir, filepath.FromSlash(tc.file))
		projects, _ := a.Load(dir, []string{path})
		if len(projects) != 1 {
			t.Fatalf("%s: %d projects", tc.file, len(projects))
		}
		before, _ := os.ReadFile(path)
		change, err := manifestChange(a.UpdateVersion(context.Background(), nil, projects[0], depIndex(t, projects[0], tc.name), tc.version))
		if err != nil {
			t.Errorf("%s %s: %v", tc.file, tc.name, err)
			continue
		}
		if strings.Count(string(before), tc.old) != 1 {
			t.Fatalf("test case %q is ambiguous", tc.old)
		}
		want := strings.Replace(string(before), tc.old, tc.new, 1)
		if change.Path != path || string(change.Before) != string(before) || string(change.After) != want {
			t.Errorf("%s %s:\n got %q\nwant %q", tc.file, tc.name, change.After, want)
		}
	}
}

func TestUpdateVersionRefuses(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"pep621/pyproject.toml": editPEP621,
		"reqs/requirements.txt": editRequirements,
	})
	a := testAdapter(nil)
	pep621, _ := a.Load(dir, []string{filepath.Join(dir, "pep621/pyproject.toml")})
	reqs, _ := a.Load(dir, []string{filepath.Join(dir, "reqs/requirements.txt")})
	cases := []struct {
		project       int
		name, version string
		want          string
	}{
		{0, "rich", "13.0", "no version is specified"},
		{0, "escape", "2.0", "escape sequences"},
		{0, "requests", "3.1", "edit pyproject.toml by hand to go past it"},
		{0, "sphinx", "7.2.6", "already allows 7.2.6"},
		{0, "requests", "two", "not a version"},
		{0, "missing", "1.0", "has no dependency -1"},
		{1, "urllib3", "2.0", "hashes pin this version"},
	}
	for _, tc := range cases {
		project := pep621[0]
		if tc.project == 1 {
			project = reqs[0]
		}
		_, err := manifestChange(a.UpdateVersion(context.Background(), nil, project, depIndex(t, project, tc.name), tc.version))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("UpdateVersion(%s, %s) error = %v, want %q", tc.name, tc.version, err, tc.want)
		}
	}

	// The manifest changed after Load: the planned edit refuses rather
	// than guessing.
	path := filepath.Join(dir, "pep621/pyproject.toml")
	if err := os.WriteFile(path, []byte(strings.Replace(editPEP621, "httpx==0.25.2", "httpx==0.26.0", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, pep621[0], depIndex(t, pep621[0], "httpx"), "0.27.0")); err == nil || !strings.Contains(err.Error(), "changed since it was read") {
		t.Errorf("stale manifest: %v", err)
	}
}

func TestUpdateVersionDynamicRequirementsFile(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"pyproject.toml":   "[project]\nname = \"lib\"\ndynamic = [\"dependencies\"]\n\n[tool.setuptools.dynamic]\ndependencies = { file = \"base.txt\" }\n",
		"base.txt":         "attrs>=23.1  # min\n",
		"requirements.txt": "",
	})
	a := testAdapter(nil)
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml")})
	change, err := manifestChange(a.UpdateVersion(context.Background(), nil, projects[0], depIndex(t, projects[0], "attrs"), "24.2.0"))
	if err != nil {
		t.Fatal(err)
	}
	if change.Path != filepath.Join(dir, "base.txt") || string(change.After) != "attrs>=24.2.0  # min\n" {
		t.Errorf("change %s %q", change.Path, change.After)
	}
}

// depIndex is the index of the first dependency named name, or -1.
func depIndex(t *testing.T, p ecosystem.Project, name string) int {
	t.Helper()
	for i, d := range p.Dependencies {
		if normalize(d.Name) == normalize(name) {
			return i
		}
	}
	return -1
}

func TestUpdateVersionPicksTheDeclaration(t *testing.T) {
	manifest := `[project]
name = "markers"
dependencies = [
    "numpy>=1.24 ; python_version < '3.12'",
    "numpy>=1.26 ; python_version >= '3.12'",
    "attrs>=23",
    "attrs>=23 ; sys_platform == 'win32'",
]
`
	dir := writeTree(t, map[string]string{"pyproject.toml": manifest})
	a := testAdapter(nil)
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml")})
	p := projects[0]
	if len(p.Dependencies) != 4 {
		t.Fatalf("got %d dependencies", len(p.Dependencies))
	}
	cases := []struct {
		index   int
		version string
		want    string
	}{
		{0, "1.25", strings.Replace(manifest, "numpy>=1.24", "numpy>=1.25", 1)},
		{1, "2.0", strings.Replace(manifest, "numpy>=1.26", "numpy>=2.0", 1)},
		{2, "24.1", strings.Replace(manifest, `"attrs>=23",`, `"attrs>=24.1",`, 1)},
		{3, "24.1", strings.Replace(manifest, "attrs>=23 ;", "attrs>=24.1 ;", 1)},
	}
	for _, tc := range cases {
		change, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, tc.index, tc.version))
		if err != nil {
			t.Errorf("UpdateVersion(%d): %v", tc.index, err)
			continue
		}
		if string(change.After) != tc.want {
			t.Errorf("UpdateVersion(%d):\n got %s\nwant %s", tc.index, change.After, tc.want)
		}
	}
	for _, bad := range []int{-1, 4} {
		if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, bad, "1.0")); err == nil || !strings.Contains(err.Error(), "has no dependency") {
			t.Errorf("UpdateVersion(%d) error = %v", bad, err)
		}
	}
}

// Poetry 2 takes [project].dependencies as the declaration; a
// [tool.poetry.dependencies] entry for the same name only refines it.
func TestPoetryEntriesRefineProjectDependencies(t *testing.T) {
	manifest := `[project]
name = "poetry2"
dependencies = ["requests>=2.31", "rich>=13"]

[tool.poetry.dependencies]
requests = { version = "^2.31", source = "corp" }
rich = { path = "../rich", develop = true }
httpx = "^0.27"

[tool.poetry.group.dev.dependencies]
requests = "^2.32"

[[tool.poetry.source]]
name = "corp"
url = "https://corp.test/simple/"
priority = "supplemental"
`
	dir := writeTree(t, map[string]string{"pyproject.toml": manifest})
	a := testAdapter(nil)
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml")})
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	want := []depRow{
		{"requests", "dependencies", ">=2.31", "", "https://corp.test/simple/", true, ""},
		{"rich", "dependencies", ">=13", "", "", false, "path dependency"},
		{"httpx", "dependencies", "^0.27", "", "https://index.test/simple/", true, ""},
		{"requests", "dev", "^2.32", "", "https://index.test/simple/", true, ""},
	}
	if got := rows(projects[0]); !reflect.DeepEqual(got, want) {
		t.Errorf("deps:\n got %+v\nwant %+v", got, want)
	}
	change, err := manifestChange(a.UpdateVersion(context.Background(), nil, projects[0], 3, "2.33.0"))
	if err != nil || string(change.After) != strings.Replace(manifest, `"^2.32"`, `"^2.33.0"`, 1) {
		t.Errorf("dev requests edit: %v\n%s", err, change.After)
	}
}
