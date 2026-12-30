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
	if tool != "pip-tools" { // pip-compile moves a package only after an edit
		out = append(out, lockScenario{name: "stale entry caps a refreshed package", manifest: deps("app>=1", "cap>=1"),
			moves: []ecosystem.LockMove{{Name: "app", Version: "2.0", Refresh: true}}})
	}
	for i := range out {
		out[i].stages = []map[string][]lockRelease{old, now}
		// pip-compile drops only a pin the conflict names, never cap's.
		if tool == "pip-tools" && (i == 5 || i == 6) {
			out[i].refuse = "app 2.0 requires other packages than 1.0"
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

func TestRebuiltEntriesAreLogged(t *testing.T) {
	const name = "stale companions of one edit"
	find := func(scs []lockScenario, name string) lockScenario {
		i := slices.IndexFunc(scs, func(sc lockScenario) bool { return sc.name == name })
		if i < 0 {
			t.Fatalf("no scenario %q", name)
		}
		return scs[i]
	}
	for _, tc := range []struct {
		lock   string
		replay func(t *testing.T)
	}{
		{"uv.lock", func(t *testing.T) { replayLockScenario(t, "uv", "uv.lock", find(uvScenarios(), name)) }},
		{"poetry.lock", func(t *testing.T) { replayFixedScenario(t, "poetry", "poetry.lock", find(poetryScenarios(), name)) }},
		{"pdm.lock", func(t *testing.T) { replayFixedScenario(t, "pdm", "pdm.lock", find(pdmScenarios(), name)) }},
		{"requirements.txt", func(t *testing.T) {
			replayFixedScenario(t, "pip-tools", "requirements.txt", find(pipScenarios(), "pip-compile "+name))
		}},
	} {
		t.Run(tc.lock, func(t *testing.T) {
			saved := logging.Current()
			t.Cleanup(func() { logging.Restore(saved) })
			var log strings.Builder
			logging.SetOutput(&log)
			logging.SetLevel(logging.LevelInfo)
			logging.SetColor(false)
			tc.replay(t)
			if line := tc.lock + ": old entries removed to resolve: compa, compb\n"; strings.Count(log.String(), line) != 1 {
				t.Errorf("want the line once:\n%s", log.String())
			}
		})
	}
}
