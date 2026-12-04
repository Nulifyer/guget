//go:build integration

package pypi

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

const uvHead = "[project]\nname = \"demo\"\nversion = \"0.1.0\"\nrequires-python = \">=3.9\"\n"

// depAt is the index of the dependency named name with kind.
func depAt(t *testing.T, p ecosystem.Project, name, kind string) int {
	t.Helper()
	for i, d := range p.Dependencies {
		if normalize(d.Name) == normalize(name) && d.Kind == kind {
			return i
		}
	}
	t.Fatalf("%s has no %s dependency %s: %+v", p.Manifest, kind, name, p.Dependencies)
	return -1
}

type manifestCase struct {
	name     string
	manifest string
	// tool is the command the real tool runs; guget runs op on the same
	// starting file.
	tool []string
	op   func(a *Adapter, p ecosystem.Project) ([]edit.Change, error)
	// lock runs the tool's lock first and checks guget's result locks.
	lock bool
	// semantic compares with line endings normalized: uv rewrites a CRLF
	// file with LF, and guget keeps the file's line endings.
	semantic bool
}

func add(name, version, kind string) func(a *Adapter, p ecosystem.Project) ([]edit.Change, error) {
	return func(a *Adapter, p ecosystem.Project) ([]edit.Change, error) {
		return a.AddDependency(context.Background(), p, name, version, kind)
	}
}

func remove(name, kind string) func(a *Adapter, p ecosystem.Project) ([]edit.Change, error) {
	return func(a *Adapter, p ecosystem.Project) ([]edit.Change, error) {
		for i, d := range p.Dependencies {
			if normalize(d.Name) == normalize(name) && d.Kind == kind {
				return a.RemoveDependency(context.Background(), p, i)
			}
		}
		return nil, nil
	}
}

