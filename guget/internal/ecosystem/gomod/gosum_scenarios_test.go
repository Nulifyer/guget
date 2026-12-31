package gomod

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"golang.org/x/mod/module"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// sumProxy is a GOPROXY serving modules from memory: @v/list, .info, .mod
// and .zip. Both the go command (in a container, recording) and guget
// (replaying) read it.
type sumProxy struct {
	modules map[string]map[string]map[string]string // path -> version -> file -> content
}

func (p sumProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	escaped, rest, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/@v/")
	path, err := module.UnescapePath(escaped)
	versions := p.modules[path]
	if !ok || err != nil || versions == nil {
		http.NotFound(w, r)
		return
	}
	if rest == "list" {
		var list []string
		for v := range versions {
			list = append(list, v)
		}
		sort.Strings(list)
		w.Write([]byte(strings.Join(list, "\n") + "\n"))
		return
	}
	ext := filepath.Ext(rest)
	version, err := module.UnescapeVersion(strings.TrimSuffix(rest, ext))
	files, found := versions[version]
	if err != nil || !found {
		http.NotFound(w, r)
		return
	}
	switch ext {
	case ".info":
		w.Write([]byte(`{"Version":"` + version + `","Time":"2024-01-01T00:00:00Z"}`))
	case ".mod":
		w.Write([]byte(files["go.mod"]))
	case ".zip":
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		names := make([]string, 0, len(files))
		for name := range files {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			f, _ := zw.Create(path + "@" + version + "/" + name)
			f.Write([]byte(files[name]))
		}
		zw.Close()
		w.Write(buf.Bytes())
	default:
		http.NotFound(w, r)
	}
}

// A sumScenario is one go.sum write guget's oracle records: the project as
// go mod tidy leaves it (before), guget's go.mod edit, and what go mod tidy
// writes after it.
type sumScenario struct {
	name    string
	modules map[string]map[string]map[string]string
	// project is the module's files before the first tidy; later are files
	// written (or, when "", removed) after it, as code changes before an
	// edit.
	project, later map[string]string
	// mod rewrites go.mod after the first tidy, for a go.mod tidy did not
	// leave.
	mod func(string) string
	// sum rewrites go.sum after the first tidy, for a go.sum tidy did not
	// write (unsorted, stale lines, CRLF).
	sum func(string) string
	// edit is guget's go.mod edit.
	edit func(t *testing.T, a *Adapter, p ecosystem.Project) ecosystem.Update
	// why is guget's refusal, "" when it writes go.sum.
	why string
	// goget is the argument of the go get that guget's edit stands for,
	// such as "example.com/a@v1.2.0", or several parted by spaces, each for
	// a go get of its own: the oracle records go.mod and go.sum after them
	// and go mod tidy, which a scenario that writes go.sum must match byte
	// for byte. "example.com/a@droprequire" is a go mod edit in its place.
	goget string
	// replayed is set when guget writes other edits than those planned one by
	// one (goGetAll): tidy of those is not what it writes.
	replayed bool
	// jointGet makes goget one go get.
	jointGet bool
}

func gomodFile(path, goVersion string, requires ...string) string {
	s := "module " + path + "\n\ngo " + goVersion + "\n"
	if len(requires) > 0 {
		s += "\nrequire (\n"
		for _, r := range requires {
			s += "\t" + r + "\n"
		}
		s += ")\n"
	}
	return s
}

func goFile(pkg string, imports ...string) string {
	s := "package " + pkg + "\n"
	for _, i := range imports {
		s += "\nimport _ \"" + i + "\"\n"
	}
	return s
}

