//go:build integration && realrepos

package gomod

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestOracleGraphRealModules compares Graph with `go mod graph` and `go
// list -m all` on real modules, through the public proxy: each directory
// GUGET_GO_ORACLE_MODULES lists (separated by the OS path-list separator)
// holding a go.mod, such as copies of caddy and pocketbase. Only go.mod and
// go.sum are copied. guget reads the graph twice: with an empty module
// cache, fetching every go.mod over HTTP, and with the cache the go command
// filled.
func TestOracleGraphRealModules(t *testing.T) {
	dirs := filepath.SplitList(os.Getenv("GUGET_GO_ORACLE_MODULES"))
	if len(dirs) == 0 {
		t.Skip("GUGET_GO_ORACLE_MODULES names no modules")
	}
	const proxy = "https://proxy.golang.org"
	for _, src := range dirs {
		t.Run(filepath.Base(src), func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range []string{"go.mod", "go.sum"} {
				data, err := os.ReadFile(filepath.Join(src, name))
				if err != nil {
					t.Fatal(err)
				}
				os.WriteFile(filepath.Join(dir, name), data, 0o644)
			}
			tool := newGoTool(t, proxy)
			start := time.Now()
			graphOut := tool.must(dir, "mod", "graph")
			goTime := time.Since(start)
			var listed []string
			for _, line := range strings.Split(strings.TrimSpace(tool.must(dir, "list", "-m", "-f", "{{if not .Main}}{{.Path}}@{{.Version}}{{end}}", "all")), "\n") {
				if line != "" {
					listed = append(listed, line)
				}
			}
			sort.Strings(listed)
			want := modGraphLines(graphOut)

			var modcache string
			for _, kv := range tool.env {
				if v, ok := strings.CutPrefix(kv, "GOMODCACHE="); ok {
					modcache = v
				}
			}
			for _, run := range []struct{ name, cache string }{{"proxy", t.TempDir()}, {"module cache", modcache}} {
				a := New(Options{Env: envOf(map[string]string{"GOPROXY": proxy, "GOMODCACHE": run.cache})})
				projects, warnings := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
				if len(warnings) > 0 {
					t.Fatal(warnings)
				}
				start := time.Now()
				g, err := a.Graph(context.Background(), projects[0])
				took := time.Since(start)
				if err != nil {
					t.Fatalf("%s: %v", run.name, err)
				}
				var nodes []string
				for _, n := range g.Nodes {
					nodes = append(nodes, n.Name+"@"+n.Version)
				}
				sort.Strings(nodes)
				if !reflect.DeepEqual(nodes, listed) {
					t.Errorf("%s: nodes differ from go list -m all:\nguget %d %v\ngo    %d %v", run.name, len(nodes), nodes, len(listed), listed)
				}
				l, workspace, err := a.graphLoader(projects[0])
				if err != nil {
					t.Fatal(err)
				}
				mg, err := l.moduleGraph(context.Background(), workspace)
				if err != nil {
					t.Fatal(err)
				}
				if got := mg.lines(); !reflect.DeepEqual(got, want) {
					t.Errorf("%s: %d lines differ from go mod graph's %d", run.name, len(got), len(want))
					diffLines(t, got, want)
				}
				t.Logf("%s: %d nodes and %d go mod graph lines agree; guget %v, go mod graph (cold) %v", run.name, len(nodes), len(want), took.Round(time.Millisecond), goTime.Round(time.Millisecond))
			}
		})
	}
}

func diffLines(t *testing.T, got, want []string) {
	t.Helper()
	in := func(list []string) map[string]bool {
		m := map[string]bool{}
		for _, s := range list {
			m[s] = true
		}
		return m
	}
	g, w := in(got), in(want)
	shown := 0
	for _, s := range got {
		if !w[s] && shown < 20 {
			t.Errorf("  only guget: %s", s)
			shown++
		}
	}
	for _, s := range want {
		if !g[s] && shown < 40 {
			t.Errorf("  only go:    %s", s)
			shown++
		}
	}
}
