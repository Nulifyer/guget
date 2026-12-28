//go:build integration

package pypi

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/edit"
)

// TestUpdateThenRefreshIsLocked runs guget's UpdateVersion, then the
// project's refreshCommands, and checks that the tool accepts the result
// in locked mode and that the lockfile installs the new version.
func TestUpdateThenRefreshIsLocked(t *testing.T) {
	index := oracleIndex(t)
	srv := httptest.NewServer(index)
	defer srv.Close()

	cases := []struct {
		name, tool, file, content string
		// setup creates the lockfile; check runs the tool's locked mode.
		setup, check  []string
		dep, to, want string
	}{
		{
			name: "uv", tool: "uv", file: "pyproject.toml",
			content: uvHead + "dependencies = [\"requests>=2.31,<2.32\", \"idna\"]\n\n[dependency-groups]\ndev = [\"pytest==8.0.0\"]\n",
			setup:   []string{"uv", "lock"}, check: []string{"uv", "lock", "--locked"},
			dep: "pytest", to: "8.1.1", want: "pytest==8.1.1",
		},
		{
			name: "uv range", tool: "uv", file: "pyproject.toml",
			content: uvHead + "dependencies = [\"requests>=2.31,<2.32\", \"idna\"]\n",
			setup:   []string{"uv", "lock"}, check: []string{"uv", "lock", "--locked"},
			dep: "requests", to: "2.31.0", want: "requests>=2.31.0,<2.32",
		},
		{
			name: "poetry", tool: "poetry", file: "pyproject.toml",
			content: "[tool.poetry]\nname = \"demo\"\nversion = \"0.1.0\"\ndescription = \"\"\nauthors = [\"A <a@example.com>\"]\npackage-mode = false\n\n[tool.poetry.dependencies]\npython = \"^3.9\"\nrequests = \"^2.31\"\n\n[tool.poetry.group.dev.dependencies]\npytest = \"~8.0.0\"\n",
			setup:   []string{"poetry", "lock"}, check: []string{"poetry", "check", "--lock"},
			dep: "pytest", to: "8.1.1", want: "pytest = \"~8.1.1\"",
		},
		{
			name: "uv pip compile", tool: "uv", file: "requirements.in",
			content: "requests==2.31.0\nflask\n",
			setup:   []string{"uv", "pip", "compile", "--quiet", "requirements.in", "-o", "requirements.txt"},
			dep:     "requests", to: "2.32.0", want: "requests==2.32.0",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin := tool(t, tc.tool)
			home := t.TempDir()
			env := toolEnv(t, home, srv.URL+"/simple/")
			dir := filepath.Join(home, "demo")
			content := tc.content
			if tc.tool == "poetry" {
				content += poetrySource(srv.URL + "/simple/")
			}
			manifest := filepath.Join(dir, tc.file)
			writeFile(t, manifest, content)
			run(t, env, dir, append([]string{bin}, tc.setup[1:]...)...)

			a := oracleAdapter(srv, home, nil)
			p := loadOne(t, a, manifest)
			i := -1
			for j, d := range p.Dependencies {
				if normalize(d.Name) == tc.dep {
					i = j
				}
			}
			if i < 0 {
				t.Fatalf("no %s in %+v", tc.dep, p.Dependencies)
			}
			change, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, i, tc.to))
			if err != nil {
				t.Fatal(err)
			}
			apply(t, []edit.Change{change})
			if got := readFile(t, manifest); !strings.Contains(got, tc.want) {
				t.Fatalf("manifest lacks %q:\n%s", tc.want, got)
			}
			refresh(t, a, env, loadOne(t, a, manifest))
			if tc.check != nil {
				run(t, env, dir, append([]string{bin}, tc.check[1:]...)...)
			}
			after := loadOne(t, a, manifest)
			for _, d := range after.Dependencies {
				if normalize(d.Name) == tc.dep && d.Resolved != tc.to {
					t.Errorf("%s resolves to %q after the refresh, want %s", tc.dep, d.Resolved, tc.to)
				}
			}
		})
	}
}
