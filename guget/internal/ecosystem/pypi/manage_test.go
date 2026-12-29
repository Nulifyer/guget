package pypi

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// These cases repeat, without the tools, what the integration oracles
// check against uv add/remove, poetry add/remove, and pip-style files.

const uvDemo = "[project]\nname = \"demo\"\nversion = \"0.1.0\"\nrequires-python = \">=3.9\"\n"

const poetryLegacy = `[tool.poetry]
name = "demo"
version = "0.1.0"
package-mode = false

[tool.poetry.dependencies]
python = "^3.9"
rich = "^13.0"

[tool.poetry.group.dev.dependencies]
black = "^24"

[[tool.poetry.source]]
name = "corp"
url = "https://corp.test/simple"
priority = "supplemental"
`

// apply writes changes to disk.
func apply(t *testing.T, changes []edit.Change) {
	t.Helper()
	plan, err := edit.NewPlan(changes...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.ApplyContext(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// loadManaged writes files, loads manifest, and returns the adapter and
// project.
func loadManaged(t *testing.T, files map[string]string, manifest string) (*Adapter, ecosystem.Project) {
	t.Helper()
	dir := writeTree(t, files)
	a := testAdapter(nil)
	path := filepath.Join(dir, filepath.FromSlash(manifest))
	projects, warnings := a.Load(filepath.Dir(path), []string{path})
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	for _, p := range projects {
		if p.Manifest == path {
			return a, p
		}
	}
	t.Fatalf("no project at %s", path)
	return nil, ecosystem.Project{}
}

func TestAddDependency(t *testing.T) {
	cases := []struct {
		name     string
		files    map[string]string
		manifest string
		pkg, ver string
		kind     string
		want     string
	}{
		{
			name:  "uv sorted multi-line array",
			files: map[string]string{"pyproject.toml": uvDemo + "dependencies = [\n    \"idna>=3.6\",\n    \"rich>=13.0\",\n]\n", "uv.lock": ""},
			pkg:   "requests", ver: "2.32.0", kind: "dependencies",
			want: uvDemo + "dependencies = [\n    \"idna>=3.6\",\n    \"requests>=2.32.0\",\n    \"rich>=13.0\",\n]\n",
		},
		{
			// uv appends to an unsorted array and writes it one item a line.
			name:  "uv unsorted one-line array appends",
			files: map[string]string{"pyproject.toml": uvDemo + "dependencies = [\"rich\", \"idna\"]\n", "uv.lock": ""},
			pkg:   "requests", ver: "2.32.0", kind: "dependencies",
			want: uvDemo + "dependencies = [\n    \"rich\",\n    \"idna\",\n    \"requests>=2.32.0\",\n]\n",
		},
		{
			name:  "uv writes the normalized name",
			files: map[string]string{"pyproject.toml": uvDemo + "dependencies = []\n", "uv.lock": ""},
			pkg:   "Zope.Interface", ver: "6.0", kind: "dependencies",
			want: uvDemo + "dependencies = [\n    \"zope-interface>=6.0\",\n]\n",
		},
		{
			name:  "uv dev starts [dependency-groups]",
			files: map[string]string{"pyproject.toml": uvDemo + "dependencies = []\n", "uv.lock": ""},
			pkg:   "pytest", ver: "8.1.1", kind: "dev",
			want: uvDemo + "dependencies = []\n\n[dependency-groups]\ndev = [\n    \"pytest>=8.1.1\",\n]\n",
		},
		{
			name:  "uv add-bounds",
			files: map[string]string{"pyproject.toml": uvDemo + "dependencies = []\n\n[tool.uv]\nadd-bounds = \"major\"\n", "uv.lock": ""},
			pkg:   "requests", ver: "2.32.0", kind: "dependencies",
			want: uvDemo + "dependencies = [\n    \"requests>=2.32.0,<3.0.0\",\n]\n\n[tool.uv]\nadd-bounds = \"major\"\n",
		},
		{
			name:  "uv new extra",
			files: map[string]string{"pyproject.toml": uvDemo + "dependencies = []\n", "uv.lock": ""},
			pkg:   "PySocks", ver: "1.7.1", kind: "optional:socks",
			want: uvDemo + "dependencies = []\n\n[project.optional-dependencies]\nsocks = [\n    \"pysocks>=1.7.1\",\n]\n",
		},
		{
			name:  "pdm keeps the spelling",
			files: map[string]string{"pyproject.toml": uvDemo + "dependencies = [\n    \"rich>=13.0\",\n]\n", "pdm.lock": ""},
			pkg:   "Flask", ver: "3.0.0", kind: "dependencies",
			want: uvDemo + "dependencies = [\n    \"Flask>=3.0.0\",\n    \"rich>=13.0\",\n]\n",
		},
		{
			name:  "poetry table",
			files: map[string]string{"pyproject.toml": poetryLegacy},
			pkg:   "Flask", ver: "3.0.0", kind: "dependencies",
			want: strings.Replace(poetryLegacy, "rich = \"^13.0\"\n", "rich = \"^13.0\"\nflask = \"^3.0.0\"\n", 1),
		},
		{
			name:  "poetry new group goes after the other groups",
			files: map[string]string{"pyproject.toml": poetryLegacy},
			pkg:   "ruff", ver: "0.4.10", kind: "lint",
			want: strings.Replace(poetryLegacy, "black = \"^24\"\n\n", "black = \"^24\"\n\n[tool.poetry.group.lint.dependencies]\nruff = \"^0.4.10\"\n\n", 1),
		},
		{
			name:  "poetry PEP 621",
			files: map[string]string{"pyproject.toml": uvDemo + "dependencies = [\n    \"rich (>=13.0,<14.0)\",\n]\n\n[tool.poetry]\npackage-mode = false\n"},
			pkg:   "zero", ver: "0.0.3", kind: "dependencies",
			want: uvDemo + "dependencies = [\n    \"rich (>=13.0,<14.0)\",\n    \"zero (>=0.0.3,<0.0.4)\",\n]\n\n[tool.poetry]\npackage-mode = false\n",
		},
		{
			name:     "requirements sorted",
			files:    map[string]string{"requirements.txt": "# pins\nflask==3.0.0\nrequests==2.31.0\n"},
			manifest: "requirements.txt",
			pkg:      "idna", ver: "3.7", kind: "dependencies",
			want: "# pins\nflask==3.0.0\nidna==3.7\nrequests==2.31.0\n",
		},
		{
			name:     "requirements unsorted keep the file's operator",
			files:    map[string]string{"requirements.txt": "rich>=13\r\nflask>=3.0\r\n\r\n# end\r\n"},
			manifest: "requirements.txt",
			pkg:      "idna", ver: "3.7", kind: "dependencies",
			want: "rich>=13\r\nflask>=3.0\r\nidna>=3.7\r\n\r\n# end\r\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			manifest := tc.manifest
			if manifest == "" {
				manifest = "pyproject.toml"
			}
			a, p := loadManaged(t, tc.files, manifest)
			changes, err := a.AddDependency(context.Background(), nil, p, tc.pkg, tc.ver, tc.kind)
			if err != nil {
				t.Fatal(err)
			}
			apply(t, changes)
			got, _ := os.ReadFile(p.Manifest)
			if string(got) != tc.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}

func TestAddDependencyRefuses(t *testing.T) {
	cases := []struct {
		name     string
		files    map[string]string
		manifest string
		pkg, ver string
		kind     string
		want     string
	}{
		{"declared", map[string]string{"pyproject.toml": uvDemo + "dependencies = [\"Rich>=13\"]\n", "uv.lock": ""}, "pyproject.toml", "rich", "13.7.1", "dependencies", "already declared in project.dependencies"},
		{"declared in a Poetry table", map[string]string{"pyproject.toml": poetryLegacy}, "pyproject.toml", "Rich", "13.7.1", "dependencies", "already declared"},
		{"bad name", map[string]string{"pyproject.toml": uvDemo, "uv.lock": ""}, "pyproject.toml", "not a name", "1.0", "dependencies", "not a Python package name"},
		{"bad version", map[string]string{"pyproject.toml": uvDemo, "uv.lock": ""}, "pyproject.toml", "rich", "latest", "dependencies", "not a version"},
		{"poetry extra without [project]", map[string]string{"pyproject.toml": poetryLegacy}, "pyproject.toml", "pysocks", "1.7.1", "optional:socks", "Poetry adds extras only"},
		{"requirements group", map[string]string{"requirements.txt": "rich\n"}, "requirements.txt", "pytest", "8.1.1", "dev", "requirements file has no \"dev\" section"},
		{"requirements duplicate", map[string]string{"requirements.txt": "Rich==13\n"}, "requirements.txt", "rich", "13.7.1", "dependencies", "already listed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, p := loadManaged(t, tc.files, tc.manifest)
			_, err := a.AddDependency(context.Background(), nil, p, tc.pkg, tc.ver, tc.kind)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRemoveDependency(t *testing.T) {
	cases := []struct {
		name     string
		files    map[string]string
		manifest string
		dep      string
		kind     string
		want     string
	}{
		{
			name:  "uv middle item",
			files: map[string]string{"pyproject.toml": uvDemo + "dependencies = [\n    \"idna>=3.6\",\n    \"requests>=2.32.0\",\n    \"rich>=13.0\",\n]\n", "uv.lock": ""},
			dep:   "requests", kind: "dependencies",
			want: uvDemo + "dependencies = [\n    \"idna>=3.6\",\n    \"rich>=13.0\",\n]\n",
		},
		{
			name: "uv drops the source and the empty sources table",
			files: map[string]string{"pyproject.toml": uvDemo + "dependencies = [\"lib\", \"rich\"]\n\n[tool.uv.sources]\nlib = { path = \"../lib\" }\n",
				"uv.lock": ""},
			// uv's reformat keeps the removed item's one-space prefix as
			// the indent, as the integration oracle confirms.
			dep: "lib", kind: "dependencies",
			want: uvDemo + "dependencies = [\n \"rich\",\n]\n",
		},
		{
			name:  "poetry key",
			files: map[string]string{"pyproject.toml": poetryLegacy},
			dep:   "rich", kind: "dependencies",
			want: strings.Replace(poetryLegacy, "rich = \"^13.0\"\n", "", 1),
		},
		{
			name:  "poetry empties the group",
			files: map[string]string{"pyproject.toml": poetryLegacy},
			dep:   "black", kind: "dev",
			want: strings.Replace(poetryLegacy, "[tool.poetry.group.dev.dependencies]\nblack = \"^24\"\n\n", "", 1),
		},
		{
			name:     "requirements keep comments and other lines",
			files:    map[string]string{"requirements.txt": "# web\nflask==3.0.0 \\\n    --hash=sha256:00\n# http\nrequests==2.31.0  # pinned\n"},
			manifest: "requirements.txt",
			dep:      "flask", kind: "dependencies",
			want: "# web\n# http\nrequests==2.31.0  # pinned\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			manifest := tc.manifest
			if manifest == "" {
				manifest = "pyproject.toml"
			}
			a, p := loadManaged(t, tc.files, manifest)
			i := -1
			for j, d := range p.Dependencies {
				if normalize(d.Name) == tc.dep && d.Kind == tc.kind {
					i = j
				}
			}
			if i < 0 {
				t.Fatalf("no %s %s in %+v", tc.kind, tc.dep, p.Dependencies)
			}
			changes, err := a.RemoveDependency(context.Background(), nil, p, i)
			if err != nil {
				t.Fatal(err)
			}
			apply(t, changes)
			got, _ := os.ReadFile(p.Manifest)
			if string(got) != tc.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}

func TestAddPlaces(t *testing.T) {
	cases := []struct {
		name     string
		files    map[string]string
		manifest string
		want     []string
	}{
		{"requirements", map[string]string{"requirements.txt": "rich\n"}, "requirements.txt", []string{"dependencies"}},
		{"uv", map[string]string{"pyproject.toml": uvDemo + "dependencies = []\n[project.optional-dependencies]\nsocks = []\n[dependency-groups]\nlint = []\ndev = []\n", "uv.lock": ""}, "pyproject.toml",
			[]string{"dependencies", "dev", "lint", "optional:socks"}},
		{"poetry legacy", map[string]string{"pyproject.toml": poetryLegacy}, "pyproject.toml", []string{"dependencies", "dev"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, p := loadManaged(t, tc.files, tc.manifest)
			if got := ecosystem.PlaceKinds(a.AddPlaces(p)); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("AddPlaces = %q, want %q", got, tc.want)
			}
		})
	}
}

// A dependency group or extra that does not exist is created, unless its
// name reads as a section with a fixed one.
func TestNewSection(t *testing.T) {
	uv := map[string]string{"pyproject.toml": uvDemo + "dependencies = []\n", "uv.lock": ""}
	poetry := map[string]string{"pyproject.toml": poetryLegacy}
	cases := []struct {
		name  string
		files map[string]string
		kind  string
		want  string // the kind, or with a leading "!" a part of the refusal
	}{
		{"group", uv, "lint", "lint"},
		{"group named like nothing fixed", uv, "deploy", "deploy"},
		{"group with a word of its own", uv, "dev-tools", "dev-tools"},
		{"extra", uv, "optional:socks", "optional:socks"},
		{"extra in another case", uv, "Optional:socks", "optional:socks"},
		{"poetry group", poetry, "lint", "lint"},
		{"misspelt", uv, "dependancies", "!reads as dependencies"},
		{"singular", uv, "dependency", "!reads as dependencies"},
		{"npm's word", uv, "devDependencies", "!reads as dev"},
		{"cargo's word", uv, "dev-dependencies", "!reads as dev"},
		{"another tool's word", uv, "build-dependencies", "!reads as dependencies"},
		{"extra without its name", uv, "optional", "!optional:<extra>"},
		{"empty extra", uv, "optional:", "!not a valid extra name"},
		{"not a name", uv, "lint tools", "!not a valid"},
		{"poetry's own word", poetry, "main", "!reads as dependencies"},
		{"poetry extra without [project]", poetry, "optional:socks", "!Poetry adds extras only"},
		{"requirements", map[string]string{"requirements.txt": "rich\n"}, "lint", "!dependencies only"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			manifest := "pyproject.toml"
			if _, ok := tc.files[manifest]; !ok {
				manifest = "requirements.txt"
			}
			a, p := loadManaged(t, tc.files, manifest)
			got, err := a.NewSection(p, tc.kind)
			if refusal, refused := strings.CutPrefix(tc.want, "!"); refused {
				if err == nil || !strings.Contains(err.Error(), refusal) {
					t.Errorf("got %q, %v; want a refusal with %q", got, err, refusal)
				}
			} else if err != nil || got != tc.want {
				t.Errorf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}
