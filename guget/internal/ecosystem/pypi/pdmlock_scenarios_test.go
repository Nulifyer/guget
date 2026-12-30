package pypi

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// pdmFakeSource makes the fake index PDM's PyPI.
const pdmFakeSource = "\n[[tool.pdm.source]]\nname = \"pypi\"\nurl = \"" + fixedIndexURL + "simple/\"\n\n[tool.pdm]\ndistribution = false\n"

func pdmDeps(deps ...string) string {
	s := lockDemo + "dependencies = ["
	for i, d := range deps {
		if i > 0 {
			s += ", "
		}
		s += "\"" + d + "\""
	}
	return s + "]\n" + pdmFakeSource
}

func pdmScenarios() []lockScenario {
	b := lockBase()
	newer := stage1(b, map[string][]lockRelease{
		"idna":       {{version: "3.8", day: 70}},
		"certifi":    {{version: "2024.6.2", day: 72}, {version: "2024.7.4", yanked: true, day: 73}, {version: "2025.1.0rc1", day: 74}},
		"rich":       {{version: "14.0.0", requires: []string{"markdown-it-py>=2.2.0", "pygments<3.0.0,>=2.13.0"}}},
		"urllib3":    {{version: "2.2.2", python: ">=3.8", sdist: true, day: 71}},
		"packaging":  {{version: "24.1"}},
		"markupsafe": {{version: "2.1.6", wheels: []string{"cp38-cp38-manylinux_2_17_x86_64", "cp39-cp39-manylinux_2_17_x86_64", "cp312-cp312-win_amd64", "pp310-pypy310_pp73-win_amd64"}, sdist: true, python: ">=3.7"}},
	})
	newer["iniconfig"] = []lockRelease{{version: "2.0.0", wheels: []string{"py3-none-any", "py2-none-any"}}}
	two := []map[string][]lockRelease{b, newer}
	dev := "\n[dependency-groups]\ndev = [\"pytest>=8\"]\n"
	return append([]lockScenario{
		{name: "move inside range", stages: two, manifest: pdmDeps("certifi>=2024,<2025", "requests>=2"),
			moves: []ecosystem.LockMove{{Name: "certifi", Version: "2024.6.2", Refresh: true}}},
		{name: "transitive move", stages: two, manifest: pdmDeps("requests>=2") + dev,
			moves: []ecosystem.LockMove{{Name: "certifi", Version: "2024.6.2", Refresh: true}}},
		{name: "move to a new python range", stages: two, manifest: pdmDeps("requests>=2"),
			moves: []ecosystem.LockMove{{Name: "idna", Version: "3.8", Refresh: true}}},
		{name: "two moves", stages: two, manifest: pdmDeps("requests>=2", "rich>=13,<14") + dev,
			moves: []ecosystem.LockMove{{Name: "urllib3", Version: "2.2.2", Refresh: true}, {Name: "packaging", Version: "24.1", Refresh: true}}},
		{name: "wheel tags", stages: two, manifest: pdmDeps("markupsafe>=2"),
			moves: []ecosystem.LockMove{{Name: "markupsafe", Version: "2.1.6", Refresh: true}}},
		{name: "move that changes requirements", stages: two, manifest: pdmDeps("rich>=13"),
			moves:  []ecosystem.LockMove{{Name: "rich", Version: "14.0.0", Refresh: true}},
			refuse: "rich 14.0.0 requires other packages than 13.7.1: typing-extensions is no longer required"},
		{name: "manifest edit past range", stages: two, manifest: pdmDeps("idna>=3.6,<3.8", "rich>=13"), after: pdmDeps("idna>=3.8,<4", "rich>=13"),
			moves: []ecosystem.LockMove{{Name: "idna", Version: "3.8"}}},
		{name: "manifest edit the lock already meets", stages: two, manifest: pdmDeps("rich>=13.7.0"), after: pdmDeps("rich>=13.7.1"),
			moves: []ecosystem.LockMove{{Name: "rich", Version: "13.7.1"}}},
		{name: "add a leaf dependency", stages: two, manifest: pdmDeps("rich>=13"), after: pdmDeps("rich>=13", "certifi>=2024"),
			moves: []ecosystem.LockMove{{Name: "certifi", Version: "2024.6.2"}}},
		{name: "add to a dev group", stages: two, manifest: pdmDeps("rich>=13") + "\n[dependency-groups]\ndev = [\"mdurl>=0.1\"]\n",
			after: pdmDeps("rich>=13") + "\n[dependency-groups]\ndev = [\"mdurl>=0.1\", \"packaging>=23\"]\n",
			moves: []ecosystem.LockMove{{Name: "packaging", Version: "24.1"}}},
		{name: "add with dependencies", stages: two, manifest: pdmDeps("certifi"), after: pdmDeps("certifi", "click"),
			refuse: "pdm.lock needs a full resolution: click requires other packages: colorama is not locked"},
		{name: "remove a dependency", stages: two, manifest: pdmDeps("click", "rich>=13"), after: pdmDeps("rich>=13")},
		{name: "remove a shared dependency", stages: two, manifest: pdmDeps("click", "rich>=13") + dev, after: pdmDeps("rich>=13") + dev,
			refuse: "pdm.lock needs a full resolution: colorama is also required elsewhere"},
	}, slices.Concat(pickScenarios("pdm", pdmDeps), staleScenarios("pdm", pdmDeps), shapeScenarios(pdmDeps))...)
}

