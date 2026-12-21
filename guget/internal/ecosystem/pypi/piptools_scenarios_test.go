package pypi

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// pipIn is a requirements.in that takes packages from the fake index.
func pipIn(deps ...string) string {
	return "--index-url " + fixedIndexURL + "simple/\n" + strings.Join(deps, "\n") + "\n"
}

func pipScenarios() []lockScenario {
	b := lockBase()
	newer := stage1(b, map[string][]lockRelease{
		"idna":      {{version: "3.8", day: 70}},
		"certifi":   {{version: "2024.6.2", day: 72}, {version: "2024.7.4", yanked: true, day: 73}, {version: "2025.1.0rc1", day: 74}},
		"rich":      {{version: "14.0.0", requires: []string{"markdown-it-py>=2.2.0", "pygments<3.0.0,>=2.13.0"}}},
		"urllib3":   {{version: "2.2.2", python: ">=3.8", sdist: true, day: 71}},
		"packaging": {{version: "24.1"}},
		"tomli":     {{version: "2.1.0", python: ">=3.13"}},
		"six":       {{version: "1.17.0", python: ">=2.7, !=3.0.*, !=3.1.*, <4"}},
	})
	two := []map[string][]lockRelease{b, newer}
	in := "requirements.in"
	pin := func(name, v string) []ecosystem.LockMove { return []ecosystem.LockMove{{Name: name, Version: v}} }
	return []lockScenario{
		{name: "pip-compile edit past range", stages: two, input: in, manifest: pipIn("idna>=3.6,<3.8", "rich>=13"), after: pipIn("idna>=3.8,<4", "rich>=13"),
			moves: pin("idna", "3.8")},
		{name: "pip-compile edit the pins already meet", stages: two, input: in, manifest: pipIn("rich>=13.7.0"), after: pipIn("rich>=13.7.1"),
			moves: pin("rich", "13.7.1")},
		{name: "pip-compile edit to a version that requires other packages", stages: two, input: in, manifest: pipIn("rich>=13,<14"), after: pipIn("rich>=14"),
			moves: pin("rich", "14.0.0"), refuse: "rich 14.0.0 requires other packages than 13.7.1"},
		{name: "pip-compile edit to a version for a newer python", stages: two, input: in, manifest: pipIn("tomli>=2,<2.1"), after: pipIn("tomli>=2.1"),
			moves: pin("tomli", "2.1.0"), refuse: "requirements.txt needs a full resolution: tomli needs Python >=3.13"},
		{name: "pip-compile add a leaf", stages: two, input: in, manifest: pipIn("rich>=13"), after: pipIn("rich>=13", "certifi>=2024"),
			moves: pin("certifi", "2024.6.2")},
		{name: "pip-compile add a package with a python range", stages: two, input: in, manifest: pipIn("rich>=13"), after: pipIn("rich>=13", "six"),
			moves: pin("six", "1.17.0")},
		{name: "pip-compile add a name with an underscore", stages: two, input: in, manifest: pipIn("rich>=13"), after: pipIn("rich>=13", "Typing_Extensions>=4"),
			moves: pin("Typing_Extensions", "4.10.0")},
		{name: "pip-compile add with dependencies", stages: two, input: in, manifest: pipIn("certifi"), after: pipIn("certifi", "requests"),
			refuse: "requirements.txt needs a full resolution: requests requires other packages"},
		{name: "pip-compile constrain a transitive package", stages: two, input: in, manifest: pipIn("requests>=2"), after: pipIn("requests>=2", "idna>=3.7"),
			moves: pin("idna", "3.7")},
		{name: "pip-compile constrain a transitive package past its pin", stages: two, input: in, manifest: pipIn("requests>=2"), after: pipIn("requests>=2", "urllib3>=2.2.2")},
		{name: "pip-compile remove a dependency", stages: two, input: in, manifest: pipIn("requests>=2", "rich>=13"), after: pipIn("rich>=13")},
		{name: "pip-compile remove one another package needs", stages: two, input: in, manifest: pipIn("rich>=13", "markdown-it-py>=3"), after: pipIn("rich>=13")},
		{name: "pip-compile remove the last dependency", stages: two, input: in, manifest: pipIn("certifi"), after: pipIn()},
		{name: "pip-compile with hashes", stages: two, input: in, manifest: pipIn("idna>=3.6,<3.8"), after: pipIn("idna>=3.8,<4"),
			compile: []string{"--generate-hashes"}, moves: pin("idna", "3.8"), refuse: "requirements.txt has hashes, which guget does not write"},
		{name: "pip-compile line annotations", stages: two, input: in, manifest: pipIn("idna>=3.6,<3.8"), after: pipIn("idna>=3.8,<4"),
			compile: []string{"--annotation-style=line"}, moves: pin("idna", "3.8"), refuse: "requirements.txt was compiled with options guget does not write"},
	}
}

// TestPipToolsLockScenarios replays each recorded pip-compile run.
func TestPipToolsLockScenarios(t *testing.T) {
	for _, sc := range pipScenarios() {
		t.Run(sc.name, func(t *testing.T) { replayFixedScenario(t, "pip-tools", "requirements.txt", sc) })
	}
}

func TestPipPythonFits(t *testing.T) {
	py, _ := ParseVersion("3.11")
	for spec, want := range map[string]bool{
		">=3.8":                             true,
		">=3.11":                            true,
		">=3.11.0":                          true,
		">=3.11.2":                          false,
		">=3.12":                            false,
		">3.10.5":                           true,
		">3.11":                             false,
		"<4":                                true,
		"<3.12":                             true,
		"<3.11.9":                           false,
		"<=3.11":                            false,
		"!=3.0.*,!=3.1.*,!=3.2.*,>=2.7":     true,
		">=2.7, !=3.0.*, !=3.1.*, !=3.11.*": false,
		"!=3.11.1":                          false,
		"!=2.*":                             true,
		"==3.*":                             true,
		"==3.11.*":                          true,
		"==3.11":                            false,
		"~=3.6":                             true,
		"~=3.11.0":                          true,
		"~=3.11.2":                          false,
		">=3.8.0a1":                         false,
		">=3.8 || <2":                       false,
		"garbage":                           false,
	} {
		if got := pipPythonFits(spec, py); got != want {
			t.Errorf("%q: %v, want %v", spec, got, want)
		}
	}
}