// sumUniverse is the modules the scenarios share.
func sumUniverse() map[string]map[string]map[string]string {
	return map[string]map[string]map[string]string{
		"example.com/a": {
			"v1.0.0": {"go.mod": gomodFile("example.com/a", "1.21", "example.com/b v1.0.0", "example.com/t v1.0.0"),
				"a.go": goFile("a", "example.com/b"), "a_test.go": goFile("a", "example.com/t")},
			"v1.1.0": {"go.mod": gomodFile("example.com/a", "1.21", "example.com/b v1.0.0", "example.com/t v1.0.0"),
				"a.go": goFile("a", "example.com/b"), "a_test.go": goFile("a", "example.com/t"), "extra.go": goFile("a")},
			"v1.2.0": {"go.mod": gomodFile("example.com/a", "1.21", "example.com/b v1.1.0", "example.com/t v1.0.0"),
				"a.go": goFile("a", "example.com/b"), "a_test.go": goFile("a", "example.com/t")},
			"v1.3.0": {"go.mod": gomodFile("example.com/a", "1.23", "example.com/b v1.0.0", "example.com/t v1.0.0"),
				"a.go": goFile("a", "example.com/b"), "a_test.go": goFile("a", "example.com/t")},
			// v1.4.0 needs b v1.2.0, which needs a newer go.
			"v1.4.0": {"go.mod": gomodFile("example.com/a", "1.21", "example.com/b v1.2.0", "example.com/t v1.0.0"),
				"a.go": goFile("a", "example.com/b"), "a_test.go": goFile("a", "example.com/t")},
		},
		"example.com/b": {
			"v1.0.0": {"go.mod": gomodFile("example.com/b", "1.21"), "b.go": goFile("b")},
			"v1.1.0": {"go.mod": gomodFile("example.com/b", "1.21"), "b.go": goFile("b"), "ignored.go": "//go:build ignore\n\npackage b\n\nimport _ \"example.com/nowhere\"\n"},
			"v1.2.0": {"go.mod": gomodFile("example.com/b", "1.23"), "b.go": goFile("b")},
		},
		"example.com/t": {
			"v1.0.0": {"go.mod": gomodFile("example.com/t", "1.21"), "t.go": goFile("t")},
			"v1.1.0": {"go.mod": gomodFile("example.com/t", "1.21"), "t.go": goFile("t")},
			"v1.2.0": {"go.mod": gomodFile("example.com/t", "1.21", "example.com/b v1.1.0"), "t.go": goFile("t", "example.com/b")},
		},
		"example.com/c": {
			"v1.0.0": {"go.mod": gomodFile("example.com/c", "1.21"), "c.go": goFile("c"), "cmd/ctool/main.go": goFile("main", "example.com/c")},
			"v1.1.0": {"go.mod": gomodFile("example.com/c", "1.21"), "c.go": goFile("c"), "cmd/ctool/main.go": goFile("main", "example.com/c")},
		},
		// old predates graph pruning: its requirements' go.mod files are in
		// the graph too.
		"example.com/old": {
			"v1.0.0": {"go.mod": gomodFile("example.com/old", "1.16", "example.com/deep v1.0.0"), "old.go": goFile("old")},
			"v1.1.0": {"go.mod": gomodFile("example.com/old", "1.16", "example.com/deep v1.1.0"), "old.go": goFile("old")},
		},
		"example.com/legacy": {
			"v1.0.0": {"go.mod": gomodFile("example.com/legacy", "1.16"), "l.go": goFile("legacy")},
			"v1.1.0": {"go.mod": gomodFile("example.com/legacy", "1.16"), "l.go": goFile("legacy")},
		},
		"example.com/deep": {
			"v1.0.0": {"go.mod": gomodFile("example.com/deep", "1.21"), "deep.go": goFile("deep")},
			"v1.1.0": {"go.mod": gomodFile("example.com/deep", "1.21"), "deep.go": goFile("deep")},
		},
		// n and n/sub are nested modules: a package of n/sub has n as a
		// candidate too.
		"example.com/n": {
			"v1.0.0": {"go.mod": gomodFile("example.com/n", "1.21"), "n.go": goFile("n")},
			"v1.1.0": {"go.mod": gomodFile("example.com/n", "1.21"), "n.go": goFile("n")},
			// v1.2.0 has the package n/sub/pkg too: an ambiguous import.
			"v1.2.0": {"go.mod": gomodFile("example.com/n", "1.21"), "n.go": goFile("n"), "sub/pkg/p.go": goFile("pkg")},
		},
		"example.com/n/sub": {
			"v1.0.0": {"go.mod": gomodFile("example.com/n/sub", "1.21"), "pkg/p.go": goFile("pkg")},
			"v1.1.0": {"go.mod": gomodFile("example.com/n/sub", "1.21"), "pkg/p.go": goFile("pkg"), "pkg/q.go": goFile("pkg")},
		},
		// p requires q requires r: raising p raises q, and q then r.
		"example.com/p": {
			"v1.0.0": {"go.mod": gomodFile("example.com/p", "1.21", "example.com/q v1.0.0"), "p.go": goFile("p", "example.com/q")},
			"v1.1.0": {"go.mod": gomodFile("example.com/p", "1.21", "example.com/q v1.1.0"), "p.go": goFile("p", "example.com/q")},
		},
		"example.com/q": {
			"v1.0.0": {"go.mod": gomodFile("example.com/q", "1.21", "example.com/r v1.0.0"), "q.go": goFile("q", "example.com/r")},
			"v1.1.0": {"go.mod": gomodFile("example.com/q", "1.21", "example.com/r v1.1.0"), "q.go": goFile("q", "example.com/r")},
		},
		"example.com/r": {
			"v1.0.0": {"go.mod": gomodFile("example.com/r", "1.21"), "r.go": goFile("r")},
			"v1.1.0": {"go.mod": gomodFile("example.com/r", "1.21"), "r.go": goFile("r")},
		},
		// f v1.1.0 imports x, which no go.mod requires yet.
		"example.com/f": {
			"v1.0.0": {"go.mod": gomodFile("example.com/f", "1.21"), "f.go": goFile("f")},
			"v1.1.0": {"go.mod": gomodFile("example.com/f", "1.21", "example.com/x v1.0.0"), "f.go": goFile("f", "example.com/x")},
		},
		// h v1.1.0 needs j v1.1.0, the only j that needs go 1.23.
		"example.com/h": {
			"v1.0.0": {"go.mod": gomodFile("example.com/h", "1.21"), "h.go": goFile("h")},
			"v1.1.0": {"go.mod": gomodFile("example.com/h", "1.21", "example.com/j v1.1.0"), "h.go": goFile("h")},
		},
		"example.com/j": {
			"v1.0.0": {"go.mod": gomodFile("example.com/j", "1.21"), "j.go": goFile("j")},
			"v1.1.0": {"go.mod": gomodFile("example.com/j", "1.23"), "j.go": goFile("j")},
			"v1.2.0": {"go.mod": gomodFile("example.com/j", "1.21"), "j.go": goFile("j")},
		},
		// u v1.1.0 needs a higher t than a does.
		"example.com/u": {
			"v1.0.0": {"go.mod": gomodFile("example.com/u", "1.21"), "u.go": goFile("u")},
			"v1.1.0": {"go.mod": gomodFile("example.com/u", "1.21", "example.com/t v1.1.0"), "u.go": goFile("u", "example.com/t")},
		},
		// v's, for go lines below 1.21: a chain the pruned graph cuts.
		"example.com/v": {
			"v1.0.0": {"go.mod": gomodFile("example.com/v", "1.17", "example.com/vv v1.0.0"), "v.go": goFile("v"), "v_test.go": goFile("v", "example.com/vv")},
			"v1.1.0": {"go.mod": gomodFile("example.com/v", "1.18", "example.com/vv v1.0.0"), "v.go": goFile("v"), "v_test.go": goFile("v", "example.com/vv")},
			"v1.2.0": {"go.mod": gomodFile("example.com/v", "1.21", "example.com/vv v1.0.0"), "v.go": goFile("v"), "v_test.go": goFile("v", "example.com/vv")},
			"v1.3.0": {"go.mod": gomodFile("example.com/v", "1.17", "example.com/vv v1.1.0"), "v.go": goFile("v"), "s/s.go": goFile("s", "example.com/vv")},
		},
		"example.com/vv": {
			"v1.0.0": {"go.mod": gomodFile("example.com/vv", "1.17", "example.com/vvv v1.0.0"), "vv.go": goFile("vv"), "s/s.go": goFile("s", "example.com/vvv")},
			"v1.1.0": {"go.mod": gomodFile("example.com/vv", "1.17", "example.com/vvv v1.1.0"), "vv.go": goFile("vv"), "s/s.go": goFile("s", "example.com/vvv")},
		},
		"example.com/vvv": {
			"v1.0.0": {"go.mod": gomodFile("example.com/vvv", "1.17"), "vvv.go": goFile("vvv")},
			"v1.1.0": {"go.mod": gomodFile("example.com/vvv", "1.17"), "vvv.go": goFile("vvv")},
		},
		"example.com/x": {
			"v1.0.0": {"go.mod": gomodFile("example.com/x", "1.21"), "x.go": goFile("x")},
		},
		// e needs c v1.1.0.
		"example.com/e": {
			"v1.0.0": {"go.mod": gomodFile("example.com/e", "1.21", "example.com/c v1.1.0"), "e.go": goFile("e", "example.com/c")},
		},
		// lo v1.0.0's package s imports w, which needs lo v1.1.0: the graph
		// has that only once w is required.
		"example.com/lo": {
			"v1.0.0": {"go.mod": gomodFile("example.com/lo", "1.21", "example.com/w v1.0.0"), "lo.go": goFile("lo"), "s/s.go": goFile("s", "example.com/w")},
			"v1.1.0": {"go.mod": gomodFile("example.com/lo", "1.21"), "lo.go": goFile("lo"), "s/s.go": goFile("s")},
		},
		"example.com/w": {
			"v1.0.0": {"go.mod": gomodFile("example.com/w", "1.21", "example.com/lo v1.1.0"), "w.go": goFile("w")},
		},
		// k v1.1.0 needs g v1.1.0, whose root package imports z, which needs
		// c v1.1.0. k imports only g/s.
		"example.com/g": {
			"v1.0.0": {"go.mod": gomodFile("example.com/g", "1.21"), "g.go": goFile("g"), "s/s.go": goFile("s")},
			"v1.1.0": {"go.mod": gomodFile("example.com/g", "1.21", "example.com/z v1.0.0"), "g.go": goFile("g", "example.com/z"), "s/s.go": goFile("s")},
		},
		"example.com/k": {
			"v1.0.0": {"go.mod": gomodFile("example.com/k", "1.21"), "k.go": goFile("k")},
			"v1.1.0": {"go.mod": gomodFile("example.com/k", "1.21", "example.com/g v1.1.0"), "k.go": goFile("k", "example.com/g/s")},
		},
		"example.com/z": {
			"v1.0.0": {"go.mod": gomodFile("example.com/z", "1.21", "example.com/c v1.1.0"), "z.go": goFile("z")},
		},
		"example.com/d": {
			"v1.0.0": {"go.mod": gomodFile("example.com/d", "1.21"), "d.go": goFile("d")},
			"v1.1.0": {"go.mod": gomodFile("example.com/d", "1.21", "example.com/c v1.0.0"), "d.go": goFile("d", "example.com/c")},
		},
	}
}

