//go:build integration

package pypi

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// poetrySource points Poetry at the test index, as the project's only
// (primary) source.
func poetrySource(index string) string {
	return "\n[[tool.poetry.source]]\nname = \"fake\"\nurl = \"" + index + "\"\npriority = \"primary\"\n"
}

// TestPoetryAddRemoveMatchesPoetry compares guget's AddDependency and
// RemoveDependency with poetry add and poetry remove (both with --lock) on
// identical copies of each manifest, byte for byte, and checks that
// poetry lock then accepts guget's result.
func TestPoetryAddRemoveMatchesPoetry(t *testing.T) {
	poetry := tool(t, "poetry")
	index := oracleIndex(t)
	srv := httptest.NewServer(index)
	defer srv.Close()
	src := poetrySource(srv.URL + "/simple/")

	legacy := `[tool.poetry]
name = "demo"
version = "0.1.0"
description = ""
authors = ["A <a@example.com>"]
package-mode = false

[tool.poetry.dependencies]
python = "^3.9"
rich = "^13.0"

[tool.poetry.group.dev.dependencies]
black = "^24"
` + src
	pep621 := `[project]
name = "demo"
version = "0.1.0"
requires-python = ">=3.9"
dependencies = [
    "rich (>=13.0,<14.0)",
]

[tool.poetry]
package-mode = false
` + src
	oneLine := `[project]
name = "demo"
version = "0.1.0"
requires-python = ">=3.9"
dependencies = ["rich (>=13.0,<14.0)", "idna"]

[tool.poetry]
package-mode = false
` + src
	groups := `[project]
name = "demo"
version = "0.1.0"
requires-python = ">=3.9"
dependencies = [
  "rich (>=13.0,<14.0)", # c
  "idna"
]

[dependency-groups]
dev = ["black", "pytest"]
lint = [
    "ruff",
]

[tool.poetry]
package-mode = false

[tool.poetry.dependencies]
idna = { source = "fake" }
` + src
	legacyGroups := `[tool.poetry]
name = "demo"
version = "0.1.0"
description = ""
authors = ["A <a@example.com>"]
package-mode = false

[tool.poetry.dependencies]
python = "^3.9"
rich = "^13.0"

[tool.poetry.group.dev.dependencies]
# formatter
black = "^24"

[tool.poetry.group.lint]
optional = true

[tool.poetry.group.lint.dependencies]
ruff = "^0.4"

# before the source
` + src

	cases := []manifestCase{
		{name: "legacy main", manifest: legacy, tool: []string{"add", "--lock", "Flask"}, op: add("Flask", "3.0.0", "dependencies"), lock: true},
		{name: "legacy existing group", manifest: legacy, tool: []string{"add", "--lock", "--group", "dev", "pytest"}, op: add("pytest", "8.1.1", "dev"), lock: true},
		{name: "legacy new group", manifest: legacy, tool: []string{"add", "--lock", "--group", "lint", "ruff"}, op: add("ruff", "0.4.10", "lint"), lock: true},
		{name: "pep621 main", manifest: pep621, tool: []string{"add", "--lock", "flask"}, op: add("flask", "3.0.0", "dependencies"), lock: true},
		{name: "pep621 new dependency-groups", manifest: pep621, tool: []string{"add", "--lock", "--group", "dev", "pytest"}, op: add("pytest", "8.1.1", "dev"), lock: true},
		{name: "pep621 new extra table", manifest: pep621, tool: []string{"add", "--lock", "--optional", "socks", "pysocks"}, op: add("pysocks", "1.7.1", "optional:socks"), lock: true},
		{name: "pep621 zero major", manifest: pep621, tool: []string{"add", "--lock", "zero"}, op: add("zero", "0.0.3", "dependencies"), lock: true},
		{name: "one-line array", manifest: oneLine, tool: []string{"add", "--lock", "flask"}, op: add("flask", "3.0.0", "dependencies"), lock: true},
		{name: "no trailing comma", manifest: groups, tool: []string{"add", "--lock", "flask"}, op: add("flask", "3.0.0", "dependencies"), lock: true},
		{name: "one-line group", manifest: groups, tool: []string{"add", "--lock", "--group", "dev", "anyio"}, op: add("anyio", "4.3.0", "dev"), lock: true},
		{name: "new key in dependency-groups", manifest: groups, tool: []string{"add", "--lock", "--group", "docs", "anyio"}, op: add("anyio", "4.3.0", "docs"), lock: true},

		{name: "remove refined main dependency", manifest: groups, tool: []string{"remove", "--lock", "idna"}, op: remove("idna", "dependencies"), lock: true},
		{name: "remove first with comment", manifest: groups, tool: []string{"remove", "--lock", "rich"}, op: remove("rich", "dependencies"), lock: true},
		{name: "remove from one-line group", manifest: groups, tool: []string{"remove", "--lock", "--group", "dev", "black"}, op: remove("black", "dev"), lock: true},
		{name: "remove empties group", manifest: groups, tool: []string{"remove", "--lock", "--group", "lint", "ruff"}, op: remove("ruff", "lint"), lock: true},
		{name: "remove from one-line array", manifest: oneLine, tool: []string{"remove", "--lock", "rich"}, op: remove("rich", "dependencies"), lock: true},
		{name: "remove legacy main", manifest: legacy, tool: []string{"remove", "--lock", "rich"}, op: remove("rich", "dependencies"), lock: true},
		{name: "remove legacy group key", manifest: legacyGroups, tool: []string{"remove", "--lock", "--group", "dev", "black"}, op: remove("black", "dev"), lock: true},
		{name: "remove empties optional legacy group", manifest: legacyGroups, tool: []string{"remove", "--lock", "--group", "lint", "ruff"}, op: remove("ruff", "lint"), lock: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			env := toolEnv(t, home, srv.URL+"/simple/")
			toolDir, gugetDir := filepath.Join(home, "tool", "demo"), filepath.Join(home, "guget", "demo")
			for _, dir := range []string{toolDir, gugetDir} {
				writeFile(t, filepath.Join(dir, "pyproject.toml"), tc.manifest)
				run(t, env, dir, poetry, "lock")
			}
			run(t, env, toolDir, append([]string{poetry}, tc.tool...)...)

			a := oracleAdapter(srv, home, nil)
			manifest := filepath.Join(gugetDir, "pyproject.toml")
			p := loadOne(t, a, manifest)
			if p.Tool != "poetry" {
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
			if got != want {
				t.Errorf("guget wrote:\n%s\npoetry wrote:\n%s", got, want)
			}
			refresh(t, a, env, loadOne(t, a, manifest))
			if out, err := runErr(env, gugetDir, poetry, "check", "--lock"); err != nil {
				t.Errorf("poetry check --lock: %v\n%s", err, out)
			}
			if strings.Contains(got, "\r") {
				t.Error("unexpected CR")
			}
		})
	}
}
