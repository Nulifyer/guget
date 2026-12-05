package gomod

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// A requirement on a compatible version gets +incompatible majors as its
// latest only when the module's newest compatible version has no go.mod,
// as `go get -u` and `go list -m -u` decide (golang.org/issue/34165).
// A requirement already on +incompatible keeps following them.
func TestAssessIncompatibleLatestFollowsTheGoCommand(t *testing.T) {
	modules := map[string]fakeModule{
		// The author added a go.mod at v1: +incompatible tags are history.
		"example.com/moved": {
			list: []string{"v1.0.0", "v1.1.0", "v2.0.0+incompatible", "v3.0.0+incompatible"},
			mods: map[string]string{"v1.1.0": modWith("example.com/moved", "")},
		},
		// No go.mod anywhere: the proxy serves the go command's stand-in.
		"example.com/legacy": {
			list: []string{"v1.0.0", "v1.1.0", "v2.0.0+incompatible", "v3.0.0+incompatible"},
			mods: map[string]string{"v1.1.0": "module example.com/legacy\n"},
		},
		"example.com/onincompat": {
			list: []string{"v1.0.0", "v2.0.0+incompatible", "v3.0.0+incompatible"},
			mods: map[string]string{"v1.0.0": modWith("example.com/onincompat", "")},
		},
	}
	_, srv := newFakeProxy(t, modules)
	dir := writeTree(t, map[string]string{"go.mod": `module example.com/app

go 1.22

require (
	example.com/moved v1.0.0
	example.com/legacy v1.0.0
	example.com/onincompat v2.0.0+incompatible
)
`})
	a := New(Options{HTTP: mirror(srv), Env: envOf(nil)})
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
	if len(warnings) != 0 {
		t.Fatal(warnings)
	}
	results := ecosystem.AssessAll(context.Background(), a, projects)[0]
	want := map[string]struct{ u, a string }{
		"example.com/moved":  {"v1.1.0", "v1.1.0"},
		"example.com/legacy": {"v1.1.0", "v3.0.0+incompatible"},
		// u keeps the requirement's major; a follows go get -u.
		"example.com/onincompat": {"v2.0.0+incompatible", "v3.0.0+incompatible"},
	}
	for j, dep := range projects[0].Dependencies {
		r := results[j]
		if r.Err != "" {
			t.Errorf("%s: %s", dep.Name, r.Err)
			continue
		}
		w := want[dep.Name]
		if got := wantedFor(dep.Resolved, r); got != w.u {
			t.Errorf("%s %s: u = %s, want %s", dep.Name, dep.Resolved, got, w.u)
		}
		if got := latestFor(dep.Resolved, r); got != w.a {
			t.Errorf("%s %s: a = %s, want %s", dep.Name, dep.Resolved, got, w.a)
		}
	}
}
