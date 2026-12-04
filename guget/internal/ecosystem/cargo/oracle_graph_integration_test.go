//go:build integration

package cargo

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// TestOracleGraph compares the graph guget reads from Cargo.lock with the
// resolve graph cargo metadata reports for the same lockfile: the same
// packages, the same direct dependencies, and the same edges, for each
// member and for the virtual workspace root.
func TestOracleGraph(t *testing.T) {
	o := newOracle(t, "")
	dir := o.tree(map[string]string{
		"Cargo.toml": "[workspace]\nmembers = [\"a\", \"b\"]\nresolver = \"2\"\n",
		"a/Cargo.toml": "[package]\nname = \"a\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nrand = \"0.8\"\ngetrandom = \"0.2\"\n\n" +
			"[dev-dependencies]\nanyhow = \"1\"\n\n[target.'cfg(windows)'.dependencies]\ntokio = \"1\"\n",
		"b/Cargo.toml": "[package]\nname = \"b\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\na = { path = \"../a\" }\nlog = \"0.4\"\n\n[build-dependencies]\nserde = \"1\"\n",
	})
	o.mustCargo(t, dir, "generate-lockfile")
	out := o.mustCargo(t, dir, "metadata", "--locked", "--format-version", "1")
	var meta struct {
		Packages []struct {
			ID, Name, Version string
			Dependencies      []struct {
				Name     string  `json:"name"`
				Req      string  `json:"req"`
				Kind     *string `json:"kind"`
				Target   *string `json:"target"`
				Optional bool    `json:"optional"`
			} `json:"dependencies"`
		} `json:"packages"`
		WorkspaceMembers []string `json:"workspace_members"`
		Resolve          struct {
			Nodes []struct {
				ID           string   `json:"id"`
				Dependencies []string `json:"dependencies"`
			} `json:"nodes"`
		} `json:"resolve"`
	}
	// cargo prints warnings to stderr; the JSON is the last line.
	if err := json.Unmarshal([]byte(lastLine(out)), &meta); err != nil {
		t.Fatalf("cargo metadata: %v\n%s", err, out)
	}
	label := map[string]string{}
	for _, p := range meta.Packages {
		label[p.ID] = p.Name + "@" + p.Version
	}
	edges := map[string][]string{}
	for _, n := range meta.Resolve.Nodes {
		edges[n.ID] = n.Dependencies
	}
	// cargoGraph is what cargo reports reachable from roots.
	cargoGraph := func(roots []string, keepRoots bool) (nodes, direct, links []string) {
		isRoot := map[string]bool{}
		for _, r := range roots {
			isRoot[r] = true
		}
		reached := map[string]bool{}
		var queue []string
		for _, r := range roots {
			if keepRoots {
				reached[r], queue = true, append(queue, r)
				direct = append(direct, label[r])
				continue
			}
			for _, d := range edges[r] {
				direct = append(direct, label[d])
				if !reached[d] && !isRoot[d] {
					reached[d], queue = true, append(queue, d)
				}
			}
		}
		for len(queue) > 0 {
			id := queue[0]
			queue = queue[1:]
			for _, d := range edges[id] {
				if !keepRoots && isRoot[d] {
					continue
				}
				links = append(links, label[id]+" -> "+label[d])
				if !reached[d] {
					reached[d], queue = true, append(queue, d)
				}
			}
		}
		for id := range reached {
			nodes = append(nodes, label[id])
		}
		return sorted(nodes), sorted(dedupe(direct)), sorted(links)
	}

	a := o.adapter()
	projects := loadAll(t, a, dir)

	// Dependencies reads the index; cargo metadata reads each downloaded
	// crate's manifest. Both must describe the same declarations.
	checked := 0
	defer func() {
		if checked != 3 {
			t.Errorf("compared the dependencies of %d crates, want 3", checked)
		}
	}()
	for _, p := range meta.Packages {
		if p.Name != "rand" && p.Name != "getrandom" {
			continue
		}
		checked++
		var want []string
		for _, d := range p.Dependencies {
			kind, cond := "dependencies", []string{}
			if d.Kind != nil {
				kind = depKind(*d.Kind)
			}
			if d.Target != nil {
				cond = append(cond, *d.Target)
			}
			if d.Optional {
				cond = append(cond, "optional")
			}
			want = append(want, fmt.Sprintf("%s %s %s [%s]", d.Name, d.Req, kind, strings.Join(cond, ", ")))
		}
		deps, err := a.Dependencies(context.Background(), projects[1], p.Name, p.Version)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, d := range deps {
			got = append(got, fmt.Sprintf("%s %s %s [%s]", d.Name, d.Spec, d.Kind, d.Condition))
		}
		if !reflect.DeepEqual(sorted(got), sorted(want)) {
			t.Errorf("%s@%s dependencies:\nguget %v\ncargo %v", p.Name, p.Version, sorted(got), sorted(want))
		}
	}
	memberID := func(name string) string {
		for _, id := range meta.WorkspaceMembers {
			if label[id] == name+"@0.1.0" {
				return id
			}
		}
		t.Fatalf("no member %s", name)
		return ""
	}
	for _, tc := range []struct {
		manifest string
		roots    []string
		keep     bool
	}{
		{"a/Cargo.toml", []string{memberID("a")}, false},
		{"b/Cargo.toml", []string{memberID("b")}, false},
		{"Cargo.toml", []string{memberID("a"), memberID("b")}, true},
	} {
		t.Run(tc.manifest, func(t *testing.T) {
			project := projectAt(t, projects, filepath.Join(dir, filepath.FromSlash(tc.manifest)))
			g, err := a.Graph(context.Background(), project)
			if err != nil {
				t.Fatal(err)
			}
			var nodes, direct, links []string
			for _, n := range g.Nodes {
				id := n.Name + "@" + n.Version
				nodes = append(nodes, id)
				if n.Direct {
					direct = append(direct, id)
				}
				for _, r := range n.Requires {
					links = append(links, id+" -> "+g.Nodes[r.Node].Name+"@"+g.Nodes[r.Node].Version)
				}
			}
			wantNodes, wantDirect, wantLinks := cargoGraph(tc.roots, tc.keep)
			if !reflect.DeepEqual(sorted(nodes), wantNodes) {
				t.Errorf("nodes:\nguget %v\ncargo %v", sorted(nodes), wantNodes)
			}
			if !reflect.DeepEqual(sorted(direct), wantDirect) {
				t.Errorf("direct:\nguget %v\ncargo %v", sorted(direct), wantDirect)
			}
			if !reflect.DeepEqual(sorted(links), wantLinks) {
				t.Errorf("edges:\nguget %v\ncargo %v", sorted(links), wantLinks)
			}
			if len(wantNodes) < 3 {
				t.Errorf("graph too small to mean anything: %v", wantNodes)
			}
		})
	}
}

func sorted(s []string) []string {
	out := append([]string{}, s...)
	sort.Strings(out)
	return out
}

func dedupe(s []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range s {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func lastLine(s string) string {
	lines := splitLines(s)
	for i := len(lines) - 1; i >= 0; i-- {
		if len(lines[i]) > 0 && lines[i][0] == '{' {
			return lines[i]
		}
	}
	return ""
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}
