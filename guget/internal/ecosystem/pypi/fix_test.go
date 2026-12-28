package pypi

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

const corpProject = `[project]
name = "app"
version = "0.1.0"
dependencies = ["corplib>=1", "requests>=2"]

[[tool.uv.index]]
name = "corp"
url = "https://pypi.corp.example/simple"

[tool.uv.sources]
corplib = { index = "corp" }
`

const corpLock = `version = 1
revision = 3
requires-python = ">=3.9"

[[package]]
name = "app"
version = "0.1.0"
source = { editable = "." }
dependencies = [{ name = "corplib" }, { name = "requests" }, { name = "gitdep" }]

[[package]]
name = "corplib"
version = "1.0.0"
source = { registry = "https://pypi.corp.example/simple" }
dependencies = [{ name = "secret" }]

[[package]]
name = "secret"
version = "0.3.0"
source = { registry = "https://pypi.corp.example/simple" }

[[package]]
name = "requests"
version = "2.31.0"
source = { registry = "https://pypi.org/simple" }
dependencies = [{ name = "idna" }]

[[package]]
name = "idna"
version = "3.6"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "gitdep"
version = "0.1.0"
source = { git = "https://github.com/x/gitdep?rev=abc#abc" }
`

// Graph nodes take the index uv.lock says served them, so a package from
// the private index is never looked up on PyPI; a git package gets none.
func TestGraphNodesCarryTheirIndex(t *testing.T) {
	dir := writeTree(t, map[string]string{"pyproject.toml": corpProject, "uv.lock": corpLock})
	a := testAdapter(nil)
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml")})
	if len(warnings) > 0 || len(projects) != 1 {
		t.Fatalf("projects %+v, warnings %q", projects, warnings)
	}
	declared := map[string]string{}
	for _, d := range projects[0].Dependencies {
		declared[d.Name] = d.Source
	}
	g, err := a.Graph(context.Background(), projects[0])
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{}
	for _, n := range g.Nodes {
		sources[n.Name] = n.Source
	}
	if !strings.Contains(declared["corplib"], "pypi.corp.example") {
		t.Fatalf("corplib declared source = %q", declared["corplib"])
	}
	for name, want := range map[string]string{
		"corplib": declared["corplib"], "secret": declared["corplib"],
		"requests": declared["requests"], "idna": declared["requests"], "gitdep": "",
	} {
		if sources[name] != want {
			t.Errorf("%s source = %q, want %q", name, sources[name], want)
		}
	}
}

func TestLockMoveByTool(t *testing.T) {
	a := testAdapter(nil)
	for _, tc := range []struct {
		lockfile, want string
		unsupported    bool
	}{
		{"uv.lock", "uv lock --upgrade-package idna==3.7", false},
		{"poetry.lock", "poetry update idna --lock", false},
		{"pdm.lock", "pdm update idna --no-sync", false},
		{"requirements.txt", "", true},
		{"", "", true},
	} {
		p := ecosystem.Project{Manifest: "/w/pyproject.toml"}
		if tc.lockfile != "" {
			p.Lockfile = "/w/" + tc.lockfile
		}
		cmds, err := a.LockMove(p, "idna", "3.7")
		if tc.unsupported {
			if !errors.Is(err, ecosystem.ErrUnsupportedFix) {
				t.Errorf("%s: %v", tc.lockfile, err)
			}
			continue
		}
		if err != nil || len(cmds) != 1 || cmds[0].Dir != filepath.Dir(p.Lockfile) || strings.Join(cmds[0].Argv, " ") != tc.want {
			t.Errorf("%s: %+v, %v", tc.lockfile, cmds, err)
		}
	}
	if _, err := a.LockMove(ecosystem.Project{Lockfile: "/w/uv.lock"}, "--frozen", "3.7"); err == nil {
		t.Error("took a flag as a package name")
	}
}

func TestOverrideByTool(t *testing.T) {
	a := testAdapter(nil)
	for _, tc := range []struct {
		name, tool, before, want string
	}{{
		name: "uv adds override-dependencies", tool: "uv",
		before: "[project]\nname = \"app\"\n",
		want:   "[project]\nname = \"app\"\n\n[tool.uv]\noverride-dependencies = [\n    \"idna==3.7\",\n]\n",
	}, {
		name: "uv rewrites its entry", tool: "uv",
		before: "[tool.uv]\noverride-dependencies = [\"idna==3.6\", \"rich>=13\"]\n",
		want:   "[tool.uv]\noverride-dependencies = [\"idna==3.7\", \"rich>=13\"]\n",
	}, {
		name: "pdm adds resolution.overrides", tool: "pdm",
		before: "[project]\nname = \"app\"\n",
		want:   "[project]\nname = \"app\"\n\n[tool.pdm.resolution.overrides]\nidna = \"==3.7\"\n",
	}, {
		name: "pdm rewrites its entry", tool: "pdm",
		before: "[tool.pdm.resolution.overrides]\nIDNA = \">=3\"\n",
		want:   "[tool.pdm.resolution.overrides]\nIDNA = \"==3.7\"\n",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeTree(t, map[string]string{"pyproject.toml": tc.before})
			p := ecosystem.Project{Manifest: filepath.Join(dir, "pyproject.toml"), Tool: tc.tool}
			changes, err := a.Override(context.Background(), nil, p, "idna", "3.7")
			if err != nil {
				t.Fatal(err)
			}
			if len(changes) != 1 || string(changes[0].After) != tc.want {
				t.Errorf("got %d changes:\n%s\nwant\n%s", len(changes), after(changes), tc.want)
			}
		})
	}
	for _, tool := range []string{"poetry", "", "pip"} {
		_, err := a.Override(context.Background(), nil, ecosystem.Project{Manifest: "/w/pyproject.toml", Tool: tool}, "idna", "3.7")
		if !errors.Is(err, ecosystem.ErrUnsupportedFix) {
			t.Errorf("%q: %v", tool, err)
		}
	}
	if _, err := a.Override(context.Background(), nil, ecosystem.Project{Manifest: "/w/requirements.txt", Tool: "uv"}, "idna", "3.7"); !errors.Is(err, ecosystem.ErrUnsupportedFix) {
		t.Errorf("requirements.txt: %v", err)
	}
}

func after(changes []edit.Change) string {
	if len(changes) == 0 {
		return ""
	}
	return string(changes[0].After)
}
