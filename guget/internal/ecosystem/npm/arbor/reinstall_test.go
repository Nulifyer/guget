package arbor

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// lint is a linter with a plugin and a parser that peer on it, as eslint's
// TypeScript packages do. The plugin brings in utils, which peers on the
// linter too: its old entry is what npm refuses. http and solo have a newer
// version in range at stage 1, which nothing asks for.
var lint = []fakePackage{
	pkg("lint", v("7.0.0", 0), v("8.0.0", 0).with("ms", "^1.0.0", "old", "^1.0.0"), v("10.0.0", 0).with("ms", "^1.0.0")),
	pkg("a-plugin", v("6.0.0", 0).peers("lint", "^8.0.0", "a-parser", "^6.0.0").with("ms", "^1.0.0", "utils", "^6.0.0"), v("8.0.0", 0).peers("lint", "^8.5.0 || ^10.0.0", "a-parser", "^8.0.0").with("ms", "^1.0.0", "utils", "^8.0.0")),
	pkg("a-parser", v("6.0.0", 0).peers("lint", "^8.0.0"), v("8.0.0", 0).peers("lint", "^8.5.0 || ^10.0.0")),
	pkg("hooks", v("4.0.0", 0).peers("lint", "^8.0.0"), v("7.0.0", 0).peers("lint", "^8.0.0 || ^10.0.0")),
	pkg("utils", v("6.0.0", 0).peers("lint", "^8.0.0"), v("8.0.0", 0).peers("lint", "^8.5.0 || ^10.0.0")),
	pkg("old", v("1.0.0", 0)),
	pkg("ms", v("1.0.0", 0), v("1.1.0", 1)),
	pkg("http", v("1.0.0", 0).with("ms", "^1.0.0"), v("1.1.0", 1).with("ms", "^1.0.0")),
	pkg("solo", v("1.0.0", 0).with("ms", "^1.0.0"), v("1.1.0", 1)),
}

const (
	lintBefore = `"devDependencies":{"a-parser":"^6.0.0","a-plugin":"^6.0.0","hooks":"^4.0.0","lint":"^8.0.0"}`
	lintAfter  = `"devDependencies":{"a-parser":"^8.0.0","a-plugin":"^8.0.0","hooks":"^7.0.0","lint":"^10.0.0"}`
	// hooks 4 needs lint 8.
	lintStuck = `"devDependencies":{"a-parser":"^8.0.0","a-plugin":"^8.0.0","hooks":"^4.0.0","lint":"^10.0.0"}`
)

// reinstallScenarios are edits npm refuses over the old lockfile.
var reinstallScenarios = []scenario{
	{
		name:      "reinstall-peers-that-move-together",
		registry:  lint,
		pkg:       `{"name":"app","version":"1.0.0","dependencies":{"http":"^1.0.0"},` + lintBefore + `}`,
		after:     `{"name":"app","version":"1.0.0","dependencies":{"http":"^1.0.0"},` + lintAfter + `}`,
		reinstall: map[string][]string{"": {"a-parser", "a-plugin", "hooks", "lint"}},
	},
	{
		// The root's own lint keeps the member's in its node_modules.
		name:     "reinstall-in-a-workspace",
		registry: lint,
		pkg:      `{"name":"app","version":"1.0.0","workspaces":["w","x"],"dependencies":{"http":"^1.0.0","lint":"^7.0.0"}}`,
		workspaces: map[string]string{
			"w": `{"name":"w","version":"1.0.0",` + lintBefore + `}`,
			"x": `{"name":"x","version":"1.0.0","dependencies":{"solo":"^1.0.0"}}`,
		},
		after:          `{"name":"app","version":"1.0.0","workspaces":["w","x"],"dependencies":{"http":"^1.0.0","lint":"^7.0.0"}}`,
		afterWorkspace: map[string]string{"w": `{"name":"w","version":"1.0.0",` + lintAfter + `}`},
		reinstall:      map[string][]string{"w": {"a-parser", "a-plugin", "hooks", "lint"}},
	},
	{
		name:     "reinstall-in-the-root-and-a-workspace",
		registry: lint,
		pkg:      `{"name":"app","version":"1.0.0","workspaces":["w","x"],"dependencies":{"http":"^1.0.0"},` + lintBefore + `}`,
		workspaces: map[string]string{
			"w": `{"name":"w","version":"1.0.0",` + lintBefore + `}`,
			"x": `{"name":"x","version":"1.0.0","dependencies":{"solo":"^1.0.0"}}`,
		},
		after:          `{"name":"app","version":"1.0.0","workspaces":["w","x"],"dependencies":{"http":"^1.0.0"},` + lintAfter + `}`,
		afterWorkspace: map[string]string{"w": `{"name":"w","version":"1.0.0",` + lintAfter + `}`},
		reinstall: map[string][]string{
			"":  {"a-parser", "a-plugin", "hooks", "lint"},
			"w": {"a-parser", "a-plugin", "hooks", "lint"},
		},
	},
	{
		// x keeps the versions that w and the root leave.
		name:     "reinstall-refused-while-a-workspace-keeps-them",
		registry: lint,
		pkg:      `{"name":"app","version":"1.0.0","workspaces":["w","x"],"dependencies":{"http":"^1.0.0"},` + lintBefore + `}`,
		workspaces: map[string]string{
			"w": `{"name":"w","version":"1.0.0",` + lintBefore + `}`,
			"x": `{"name":"x","version":"1.0.0","dependencies":{"solo":"^1.0.0"},` + lintBefore + `}`,
		},
		after:          `{"name":"app","version":"1.0.0","workspaces":["w","x"],"dependencies":{"http":"^1.0.0"},` + lintAfter + `}`,
		afterWorkspace: map[string]string{"w": `{"name":"w","version":"1.0.0",` + lintAfter + `}`},
		reinstall: map[string][]string{
			"":  {"a-parser", "a-plugin", "hooks", "lint"},
			"w": {"a-parser", "a-plugin", "hooks", "lint"},
		},
	},
	{
		// The new versions do not work together either.
		name:      "reinstall-refused-again",
		registry:  lint,
		pkg:       `{"name":"app","version":"1.0.0",` + lintBefore + `}`,
		after:     `{"name":"app","version":"1.0.0",` + lintStuck + `}`,
		reinstall: map[string][]string{"": {"a-parser", "a-plugin", "lint"}},
	},
}

