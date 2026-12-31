package pypi

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// poetryFakeSource makes the fake index the project's primary Poetry source.
const poetryFakeSource = "\n[[tool.poetry.source]]\nname = \"fake\"\nurl = \"" + fixedIndexURL + "simple/\"\npriority = \"primary\"\n"

func poetryDeps(deps ...string) string {
	s := lockDemo + "dependencies = ["
	for i, d := range deps {
		if i > 0 {
			s += ", "
		}
		s += "\"" + d + "\""
	}
	return s + "]\n" + poetryFakeSource
}

func poetryScenarios() []lockScenario {
	b := lockBase()
	newer := stage1(b, map[string][]lockRelease{
		"idna":      {{version: "3.8", day: 70}},
		"certifi":   {{version: "2024.6.2", day: 72}, {version: "2024.7.4", yanked: true, day: 73}, {version: "2025.1.0rc1", day: 74}},
		"rich":      {{version: "14.0.0", requires: []string{"markdown-it-py>=2.2.0", "pygments<3.0.0,>=2.13.0"}}},
		"urllib3":   {{version: "2.2.2", python: ">=3.8", sdist: true, day: 71}},
		"mdurl":     {{version: "0.1.3", python: ">=3.7"}},
		"colorama":  {{version: "0.4.7", wheels: []string{"py2.py3-none-any"}, sdist: true}},
		"packaging": {{version: "24.1"}},
	})
	// A new wheel for a version already locked.
	newer["iniconfig"] = []lockRelease{{version: "2.0.0", wheels: []string{"py3-none-any", "py2-none-any"}}}
	two := []map[string][]lockRelease{b, newer}
	dev := "\n[tool.poetry.group.dev.dependencies]\npytest = \">=8\"\n"
	legacy := "[tool.poetry]\nname = \"demo\"\nversion = \"0.1.0\"\ndescription = \"\"\nauthors = []\npackage-mode = false\n\n[tool.poetry.dependencies]\npython = \"^3.9\"\nrich = \"^13.7\"\nrequests = {version = \">=2\", extras = [\"socks\"]}\n" + poetryFakeSource
	return append([]lockScenario{
		{name: "move inside range", stages: two, manifest: poetryDeps("certifi>=2024,<2025", "requests>=2"),
			moves: []ecosystem.LockMove{{Name: "certifi", Version: "2024.6.2", Refresh: true}}},
		{name: "transitive move", stages: two, manifest: poetryDeps("requests>=2") + dev,
			moves: []ecosystem.LockMove{{Name: "certifi", Version: "2024.6.2", Refresh: true}}},
		{name: "move to a new python range", stages: two, manifest: poetryDeps("requests>=2"),
			moves: []ecosystem.LockMove{{Name: "idna", Version: "3.8", Refresh: true}}},
		{name: "two moves", stages: two, manifest: poetryDeps("requests>=2", "rich>=13") + dev,
			moves: []ecosystem.LockMove{{Name: "urllib3", Version: "2.2.2", Refresh: true}, {Name: "packaging", Version: "24.1", Refresh: true}}},
		{name: "move that changes requirements", stages: two, manifest: poetryDeps("rich>=13"),
			moves:  []ecosystem.LockMove{{Name: "rich", Version: "14.0.0", Refresh: true}},
			refuse: "rich 14.0.0 requires other packages than 13.7.1: typing-extensions is no longer required"},
		{name: "manifest edit past range", stages: two, manifest: poetryDeps("idna>=3.6,<3.8", "rich>=13"), after: poetryDeps("idna>=3.8,<4", "rich>=13"),
			moves: []ecosystem.LockMove{{Name: "idna", Version: "3.8"}}},
		{name: "manifest edit the lock already meets", stages: two, manifest: poetryDeps("rich>=13.7.0"), after: poetryDeps("rich>=13.7.1"),
			moves: []ecosystem.LockMove{{Name: "rich", Version: "13.7.1"}}},
		{name: "add a leaf dependency", stages: two, manifest: poetryDeps("rich>=13"), after: poetryDeps("rich>=13", "certifi>=2024"),
			moves: []ecosystem.LockMove{{Name: "certifi", Version: "2024.6.2"}}},
		{name: "add to a dev group", stages: two, manifest: poetryDeps("rich>=13") + "\n[tool.poetry.group.dev.dependencies]\nmdurl = \">=0.1\"\n",
			after: poetryDeps("rich>=13") + "\n[tool.poetry.group.dev.dependencies]\nmdurl = \">=0.1\"\npackaging = \">=23\"\n",
			moves: []ecosystem.LockMove{{Name: "packaging", Version: "24.1"}}},
		{name: "add with dependencies", stages: two, manifest: poetryDeps("certifi"), after: poetryDeps("certifi", "click"),
			refuse: "poetry.lock needs a full resolution: click requires other packages: colorama is not locked"},
		{name: "remove a dependency", stages: two, manifest: poetryDeps("click", "rich>=13"), after: poetryDeps("rich>=13")},
		{name: "remove the last dependency", stages: two, manifest: poetryDeps("packaging>=23"), after: poetryDeps()},
		{name: "add to a project of none", stages: two, manifest: poetryDeps(), after: poetryDeps("packaging>=23"),
			moves: []ecosystem.LockMove{{Name: "packaging", Version: "24.1"}}},
		{name: "remove a shared dependency", stages: two, manifest: poetryDeps("click", "rich>=13") + dev, after: poetryDeps("rich>=13") + dev,
			refuse: "poetry.lock needs a full resolution: colorama is also required elsewhere"},
		{name: "legacy tool.poetry project", stages: two, manifest: legacy,
			moves: []ecosystem.LockMove{{Name: "certifi", Version: "2024.6.2", Refresh: true}}},
		{name: "caret python and a new requires-python", stages: two, manifest: legacy,
			moves: []ecosystem.LockMove{{Name: "mdurl", Version: "0.1.3", Refresh: true}}},
	}, slices.Concat(pickScenarios("poetry", poetryDeps), staleScenarios("poetry", poetryDeps), poetryShapes(poetryFakeSource, poetryDeps))...)
}

