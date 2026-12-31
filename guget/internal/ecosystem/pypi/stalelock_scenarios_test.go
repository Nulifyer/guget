package pypi

import (
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
)

// staleScenarios are edits that old entries of the lockfile conflict with,
// which the tool named resolves again. deps writes its manifest.
func staleScenarios(tool string, deps func(deps ...string) string) []lockScenario {
	r := func(version string, requires ...string) lockRelease {
		return lockRelease{version: version, requires: requires}
	}
	win := `; sys_platform == "win32"`
	old := map[string][]lockRelease{
		"app": {r("1.0", "lib>=1")}, "lib": {r("1.0")},
		"free": {r("1.0", "shared")}, "shared": {r("1.0"), r("1.5"), r("2.0")},
		"cap": {r("1.0", "lib<2")}, "top": {r("1.0", "mid>=1")}, "mid": {r("1.0", "lib<2")},
		"left": {r("1.0", "compa>=1")}, "right": {r("1.0", "compb>=1")},
		"compa": {r("1.0", "compb<2")}, "compb": {r("1.0", "compa<2")},
		"wapp": {r("1.0", "lib>=1"+win)},
	}
	now := stage1(old, map[string][]lockRelease{
		"app": {r("2.0", "lib>=2")}, "lib": {r("2.0"), r("2.1")},
		"free": {r("2.0", "shared<2")},
		"cap":  {r("1.1", "lib<3")}, "mid": {r("1.1", "lib<3")},
		"left": {r("2.0", "compa>=2")}, "right": {r("2.0", "compb>=2")},
		"compa": {r("2.0", "compb>=2")}, "compb": {r("2.0", "compa>=2")},
		"wapp": {r("2.0", "lib>=2"+win)},
		"newp": {r("1.0", "lib>=2")},
	})
	// What real packages have: aws moves core past its old entry, which
	// move caps with a pre-release bound. core splits what it requires by
	// Python, back merges it again, and extra changes an extra nobody asks for.
	py := func(v, python string, requires ...string) lockRelease {
		return lockRelease{version: v, python: python, requires: requires}
	}
	const before38, from38 = `; python_version < "3.8"`, `; python_version >= "3.8"`
	shapes := map[string][]lockRelease{
		"bound": {r("1.0", "core<1.1,>=1.0", "move>=1")}, "move": {r("1.0", "core<2.0a.0,>=1.0")},
		"core":  {r("1.0")},
		"split": {r("1.0", "half<1.1,>=1.0")}, "half": {r("1.0", "util<2,>=1.0")}, "util": {r("1.0")},
		"back": {r("1.0", "whole<1.1,>=1.0")}, "whole": {r("1.0", "util<1; python_version < '3.8'", "util<2,>=1.0; python_version >= '3.8'")},
		"extra":  {r("1.0", "lib>=1", `kit[fast]<1.1,>=1.0; extra == "fast"`)},
		"asks":   {r("1.0", "lib>=1")},
		"ranged": {r("1.0", "old>=1")}, "old": {py("1.0", ">= 2.7, !=3.0.*, !=3.1.*")},
		"early": {r("1.0", "beta<1.1,>=1.0", "keep>=1")}, "keep": {r("1.0", "beta<2.0a.0,>=1.0")}, "beta": {r("1.0")},
		"alpha": {r("1.0a1")},
		"host":  {r("1.0", "pinned<2.0", "side>=1.0")}, "pinned": {py("1.0", ">=3.8")}, "side": {r("1.0")}, "plain": {r("1.0")},
		"ant": {r("1.0", "bee")}, "bee": {r("1.0")}, "fox": {r("1.0", "bee")},
	}
	newShapes := stage1(shapes, map[string][]lockRelease{
		"bound": {r("2.0", "core<1.6,>=1.5", "move<3.0.0dev,>=1")}, "core": {r("1.5")},
		"split": {r("2.0", "half<1.6,>=1.5")}, "half": {r("1.5", "util<2,>=1.0"+before38, "util<3,>=1.0"+from38)},
		"back": {r("2.0", "whole<1.6,>=1.5")}, "whole": {r("1.5", "util<3,>=1.0")},
		"extra": {r("2.0", "lib>=2", `kit[fast]<2.0a.0,>=1.5; extra == "fast"`, `pinned==0.19; extra == "fast"`)},
		"asks":  {r("2.0", "lib>=2.0a1")},
		"early": {r("2.0", "beta<1.7,>=1.5", "keep>=1")}, "beta": {r("1.5"), r("1.6a1")},
		"ranged": {r("2.0", "old>=2")},
		"host":   {r("2.0", "pinned>=2.0", "side>=2.0")}, "pinned": {py("2.0", ">=3.8")}, "side": {r("2.0")},
		"ant": {r("2.0")}, "newant": {r("1.0", "ant>=2.0")},
		"old": {py("2.0", ">=2.7, !=3.0.*, !=3.1.*"), py("2.1", ">=3.14")},
	})
	for name, list := range shapes {
		old[name] = list
	}
	for name, list := range newShapes {
		now[name] = list
	}
	pick := func(name string) []ecosystem.LockMove {
		return []ecosystem.LockMove{{Name: name, Version: "2.0", Picked: "pyproject.toml"}}
	}
	out := []lockScenario{
		{name: "stale entry below a new range", manifest: deps("app==1.0"), after: deps("app==2.0"),
			moves: []ecosystem.LockMove{{Name: "app", Version: "2.0"}}},
		{name: "stale entry above a new range", manifest: deps("free==1.0"), after: deps("free==2.0"),
			moves: []ecosystem.LockMove{{Name: "free", Version: "2.0"}}},
		{name: "stale entry under a marker", manifest: deps("wapp==1.0"), after: deps("wapp==2.0"),
			moves: []ecosystem.LockMove{{Name: "wapp", Version: "2.0"}}},
		{name: "stale companions of two edits", manifest: deps("left==1.0", "right==1.0"), after: deps("left==2.0", "right==2.0"),
			moves: []ecosystem.LockMove{{Name: "left", Version: "2.0"}, {Name: "right", Version: "2.0"}}},
		{name: "stale companions of one edit", manifest: deps("left>=1", "right>=1"), after: deps("left>=2.0", "right>=1"), moves: pick("left")},
		{name: "stale declared package caps another", manifest: deps("app>=1", "cap>=1"), after: deps("app>=2.0", "cap>=1"), moves: pick("app")},
		{name: "stale transitive package caps another", manifest: deps("app>=1", "top>=1"), after: deps("app>=2.0", "top>=1"), moves: pick("app")},
		{name: "stale entry below an added range", manifest: deps("app>=1"), after: deps("app>=1", "newp>=1.0"),
			moves: []ecosystem.LockMove{{Name: "newp", Version: "1.0"}}},
	}
	for _, sc := range []struct{ name, app string }{
		{"stale entry under a pre-release bound", "bound"},
		{"stale entry that splits a requirement by python", "split"},
		{"stale entry that merges a requirement", "back"},
		{"stale entry of a package with extras", "extra"},
		{"stale entry of a package that asks for a pre-release", "asks"},
		{"stale entry with a python range", "ranged"},
	} {
		out = append(out, lockScenario{name: sc.name, manifest: deps(sc.app + "==1.0"), after: deps(sc.app + "==2.0"),
			moves: []ecosystem.LockMove{{Name: sc.app, Version: "2.0"}}})
	}
	out = append(out,
		lockScenario{name: "stale entry with a newer pre-release", manifest: deps("early==1.0"), after: deps("early==2.0"),
			moves: []ecosystem.LockMove{{Name: "early", Version: "2.0"}}},
		lockScenario{name: "stale entry beside a locked pre-release", manifest: deps("app==1.0", "alpha==1.0a1"), after: deps("app==2.0", "alpha==1.0a1"),
			moves: []ecosystem.LockMove{{Name: "app", Version: "2.0"}}})
	if tool != "pip-tools" { // pip-compile moves a package only after an edit
		out = append(out, lockScenario{name: "stale entry caps a refreshed package", manifest: deps("app>=1", "cap>=1"),
			moves: []ecosystem.LockMove{{Name: "app", Version: "2.0", Refresh: true}}})
	}
	if tool == "pip-tools" {
		// pinned has a Requires-Python, which pip pins as well. Whether
		// pinned or plain comes first decides which pins pip-compile drops.
		for _, sc := range []struct{ name, first, second, refuse string }{
			{"stale entry with a python range listed first", "pinned>=1.0", "plain>=1.0", "host 2.0 requires other packages than 1.0: no versions fit with the old pins"},
			{"stale entry with a python range listed second", "plain>=1.0", "pinned>=1.0", ""},
		} {
			out = append(out, lockScenario{name: sc.name, manifest: deps(sc.first, sc.second, "host>=1.0"), after: deps(sc.first, sc.second, "host>=2.0"),
				moves: []ecosystem.LockMove{{Name: "host", Version: "2.0"}}, refuse: sc.refuse})
		}
	}
	if tool == "pip-tools" {
		// pip-compile names the package that first asked for another, even
		// when its version lost in the search: ant 1.0 asks for bee.
		out = append(out, lockScenario{name: "stale entry that asked for another first", manifest: deps("ant>=1.0", "fox>=1.0"), after: deps("ant>=1.0", "fox>=1.0", "newant>=1.0"),
			moves: []ecosystem.LockMove{{Name: "newant", Version: "1.0"}}})
	}
	for i := range out {
		out[i].stages = []map[string][]lockRelease{old, now}
		// pip-compile drops only a pin the conflict names, never cap's.
		if tool == "pip-tools" && (i == 5 || i == 6) {
			out[i].refuse = "app 2.0 requires other packages than 1.0: no versions fit with the old pins"
		}
		switch out[i].name {
		case "stale entry of a package that asks for a pre-release":
			if tool == "pdm" || tool == "poetry" {
				out[i].refuse = "asks 2.0 requires other packages than 1.0: lib >=2.0a1 asks for a pre-release"
			}
		case "stale entry with a newer pre-release":
			if tool == "pdm" {
				out[i].refuse = "early 2.0 requires other packages than 1.0: beta has a pre-release its range allows"
			}
		case "stale entry beside a locked pre-release":
			if tool != "pip-tools" {
				out[i].refuse = "app 2.0 requires other packages than 1.0: alpha ==1.0a1 asks for a pre-release"
			}
			if tool == "uv" {
				out[i].refuse = "alpha asks for a pre-release"
			}
		case "stale entry with a python range":
			if tool == "uv" {
				out[i].refuse = "needs a split resolution: old 2.1 needs a newer Python"
			}
		}
	}
	return out
}

