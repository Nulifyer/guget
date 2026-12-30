package pypi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// poetry1Versions are the Poetry 1 releases the oracle records, each
// with the Python image it runs on and packages of its time it needs.
var poetry1Versions = []struct{ poetry, python, pins string }{
	{"1.8.5", "3.12", ""},
	{"1.7.1", "3.12", ""},
	{"1.6.1", "3.11", ""},
	{"1.5.1", "3.11", ""},
	{"1.4.2", "3.11", ""},
	{"1.3.2", "3.11", ""},
	{"1.2.2", "3.10", ""},
	{"1.1.15", "3.10", "virtualenv==20.10.0 setuptools==59.6.0"},
}

// poetry1Project is a [tool.poetry] project, as Poetry 1 reads it, with
// deps in [tool.poetry.dependencies] and more after it (groups).
func poetry1Project(poetry string, deps []string, more string) string {
	s := "[tool.poetry]\nname = \"demo\"\nversion = \"0.1.0\"\ndescription = \"\"\nauthors = []\n\n[tool.poetry.dependencies]\npython = \"^3.9\"\n"
	for _, d := range deps {
		s += d + "\n"
	}
	s += more
	// Poetry 1.8 drops PyPI for a primary source; 1.5 to 1.7 for a default
	// one, which older releases set with default = true.
	source := "priority = \"primary\""
	switch {
	case poetry < "1.5":
		source = "default = true"
	case poetry < "1.8":
		source = "priority = \"default\""
	}
	return s + "\n[[tool.poetry.source]]\nname = \"fake\"\nurl = \"" + fixedIndexURL + "simple/\"\n" + source + "\n"
}