func depIndex(t *testing.T, p ecosystem.Project, name string) int {
	t.Helper()
	for i, d := range p.Dependencies {
		if d.Name == name {
			return i
		}
	}
	t.Fatalf("%s does not require %s", p.Manifest, name)
	return -1
}

func bump(name, version string) func(*testing.T, *Adapter, ecosystem.Project) ecosystem.Update {
	return func(t *testing.T, a *Adapter, p ecosystem.Project) ecosystem.Update {
		up, err := a.UpdateVersion(context.Background(), nil, p, depIndex(t, p, name), version)
		if err != nil {
			t.Fatal(err)
		}
		return up
	}
}

// bumps plans one bump after another, of the package and version pairs moves.
func bumps(moves ...string) func(*testing.T, *Adapter, ecosystem.Project) ecosystem.Update {
	return func(t *testing.T, a *Adapter, p ecosystem.Project) ecosystem.Update {
		var out ecosystem.Update
		for i := 0; i < len(moves); i += 2 {
			up, err := a.UpdateVersion(context.Background(), out.Changes, p, depIndex(t, p, moves[i]), moves[i+1])
			if err != nil {
				t.Fatal(err)
			}
			out.Changes, out.Lock = up.Changes, append(out.Lock, up.Lock...)
		}
		return out
	}
}

func override(name, version string) func(*testing.T, *Adapter, ecosystem.Project) ecosystem.Update {
	return func(t *testing.T, a *Adapter, p ecosystem.Project) ecosystem.Update {
		changes, err := a.Override(context.Background(), nil, p, name, version)
		if err != nil {
			t.Fatal(err)
		}
		return ecosystem.Update{Changes: changes, Lock: []ecosystem.LockMove{{Name: name, Version: version}}}
	}
}

func add(name, version string) func(*testing.T, *Adapter, ecosystem.Project) ecosystem.Update {
	return func(t *testing.T, a *Adapter, p ecosystem.Project) ecosystem.Update {
		changes, err := a.AddDependency(context.Background(), nil, p, name, version, "")
		if err != nil {
			t.Fatal(err)
		}
		return ecosystem.Update{Changes: changes, Lock: []ecosystem.LockMove{{Name: name, Version: version}}}
	}
}

func drop(name string) func(*testing.T, *Adapter, ecosystem.Project) ecosystem.Update {
	return func(t *testing.T, a *Adapter, p ecosystem.Project) ecosystem.Update {
		changes, err := a.RemoveDependency(context.Background(), nil, p, depIndex(t, p, name))
		if err != nil {
			t.Fatal(err)
		}
		return ecosystem.Update{Changes: changes}
	}
}