func TestRebuiltEntries(t *testing.T) {
	entry := func(name, version string) string {
		return "[[package]]\nname = \"" + name + "\"\nversion = \"" + version + "\"\n\n"
	}
	before := entry("app", "1.0") + entry("gone", "1.0") + entry("lib", "1.0") + entry("same", "1.0")
	after := entry("app", "2.0") + entry("lib", "2.0") + entry("new", "1.0") + entry("same", "1.0")
	moves := []ecosystem.LockMove{{Name: "App", Version: "2.0"}}
	if got := rebuiltEntries(before, after, moves); !slices.Equal(got, []string{"lib"}) {
		t.Errorf("toml: %q", got)
	}
	if got := rebuiltEntries("app==1.0\nlib[x]==1.0 \\\n    --hash=a\n", "app==2.0\nlib[x]==2.0 \\\n    --hash=b\n", moves); !slices.Equal(got, []string{"lib"}) {
		t.Errorf("requirements: %q", got)
	}
}

// The log names old entries only when a search moved them past a conflict.
// The plain pass of uv and pip-compile moves a package along that no move
// names. In poetry.lock and pdm.lock only the edited package can, when the
// run names no move.
func TestRebuiltEntriesAreLogged(t *testing.T) {
	const stale = "stale companions of one edit"
	const moved = "old entries removed to resolve: compa, compb\n"
	uv := func(t *testing.T, sc lockScenario) { replayLockScenario(t, "uv", "uv.lock", sc) }
	fixed := func(tool, lock string) func(*testing.T, lockScenario) {
		return func(t *testing.T, sc lockScenario) { replayFixedScenario(t, tool, lock, sc) }
	}
	poetry, pdm, pip := fixed("poetry", "poetry.lock"), fixed("pdm", "pdm.lock"), fixed("pip-tools", "requirements.txt")
	for _, tc := range []struct {
		scenarios []lockScenario
		name      string
		replay    func(*testing.T, lockScenario)
		log       string // "" for no line
	}{
		{uvScenarios(), stale, uv, "uv.lock: " + moved},
		{uvScenarios(), "stale entry below a new range", uv, ""},
		{poetryScenarios(), stale, poetry, "poetry.lock: " + moved},
		{poetryScenarios(), "manifest edit past range", poetry, ""},
		{pdmScenarios(), stale, pdm, "pdm.lock: " + moved},
		{pdmScenarios(), "manifest edit past range", pdm, ""},
		{pipScenarios(), "pip-compile " + stale, pip, "requirements.txt: " + moved},
		{pipScenarios(), "pip-compile constrain a transitive package past its pin", pip, ""},
	} {
		i := slices.IndexFunc(tc.scenarios, func(sc lockScenario) bool { return sc.name == tc.name })
		if i < 0 {
			t.Fatalf("no scenario %q", tc.name)
		}
		t.Run(tc.name, func(t *testing.T) {
			saved := logging.Current()
			t.Cleanup(func() { logging.Restore(saved) })
			var log strings.Builder
			logging.SetOutput(&log)
			logging.SetLevel(logging.LevelInfo)
			logging.SetColor(false)
			sc := tc.scenarios[i]
			if tc.log == "" && sc.name == "manifest edit past range" {
				sc.moves = nil
			}
			tc.replay(t, sc)
			if tc.log == "" && strings.Contains(log.String(), "old entries") || tc.log != "" && strings.Count(log.String(), tc.log) != 1 {
				t.Errorf("want %q once:\n%s", tc.log, log.String())
			}
		})
	}
}