func poetry1Scenarios(poetry string) []lockScenario {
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
	// A wheel, with other requirements, for a version locked from its sdist.
	b["solo"] = []lockRelease{{version: "1.0", sdistOnly: true}}
	newer["solo"] = []lockRelease{{version: "1.0", requires: []string{"idna>=3"}, sdist: true}}
	two := []map[string][]lockRelease{b, newer}
	p := func(deps ...string) string { return poetry1Project(poetry, deps, "") }
	group := func(name string, deps ...string) string {
		s := "\n[tool.poetry.group." + name + ".dependencies]\n"
		for _, d := range deps {
			s += d + "\n"
		}
		return s
	}
	pg := func(deps []string, more string) string { return poetry1Project(poetry, deps, more) }
	move := func(name, v string) []ecosystem.LockMove {
		return []ecosystem.LockMove{{Name: name, Version: v, Refresh: true}}
	}
	pin := func(name, v string) []ecosystem.LockMove { return []ecosystem.LockMove{{Name: name, Version: v}} }
	all := []lockScenario{
		{name: "move inside range", stages: two, manifest: p(`certifi = ">=2024,<2025"`, `requests = ">=2"`), moves: move("certifi", "2024.6.2")},
		{name: "transitive move", stages: two, manifest: pg([]string{`requests = ">=2"`}, group("dev", `pytest = ">=8"`)), moves: move("certifi", "2024.6.2")},
		{name: "move to a new python range", stages: two, manifest: p(`requests = ">=2"`), moves: move("idna", "3.8")},
		{name: "two moves", stages: two, manifest: pg([]string{`requests = ">=2"`, `rich = ">=13"`}, group("dev", `pytest = ">=8"`)),
			moves: []ecosystem.LockMove{{Name: "urllib3", Version: "2.2.2", Refresh: true}, {Name: "packaging", Version: "24.1", Refresh: true}}},
		{name: "move that changes requirements", stages: two, manifest: p(`rich = ">=13"`), moves: move("rich", "14.0.0"),
			refuse: "rich 14.0.0 requires other packages than 13.7.1: typing-extensions is no longer required"},
		{name: "caret python and a new requires-python", stages: two, manifest: p(`rich = "^13.7"`), moves: move("mdurl", "0.1.3")},
		{name: "extras", stages: two, manifest: p(`requests = {version = ">=2", extras = ["socks"]}`), moves: move("certifi", "2024.6.2")},
		{name: "manifest edit past range", stages: two, manifest: p(`idna = ">=3.6,<3.8"`, `rich = ">=13"`), after: p(`idna = ">=3.8,<4"`, `rich = ">=13"`),
			moves: pin("idna", "3.8")},
		{name: "manifest edit the lock already meets", stages: two, manifest: p(`rich = ">=13.7.0"`), after: p(`rich = ">=13.7.1"`), moves: pin("rich", "13.7.1")},
		{name: "add a leaf dependency", stages: two, manifest: p(`rich = ">=13"`), after: p(`rich = ">=13"`, `certifi = ">=2024"`), moves: pin("certifi", "2024.6.2")},
		{name: "add to a dev group", stages: two, manifest: pg([]string{`rich = ">=13"`}, group("dev", `mdurl = ">=0.1"`)),
			after: pg([]string{`rich = ">=13"`}, group("dev", `mdurl = ">=0.1"`, `packaging = ">=23"`)), moves: pin("packaging", "24.1")},
		{name: "add to legacy dev-dependencies", stages: two, manifest: pg([]string{`rich = ">=13"`}, "\n[tool.poetry.dev-dependencies]\nmdurl = \">=0.1\"\n"),
			after: pg([]string{`rich = ">=13"`}, "\n[tool.poetry.dev-dependencies]\nmdurl = \">=0.1\"\npackaging = \">=23\"\n"), moves: pin("packaging", "24.1")},
		{name: "add with dependencies", stages: two, manifest: p(`certifi = "*"`), after: p(`certifi = "*"`, `click = "*"`),
			refuse: "poetry.lock needs a full resolution: click requires other packages: click requires a package under a marker"},
		{name: "remove a dependency", stages: two, manifest: p(`click = "*"`, `rich = ">=13"`), after: p(`rich = ">=13"`)},
		{name: "a wheel for a version locked from its sdist", stages: two, manifest: p(`solo = ">=1"`), after: p(`solo = ">=1"`, `packaging = ">=23"`),
			moves: pin("packaging", "24.1"), refuse: "poetry.lock needs a full resolution: solo 1.0 has a wheel now"},
		{name: "remove the last dependency", stages: two, manifest: p(`packaging = ">=23"`), after: p()},
		{name: "add to a project of none", stages: two, manifest: p(), after: p(`packaging = ">=23"`), moves: pin("packaging", "24.1")},
		{name: "remove a shared dependency", stages: two, manifest: pg([]string{`click = "*"`, `rich = ">=13"`}, group("dev", `pytest = ">=8"`)),
			after: pg([]string{`rich = ">=13"`}, group("dev", `pytest = ">=8"`)), refuse: "poetry.lock needs a full resolution: colorama is also required elsewhere"},
	}
	var out []lockScenario
	for _, sc := range all {
		if poetry < "1.2" && strings.Contains(sc.manifest, "[tool.poetry.group.") {
			continue // groups came with Poetry 1.2
		}
		// Lock version 1.1, of Poetry 1.1 and 1.2, does not say which
		// wrote it, and only 1.1 takes yanked releases.
		for _, m := range sc.moves {
			if poetry < "1.3" && m.Name == "certifi" {
				sc.refuse = "poetry.lock may be Poetry 1.1's, which takes yanked certifi 2024.7.4"
			}
		}
		if why, _, more := strings.Cut(sc.refuse, " requires other packages"); poetry < "1.3" && more {
			sc.refuse = why + " requires other packages" + map[string]string{"rich 14.0.0": " than 13.7.1"}[why] + ": guget does not search as this version of Poetry does"
		}
		out = append(out, sc)
	}
	for _, sc := range staleScenarios("poetry-"+poetry, func(deps ...string) string { return p(poetry1Deps(deps)...) }) {
		// Poetry before 1.3 searches in an order guget does not follow, and
		// poetry add of 1.3 and 1.4 moves other packages too.
		if poetry >= "1.3" && (sc.name == "stale entry below a new range" || sc.name == "stale entry caps a refreshed package") ||
			poetry >= "1.5" && (sc.name == "stale companions of one edit" || sc.name == "stale entry under a pre-release bound" || sc.name == "stale entry of a package with extras") {
			out = append(out, sc)
		}
	}
	if poetry == "1.2.2" || poetry == "1.8.5" {
		_, source, _ := strings.Cut(p(), "\n[[tool.poetry.source]]")
		for _, sc := range poetryShapes("\n[[tool.poetry.source]]"+source, func(deps ...string) string { return p(poetry1Deps(deps)...) }) {
			if strings.HasPrefix(sc.name, "names as published under markers") {
				sc.refuse = "marked 2.0 requires other packages than 1.0: marked requires a package under a marker"
			}
			if strings.HasPrefix(sc.name, "names as published with extras") {
				sc.refuse = "extras 2.0 requires other packages than 1.0: with-extras requires a package under a marker"
			}
			// Poetry before 1.3 searches in an order guget does not follow.
			if name := strings.TrimSuffix(sc.name, " from PyPI"); poetry > "1.3" || sc.name == name && (name == "blocks gain extras" || name == "blocks lose extras" || name == "summaries with quotes") {
				out = append(out, sc)
			}
		}
	}
	return append(out, pickScenarios("poetry-"+poetry, func(deps ...string) string { return p(poetry1Deps(deps)...) })...)
}

// TestPoetry1LockScenarios replays each recorded Poetry 1 run.
func TestPoetry1LockScenarios(t *testing.T) {
	for _, v := range poetry1Versions {
		for _, sc := range poetry1Scenarios(v.poetry) {
			t.Run(v.poetry+"/"+sc.name, func(t *testing.T) { replayFixedScenario(t, "poetry-"+v.poetry, "poetry.lock", sc) })
		}
	}
}

// TestPoetry1LockDisplayNames refuses a lock version 1.1 file with a name
// as the index displays it: on poetry lock --no-update, Poetry 1.1.15
// writes it normalized and 1.2.2 keeps it.
func TestPoetry1LockDisplayNames(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "lockwrite", "poetry-1.2.2", "remove-a-dependency", "lock0"))
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Replace(string(data), "name = \"pygments\"", "name = \"Pygments\"", 1)
	s = strings.Replace(s, "\npygments = [\n", "\nPygments = [\n", 1)
	_, why, err := parsePoetryLock([]byte(s))
	if err != nil || why != "poetry.lock may be Poetry 1.1's, which renames Pygments" {
		t.Fatalf("got %q, %v", why, err)
	}
}
