//go:build integration

package pypi

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// treeEdges is a dependency tree as sets: every package as "name version",
// the direct ones, and every "parent -> child" edge.
type treeEdges struct {
	nodes, direct, edges map[string]bool
}

func newTreeEdges() treeEdges {
	return treeEdges{nodes: map[string]bool{}, direct: map[string]bool{}, edges: map[string]bool{}}
}

func (t treeEdges) String() string {
	var b strings.Builder
	for _, set := range []struct {
		name string
		m    map[string]bool
	}{{"nodes", t.nodes}, {"direct", t.direct}, {"edges", t.edges}} {
		keys := sortedKeys(set.m)
		b.WriteString(set.name + ": " + strings.Join(keys, ", ") + "\n")
	}
	return b.String()
}

func diffSets(t *testing.T, what string, got, want map[string]bool) {
	t.Helper()
	var missing, extra []string
	for k := range want {
		if !got[k] {
			missing = append(missing, k)
		}
	}
	for k := range got {
		if !want[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing)+len(extra) > 0 {
		t.Errorf("%s: guget is missing %v and has extra %v", what, missing, extra)
	}
}

// require fails unless the tool's tree has every id, so that a tree the
// parser misread cannot pass by being empty.
func require(t *testing.T, tree treeEdges, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if !tree.nodes[id] {
			t.Fatalf("the tool's tree has no %s:\n%s", id, tree)
		}
	}
}

// graphEdges flattens a guget graph the same way.
func graphEdges(g ecosystem.Graph, withVersions bool) treeEdges {
	out := newTreeEdges()
	id := func(n ecosystem.GraphNode) string {
		if withVersions {
			return normalize(n.Name) + " " + n.Version
		}
		return normalize(n.Name)
	}
	for _, n := range g.Nodes {
		out.nodes[id(n)] = true
		if n.Direct {
			out.direct[id(n)] = true
		}
		for _, r := range n.Requires {
			out.edges[id(n)+" -> "+id(g.Nodes[r.Node])] = true
		}
	}
	return out
}

var uvTreeLine = regexp.MustCompile(`^((?:[│ ] {3}|[├└]── )*)([A-Za-z0-9._-]+)(?:\[[^\]]*\])? v(\S+)`)

// parseUVTree reads uv tree and uv pip tree output. root says whether the
// first line is the project itself, whose children are then direct.
func parseUVTree(t *testing.T, out string, root bool) treeEdges {
	tree := newTreeEdges()
	var stack []string
	if !root {
		stack = []string{""}
	}
	for _, line := range strings.Split(out, "\n") {
		m := uvTreeLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		depth := len([]rune(m[1])) / 4
		if !root {
			depth++
		}
		id := normalize(m[2]) + " " + m[3]
		if depth == 0 {
			stack = []string{id}
			continue
		}
		if depth > len(stack) {
			t.Fatalf("bad tree line %q", line)
		}
		stack = append(stack[:depth], id)
		tree.nodes[id] = true
		if depth == 1 {
			tree.direct[id] = true
		} else {
			tree.edges[stack[depth-1]+" -> "+id] = true
		}
	}
	return tree
}