// TestUVAddRemoveMatchesUV compares guget's AddDependency and
// RemoveDependency with uv add and uv remove on identical copies of each
// manifest. The files must be byte for byte equal.
func TestUVAddRemoveMatchesUV(t *testing.T) {
	uv := tool(t, "uv")
	index := oracleIndex(t)
	srv := httptest.NewServer(index)
	defer srv.Close()

	rmFixture := uvHead + `dependencies = [
  # leading
  "rich>=13",

  "Zope.Interface", # zz
  "idna" ,  # after idna
]

[project.optional-dependencies]
socks = ["pysocks", "rich"]

[dependency-groups]
dev = ["pytest>=8"]
lint = ["ruff", "black"]

[tool.uv.sources]
rich = { path = "../rich" }
pytest = { path = "../pytest" }

[tool.x]
y = 1
`
	cases := []manifestCase{
		{name: "empty array", manifest: uvHead + "dependencies = []\n", tool: []string{"add", "--no-sync", "flask"}, op: add("flask", "3.0.0", "dependencies"), lock: true},
		{name: "one line unsorted", manifest: uvHead + "dependencies = [\"rich>=13\", \"idna\"]\n", tool: []string{"add", "--no-sync", "flask"}, op: add("flask", "3.0.0", "dependencies"), lock: true},
		{name: "comments", manifest: uvHead + "dependencies = [\n  \"rich>=13\",\n  \"idna\", # comment\n  # trailing comment\n]\n\n[tool.other]\nx = 1\n", tool: []string{"add", "--no-sync", "flask"}, op: add("flask", "3.0.0", "dependencies"), lock: true},
		{name: "no trailing comma", manifest: uvHead + "dependencies = [\n    \"rich>=13\",\n    \"idna\"\n]\n", tool: []string{"add", "--no-sync", "flask"}, op: add("flask", "3.0.0", "dependencies"), lock: true},
		{name: "last item comment without comma", manifest: uvHead + "dependencies = [\n    \"rich>=13\",\n    \"idna\" # keep\n]\n", tool: []string{"add", "--no-sync", "flask"}, op: add("flask", "3.0.0", "dependencies"), lock: true},
		{name: "no dependencies key", manifest: uvHead, tool: []string{"add", "--no-sync", "flask"}, op: add("flask", "3.0.0", "dependencies"), lock: true},
		{name: "tabs", manifest: uvHead + "dependencies = [\n\t\"rich>=13\",\n\t\"idna\",\n]\n", tool: []string{"add", "--no-sync", "flask"}, op: add("flask", "3.0.0", "dependencies"), lock: true},
		{name: "sorted, first", manifest: uvHead + "dependencies = [\n  # leading\n  \"rich>=13\",\n\n  \"zope-interface\", # zz\n]\n\n[dependency-groups]\ndev = [\"pytest>=8\"]\n\n[tool.x]\ny = 1\n", tool: []string{"add", "--no-sync", "anyio"}, op: add("anyio", "4.3.0", "dependencies"), lock: true},
		{name: "sorted, middle after comment", manifest: uvHead + "dependencies = [\n    \"anyio\", # eol\n    \"rich\",\n]\n", tool: []string{"add", "--no-sync", "flask"}, op: add("flask", "3.0.0", "dependencies"), lock: true},
		{name: "comment on bracket", manifest: uvHead + "dependencies = [ # open\n  \"rich\",\n]\n", tool: []string{"add", "--no-sync", "idna"}, op: add("idna", "3.7", "dependencies"), lock: true},
		{name: "case and dots", manifest: uvHead + "dependencies = [\n    \"rich\",\n]\n", tool: []string{"add", "--no-sync", "Zope.Interface"}, op: add("Zope.Interface", "6.0", "dependencies"), lock: true},
		{name: "dev to new group table", manifest: uvHead + "dependencies = [\"rich\"]\n\n[tool.x]\ny = 1\n", tool: []string{"add", "--no-sync", "--dev", "pytest"}, op: add("pytest", "8.1.1", "dev"), lock: true},
		{name: "dev to existing group", manifest: uvHead + "dependencies = [\"rich\"]\n[dependency-groups]\ndev = [\"pytest>=8\"]\n", tool: []string{"add", "--no-sync", "--dev", "black"}, op: add("black", "24.1.0", "dev"), lock: true},
		{name: "dev to legacy dev-dependencies", manifest: uvHead + "dependencies = [\"rich\"]\n\n[tool.uv]\ndev-dependencies = [\"black\"]\n", tool: []string{"add", "--no-sync", "--dev", "pytest"}, op: add("pytest", "8.1.1", "dev"), lock: true},
		{name: "new group, sorted", manifest: uvHead + "dependencies = [\"rich\"]\n[dependency-groups]\ndev = [\"pytest\"]\ntest = [\"black\"]\n", tool: []string{"add", "--no-sync", "--group", "lint", "ruff"}, op: add("ruff", "0.4.10", "lint"), lock: true},
		{name: "new group, unsorted", manifest: uvHead + "dependencies = [\"rich\"]\n[dependency-groups]\ntest = [\"black\"]\ndev = [\"pytest\"]\n", tool: []string{"add", "--no-sync", "--group", "lint", "ruff"}, op: add("ruff", "0.4.10", "lint"), lock: true},
		{name: "existing extra", manifest: uvHead + "dependencies = [\"rich\"]\n[project.optional-dependencies]\nsocks = [\"pysocks\"]\n\n[tool.x]\ny = 1\n", tool: []string{"add", "--no-sync", "--optional", "socks", "idna"}, op: add("idna", "3.7", "optional:socks"), lock: true},
		{name: "new extra", manifest: uvHead + "dependencies = [\"rich\"]\n[project.optional-dependencies]\nsocks = [\"pysocks\"]\n\n[tool.x]\ny = 1\n", tool: []string{"add", "--no-sync", "--optional", "web", "flask"}, op: add("flask", "3.0.0", "optional:web"), lock: true},
		{name: "new optional table", manifest: uvHead + "dependencies = [\"rich\"]\n\n# about x\n[tool.x]\ny = 1\n", tool: []string{"add", "--no-sync", "--optional", "web", "flask"}, op: add("flask", "3.0.0", "optional:web"), lock: true},
		{name: "add-bounds major", manifest: uvHead + "dependencies = [\"rich\"]\n\n[tool.uv]\nadd-bounds = \"major\"\n", tool: []string{"add", "--no-sync", "zero"}, op: add("zero", "0.0.3", "dependencies"), lock: true},
		{name: "add-bounds minor", manifest: uvHead + "dependencies = [\"rich\"]\n\n[tool.uv]\nadd-bounds = \"minor\"\n", tool: []string{"add", "--no-sync", "flask"}, op: add("flask", "3.0.0", "dependencies"), lock: true},
		{name: "add-bounds exact", manifest: uvHead + "dependencies = [\"rich\"]\n\n[tool.uv]\nadd-bounds = \"exact\"\n", tool: []string{"add", "--no-sync", "ruff"}, op: add("ruff", "0.4.10", "dependencies"), lock: true},
		{name: "CRLF", manifest: strings.ReplaceAll(uvHead+"dependencies = [\n    \"rich>=13\",\n]\n", "\n", "\r\n"), tool: []string{"add", "--no-sync", "flask"}, op: add("flask", "3.0.0", "dependencies"), lock: true, semantic: true},

		{name: "remove first, keeps its comment", manifest: rmFixture, tool: []string{"remove", "--frozen", "rich"}, op: remove("rich", "dependencies")},
		{name: "remove with end-of-line comment", manifest: rmFixture, tool: []string{"remove", "--frozen", "zope-interface"}, op: remove("zope-interface", "dependencies")},
		{name: "remove last with trailing comment", manifest: rmFixture, tool: []string{"remove", "--frozen", "idna"}, op: remove("idna", "dependencies")},
		{name: "remove dev drops its source", manifest: rmFixture, tool: []string{"remove", "--frozen", "--dev", "pytest"}, op: remove("pytest", "dev")},
		{name: "remove from one-line group", manifest: rmFixture, tool: []string{"remove", "--frozen", "--group", "lint", "ruff"}, op: remove("ruff", "lint")},
		{name: "remove from extra", manifest: rmFixture, tool: []string{"remove", "--frozen", "--optional", "socks", "pysocks"}, op: remove("pysocks", "optional")},
		{name: "remove last source drops the table", manifest: uvHead + "dependencies = [\"rich\"]\n\n# about uv\n[tool.uv]\nmanaged = true\n\n# sources here\n[tool.uv.sources]\nrich = { path = \"../rich\" }\n\n# x table\n[tool.x]\ny = 1\n", tool: []string{"remove", "--frozen", "rich"}, op: remove("rich", "dependencies")},
		{name: "remove from one-line dependencies with a source", manifest: uvHead + "dependencies = [\"lib\", \"rich\"]\n\n[tool.uv.sources]\nlib = { path = \"../lib\" }\n", tool: []string{"remove", "--frozen", "lib"}, op: remove("lib", "dependencies")},
		{name: "remove and relock", manifest: uvHead + "dependencies = [\n    \"flask>=3\",\n    \"rich>=13\",\n]\n", tool: []string{"remove", "--no-sync", "flask"}, op: remove("flask", "dependencies"), lock: true},
		{name: "remove legacy dev", manifest: uvHead + "dependencies = [\"rich\"]\n\n[tool.uv]\ndev-dependencies = [\"black\", \"pytest\"]\n", tool: []string{"remove", "--no-sync", "--dev", "black"}, op: remove("black", "dev"), lock: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			env := toolEnv(t, home, srv.URL+"/simple/")
			toolDir, gugetDir := filepath.Join(home, "tool", "demo"), filepath.Join(home, "guget", "demo")
			for _, dir := range []string{toolDir, gugetDir} {
				writeFile(t, filepath.Join(dir, "pyproject.toml"), tc.manifest)
				if tc.lock {
					run(t, env, dir, uv, "lock")
				} else {
					// Mark the project as uv's without locking it.
					writeFile(t, filepath.Join(dir, "uv.lock"), "version = 1\nrevision = 3\nrequires-python = \">=3.9\"\n")
				}
			}
			run(t, env, toolDir, append([]string{uv}, tc.tool...)...)

			a := oracleAdapter(srv, home, nil)
			manifest := filepath.Join(gugetDir, "pyproject.toml")
			p := loadOne(t, a, manifest)
			if p.Tool != "uv" {
				t.Fatalf("Tool = %q", p.Tool)
			}
			changes, err := tc.op(a, p)
			if err != nil {
				t.Fatal(err)
			}
			if len(changes) == 0 {
				t.Fatal("no change")
			}
			apply(t, changes)
			want := readFile(t, filepath.Join(toolDir, "pyproject.toml"))
			got := readFile(t, manifest)
			if tc.semantic {
				got = strings.ReplaceAll(got, "\r\n", "\n")
				if !strings.Contains(readFile(t, manifest), "\r\n") {
					t.Error("guget dropped the file's CRLF line endings")
				}
			}
			if got != want {
				t.Errorf("guget wrote:\n%s\nuv wrote:\n%s", got, want)
			}
			if tc.lock {
				refresh(t, a, env, loadOne(t, a, manifest))
				run(t, env, gugetDir, uv, "lock", "--locked")
			}
		})
	}
}