var sumScenarios = []sumScenario{
	{
		name:    "update-direct",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0"), "main.go": goFile("main", "example.com/a")},
		edit:    bump("example.com/a", "v1.1.0"),
		goget:   "example.com/a@v1.1.0",
	},
	{
		// a v1.2.0 needs b v1.1.0: go get raises the // indirect b.
		name:    "update-needs-raise",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0"), "main.go": goFile("main", "example.com/a")},
		edit:    bump("example.com/a", "v1.2.0"),
		goget:   "example.com/a@v1.2.0",
	},
	{
		name:    "update-raises-direct",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/b v1.0.0"), "main.go": goFile("main", "example.com/a", "example.com/b")},
		edit:    bump("example.com/a", "v1.2.0"),
		goget:   "example.com/a@v1.2.0",
	},
	{
		name:    "update-raises-chain",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/p v1.0.0"), "main.go": goFile("main", "example.com/p")},
		edit:    bump("example.com/p", "v1.1.0"),
		goget:   "example.com/p@v1.1.0",
	},
	{
		// f v1.1.0's package imports x: go get requires x too.
		name:    "update-adds-import",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/f v1.0.0"), "main.go": goFile("main", "example.com/a", "example.com/f")},
		edit:    bump("example.com/f", "v1.1.0"),
		goget:   "example.com/f@v1.1.0",
	},
	{
		name:    "update-adds-no-block",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/f v1.0.0"), "main.go": goFile("main", "example.com/f")},
		edit:    bump("example.com/f", "v1.1.0"),
		goget:   "example.com/f@v1.1.0",
	},
	{
		name:    "update-needs-go",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0"), "main.go": goFile("main", "example.com/a")},
		edit:    bump("example.com/a", "v1.3.0"),
		goget:   "example.com/a@v1.3.0",
	},
	{
		// a v1.4.0 raises b to v1.2.0, which needs go 1.23.
		name:    "update-raise-needs-go",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0"), "main.go": goFile("main", "example.com/a")},
		edit:    bump("example.com/a", "v1.4.0"),
		goget:   "example.com/a@v1.4.0",
	},
	{
		name:    "downgrade-below-requirement",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.2.0"), "main.go": goFile("main", "example.com/a")},
		edit:    bump("example.com/b", "v1.0.0"),
		why:     "example.com/a requires example.com/b v1.1.0; go get would lower it",
		goget:   "example.com/b@v1.0.0",
	},
	{
		name:    "transitive-indirect",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0"), "main.go": goFile("main", "example.com/a")},
		edit:    bump("example.com/b", "v1.1.0"),
		goget:   "example.com/b@v1.1.0",
	},
	{
		// A fix of a module no go.mod requires: a's tests import t, so
		// tidy keeps the raised t as an indirect requirement.
		name:    "override-indirect-line",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0"), "main.go": goFile("main", "example.com/a")},
		edit:    override("example.com/t", "v1.1.0"),
		goget:   "example.com/t@v1.1.0",
	},
	{
		// t v1.2.0 needs b v1.1.0: the fix raises b too.
		name:    "override-raises",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0"), "main.go": goFile("main", "example.com/a")},
		edit:    override("example.com/t", "v1.2.0"),
		goget:   "example.com/t@v1.2.0",
	},
	{
		name:    "override-indirect-block",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/d v1.1.0"), "main.go": goFile("main", "example.com/a", "example.com/d")},
		edit:    override("example.com/t", "v1.1.0"),
		goget:   "example.com/t@v1.1.0",
	},
	{
		name:    "add-imported",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0"), "main.go": goFile("main", "example.com/a")},
		later:   map[string]string{"c.go": goFile("main", "example.com/c")},
		edit:    add("example.com/c", "v1.0.0"),
		goget:   "example.com/c@v1.0.0",
	},
	{
		name:    "add-raises",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/c v1.0.0"), "main.go": goFile("main", "example.com/a", "example.com/c")},
		later:   map[string]string{"e.go": goFile("main", "example.com/e")},
		edit:    add("example.com/e", "v1.0.0"),
		goget:   "example.com/e@v1.0.0",
	},
	{
		name:    "add-unimported",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0"), "main.go": goFile("main", "example.com/a")},
		edit:    add("example.com/c", "v1.0.0"),
		goget:   "example.com/c@v1.0.0",
		why:     "go mod tidy would drop example.com/c: no package needs it",
	},
	{
		name: "remove",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/c v1.0.0"), "main.go": goFile("main", "example.com/a"),
			"c.go": goFile("main", "example.com/c")},
		later: map[string]string{"c.go": ""},
		edit:  drop("example.com/c"),
	},
	{
		// a needs b: tidy lists it again, // indirect.
		name: "remove-required-elsewhere",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/b v1.0.0"), "main.go": goFile("main", "example.com/a"),
			"b.go": goFile("main", "example.com/b")},
		later: map[string]string{"b.go": ""},
		edit:  drop("example.com/b"),
	},
	{
		// At the version a asks for, not the one it was at.
		name: "remove-stays-lower",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/b v1.1.0"), "main.go": goFile("main", "example.com/a"),
			"b.go": goFile("main", "example.com/b")},
		later: map[string]string{"b.go": ""},
		edit:  drop("example.com/b"),
	},
	{
		name:    "remove-indirect-needed",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0"), "main.go": goFile("main", "example.com/a")},
		edit:    drop("example.com/b"),
	},
	{
		// Only a's test needs t, which a brings in at an older version.
		name: "remove-test-dependency",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/t v1.1.0 // indirect"),
			"main.go": goFile("main", "example.com/a")},
		edit: drop("example.com/t"),
	},
	{
		name: "remove-with-requirements",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/b v1.0.0", "example.com/d v1.1.0"), "main.go": goFile("main", "example.com/b"),
			"d.go": goFile("main", "example.com/d")},
		later: map[string]string{"d.go": ""},
		edit:  drop("example.com/d"),
	},
	{
		// No go get runs: the layout stays.
		name: "remove-layout",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/c v1.0.0"), "main.go": goFile("main", "example.com/a"),
			"c.go": goFile("main", "example.com/c"), "p.go": goFile("main", "example.com/p")},
		mod: func(s string) string {
			return strings.Replace(s, "\texample.com/c v1.0.0\n", "", 1) + "\nrequire example.com/c v1.0.0\n"
		},
		later: map[string]string{"c.go": "", "p.go": ""},
		edit:  drop("example.com/c"),
	},
	{
		// go mod edit makes a line of the block of one, which c's requirement
		// then leaves as it becomes direct.
		name: "remove-block-of-one",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/c v1.0.0", "example.com/j v1.0.0"), "main.go": goFile("main", "example.com/a", "example.com/j"),
			"c.go": goFile("main", "example.com/c")},
		mod: func(string) string {
			return "module example.com/m\n\ngo 1.22\n\nrequire (\n\texample.com/a v1.0.0\n\texample.com/c v1.0.0\n\texample.com/j v1.0.0\n)\n\nrequire (\n\texample.com/b v1.0.0 // indirect\n)\n"
		},
		later:    map[string]string{"c.go": "", "b.go": goFile("main", "example.com/b")},
		edit:     drop("example.com/c"),
		goget:    "example.com/c@droprequire",
		replayed: true,
	},
	{
		name:    "unpruned-dependency",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.21", "example.com/old v1.0.0"), "main.go": goFile("main", "example.com/old")},
		edit:    bump("example.com/old", "v1.1.0"),
		goget:   "example.com/old@v1.1.0",
	},
	{
		name: "nested-modules",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/n v1.0.0", "example.com/n/sub v1.0.0"),
			"main.go": goFile("main", "example.com/n", "example.com/n/sub/pkg")},
		edit:  bump("example.com/n/sub", "v1.1.0"),
		goget: "example.com/n/sub@v1.1.0",
	},
	{
		name: "tool-directive",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.24", "example.com/a v1.0.0", "example.com/c v1.0.0") + "\ntool example.com/c/cmd/ctool\n",
			"main.go": goFile("main", "example.com/a")},
		edit:  bump("example.com/c", "v1.1.0"),
		goget: "example.com/c@v1.1.0",
	},
	{
		name:    "unsorted-crlf-sum",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0"), "main.go": goFile("main", "example.com/a")},
		sum: func(s string) string {
			lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
			sort.Sort(sort.Reverse(sort.StringSlice(lines)))
			return strings.Join(lines, "\r\n") + "\r\n"
		},
		edit:  bump("example.com/a", "v1.1.0"),
		goget: "example.com/a@v1.1.0",
	},
	{
		name:    "stale-sum-lines",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0"), "main.go": goFile("main", "example.com/a")},
		sum: func(s string) string {
			return s + "example.com/gone v1.0.0 h1:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU=\nnot a line\n"
		},
		edit:  bump("example.com/a", "v1.1.0"),
		goget: "example.com/a@v1.1.0",
	},
	{
		name: "test-dependency-root",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/t v1.1.0 // indirect"),
			"main.go": goFile("main", "example.com/a")},
		edit:  bump("example.com/a", "v1.1.0"),
		goget: "example.com/a@v1.1.0",
	},
	{
		name: "main-test-and-ignored-files",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/c v1.0.0"),
			"main.go": goFile("main", "example.com/a"), "main_test.go": goFile("main", "example.com/c"),
			"gen.go":   "//go:build ignore\n\npackage main\n\nimport _ \"example.com/d\"\n",
			"_skip.go": goFile("main", "example.com/legacy"), "testdata/x.go": goFile("x", "example.com/legacy"),
			"tools.go": "//go:build tools\n\npackage main\n\nimport _ \"example.com/old\"\n"},
		edit:  bump("example.com/c", "v1.1.0"),
		goget: "example.com/c@v1.1.0",
	},
	{
		name: "toolchain-kept",
		project: map[string]string{"go.mod": strings.Replace(gomodFile("example.com/m", "1.22", "example.com/a v1.0.0"), "go 1.22\n", "go 1.22\n\ntoolchain go1.23.4\n", 1),
			"main.go": goFile("main", "example.com/a")},
		edit:  bump("example.com/a", "v1.1.0"),
		goget: "example.com/a@v1.1.0",
	},
	{
		name: "ambiguous-import",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/n v1.0.0", "example.com/n/sub v1.0.0"),
			"main.go": goFile("main", "example.com/n", "example.com/n/sub/pkg")},
		edit: bump("example.com/n", "v1.2.0"),
		why:  "example.com/n/sub/pkg: ambiguous import: found in example.com/n and example.com/n/sub",
	},
	{
		name:    "go-1.16",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.16", "example.com/legacy v1.0.0"), "main.go": goFile("main", "example.com/legacy")},
		edit:    bump("example.com/legacy", "v1.1.0"),
		why:     "go.mod says go 1.16; guget writes go.sum for go 1.17 and later",
	},
	{
		name:    "go-1.20",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.20", "example.com/v v1.0.0"), "main.go": goFile("main", "example.com/v")},
		edit:    bump("example.com/v", "v1.1.0"),
		goget:   "example.com/v@v1.1.0",
	},
	{
		// The update needs go 1.21, which go.sum then follows.
		name:    "go-1.20-rises",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.20", "example.com/v v1.0.0"), "main.go": goFile("main", "example.com/v")},
		edit:    bump("example.com/v", "v1.2.0"),
		goget:   "example.com/v@v1.2.0",
	},
	{
		// go.sum also has what go 1.16 reads.
		name:    "go-1.17",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.17", "example.com/v v1.0.0"), "main.go": goFile("main", "example.com/v")},
		edit:    bump("example.com/v", "v1.1.0"),
		goget:   "example.com/v@v1.1.0",
	},
	{
		// v v1.3.0 needs a vv that needs vvv v1.1.0, which only go 1.16 sees.
		name:    "go-1.17-differs-from-1.16",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.17", "example.com/v v1.1.0", "example.com/vvv v1.0.0"), "main.go": goFile("main", "example.com/v", "example.com/vvv")},
		edit:    bump("example.com/v", "v1.3.0"),
		why:     "go mod tidy fails: go 1.16 would not load example.com/vvv from example.com/vvv v1.0.0",
		goget:   "example.com/v@v1.3.0",
	},
	{
		name:    "go-1.18-differs-from-1.16",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.18", "example.com/v v1.1.0", "example.com/vvv v1.0.0"), "main.go": goFile("main", "example.com/v", "example.com/vvv")},
		edit:    bump("example.com/v", "v1.3.0"),
		goget:   "example.com/v@v1.3.0",
	},
	{
		// Which toolchain line go get then keeps depends on the graph.
		name: "tool-go-1.22-toolchain",
		project: map[string]string{"go.mod": strings.Replace(gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/c v1.0.0"), "go 1.22\n", "go 1.22\n\ntoolchain go1.23.4\n", 1) + "\ntool example.com/c/cmd/ctool\n",
			"main.go": goFile("main", "example.com/a")},
		edit:  bump("example.com/a", "v1.1.0"),
		why:   "go.mod has tool lines and a toolchain line, with go 1.22",
		goget: "example.com/a@v1.1.0",
	},
	{
		// go get writes go 1.24 for the tool line.
		name: "tool-go-1.22",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/c v1.0.0") + "\ntool example.com/c/cmd/ctool\n",
			"main.go": goFile("main", "example.com/a")},
		edit:  bump("example.com/a", "v1.1.0"),
		goget: "example.com/a@v1.1.0",
	},

	// What go mod tidy changes in go.mod besides the edit.
	{
		name:    "tidy-adds-indirect",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/c v1.0.0"), "main.go": goFile("main", "example.com/a", "example.com/c")},
		mod:     without("\nrequire example.com/b v1.0.0 // indirect\n"),
		edit:    bump("example.com/c", "v1.1.0"),
		goget:   "example.com/c@v1.1.0",
	},
	{
		name:    "tidy-adds-direct",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/p v1.0.0"), "main.go": goFile("main", "example.com/a", "example.com/p")},
		mod:     without("\texample.com/r v1.0.0 // indirect\n"),
		later:   map[string]string{"r.go": goFile("main", "example.com/r")},
		edit:    bump("example.com/a", "v1.1.0"),
		goget:   "example.com/a@v1.1.0",
	},
	{
		name:    "tidy-drops-unused",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/c v1.0.0"), "main.go": goFile("main", "example.com/a"), "c.go": goFile("main", "example.com/c")},
		later:   map[string]string{"c.go": ""},
		edit:    bump("example.com/a", "v1.1.0"),
		goget:   "example.com/a@v1.1.0",
	},
	{
		// The requirement updated is the one nothing imports.
		name:    "tidy-drops-updated",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/c v1.0.0"), "main.go": goFile("main", "example.com/a"), "c.go": goFile("main", "example.com/c")},
		later:   map[string]string{"c.go": ""},
		edit:    bump("example.com/c", "v1.1.0"),
		goget:   "example.com/c@v1.1.0",
	},
	{
		name:    "tidy-direct-from-indirect",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/p v1.0.0"), "main.go": goFile("main", "example.com/p")},
		later:   map[string]string{"r.go": goFile("main", "example.com/r")},
		edit:    bump("example.com/p", "v1.1.0"),
		goget:   "example.com/p@v1.1.0",
	},
	{
		name:    "tidy-indirect-from-direct",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/b v1.0.0", "example.com/c v1.0.0"), "main.go": goFile("main", "example.com/a", "example.com/c"), "b.go": goFile("main", "example.com/b")},
		later:   map[string]string{"b.go": ""},
		edit:    bump("example.com/c", "v1.1.0"),
		goget:   "example.com/c@v1.1.0",
	},
	{
		// go get adds c for d v1.1.0's import, which nothing here imports.
		name:    "tidy-drops-added",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/d v1.0.0"), "main.go": goFile("main", "example.com/a"), "d.go": goFile("main", "example.com/d")},
		later:   map[string]string{"d.go": ""},
		edit:    bump("example.com/d", "v1.1.0"),
		goget:   "example.com/d@v1.1.0",
	},
	{
		name:    "tidy-lowered-drops",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/d v1.1.0"), "main.go": goFile("main", "example.com/d")},
		edit:    bump("example.com/d", "v1.0.0"),
		goget:   "example.com/d@v1.0.0",
	},
	{
		name:    "tidy-several-edits",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/c v1.0.0", "example.com/p v1.0.0"), "main.go": goFile("main", "example.com/a", "example.com/p"), "c.go": goFile("main", "example.com/c")},
		later:   map[string]string{"c.go": ""},
		edit:    bumps("example.com/a", "v1.4.0", "example.com/p", "v1.1.0"),
		goget:   "example.com/a@v1.4.0 example.com/p@v1.1.0",
	},
	{
		// u v1.1.0 raises t, which a's test imports, and nothing needs u: t
		// goes back once u is gone.
		name:    "tidy-drops-raiser",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/u v1.0.0"), "main.go": goFile("main", "example.com/a"), "u.go": goFile("main", "example.com/u")},
		later:   map[string]string{"u.go": ""},
		edit:    bumps("example.com/a", "v1.1.0", "example.com/u", "v1.1.0"),
		goget:   "example.com/a@v1.1.0", replayed: true,
	},
	{
		// h alone would raise j to v1.1.0, which needs go 1.23: one go get of
		// both does not read it.
		name:     "joint-go-line",
		project:  map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/h v1.0.0", "example.com/j v1.0.0"), "main.go": goFile("main", "example.com/h", "example.com/j")},
		edit:     bumps("example.com/h", "v1.1.0", "example.com/j", "v1.2.0"),
		jointGet: true, replayed: true,
		goget: "example.com/h@v1.1.0 example.com/j@v1.2.0",
	},
	{
		// go get of both at once fails: a v1.2.0 needs b v1.1.0.
		name:     "joint-lowered-too-far",
		project:  map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/b v1.2.0"), "main.go": goFile("main", "example.com/a", "example.com/b")},
		edit:     bumps("example.com/b", "v1.0.0", "example.com/a", "v1.2.0"),
		jointGet: true, replayed: true,
		why:   "example.com/a requires example.com/b v1.1.0; go get would lower it",
		goget: "example.com/b@v1.0.0 example.com/a@v1.2.0",
	},
	{
		// The first edit raises g to the version the second asks for: go get
		// of g still loads what it imports, and raises c.
		name:    "already-raised",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/c v1.0.0", "example.com/g v1.0.0", "example.com/k v1.0.0"), "main.go": goFile("main", "example.com/c", "example.com/g/s", "example.com/k")},
		edit:    bumps("example.com/k", "v1.1.0", "example.com/g", "v1.1.0"),
		goget:   "example.com/k@v1.1.0 example.com/g@v1.1.0",
	},
	{
		name:    "tidy-unpruned-adds",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.21", "example.com/old v1.0.0", "example.com/c v1.0.0"), "main.go": goFile("main", "example.com/old", "example.com/c")},
		later:   map[string]string{"deep.go": goFile("main", "example.com/deep")},
		edit:    bump("example.com/c", "v1.1.0"),
		goget:   "example.com/c@v1.1.0",
	},
	{
		name:    "tidy-lookup",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0"), "main.go": goFile("main", "example.com/a")},
		later:   map[string]string{"x.go": goFile("main", "example.com/x")},
		edit:    bump("example.com/a", "v1.1.0"),
		why:     "no module in go.mod provides example.com/x",
		goget:   "example.com/a@v1.1.0",
	},
	{
		name: "tidy-go-toolchain-dropped",
		project: map[string]string{"go.mod": strings.Replace(gomodFile("example.com/m", "1.22", "example.com/a v1.0.0"), "go 1.22\n", "go 1.22\n\ntoolchain go1.22.4\n", 1),
			"main.go": goFile("main", "example.com/a")},
		edit:  bump("example.com/a", "v1.3.0"),
		goget: "example.com/a@v1.3.0",
	},
	{
		name: "tidy-go-toolchain-kept",
		project: map[string]string{"go.mod": strings.Replace(gomodFile("example.com/m", "1.22", "example.com/a v1.0.0"), "go 1.22\n", "go 1.22\n\ntoolchain go1.23.4\n", 1),
			"main.go": goFile("main", "example.com/a")},
		edit:  bump("example.com/a", "v1.3.0"),
		goget: "example.com/a@v1.3.0",
	},
	{
		// The go line was too low before the edit.
		name:    "tidy-go-behind",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.3.0", "example.com/c v1.0.0"), "main.go": goFile("main", "example.com/a", "example.com/c")},
		mod:     func(s string) string { return strings.Replace(s, "go 1.23\n", "go 1.22\n", 1) },
		edit:    bump("example.com/c", "v1.1.0"),
		goget:   "example.com/c@v1.1.0",
	},
	{
		// From go 1.27 tidy keeps at most one block of each kind.
		name: "tidy-go-1.27-blocks",
		project: map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n",
			"main.go": goFile("main", "example.com/a", "example.com/c", "example.com/p")},
		mod: func(string) string {
			return "module example.com/m\n\ngo 1.27\n\n// first\nrequire example.com/a v1.0.0\n\nrequire (\n\texample.com/c v1.0.0 // why c\n\texample.com/b v1.0.0 // indirect\n)\n\nrequire (\n\texample.com/p v1.0.0\n\texample.com/q v1.0.0 // indirect; kept\n)\n"
		},
		edit:  bump("example.com/p", "v1.1.0"),
		goget: "example.com/p@v1.1.0",
	},
	{
		name: "tidy-go-1.26-blocks",
		project: map[string]string{"go.mod": "module example.com/m\n\ngo 1.26\n",
			"main.go": goFile("main", "example.com/a", "example.com/c", "example.com/p")},
		mod: func(string) string {
			return "module example.com/m\n\ngo 1.26\n\n// first\nrequire example.com/a v1.0.0\n\nrequire (\n\texample.com/c v1.0.0 // why c\n\texample.com/b v1.0.0 // indirect\n)\n\nrequire (\n\texample.com/p v1.0.0\n\texample.com/q v1.0.0 // indirect; kept\n)\n"
		},
		edit:  bump("example.com/p", "v1.1.0"),
		goget: "example.com/p@v1.1.0",
	},
	{
		// The go.mod on disk has q too low for p: go get raises it first,
		// and keeps it when the lower p no longer needs it.
		name:    "disk-too-low",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/p v1.1.0", "example.com/q v1.1.0"), "main.go": goFile("main", "example.com/p", "example.com/q")},
		mod:     func(s string) string { return strings.Replace(s, "example.com/q v1.1.0", "example.com/q v1.0.0", 1) },
		edit:    bump("example.com/p", "v1.0.0"),
		why:     "go.mod needs example.com/q raised to v1.1.0",
		goget:   "example.com/p@v1.0.0",
	},
	{
		// go get turns the block of one into a line, which tidy then keeps
		// where it is.
		name:    "tidy-block-of-one",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/c v1.0.0", "example.com/p v1.0.0"), "main.go": goFile("main", "example.com/c", "example.com/p")},
		mod:     without("\texample.com/q v1.0.0 // indirect\n"),
		later:   map[string]string{"r.go": goFile("main", "example.com/r")},
		edit:    bump("example.com/c", "v1.1.0"),
		goget:   "example.com/c@v1.1.0",
	},
	{
		name:    "tidy-crlf-mod",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/c v1.0.0"), "main.go": goFile("main", "example.com/a"), "c.go": goFile("main", "example.com/c")},
		later:   map[string]string{"c.go": ""},
		mod:     func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") },
		edit:    bump("example.com/a", "v1.1.0"),
		goget:   "example.com/a@v1.1.0",
	},
	{
		// Nothing needs tidying but the layout.
		name:    "tidy-layout",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0"), "main.go": goFile("main", "example.com/a")},
		mod:     func(s string) string { return strings.Replace(s, "go 1.22\n", "go   1.22\n\n\n", 1) },
		edit:    bump("example.com/a", "v1.1.0"),
		goget:   "example.com/a@v1.1.0",
	},
	{
		// What go get lowers, tidy raises again.
		name:    "tidy-raises-back",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/lo v1.1.0"), "main.go": goFile("main", "example.com/lo", "example.com/lo/s")},
		edit:    bump("example.com/lo", "v1.0.0"),
		why:     "go mod tidy would raise example.com/lo to v1.1.0",
		goget:   "example.com/lo@v1.0.0",
	},
	{
		// The update adds b again, lower: go get b@none removes a first.
		name:    "remove-added-again",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.23", "example.com/a v1.0.0", "example.com/b v1.2.0", "example.com/t v1.1.0"), "main.go": goFile("main", "example.com/a", "example.com/t"), "b.go": goFile("main", "example.com/b")},
		later:   map[string]string{"b.go": ""},
		edit: func(t *testing.T, a *Adapter, p ecosystem.Project) ecosystem.Update {
			removed := drop("example.com/b")(t, a, p)
			up, err := a.UpdateVersion(context.Background(), removed.Changes, p, depIndex(t, p, "example.com/t"), "v1.2.0")
			if err != nil {
				t.Fatal(err)
			}
			return up
		},
		why:   "example.com/a requires example.com/b; go get example.com/b@none would lower it",
		goget: "example.com/b@none example.com/t@v1.2.0",
	},
	{
		name: "tidy-adds-tool",
		project: map[string]string{"go.mod": gomodFile("example.com/m", "1.24", "example.com/a v1.0.0", "example.com/e v1.0.0"),
			"main.go": goFile("main", "example.com/a"), "e.go": goFile("main", "example.com/e")},
		mod: func(s string) string {
			return strings.Replace(s, "\texample.com/c v1.1.0 // indirect\n", "", 1) + "\ntool example.com/c/cmd/ctool\n"
		},
		edit:  bump("example.com/a", "v1.1.0"),
		goget: "example.com/a@v1.1.0",
	},
}