// TestPDMLockScenarios replays each recorded PDM run.
func TestPDMLockScenarios(t *testing.T) {
	for _, sc := range pdmScenarios() {
		t.Run(sc.name, func(t *testing.T) { replayFixedScenario(t, "pdm", "pdm.lock", sc) })
	}
}

// TestPDMLockOlderFileList moves a package whose entry lists every wheel,
// as older PDM versions locked them: the move still matches PDM's output.
func TestPDMLockOlderFileList(t *testing.T) {
	var sc lockScenario
	for _, s := range pdmScenarios() {
		if s.name == "wheel tags" {
			sc = s
		}
	}
	golden := lockGolden("pdm", sc.name)
	lock0, err := os.ReadFile(filepath.Join(golden, "lock0"))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := os.ReadFile(filepath.Join(golden, "lock1"))
	x := &lockIndex{}
	var lines []string
	for _, r := range sc.stages[0]["markupsafe"] {
		for _, f := range x.files("markupsafe", r) {
			lines = append(lines, fmt.Sprintf("    {file = %q, hash = \"sha256:%s\"},\n", f.filename, sha(f.data)))
		}
	}
	sort.Strings(lines)
	text := string(lock0)
	i := strings.Index(text, "name = \"markupsafe\"")
	start := i + strings.Index(text[i:], "files = [\n") + len("files = [\n")
	end := start + strings.Index(text[start:], "]\n")
	older := text[:start] + strings.Join(lines, "") + text[end:]
	if older == text || !strings.Contains(older, "cp38-cp38") {
		t.Fatal("the older file list adds no wheel")
	}
	replayFixedLock(t, "pdm.lock", sc, []byte(older), want, nil)
}

func TestPDMPlainRequires(t *testing.T) {
	same := [][2][]string{
		{{"MarkupSafe (>=2.0)", "Babel (>=2.7) ; extra == 'i18n'"}, {"MarkupSafe>=2.0", `Babel>=2.7; extra == "i18n"`}},
		{{"foo (<2,>=1)"}, {"foo>=1, <2"}},
		{{"foo; python_version < '3.9'"}, {`foo ; python_version < "3.9"`}},
	}
	for _, c := range same {
		if !sameStrings(pdmPlainRequires(c[0]), pdmPlainRequires(c[1])) {
			t.Errorf("%q and %q differ: %q %q", c[0], c[1], pdmPlainRequires(c[0]), pdmPlainRequires(c[1]))
		}
	}
	differ := [][2][]string{
		{{"MarkupSafe>=2.0"}, {"markupsafe>=2.0"}},
		{{"foo; extra == 'a' or python_version < '3.9'"}, {}},
		{{"foo; extra != 'a'"}, {}},
		{{"foo>=1"}, {"foo>=1.0"}},
	}
	for _, c := range differ {
		if sameStrings(pdmPlainRequires(c[0]), pdmPlainRequires(c[1])) {
			t.Errorf("%q and %q match", c[0], c[1])
		}
	}
}

// TestPDMLockOlderLockVersion moves a package in a lock written as lock
// version 4.5.x: PDM 2.29 writes it back as 4.6.0 and changes nothing else.
// Older lock versions are refused.
func TestPDMLockOlderLockVersion(t *testing.T) {
	var sc lockScenario
	for _, s := range pdmScenarios() {
		if s.name == "move inside range" {
			sc = s
		}
	}
	golden := lockGolden("pdm", sc.name)
	lock0, err := os.ReadFile(filepath.Join(golden, "lock0"))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := os.ReadFile(filepath.Join(golden, "lock1"))
	for _, v := range []string{"4.5.0", "4.5.1"} {
		older := strings.Replace(string(lock0), `lock_version = "4.6.0"`, `lock_version = "`+v+`"`, 1)
		if older == string(lock0) {
			t.Fatal("lock0 is not lock version 4.6.0")
		}
		t.Run(v, func(t *testing.T) { replayFixedLock(t, "pdm.lock", sc, []byte(older), want, nil) })
	}
	sc.refuse = "pdm.lock lock_version 4.4.1 is not one guget writes (4.5.0 to 4.6.0)"
	older := strings.Replace(string(lock0), `lock_version = "4.6.0"`, `lock_version = "4.4.1"`, 1)
	replayFixedLock(t, "pdm.lock", sc, []byte(older), want, nil)
}