// TestPoetryLockScenarios replays each recorded Poetry run.
func TestPoetryLockScenarios(t *testing.T) {
	for _, sc := range poetryScenarios() {
		t.Run(sc.name, func(t *testing.T) { replayFixedScenario(t, "poetry", "poetry.lock", sc) })
	}
}

// replayFixedScenario is replayLockScenario for an index at
// fixedIndexURL.
func replayFixedScenario(t *testing.T, tool, lockName string, sc lockScenario) {
	golden := lockGolden(tool, sc.name)
	lock0, err := os.ReadFile(filepath.Join(golden, "lock0"))
	if err != nil {
		t.Skipf("not recorded: %v", err)
	}
	want, _ := os.ReadFile(filepath.Join(golden, "lock1"))
	toolErr, _ := os.ReadFile(filepath.Join(golden, "error.txt"))
	replayFixedLock(t, lockName, sc, lock0, want, toolErr)
}

// replayFixedLock writes lockName from lock0 as sc's edit would and
// checks it against want, or against sc.refuse.
func replayFixedLock(t *testing.T, lockName string, sc lockScenario, lock0, want, toolErr []byte) {
	change, held, ok, why, err := writeLockScenario(t, lockName, sc, lock0)
	if sc.refuse != "" {
		if ok || why != sc.refuse {
			t.Fatalf("ok=%v why=%q err=%v, want refusal %q", ok, why, err, sc.refuse)
		}
		return
	}
	if err != nil || !ok {
		t.Fatalf("ok=%v why=%q err=%v (tool: %s)", ok, why, err, toolErr)
	}
	if len(want) == 0 {
		t.Fatalf("the tool refused but guget wrote: %s", toolErr)
	}
	got := lock0
	if change.Path != "" {
		got = change.After
	}
	want = []byte(rangedHash(t, lockName, sc, string(want)))
	if string(got) != string(want) {
		t.Errorf("held %v\n%s", held, lineDiff(string(want), string(got)))
	}
}

// writeLockScenario is WriteLock's answer for sc's edit of a project locked
// as lock0.
func writeLockScenario(t *testing.T, lockName string, sc lockScenario, lock0 []byte) (edit.Change, []string, bool, string, error) {
	t.Helper()
	x := &lockIndex{stages: sc.stages[len(sc.stages)-1:]}
	client := lockClient(t, x)
	dir := filepath.Join(t.TempDir(), "demo")
	input := sc.input
	if input == "" {
		input = "pyproject.toml"
	}
	manifest := filepath.Join(dir, input)
	putFile(t, manifest, sc.manifest)
	lockfile := filepath.Join(dir, lockName)
	putFile(t, lockfile, string(lock0))
	index := fixedIndexURL + "simple/"
	if fromPyPI(sc.manifest) {
		index = DefaultIndex
	}
	a := New(Options{HTTP: client, Index: index, Env: func(string) string { return "" },
		Home: filepath.Join(dir, "..", "home"), SystemConfigDir: filepath.Join(dir, "..", "etc"), GOOS: "linux"})
	projects, warnings := a.Load(dir, []string{manifest})
	if len(warnings) > 0 || len(projects) != 1 {
		t.Fatalf("load: %v %d", warnings, len(projects))
	}
	var changes []edit.Change
	if sc.after != "" {
		c, err := edit.NewChange(manifest, []byte(sc.manifest), []byte(sc.after))
		if err != nil {
			t.Fatal(err)
		}
		changes = append(changes, c)
	}
	return a.WriteLock(context.Background(), lockfile, changes, sc.moves)
}