func init() {
	scenarios = append(scenarios, reinstallScenarios...)
	// npm takes the linter alone over the old lockfile, with a warning
	// (ERESOLVE overriding peer dependency), so nothing is uninstalled.
	scenarios = append(scenarios, scenario{
		name:     "peers-overridden-over-the-old-lockfile",
		registry: lint,
		pkg:      `{"name":"app","version":"1.0.0",` + lintBefore + `}`,
		after:    `{"name":"app","version":"1.0.0","devDependencies":{"a-parser":"^6.0.0","a-plugin":"^6.0.0","hooks":"^4.0.0","lint":"^10.0.0"}}`,
	})
}

// Reinstall writes what npm uninstall of the moved dependencies and npm
// install of the edited manifests write, where npm install alone is refused.
func TestReinstallMatchesNpm(t *testing.T) {
	for _, sc := range scenarios {
		if sc.reinstall == nil {
			continue
		}
		t.Run(sc.name, func(t *testing.T) {
			reg := newFakeRegistry("http://registry.test/", sc.registry...)
			reg.stage = 1
			f := DetectFormat([]byte(sc.after))
			tree := loadScenario(t, sc, "lock0.json", sc.after, sc.afterWorkspace)
			if _, err := Build(context.Background(), reg, tree, Request{}, f); !errors.Is(err, ErrPeerConflict) {
				t.Fatalf("Build over the old lockfile: %v; npm refuses it", err)
			}
			data, err := os.ReadFile(filepath.Join("testdata", sc.name, "lock0.json"))
			if err != nil {
				t.Fatal(err)
			}
			lock, err := ParseObject(data)
			if err != nil {
				t.Fatal(err)
			}
			res, names, err := Reinstall(context.Background(), reg, lock, loader(t, sc), Request{}, f)
			if _, statErr := os.Stat(filepath.Join("testdata", sc.name, "error.txt")); statErr == nil {
				if !errors.Is(err, ErrPeerConflict) {
					t.Fatalf("err = %v; npm refuses it again", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			for _, dir := range slices.Sorted(maps.Keys(sc.reinstall)) {
				want = append(want, sc.reinstall[dir]...)
			}
			slices.Sort(want)
			slices.Sort(names)
			if !slices.Equal(names, slices.Compact(want)) {
				t.Errorf("uninstalled %v, want %v", names, want)
			}
			npm, _ := os.ReadFile(filepath.Join("testdata", sc.name, "lock1.json"))
			if string(res.Lockfile) != string(npm) {
				t.Errorf("differs from npm:\n%s", lineDiff(string(npm), string(res.Lockfile)))
			}
		})
	}
}

// loader loads a lockfile with sc's edited manifests.
func loader(t *testing.T, sc scenario) func(*Object) (*Tree, error) {
	return func(lock *Object) (*Tree, error) {
		parse := func(text string) *Object {
			o, err := ParseObject([]byte(text))
			if err != nil {
				t.Fatal(err)
			}
			return o
		}
		var ws []Workspace
		for _, dir := range sc.workspaceDirs() {
			text := sc.workspaces[dir]
			if after, ok := sc.afterWorkspace[dir]; ok {
				text = after
			}
			ws = append(ws, Workspace{Dir: dir, Pkg: parse(text)})
		}
		return Load(lock, parse(sc.after), ws)
	}
}