// without drops text from a go.mod.
func without(text string) func(string) string {
	return func(s string) string { return strings.Replace(s, text, "", 1) }
}

// scenarioFiles is the project's files at the edit: project, then later.
func (sc sumScenario) files() map[string]string {
	out := map[string]string{}
	for name, content := range sc.project {
		if name != "go.mod" {
			out[name] = content
		}
	}
	for name, content := range sc.later {
		if content == "" {
			delete(out, name)
		} else {
			out[name] = content
		}
	}
	return out
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func sumTestAdapter(t *testing.T, proxy string) *Adapter {
	home := t.TempDir()
	return New(Options{Env: envOf(map[string]string{
		"GOPROXY": proxy, "GOSUMDB": "off", "HOME": home, "GOPATH": filepath.Join(home, "gopath"),
		"GOMODCACHE": filepath.Join(home, "modcache"),
	})})
}

// gugetEdit applies sc's edit to the project in dir and returns the update.
func gugetEdit(t *testing.T, a *Adapter, sc sumScenario, dir string) ecosystem.Update {
	t.Helper()
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
	if len(warnings) > 0 || len(projects) != 1 {
		t.Fatalf("Load: %v %v", projects, warnings)
	}
	return sc.edit(t, a, projects[0])
}

func readTestdata(t *testing.T, dir, name string) (string, bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if os.IsNotExist(err) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data), true
}

