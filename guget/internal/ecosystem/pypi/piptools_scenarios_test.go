package pypi

import (
	"os"
	"path/filepath"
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
	// A new wheel for a version already pinned, and a newer idna.
	newWheel := stage1(b, nil)
	newWheel["iniconfig"] = []lockRelease{{version: "2.0.0", wheels: []string{"py3-none-any", "py2-none-any"}}}
	// A package with extras, and one that asks for another of them.
	web := stage1(b, map[string][]lockRelease{
		"web": {{version: "1.0", requires: []string{`idna; extra == "a"`, `certifi; extra == "b"`}}},
		"app": {{version: "1.0", requires: []string{"web[a]>=1"}}},
	})
	webNewer := stage1(web, nil)
	newer["multi"] = []lockRelease{{version: "1.0", python: ">=3.8", sdist: true,
		wheels: []string{"cp312-cp312-manylinux_2_17_x86_64", "cp39-cp39-win_amd64", "py3-none-any", "cp313-cp313t-macosx_11_0_arm64", "pp310-pypy310_pp73-win_amd64"}}}
	// A package that requires setuptools, which pip-compile calls unsafe.
	tool := stage1(b, map[string][]lockRelease{
		"tool":       {{version: "1.0", requires: []string{"setuptools>=40"}}},
		"setuptools": {{version: "75.1.0", python: ">=3.8"}},
	})
	toolNewer := stage1(tool, map[string][]lockRelease{"idna": {{version: "3.8", day: 70}}})
	// cat 3.0 asks for elk first, then gnu moves cat to 2.0, which does not:
	// the first lock names cat beside elk, and one from its pins does not.
	first := map[string][]lockRelease{
		"elk": {{version: "1.0"}}, "dog": {{version: "1.0", requires: []string{"elk"}}},
		"cat": {{version: "2.0"}, {version: "3.0", requires: []string{"elk"}}},
		"gnu": {{version: "1.0", requires: []string{"cat<3.0"}}},
	}
	firstNewer := stage1(first, map[string][]lockRelease{"idna": {{version: "3.8"}}})
	// Packages an edit brings in: one behind an extra, one under a marker
	// that does not hold, one with a pre-release only, one whose newest
	// version is for other Pythons, and setuptools.
	deep := stage1(tool, map[string][]lockRelease{
		"top": {{version: "1.0", requires: []string{"mid[fast]>=1", `never; sys_platform == "win32"`, `brotli; platform_python_implementation == "CPython"`}, sdist: true}},
		"mid": {{version: "1.0", requires: []string{`idna; extra == "fast"`, `certifi; extra == "slow"`}},
			{version: "1.1", requires: []string{`idna<3.7; extra == "fast"`, "early", "tool"}}},
		"brotli": {{version: "1.0"}, {version: "1.1", wheels: []string{"cp313-cp313-manylinux_2_17_x86_64"}}, {version: "1.2", python: ">=3.13"}},
		"early":  {{version: "1.0b1"}, {version: "1.0rc1"}},
	})
	deepNewer := stage1(deep, map[string][]lockRelease{"early": {{version: "1.0rc2"}}})
	old := `python_version < '3.11'`
	hashes := []string{"--generate-hashes"}
	in := "requirements.in"
	pin := func(name, v string) []ecosystem.LockMove { return []ecosystem.LockMove{{Name: name, Version: v}} }
	return append([]lockScenario{
		{name: "pip-compile edit past range", stages: two, input: in, manifest: pipIn("idna>=3.6,<3.8", "rich>=13"), after: pipIn("idna>=3.8,<4", "rich>=13"),
			moves: pin("idna", "3.8")},
		{name: "pip-compile edit the pins already meet", stages: two, input: in, manifest: pipIn("rich>=13.7.0"), after: pipIn("rich>=13.7.1"),
			moves: pin("rich", "13.7.1")},
		{name: "pip-compile edit to a version that requires other packages", stages: two, input: in, manifest: pipIn("rich>=13,<14"), after: pipIn("rich>=14"),
			moves: pin("rich", "14.0.0")},
		{name: "pip-compile edit to a version for a newer python", stages: two, input: in, manifest: pipIn("tomli>=2,<2.1"), after: pipIn("tomli>=2.1"),
			moves: pin("tomli", "2.1.0"), refuse: "requirements.txt needs a full resolution: tomli needs Python >=3.13"},
		{name: "pip-compile add a leaf", stages: two, input: in, manifest: pipIn("rich>=13"), after: pipIn("rich>=13", "certifi>=2024"),
			moves: pin("certifi", "2024.6.2")},
		{name: "pip-compile add a package with a python range", stages: two, input: in, manifest: pipIn("rich>=13"), after: pipIn("rich>=13", "six"),
			moves: pin("six", "1.17.0")},
		{name: "pip-compile add a name with an underscore", stages: two, input: in, manifest: pipIn("rich>=13"), after: pipIn("rich>=13", "Typing_Extensions>=4"),
			moves: pin("Typing_Extensions", "4.10.0")},
		{name: "pip-compile add beside a lost first asker", stages: []map[string][]lockRelease{first, firstNewer}, input: in,
			manifest: pipIn("cat>=1.0", "dog>=1.0", "gnu>=1.0"), after: pipIn("cat>=1.0", "dog>=1.0", "gnu>=1.0", "idna>=3.8"), moves: pin("idna", "3.8")},
		{name: "pip-compile add with dependencies", stages: two, input: in, manifest: pipIn("certifi"), after: pipIn("certifi", "requests")},
		{name: "pip-compile add a package that brings in others", stages: []map[string][]lockRelease{deep, deepNewer}, input: in,
			manifest: pipIn("rich"), after: pipIn("rich", "top"), moves: pin("top", "1.0")},
		{name: "pip-compile with hashes add a package that brings in others", stages: []map[string][]lockRelease{deep, deepNewer}, input: in,
			manifest: pipIn("rich"), after: pipIn("rich", "top"), moves: pin("top", "1.0"), compile: hashes},
		{name: "pip-compile remove a package that brought in others", stages: []map[string][]lockRelease{deep, deepNewer}, input: in,
			manifest: pipIn("rich", "top", "idna"), after: pipIn("rich", "idna")},
		{name: "pip-compile go back past a package that brought in others", stages: []map[string][]lockRelease{deep, deepNewer}, input: in,
			manifest: pipIn("top", "mid"), after: pipIn("top", "mid<1.1"), moves: pin("mid", "1.0")},
		{name: "pip-compile edit beside a pre-release", stages: []map[string][]lockRelease{deep, deepNewer}, input: in,
			manifest: pipIn("early", "idna<3.7"), after: pipIn("early", "idna>=3.7"), moves: pin("idna", "3.7")},
		{name: "pip-compile ask for a newer pre-release", stages: []map[string][]lockRelease{deep, deepNewer}, input: in,
			manifest: pipIn("early"), after: pipIn("early>=1.0rc2"), moves: pin("early", "1.0rc2")},
		{name: "pip-compile edit beside markers", stages: two, input: in,
			manifest: pipIn("idna>=3.6,<3.8", "rich; (sys_platform != 'win32' or os.name == 'nt') and python_version>='3.10'", "tomli; "+old, "tomli; "+old, "colorama; sys_platform=='win32'"),
			after:    pipIn("idna>=3.8,<4", "rich; (sys_platform != 'win32' or os.name == 'nt') and python_version>='3.10'", "tomli; "+old, "tomli; "+old, "colorama; sys_platform=='win32'"),
			moves:    pin("idna", "3.8"), refuse: "the .in file has requirements guget does not compile"},
		{name: "pip-compile add with a marker", stages: two, input: in, manifest: pipIn("rich", "tomli; "+old),
			after: pipIn("rich", "tomli; "+old, "requests; (sys_platform != 'win32' or os_name == 'nt') and ((python_version>='3.10'))")},
		{name: "pip-compile change a marker", stages: two, input: in, compile: hashes, manifest: pipIn("requests; python_version > '3.8'", "idna"),
			after: pipIn("requests; '3.9' < python_version", "idna")},
		{name: "pip-compile marker that stops to hold", stages: two, input: in, manifest: pipIn("requests; python_version > '3.8'", "idna"),
			after: pipIn("requests; python_version > '3.13'", "idna")},
		{name: "pip-compile constrain a transitive package", stages: two, input: in, manifest: pipIn("requests>=2"), after: pipIn("requests>=2", "idna>=3.7"),
			moves: pin("idna", "3.7")},
		{name: "pip-compile constrain a transitive package past its pin", stages: two, input: in, manifest: pipIn("requests>=2"), after: pipIn("requests>=2", "urllib3>=2.2.2")},
		{name: "pip-compile remove a dependency", stages: two, input: in, manifest: pipIn("requests>=2", "rich>=13"), after: pipIn("rich>=13")},
		{name: "pip-compile remove one another package needs", stages: two, input: in, manifest: pipIn("rich>=13", "markdown-it-py>=3"), after: pipIn("rich>=13")},
		{name: "pip-compile remove the last dependency", stages: two, input: in, manifest: pipIn("certifi"), after: pipIn()},
		{name: "pip-compile with hashes", stages: two, input: in, manifest: pipIn("idna>=3.6,<3.8"), after: pipIn("idna>=3.8,<4"),
			compile: []string{"--generate-hashes"}, moves: pin("idna", "3.8")},
		{name: "pip-compile with hashes add a package with many files", stages: two, input: in, manifest: pipIn("idna"), after: pipIn("idna", "multi"),
			compile: hashes, moves: pin("multi", "1.0")},
		{name: "pip-compile with hashes and a new file for a pinned version", stages: []map[string][]lockRelease{b, newWheel}, input: in,
			manifest: pipIn("iniconfig", "idna>=3.6,<3.7"), after: pipIn("iniconfig", "idna>=3.7"), compile: hashes, moves: pin("idna", "3.7")},
		{name: "pip-compile with hashes remove a dependency", stages: two, input: in, manifest: pipIn("requests>=2", "rich>=13"), after: pipIn("rich>=13"),
			compile: hashes},
		{name: "pip-compile with hashes and extras", stages: two, input: in, manifest: pipIn("requests[socks]>=2", "idna>=3.6,<3.8"),
			after: pipIn("requests[socks]>=2", "idna>=3.8"), compile: hashes, moves: pin("idna", "3.8")},
		{name: "pip-compile with hashes and a constraint on a transitive package", stages: two, input: in, manifest: pipIn("requests>=2"),
			after: pipIn("requests>=2", "idna>=3.7"), compile: hashes, moves: pin("idna", "3.7")},
		{name: "pip-compile edit beside an extras pin", stages: two, input: in, manifest: pipIn("requests[socks]>=2", "idna>=3.6,<3.8"),
			after: pipIn("requests[socks]>=2", "idna>=3.8"), moves: pin("idna", "3.8")},
		{name: "pip-compile edit an extras pin", stages: two, input: in, manifest: pipIn("requests[socks]>=2,<2.31"),
			after: pipIn("requests[socks]>=2.31"), moves: pin("requests", "2.31.0")},
		{name: "pip-compile add with extras", stages: two, input: in, manifest: pipIn("idna"), after: pipIn("idna", "requests[socks]>=2")},
		{name: "pip-compile ask for extras", stages: two, input: in, manifest: pipIn("requests>=2"), after: pipIn("requests[socks]>=2")},
		{name: "pip-compile remove a requirement with extras", stages: two, input: in, manifest: pipIn("requests[socks]>=2", "rich>=13"),
			after: pipIn("rich>=13")},
		{name: "pip-compile extras from a dependency", stages: []map[string][]lockRelease{web, webNewer}, input: in,
			manifest: pipIn("web[B]", "app", "packaging>=23,<24"), after: pipIn("web[B]", "app", "packaging>=24"), moves: pin("packaging", "24.0")},
		{name: "pip-compile remove the package that asks for extras", stages: []map[string][]lockRelease{web, webNewer}, input: in,
			manifest: pipIn("web", "app"), after: pipIn("web")},
		{name: "pip-compile edit a package named twice", stages: two, input: in, manifest: pipIn("idna>=3.6,<3.8", "rich>=13", "IDNA>=3.6"),
			after: pipIn("idna>=3.8,<4", "rich>=13", "IDNA>=3.6"), moves: pin("idna", "3.8")},
		{name: "pip-compile edit beside a package named twice", stages: two, input: in, manifest: pipIn("certifi", "idna>=3.6,<3.8", "certifi"),
			after: pipIn("certifi", "idna>=3.8,<4", "certifi"), moves: pin("idna", "3.8")},
		{name: "pip-compile with hashes and an unsafe package", stages: []map[string][]lockRelease{tool, toolNewer}, input: in,
			manifest: pipIn("tool", "idna>=3.6,<3.8"), after: pipIn("tool", "idna>=3.8"), compile: hashes, moves: pin("idna", "3.8")},
		{name: "pip-compile with hashes and setuptools asked for", stages: []map[string][]lockRelease{tool, toolNewer}, input: in,
			manifest: pipIn("setuptools", "idna>=3.6,<3.8"), after: pipIn("setuptools", "idna>=3.8"), compile: hashes, moves: pin("idna", "3.8")},
		{name: "pip-compile with setuptools asked for", stages: []map[string][]lockRelease{tool, toolNewer}, input: in,
			manifest: pipIn("setuptools", "idna>=3.6,<3.8"), after: pipIn("setuptools", "idna>=3.8"), moves: pin("idna", "3.8")},
		{name: "pip-compile remove setuptools", stages: []map[string][]lockRelease{tool, toolNewer}, input: in,
			manifest: pipIn("setuptools", "idna"), after: pipIn("idna")},
		{name: "pip-compile line annotations", stages: two, input: in, manifest: pipIn("idna>=3.6,<3.8"), after: pipIn("idna>=3.8,<4"),
			compile: []string{"--annotation-style=line"}, moves: pin("idna", "3.8"), refuse: "requirements.txt was compiled with options guget does not write"},
	}, append(pipPicks(pickScenarios("pip-tools", pipIn)), pipStale(append(staleScenarios("pip-tools", pipIn), nameScenarios(pipIn)...))...)...)
}

