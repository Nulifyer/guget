package gomod

import (
	"context"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// layouts are canonically formatted go.mod bodies (after the module and go
// lines) in the shapes the go command writes and people keep.
var layouts = []struct {
	name, body string
	// restructured is true when the go command, given a new direct
	// requirement, also moves existing ones: guget leaves them, and the
	// result is compared by requirements alone. "1.27" means only from go
	// 1.27, which keeps at most one direct and one indirect block.
	restructured string
}{
	{"direct and indirect blocks", "require (\n\tgithub.com/b/b v1.0.0\n\tgithub.com/d/d v1.0.0\n)\n\nrequire (\n\tgithub.com/i/i v1.0.0 // indirect\n\tgithub.com/j/j v1.0.0 // indirect\n)\n", ""},
	{"single lines", "require github.com/b/b v1.0.0\n\nrequire github.com/i/i v1.0.0 // indirect\n", ""},
	{"only an indirect line", "require github.com/i/i v1.0.0 // indirect\n", ""},
	{"only an indirect block", "require (\n\tgithub.com/i/i v1.0.0 // indirect\n\tgithub.com/j/j v1.0.0 // indirect\n)\n", ""},
	{"no requirements", "exclude github.com/b/b v0.9.0\n\nreplace github.com/x/x => ../x\n", ""},
	{"nothing else", "", ""},
	{"commented direct block", "// Pinned.\nrequire (\n\tgithub.com/b/b v1.0.0\n\tgithub.com/d/d v1.0.0\n)\n\nrequire github.com/i/i v1.0.0 // indirect\n", "1.27"},
	{"two direct blocks", "require (\n\tgithub.com/b/b v1.0.0\n\tgithub.com/d/d v1.0.0\n)\n\nrequire (\n\tgithub.com/f/f v1.0.0\n\tgithub.com/z/z v1.0.0\n)\n", "1.27"},
	{"lines with comments", "require (\n\tgithub.com/b/b v1.0.0 // why\n\tgithub.com/d/d v1.0.0\n)\n\nexclude github.com/b/b v0.9.0\n", "1.27"},
	{"lone mixed block", "require (\n\tgithub.com/b/b v1.0.0\n\tgithub.com/i/i v1.0.0 // indirect\n\tgithub.com/z/z v1.0.0\n)\n", "1.17"},
}

// goCommandAdd is what the go command writes when a new direct requirement
// joins f: modload's own calls into golang.org/x/mod/modfile.
func goCommandAdd(t *testing.T, data []byte, path, version string) string {
	t.Helper()
	f, err := modfile.Parse("go.mod", data, nil)
	if err != nil {
		t.Fatal(err)
	}
	var reqs []*modfile.Require
	for _, r := range f.Require {
		reqs = append(reqs, &modfile.Require{Mod: r.Mod, Indirect: r.Indirect})
	}
	reqs = append(reqs, &modfile.Require{Mod: module.Version{Path: path, Version: version}})
	switch goVersion := f.Go.Version; {
	case !separateIndirect(f):
		f.SetRequire(reqs)
	case goVersion < "1.27":
		f.SetRequireSeparateIndirect(reqs)
	default:
		f.SetRequireAtMostTwo(reqs)
	}
	f.Cleanup()
	out, err := f.Format()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// goCommandDrop is what `go mod edit -droprequire=path` writes.
func goCommandDrop(t *testing.T, data []byte, path string) string {
	t.Helper()
	f, err := modfile.Parse("go.mod", data, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.DropRequire(path); err != nil {
		t.Fatal(err)
	}
	f.SortBlocks()
	f.Cleanup()
	out, err := f.Format()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func canonical(t *testing.T, data string) bool {
	t.Helper()
	f, err := modfile.Parse("go.mod", []byte(data), nil)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := f.Format()
	return string(out) == data
}

func reqSummary(t *testing.T, data string) []string {
	t.Helper()
	f, err := modfile.Parse("go.mod", []byte(data), nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range f.Require {
		s := r.Mod.Path + " " + r.Mod.Version
		if r.Indirect {
			s += " indirect"
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// planOne returns a function that takes a plan of one change and returns
// the file it writes.
func planOne(t *testing.T) func([]edit.Change, error) string {
	return func(changes []edit.Change, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if len(changes) != 1 {
			t.Fatalf("%d changes", len(changes))
		}
		return string(changes[0].After)
	}
}

// TestAddDependencyMatchesGoCommand checks AddDependency against the
// golang.org/x/mod/modfile calls the go command makes, for every layout, go
// version, and sort position.
func TestAddDependencyMatchesGoCommand(t *testing.T) {
	a := offlineAdapter()
	for _, goVersion := range []string{"1.16", "1.21", "1.27"} {
		for _, l := range layouts {
			for _, path := range []string{"github.com/a/first", "github.com/c/middle", "github.com/zz/last"} {
				t.Run(goVersion+"/"+l.name+"/"+path, func(t *testing.T) {
					before := "module example.com/m\n\ngo " + goVersion + "\n"
					if l.body != "" {
						before += "\n" + l.body
					}
					if !canonical(t, before) {
						t.Fatalf("layout is not canonical:\n%s", before)
					}
					dir := writeTree(t, map[string]string{"go.mod": before})
					project := loadOne(t, dir, "go.mod")
					got := planOne(t)(a.AddDependency(context.Background(), nil, project, path, "v1.2.3", KindRequire))
					want := goCommandAdd(t, []byte(before), path, "v1.2.3")
					restructured := l.restructured != "" && goVersion >= l.restructured
					if restructured {
						if g, w := reqSummary(t, got), reqSummary(t, want); !reflect.DeepEqual(g, w) {
							t.Errorf("requirements:\nguget %q\ngo    %q", g, w)
						}
						return
					}
					if got != want {
						t.Errorf("--- guget\n%s--- go\n%s", got, want)
					}
				})
			}
		}
	}
}

// TestRemoveDependencyMatchesGoCommand drops each requirement of every
// layout and compares with `go mod edit -droprequire`.
func TestRemoveDependencyMatchesGoCommand(t *testing.T) {
	a := offlineAdapter()
	extra := []struct{ name, body string }{
		{"comment above a line", "require (\n\tgithub.com/b/b v1.0.0\n\t// Needed for X.\n\tgithub.com/d/d v1.0.0\n\tgithub.com/f/f v1.0.0\n)\n"},
		{"block of two with comments", "require (\n\t// First.\n\tgithub.com/b/b v1.0.0 // b\n\t// Second.\n\tgithub.com/d/d v1.0.0 // d\n)\n\nexclude github.com/b/b v0.9.0\n"},
		{"commented single line", "// Why b.\nrequire github.com/b/b v1.0.0\n\nexclude github.com/b/b v0.9.0\n"},
		// Dropping b removes its block; dropping d leaves b's block of one,
		// which go mod edit also rewrites as a line and guget leaves alone.
		{"block of one", "require (\n\tgithub.com/b/b v1.0.0\n)\n\nrequire github.com/d/d v1.0.0\n"},
		{"between other statements", "require github.com/b/b v1.0.0\n\nrequire github.com/d/d v1.0.0\n\nreplace github.com/x/x => ../x\n"},
	}
	cases := append([]struct{ name, body string }{}, extra...)
	for _, l := range layouts {
		cases = append(cases, struct{ name, body string }{l.name, l.body})
	}
	for _, c := range cases {
		before := "module example.com/m\n\ngo 1.21\n"
		if c.body != "" {
			before += "\n" + c.body
		}
		if !canonical(t, before) {
			t.Fatalf("%s is not canonical:\n%s", c.name, before)
		}
		f, _ := modfile.Parse("go.mod", []byte(before), nil)
		for _, r := range f.Require {
			t.Run(c.name+"/"+r.Mod.Path, func(t *testing.T) {
				dir := writeTree(t, map[string]string{"go.mod": before})
				project := loadOne(t, dir, "go.mod")
				got := planOne(t)(a.RemoveDependency(context.Background(), nil, project, indexOf(t, project, r.Mod.Path, 0)))
				want := goCommandDrop(t, []byte(before), r.Mod.Path)
				if c.name == "block of one" && r.Mod.Path == "github.com/d/d" {
					if g, w := reqSummary(t, got), reqSummary(t, want); !reflect.DeepEqual(g, w) {
						t.Errorf("requirements:\nguget %q\ngo    %q", g, w)
					}
					return
				}
				if got != want {
					t.Errorf("--- guget\n%s--- go mod edit\n%s", got, want)
				}
			})
		}
	}
}

func TestAddDependencyKeepsBytes(t *testing.T) {
	a := offlineAdapter()
	tests := []struct{ name, before, after string }{
		{"CRLF",
			"module m\r\n\r\ngo 1.21\r\n\r\nrequire (\r\n\tgithub.com/b/b v1.0.0\r\n)\r\n",
			"module m\r\n\r\ngo 1.21\r\n\r\nrequire (\r\n\tgithub.com/b/b v1.0.0\r\n\tgithub.com/c/middle v1.2.3\r\n)\r\n"},
		{"space indentation and alignment",
			"module m\n\ngo 1.21\n\nrequire (\n    github.com/b/b    v1.0.0\n    github.com/d/d    v1.0.0\n)\n",
			"module m\n\ngo 1.21\n\nrequire (\n    github.com/b/b    v1.0.0\n    github.com/c/middle v1.2.3\n    github.com/d/d    v1.0.0\n)\n"},
		{"unsorted block keeps its order",
			"module m\n\ngo 1.21\n\nrequire (\n\tgithub.com/z/z v1.0.0\n\tgithub.com/b/b v1.0.0\n)\n",
			"module m\n\ngo 1.21\n\nrequire (\n\tgithub.com/c/middle v1.2.3\n\tgithub.com/z/z v1.0.0\n\tgithub.com/b/b v1.0.0\n)\n"},
		{"no final newline",
			"module m\n\ngo 1.21",
			"module m\n\ngo 1.21\n\nrequire github.com/c/middle v1.2.3\n"},
		{"single line with a comment, go 1.16",
			"module m\n\ngo 1.16\n\nrequire github.com/z/z v1.0.0 // pinned\n",
			"module m\n\ngo 1.16\n\nrequire (\n\tgithub.com/c/middle v1.2.3\n\tgithub.com/z/z v1.0.0 // pinned\n)\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeTree(t, map[string]string{"go.mod": tt.before})
			got := planOne(t)(a.AddDependency(context.Background(), nil, loadOne(t, dir, "go.mod"), "github.com/c/middle", "v1.2.3", ""))
			if got != tt.after {
				t.Errorf("got\n%q\nwant\n%q", got, tt.after)
			}
		})
	}
}

func TestAddDependencyRefuses(t *testing.T) {
	a := offlineAdapter()
	dir := writeTree(t, map[string]string{
		"go.mod":  "module example.com/m\n\ngo 1.21\n\nrequire github.com/b/b v1.0.0\n\nrequire github.com/i/i v1.0.0 // indirect\n",
		"go.work": "go 1.21\n\nuse .\n",
	})
	project := loadOne(t, dir, "go.mod")
	for _, tt := range []struct{ name, path, version, kind, want string }{
		{"already required", "github.com/b/b", "v1.1.0", "", "go.mod already requires github.com/b/b v1.0.0; change its version instead"},
		{"already indirect", "github.com/i/i", "v1.1.0", "", "go.mod already requires github.com/i/i v1.0.0 // indirect; change its version instead"},
		{"other kind", "github.com/n/n", "v1.0.0", "indirect", `Go modules have one kind of requirement, "require"`},
		{"bad path", "not a path", "v1.0.0", "", "is not a module path"},
		{"bad version", "github.com/n/n", "1.0.0", "", `"1.0.0" is not a semantic version`},
		{"short version", "github.com/n/n", "v1.2", "", `"v1.2" is not a canonical version; use v1.2.0`},
		{"wrong major", "github.com/n/n", "v2.0.0", "", "a new major version is a different module path"},
		{"wrong major for /v2", "github.com/n/n/v2", "v1.0.0", "", "a new major version is a different module path"},
		{"itself", "example.com/m", "v1.0.0", "", "is this module's own path"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := a.AddDependency(context.Background(), nil, project, tt.path, tt.version, tt.kind)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
	if _, err := a.AddDependency(context.Background(), nil, ecosystem.Project{Manifest: filepath.Join(dir, "go.work")}, "github.com/n/n", "v1.0.0", ""); err == nil {
		t.Error("go.work accepted a requirement")
	}
	for _, ok := range []struct{ path, version string }{
		{"github.com/n/n", "v2.0.0+incompatible"},
		{"github.com/n/n/v3", "v3.1.0"},
		{"gopkg.in/yaml.v3", "v3.0.1"},
		{"github.com/n/n", "v0.0.0-20240102030405-abcdefabcdef"},
	} {
		if _, err := a.AddDependency(context.Background(), nil, project, ok.path, ok.version, KindRequire); err != nil {
			t.Errorf("%s %s: %v", ok.path, ok.version, err)
		}
	}
}

func TestRemoveDependencyKeepsBytes(t *testing.T) {
	a := offlineAdapter()
	before := "module m\r\n\r\ngo 1.21\r\n\r\nrequire (\r\n\tgithub.com/b/b v1.0.0 // keep\r\n\tgithub.com/d/d v1.0.0\r\n\tgithub.com/f/f v1.0.0\r\n)\r\n"
	dir := writeTree(t, map[string]string{"go.mod": before})
	project := loadOne(t, dir, "go.mod")
	got := planOne(t)(a.RemoveDependency(context.Background(), nil, project, indexOf(t, project, "github.com/d/d", 0)))
	if want := "module m\r\n\r\ngo 1.21\r\n\r\nrequire (\r\n\tgithub.com/b/b v1.0.0 // keep\r\n\tgithub.com/f/f v1.0.0\r\n)\r\n"; got != want {
		t.Errorf("got %q", got)
	}
	// Duplicate requirements all go, as with go mod edit.
	dup := "module m\n\ngo 1.21\n\nrequire github.com/b/b v1.0.0\n\nrequire (\n\tgithub.com/b/b v1.1.0\n\tgithub.com/d/d v1.0.0\n)\n"
	dir = writeTree(t, map[string]string{"go.mod": dup})
	project = loadOne(t, dir, "go.mod")
	got = planOne(t)(a.RemoveDependency(context.Background(), nil, project, indexOf(t, project, "github.com/b/b", 1)))
	if want := goCommandDrop(t, []byte(dup), "github.com/b/b"); got != want {
		t.Errorf("--- guget\n%s--- go mod edit\n%s", got, want)
	}
}

func TestRemoveDependencyRefusesWhileUsed(t *testing.T) {
	a := offlineAdapter()
	gomod := "module example.com/m\n\ngo 1.24\n\ntool github.com/t/t/cmd/gen\n\nrequire (\n\tgithub.com/a/a v1.0.0\n\tgithub.com/a/a/sub v1.0.0\n\tgithub.com/t/t v1.0.0\n\tgithub.com/u/u v1.0.0\n\tgithub.com/v/v v1.0.0\n\tgithub.com/w/w v1.0.0\n)\n"
	dir := writeTree(t, map[string]string{
		"go.mod":                  gomod,
		"main.go":                 "package main\n\nimport \"github.com/a/a/sub/pkg\"\n",
		"internal/x/x_test.go":    "package x\n\nimport (\n\t\"fmt\"\n\tu \"github.com/u/u/v\"\n)\n",
		"vendor/v/v.go":           "package v\n\nimport \"github.com/v/v\"\n",
		"testdata/v.go":           "package v\n\nimport \"github.com/v/v\"\n",
		"nested/go.mod":           "module example.com/m/nested\n",
		"nested/w.go":             "package nested\n\nimport \"github.com/w/w\"\n",
		"_skip/w.go":              "package skip\n\nimport \"github.com/w/w\"\n",
		"broken.go":               "this is not Go",
		"github.com/a/a/notes.md": "",
	})
	project := loadOne(t, dir, "go.mod")
	for path, want := range map[string]string{
		"github.com/a/a/sub": "example.com/m still uses github.com/a/a/sub (imported by main.go), so `go mod tidy` would add the requirement back; remove that use first",
		"github.com/u/u":     "imported by internal/x/x_test.go",
		"github.com/t/t":     "(tool github.com/t/t/cmd/gen)",
		"github.com/a/a":     "", // sub is its own module
		"github.com/v/v":     "", // only vendor and testdata use it
		"github.com/w/w":     "", // only another module and an ignored directory use it
	} {
		_, err := a.RemoveDependency(context.Background(), nil, project, indexOf(t, project, path, 0))
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", path, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: err = %v, want %q", path, err, want)
		}
	}
}

func TestRemoveDependencyRefusesGoWorkReplace(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"go.work":  "go 1.21\n\nuse ./m\n\nreplace github.com/x/y v1.0.0 => github.com/x/y v1.0.1\n",
		"m/go.mod": "module example.com/m\n",
	})
	project := loadOne(t, dir, "go.work")
	_, err := offlineAdapter().RemoveDependency(context.Background(), nil, project, 0)
	if err == nil || !strings.Contains(err.Error(), "go work edit -dropreplace=github.com/x/y") {
		t.Errorf("err = %v", err)
	}
}

func TestRefreshCommandsFetchUnimportedChanges(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"go.mod":  "module example.com/m\n\ngo 1.21\n\nrequire (\n\tgithub.com/a/a v1.0.0\n\tgithub.com/n/n v1.2.0\n)\n",
		"main.go": "package main\n\nimport _ \"github.com/a/a\"\n",
	})
	a := offlineAdapter()
	project := loadOne(t, dir, "go.mod")
	if project.Lockfile != "" {
		t.Fatal("fixture has a go.sum")
	}
	argv := func(changed ...string) []string {
		var idx []int
		for _, name := range changed {
			idx = append(idx, indexOf(t, project, name, 0))
		}
		commands, ok := a.refreshCommands(project, idx)
		if !ok {
			t.Fatal("no commands for a module with requirements and no go.sum yet")
		}
		var out []string
		for _, c := range commands {
			out = append(out, strings.Join(c.Argv, " ")+" "+strings.Join(c.Env, " "))
		}
		return out
	}
	if got := argv(); !reflect.DeepEqual(got, []string{"go mod tidy GOTOOLCHAIN=local"}) {
		t.Errorf("nothing changed: %q", got)
	}
	if got := argv("github.com/a/a"); !reflect.DeepEqual(got, []string{"go mod tidy GOTOOLCHAIN=local"}) {
		t.Errorf("imported: %q", got)
	}
	want := []string{"go mod tidy GOTOOLCHAIN=local", "go get github.com/n/n@v1.2.0 GOTOOLCHAIN=local GOWORK=off"}
	if got := argv("github.com/a/a", "github.com/n/n"); !reflect.DeepEqual(got, want) {
		t.Errorf("not imported: %q", got)
	}

	empty := writeTree(t, map[string]string{"go.mod": "module example.com/e\n"})
	if _, ok := a.refreshCommands(loadOne(t, empty, "go.mod"), nil); ok {
		t.Error("a module with no requirements and no go.sum has nothing to refresh")
	}
}
