// Package estimatetest compares the graph guget estimates for a project
// with the one a package manager resolved for it, over the lockfile
// scenarios each format's writer recorded.
package estimatetest

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/npm/locktest"
)

// Registry is the address the recorded lockfiles name.
const Registry = "http://registry.test/"

// Run compares guget's graph with the package manager's for every
// recorded scenario, for the project without a lockfile and for the one
// edited after its last install. differs has the comparisons ("scenario/
// no-lockfile", "scenario/outdated") where guget knowingly shows
// something else, and why; a name may be a path.Match pattern. One where
// the two agree after all fails, so that the list stays true.
func Run(t *testing.T, recs []locktest.Recorded, differs map[string]string) {
	unused := maps.Clone(differs)
	compare := func(name string, c Case) {
		t.Run(name, func(t *testing.T) {
			diff := Compare(t, c)
			for pattern, why := range differs {
				if ok, err := path.Match(pattern, name); err != nil || !ok {
					continue
				}
				if diff != "" {
					delete(unused, pattern)
					t.Skipf("known difference: %s:\n%s", why, diff)
				}
			}
			if diff != "" {
				t.Error(diff)
			}
		})
	}
	for _, rec := range recs {
		if !rec.OnlyNext {
			files := maps.Clone(rec.Before)
			if root := files["package.json"]; rec.Manager != "" && !strings.Contains(root, `"packageManager"`) {
				files["package.json"] = strings.Replace(root, "{", `{"packageManager":"`+rec.Manager+`",`, 1)
			}
			compare(rec.Name+"/no-lockfile", Case{Files: files, Lockfile: rec.Lockfile, Want: rec.Fresh, Handler: rec.Handler(0)})
		}
		if rec.Next != "" {
			compare(rec.Name+"/outdated", Case{Files: rec.After, Lockfile: rec.Lockfile, Lock: rec.Fresh, Want: rec.Next, Handler: rec.Handler(1)})
		}
	}
	for name := range unused {
		t.Errorf("%s is listed as different, but nothing it names is", name)
	}
}

// Case is one project and what its package manager resolved.
type Case struct {
	// Files are the project's, by path.
	Files map[string]string
	// Lockfile is the lockfile's name, and Lock the one the project has,
	// or "" for none.
	Lockfile, Lock string
	// Want is the lockfile the package manager writes for Files.
	Want string
	// Handler is the registry.
	Handler http.Handler
}

type doer struct{ h http.Handler }

func (d doer) Do(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	d.h.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

// Compare is where the graphs guget estimates for the case's projects
// differ from those of the lockfile the package manager wrote, and where
// guget calls that lockfile outdated, or changes it when it resolves
// again though nothing changed.
func Compare(t *testing.T, c Case) string {
	t.Helper()
	want := graphs(t, c, c.Want, false)
	got := graphs(t, c, c.Lock, false)
	again := graphs(t, c, c.Want, true)
	outdated := slices.ContainsFunc(slices.Collect(maps.Values(got)), func(r result) bool { return r.outdated != "" })
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	for _, name := range slices.Sorted(maps.Keys(want)) {
		w := want[name]
		if w.Approximate {
			add("%s: guget calls the package manager's own lockfile outdated: %s", name, cmp.Or(w.outdated, "it lacks a package"))
			continue
		}
		if a := again[name]; a.err != nil {
			add("%s resolved again: %v", name, a.err)
		} else if diff := Diff(w.Graph, a.Graph); diff != "" {
			add("%s resolved again:\n%s", name, diff)
		}
		g, ok := got[name]
		switch {
		case !ok:
			add("%s: no estimate", name)
		case g.err != nil:
			add("%s: %v", name, g.err)
		case outdated && !g.Approximate:
			// The lockfile fits this project; only another's change moves it.
		default:
			if diff := Diff(w.Graph, g.Graph); diff != "" {
				add("%s (approximate %v, %s):\n%s", name, g.Approximate, g.outdated, diff)
			}
		}
	}
	return strings.Join(out, "\n")
}

type result struct {
	ecosystem.Graph
	outdated string
	err      error
}

func graphs(t *testing.T, c Case, lock string, resolve bool) map[string]result {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{}
	for name, content := range c.Files {
		files[name] = content
	}
	if lock != "" {
		files[c.Lockfile] = lock
	}
	var manifests []string
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if base := filepath.Base(p); base == "package.json" || base == "pnpm-workspace.yaml" {
			manifests = append(manifests, p)
		}
	}
	env := map[string]string{"npm_config_registry": Registry, "YARN_NPM_REGISTRY_SERVER": strings.TrimSuffix(Registry, "/")}
	a := npm.New(npm.Options{HTTP: doer{c.Handler}, Home: t.TempDir(), Env: func(k string) string { return env[k] }})
	slices.Sort(manifests)
	projects, _ := a.Load(dir, manifests)
	out := map[string]result{}
	for _, p := range projects {
		if lock != "" && p.Lockfile == "" {
			continue // a folder the workspace leaves out
		}
		if resolve {
			p.LockOutdated = "to resolve again"
		}
		g, err := a.Graph(context.Background(), p)
		rel, _ := filepath.Rel(dir, p.Manifest)
		out[rel] = result{g, p.LockOutdated, err}
	}
	return out
}

// Diff is how got differs from want: the packages and the dependencies
// only one of them has.
func Diff(want, got ecosystem.Graph) string {
	lines := func(g ecosystem.Graph) map[string]bool {
		out := map[string]bool{}
		id := func(n ecosystem.GraphNode) string { return n.Name + " " + n.Version }
		for _, n := range g.Nodes {
			direct := ""
			if n.Direct {
				direct = " (direct)"
			}
			out[id(n)+direct] = true
			for _, e := range n.Requires {
				out[id(n)+" > "+id(g.Nodes[e.Node])] = true
			}
		}
		return out
	}
	w, g := lines(want), lines(got)
	var diff []string
	for l := range w {
		if !g[l] {
			diff = append(diff, "- "+l)
		}
	}
	for l := range g {
		if !w[l] {
			diff = append(diff, "+ "+l)
		}
	}
	slices.SortFunc(diff, func(a, b string) int { return strings.Compare(a[2:], b[2:]) })
	return strings.Join(diff, "\n")
}

// Document serves package documents by name from get, which returns nil
// for a package it does not have.
func Document(get func(name string) []byte) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		data := get(strings.TrimPrefix(req.URL.Path, "/"))
		w.Header().Set("Content-Type", "application/json")
		if data == nil {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":"Not found"}`)
			return
		}
		w.Write(data)
	})
}