// pipStale are stale-entry scenarios compiled from requirements.in, one
// also with hashes.
func pipStale(scs []lockScenario) []lockScenario {
	for i := range scs {
		scs[i].name, scs[i].input = "pip-compile "+scs[i].name, "requirements.in"
	}
	hashed := scs[0]
	hashed.name, hashed.compile = "pip-compile with hashes and a stale entry", []string{"--generate-hashes"}
	return append(scs, hashed)
}

// pipPicks are picks compiled from requirements.in, one with hashes, one
// from pyproject.toml, and one that names no input.
func pipPicks(picks []lockScenario) []lockScenario {
	for i := range picks {
		picks[i].name, picks[i].input = "pip-compile "+picks[i].name, "requirements.in"
	}
	hashed, project := picks[1], picks[0]
	hashed.name, hashed.compile = "pip-compile with hashes pick lower", []string{"--generate-hashes"}
	project.name, project.input = "pyproject pick lower, range as written", "pyproject.toml"
	project.manifest = pipProject([]string{"idna>=3.6", "rich>=13"})
	bare := picks[1]
	bare.name, bare.noInput = "pip-compile pick lower with the default input", true
	return append(picks, hashed, project, bare)
}

// pipProject is a pyproject.toml with deps and, in each extras line
// ("dev = [...]"), an optional-dependencies table entry.
func pipProject(deps []string, extras ...string) string {
	quoted := make([]string, len(deps))
	for i, d := range deps {
		quoted[i] = `"` + d + `"`
	}
	s := "[project]\nname = \"Demo_App\"\nversion = \"0.1.0\"\ndependencies = [" + strings.Join(quoted, ", ") + "]\n"
	if len(extras) > 0 {
		s += "\n[project.optional-dependencies]\n" + strings.Join(extras, "\n") + "\n"
	}
	return s + "\n[build-system]\nrequires = [\"setuptools\"]\nbuild-backend = \"setuptools.build_meta\"\n"
}