// TestGoSumScenarios replays what go mod tidy (go 1.27.5) recorded for each
// scenario (gosum_oracle_integration_test.go): guget's go.mod and go.sum must
// be byte-identical, or guget must refuse with the scenario's why.
func TestGoSumScenarios(t *testing.T) {
	srv := httptest.NewServer(sumProxy{modules: sumUniverse()})
	t.Cleanup(srv.Close)
	for _, sc := range sumScenarios {
		t.Run(sc.name, func(t *testing.T) {
			rec := filepath.Join("testdata", "gosum", sc.name)
			beforeMod, ok := readTestdata(t, rec, "before.mod")
			if !ok {
				t.Skip("not recorded; run the oracle with GUGET_ORACLE_RECORD=1")
			}
			beforeSum, _ := readTestdata(t, rec, "before.sum")
			tidyMod, _ := readTestdata(t, rec, "tidy.mod")
			tidySum, _ := readTestdata(t, rec, "tidy.sum")
			tidyErr, failed := readTestdata(t, rec, "tidy-error.txt")

			dir := t.TempDir()
			writeFiles(t, dir, sc.files())
			writeFiles(t, dir, map[string]string{"go.mod": beforeMod, "go.sum": beforeSum})
			a := sumTestAdapter(t, srv.URL)
			up := gugetEdit(t, a, sc, dir)
			var gugetMod string
			for _, c := range up.Changes {
				if filepath.Base(c.Path) == "go.mod" {
					gugetMod = string(c.After)
				}
			}
			if recorded, _ := readTestdata(t, rec, "guget.mod"); recorded != gugetMod {
				t.Fatalf("guget's go.mod edit is not the one recorded:\n%s\nrecorded:\n%s", gugetMod, recorded)
			}
			getMod, _ := readTestdata(t, rec, "goget.mod")
			getSum, _ := readTestdata(t, rec, "goget.sum")
			getErr, getFailed := readTestdata(t, rec, "goget-error.txt")
			if sc.goget != "" && getMod == "" {
				t.Fatal("go get not recorded; run the oracle with GUGET_ORACLE_RECORD=1")
			}
			var settled ecosystem.Settled
			change, _, ok, why, err := a.WriteLock(ecosystem.WithSettled(context.Background(), &settled), filepath.Join(dir, "go.sum"), up.Changes, up.Lock)
			if err != nil {
				t.Fatal(err)
			}
			if sc.why != "" {
				if ok || why != sc.why {
					t.Fatalf("WriteLock = ok %v, why %q; want refusal %q", ok, why, sc.why)
				}
				if !failed && tidyMod == gugetMod && !strings.HasPrefix(sc.why, "go.mod says go") && sc.goget == "" {
					t.Fatalf("go mod tidy left go.mod as guget wrote it, yet guget refused: %s", why)
				}
				if sc.goget != "" && !getFailed && getMod == gugetMod && tidyMod == gugetMod {
					t.Fatalf("go get %s and go mod tidy write go.mod as guget did, yet guget refused: %s", sc.goget, why)
				}
				return
			}
			if !ok {
				t.Fatalf("WriteLock refused: %s", why)
			}
			if failed || getFailed {
				t.Fatalf("the go command failed, yet the scenario expects a write:\n%s%s", tidyErr, getErr)
			}
			mod, sum := gugetMod, beforeSum
			if settled.Change.Path != "" {
				if mod = string(settled.Change.After); string(settled.Change.Before) != beforeMod {
					t.Errorf("the rewritten go.mod starts from:\n%s", settled.Change.Before)
				}
			}
			if change.Path != "" {
				sum = string(change.After)
			}
			same := func(what, name, got, want string) {
				if got != want {
					t.Errorf("%s is not %s's:\n%q\nwant:\n%q", name, what, got, want)
				}
			}
			if !sc.replayed {
				same("go mod tidy", "go.sum", sum, tidySum)
			}
			if sc.goget == "" {
				same("go mod tidy", "go.mod", mod, tidyMod)
			} else {
				// go get lays go.mod out before tidy does, which can place a
				// line elsewhere than tidy alone would.
				same("go get "+sc.goget, "go.mod", mod, getMod)
				same("go get "+sc.goget, "go.sum", sum, getSum)
			}
		})
	}
}

func TestWriteLockNeverCreatesGoSum(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"go.mod": gomodFile("example.com/m", "1.22")})
	a := sumTestAdapter(t, "off")
	change, held, ok, why, err := a.WriteLock(context.Background(), filepath.Join(dir, "go.sum"), nil, nil)
	if err != nil || ok || why != "" || change.Path != "" || held != nil {
		t.Fatalf("WriteLock = %v %v %v %q %v; want nothing", change, held, ok, why, err)
	}
	if a.WritesLock(filepath.Join(dir, "go.work.sum")) {
		t.Fatal("WritesLock(go.work.sum) = true")
	}
}