// TestGraphMatchesUVTree compares Graph on a uv.lock with uv tree, and on
// a uv pip compile output with uv pip tree over the installed result.
func TestGraphMatchesUVTree(t *testing.T) {
	uv := tool(t, "uv")
	index := oracleIndex(t)
	srv := httptest.NewServer(index)
	defer srv.Close()

	t.Run("uv.lock", func(t *testing.T) {
		home := t.TempDir()
		env := toolEnv(t, home, srv.URL+"/simple/")
		dir := filepath.Join(home, "demo")
		writeFile(t, filepath.Join(dir, "pyproject.toml"), uvHead+`dependencies = ["requests[socks]>=2.31", "flask"]

[project.optional-dependencies]
fancy = ["rich"]

[dependency-groups]
dev = ["pytest"]
lint = ["ruff"]
`)
		run(t, env, dir, uv, "lock")
		out := run(t, env, dir, uv, "tree", "--frozen", "--all-groups")
		want := parseUVTree(t, out, true)
		a := oracleAdapter(srv, home, nil)
		p := loadOne(t, a, filepath.Join(dir, "pyproject.toml"))
		g, err := a.Graph(context.Background(), p)
		if err != nil {
			t.Fatal(err)
		}
		got := graphEdges(g, true)
		require(t, want, "rich 13.7.1", "ruff 0.4.10", "pytest 8.1.1", "pysocks 1.7.1", "werkzeug 3.0.1")
		diffSets(t, "nodes", got.nodes, want.nodes)
		diffSets(t, "direct", got.direct, want.direct)
		diffSets(t, "edges", got.edges, want.edges)
		if t.Failed() {
			t.Logf("uv tree:\n%s", out)
		}
		if g.From != "uv.lock" {
			t.Errorf("From = %q", g.From)
		}
	})

	t.Run("uv pip compile", func(t *testing.T) {
		home := t.TempDir()
		env := toolEnv(t, home, srv.URL+"/simple/")
		dir := filepath.Join(home, "demo")
		// uv pip tree reads installed metadata, which does not record the
		// extras a requirement asked for: it would show PySocks, brought in
		// by requests[socks], as a top-level package. The compiled file's
		// "# via requests" says otherwise, and guget follows the file.
		writeFile(t, filepath.Join(dir, "requirements.in"), "requests[socks]\nflask>=3\n")
		run(t, env, dir, uv, "pip", "compile", "requirements.in", "-o", "requirements.txt")
		run(t, env, dir, uv, "venv", "--quiet", ".venv")
		python := filepath.Join(dir, ".venv", "bin", "python")
		run(t, env, dir, uv, "pip", "sync", "--python", python, "requirements.txt")
		out := run(t, env, dir, uv, "pip", "tree", "--python", python)
		want := parseUVTree(t, out, false)
		delete(want.direct, "pysocks 1.7.1")
		want.edges["requests 2.32.0 -> pysocks 1.7.1"] = true
		a := oracleAdapter(srv, home, nil)
		p := loadOne(t, a, filepath.Join(dir, "requirements.in"))
		if p.Lockfile == "" {
			t.Fatal("no lockfile")
		}
		g, err := a.Graph(context.Background(), p)
		if err != nil {
			t.Fatal(err)
		}
		got := graphEdges(g, true)
		require(t, want, "pysocks 1.7.1", "werkzeug 3.0.1", "idna 3.7")
		diffSets(t, "nodes", got.nodes, want.nodes)
		diffSets(t, "direct", got.direct, want.direct)
		diffSets(t, "edges", got.edges, want.edges)
		if t.Failed() {
			t.Logf("uv pip tree:\n%s\n%s", out, readFile(t, filepath.Join(dir, "requirements.txt")))
		}
	})
}

var poetryTreeLine = regexp.MustCompile(`^((?:[│ ] {3}|[├└]── )*)([A-Za-z0-9._-]+)(?:\[[^\]]*\])? `)

// TestGraphMatchesPoetryShow compares Graph on a poetry.lock with poetry
// show --tree, which names children without versions, and with poetry
// show's flat list of locked versions.
func TestGraphMatchesPoetryShow(t *testing.T) {
	poetry := tool(t, "poetry")
	index := oracleIndex(t)
	srv := httptest.NewServer(index)
	defer srv.Close()
	home := t.TempDir()
	env := toolEnv(t, home, srv.URL+"/simple/")
	dir := filepath.Join(home, "demo")
	writeFile(t, filepath.Join(dir, "pyproject.toml"), `[tool.poetry]
name = "demo"
version = "0.1.0"
description = ""
authors = ["A <a@example.com>"]
package-mode = false

[tool.poetry.dependencies]
python = "^3.9"
requests = { version = "^2.31", extras = ["socks"] }
flask = "^3"

[tool.poetry.group.dev.dependencies]
pytest = "^8"
`+poetrySource(srv.URL+"/simple/"))
	run(t, env, dir, poetry, "lock")
	treeOut := run(t, env, dir, poetry, "show", "--tree", "--no-ansi")
	want := newTreeEdges()
	var stack []string
	for _, line := range strings.Split(treeOut, "\n") {
		m := poetryTreeLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		depth := len([]rune(m[1])) / 4
		id := normalize(m[2])
		if depth > len(stack) {
			t.Fatalf("bad tree line %q", line)
		}
		stack = append(stack[:depth], id)
		want.nodes[id] = true
		if depth == 0 {
			want.direct[id] = true
		} else {
			want.edges[stack[depth-1]+" -> "+id] = true
		}
	}
	a := oracleAdapter(srv, home, nil)
	p := loadOne(t, a, filepath.Join(dir, "pyproject.toml"))
	g, err := a.Graph(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	got := graphEdges(g, false)
	require(t, want, "pysocks", "werkzeug", "pytest", "idna")
	diffSets(t, "nodes", got.nodes, want.nodes)
	diffSets(t, "direct", got.direct, want.direct)
	diffSets(t, "edges", got.edges, want.edges)

	flat := run(t, env, dir, poetry, "show", "--no-ansi")
	versions := map[string]bool{}
	for _, line := range strings.Split(flat, "\n") {
		f := strings.Fields(strings.ReplaceAll(line, "(!)", ""))
		if len(f) >= 2 {
			versions[normalize(f[0])+" "+f[1]] = true
		}
	}
	diffSets(t, "versions", graphEdges(g, true).nodes, versions)
	if t.Failed() {
		t.Logf("poetry show --tree:\n%s\npoetry show:\n%s", treeOut, flat)
	}
}