// pyprojectScenarios compile pyproject.toml: pip-compile reads its
// [project] table itself, without the build backend.
func pyprojectScenarios() []lockScenario {
	b := lockBase()
	newer := stage1(b, map[string][]lockRelease{
		"idna":       {{version: "3.8", day: 70}},
		"certifi":    {{version: "2024.6.2", day: 72}},
		"setuptools": {{version: "75.1.0", python: ">=3.8"}},
	})
	two := []map[string][]lockRelease{b, newer}
	py := "pyproject.toml"
	pin := func(name, v string) []ecosystem.LockMove { return []ecosystem.LockMove{{Name: name, Version: v}} }
	dev := []string{"--extra=dev", "--output-file=requirements-dev.txt"}
	return []lockScenario{
		{name: "pyproject edit past range", stages: two, input: py, manifest: pipProject([]string{"idna>=3.6,<3.8", "rich>=13"}),
			after: pipProject([]string{"idna>=3.8,<4", "rich>=13"}), moves: pin("idna", "3.8")},
		{name: "pyproject edit past range with the default input", stages: two, input: py, noInput: true,
			manifest: pipProject([]string{"idna>=3.6,<3.8", "requests>=2"}), after: pipProject([]string{"idna>=3.8,<4", "requests>=2"}), moves: pin("idna", "3.8")},
		{name: "pyproject add a leaf", stages: two, input: py, manifest: pipProject([]string{"rich>=13"}),
			after: pipProject([]string{"rich>=13", "certifi>=2024"}), moves: pin("certifi", "2024.6.2")},
		{name: "pyproject remove a dependency", stages: two, input: py, manifest: pipProject([]string{"requests>=2", "rich>=13"}),
			after: pipProject([]string{"rich>=13"})},
		{name: "pyproject edit an extra the header selects", stages: two, input: py, compile: dev, output: "requirements-dev.txt",
			manifest: pipProject([]string{"rich>=13"}, `dev = ["idna>=3.6,<3.8"]`, `docs = ["certifi"]`),
			after:    pipProject([]string{"rich>=13"}, `dev = ["idna>=3.8,<4"]`, `docs = ["certifi"]`), moves: pin("idna", "3.8")},
		{name: "pyproject add to an extra the header selects", stages: two, input: py, compile: dev, output: "requirements-dev.txt",
			manifest: pipProject([]string{"rich>=13"}, `dev = ["idna>=3.6"]`),
			after:    pipProject([]string{"rich>=13"}, `dev = ["idna>=3.6", "certifi>=2024"]`), moves: pin("certifi", "2024.6.2")},
		{name: "pyproject edit an extra the header does not select", stages: two, input: py, compile: dev, output: "requirements-dev.txt",
			manifest: pipProject([]string{"rich>=13"}, `dev = ["idna>=3.6,<3.8"]`, `docs = ["certifi<2024.6"]`),
			after:    pipProject([]string{"rich>=13"}, `dev = ["idna>=3.6,<3.8"]`, `docs = ["certifi>=2024.6"]`)},
		{name: "pyproject edit with all extras", stages: two, input: py, compile: []string{"--all-extras"},
			manifest: pipProject([]string{"rich>=13"}, `dev = ["idna>=3.6,<3.8"]`, `docs = ["certifi"]`),
			after:    pipProject([]string{"rich>=13"}, `dev = ["idna>=3.8,<4"]`, `docs = ["certifi"]`), moves: pin("idna", "3.8")},
		{name: "pyproject edit a dependency an extra also names", stages: two, input: py, compile: dev, output: "requirements-dev.txt",
			manifest: pipProject([]string{"idna>=3.6,<3.8", "rich>=13"}, `dev = ["idna>=3.6", "certifi"]`),
			after:    pipProject([]string{"idna>=3.8,<4", "rich>=13"}, `dev = ["idna>=3.6", "certifi"]`), moves: pin("idna", "3.8")},
		{name: "pyproject edit an extra that names a dependency", stages: two, input: py, compile: []string{"--all-extras"},
			manifest: pipProject([]string{"idna", "rich>=13"}, `dev = ["IDNA<3.8"]`),
			after:    pipProject([]string{"idna", "rich>=13"}, `dev = ["IDNA>=3.8"]`), moves: pin("idna", "3.8")},
		{name: "pyproject remove a dependency an extra also names", stages: two, input: py, compile: dev, output: "requirements-dev.txt",
			manifest: pipProject([]string{"certifi", "rich>=13"}, `dev = ["certifi>=2024"]`),
			after:    pipProject([]string{"rich>=13"}, `dev = ["certifi>=2024"]`)},
		{name: "pyproject edit a dependency two extras name", stages: two, input: py, compile: []string{"--all-extras"},
			manifest: pipProject([]string{"rich>=13"}, `dev = ["idna>=3.6,<3.8"]`, `docs = ["idna"]`),
			after:    pipProject([]string{"rich>=13"}, `dev = ["idna>=3.8"]`, `docs = ["idna"]`), moves: pin("idna", "3.8")},
		{name: "pyproject with an extras requirement", stages: two, input: py, manifest: pipProject([]string{"idna>=3.6,<3.8", "requests[socks]>=2"}),
			after: pipProject([]string{"idna>=3.8,<4", "requests[socks]>=2"}), moves: pin("idna", "3.8")},
		{name: "pyproject with a marker", stages: two, input: py, manifest: pipProject([]string{"idna>=3.6,<3.8", `tomli; python_version < '3.11'`}),
			after: pipProject([]string{"idna>=3.8,<4", `tomli; python_version < '3.11'`}), moves: pin("idna", "3.8")},
		{name: "pyproject with a marker in an extra", stages: two, input: py, compile: []string{"--all-extras"},
			manifest: pipProject([]string{"idna>=3.6,<3.8"}, `dev = ["tomli; python_version < '3.11'"]`),
			after:    pipProject([]string{"idna>=3.8,<4"}, `dev = ["tomli; python_version < '3.11'"]`), moves: pin("idna", "3.8"),
			refuse: "pyproject.toml has requirements guget does not compile"},
		{name: "pyproject add setuptools", stages: two, input: py, manifest: pipProject([]string{"idna>=3.6"}),
			after: pipProject([]string{"idna>=3.6", "setuptools"})},
		{name: "pyproject with hashes", stages: two, input: py, compile: []string{"--generate-hashes"},
			manifest: pipProject([]string{"idna>=3.6,<3.8"}), after: pipProject([]string{"idna>=3.8,<4"}), moves: pin("idna", "3.8")},
	}
}

// TestPipToolsLockScenarios replays each recorded pip-compile run.
func TestPipToolsLockScenarios(t *testing.T) {
	for _, sc := range append(pipScenarios(), pyprojectScenarios()...) {
		output := sc.output
		if output == "" {
			output = "requirements.txt"
		}
		t.Run(sc.name, func(t *testing.T) { replayFixedScenario(t, "pip-tools", output, sc) })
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

// TestPipCompiledFinalLineBreak reads output that lost its final line
// break as pip-compile writes it again, with one.
func TestPipCompiledFinalLineBreak(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "lockwrite", "pip-tools", "pip-compile-add-a-leaf", "lock0"))
	if err != nil {
		t.Fatal(err)
	}
	c, why := parsePipCompiled([]byte(strings.TrimSuffix(string(data), "\n")))
	if why != "" || c.render() != string(data) {
		t.Fatalf("why %q", why)
	}
}
