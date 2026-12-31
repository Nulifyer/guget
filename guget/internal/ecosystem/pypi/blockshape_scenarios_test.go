package pypi

import (
	"net/http"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// fromPyPI is a Poetry manifest without its fake source, so that the lock
// has no [package.source] tables. The recorder points Poetry's own PyPI
// address at the fake index.
func fromPyPI(manifest string) bool {
	return strings.Contains(manifest, "[tool.poetry") && !strings.Contains(manifest, fixedIndexURL) ||
		strings.Contains(manifest, onPyPI)
}

// onPyPI marks a [project] manifest that takes its packages from PyPI.
const onPyPI = "\n[tool.poetry]\npackage-mode = false\n"

// pypiToFixed sends requests for PyPI to the fixed index.
type pypiToFixed struct{ http.RoundTripper }

func (p pypiToFixed) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == "pypi.org" {
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host = "http", fixedIndexAddr
	}
	return p.RoundTripper.RoundTrip(r)
}

// shapeScenarios change which sections the first, a middle and the last
// block of a lockfile have, and name dependencies as published. deps writes
// the manifest.
func shapeScenarios(deps func(deps ...string) string) []lockScenario {
	const fast, slow = `lib>=1; extra == "fast"`, `lib<9; extra == "slow"`
	var out []lockScenario
	for _, sc := range []struct {
		name     string
		old, now []string
	}{
		{"blocks gain extras", nil, []string{fast}},
		{"blocks lose extras", []string{fast}, nil},
		{"blocks gain dependencies", nil, []string{"lib>=1"}},
		{"blocks lose dependencies", []string{"lib>=1"}, nil},
		{"blocks gain both", nil, []string{"lib>=1", fast}},
		{"blocks lose both", []string{"lib>=1", fast}, nil},
		{"blocks with extras gain dependencies", []string{fast}, []string{"lib>=1", fast}},
		{"blocks with extras lose dependencies", []string{"lib>=1", fast}, []string{fast}},
		{"blocks with dependencies gain extras", []string{"lib>=1"}, []string{"lib>=1", fast}},
		{"blocks with dependencies lose extras", []string{"lib>=1", fast}, []string{"lib>=1"}},
		{"blocks change both", []string{"lib>=1", fast}, []string{"lib>=1,<8", slow}},
	} {
		old, now := map[string][]lockRelease{"lib": {{version: "1.0"}}}, map[string][]lockRelease{}
		var before, after []string
		var moves []ecosystem.LockMove
		for _, name := range []string{"aaa", "mmm", "zzz"} {
			old[name] = []lockRelease{{version: "1.0", requires: sc.old}}
			now[name] = []lockRelease{{version: "2.0", requires: sc.now}}
			before, after = append(before, name+"==1.0"), append(after, name+"==2.0")
			moves = append(moves, ecosystem.LockMove{Name: name, Version: "2.0"})
		}
		out = append(out, lockScenario{name: sc.name, stages: []map[string][]lockRelease{old, stage1(old, now)},
			manifest: deps(append(before, "lib>=1.0")...), after: deps(append(after, "lib>=1.0")...), moves: moves})
	}
	return append(out, nameScenarios(deps)...)
}

// nameScenarios move a package whose metadata spells the names of what it
// requires in other ways than the lockfile names packages.
func nameScenarios(deps func(deps ...string) string) []lockScenario {
	const mark = `; python_version >= "3.8"`
	old := map[string][]lockRelease{"under-score": {{version: "1.0"}}, "dot-ted": {{version: "1.0"}}, "mixed-case": {{version: "1.0"}}, "double-sep": {{version: "1.0"}}}
	old["user"] = []lockRelease{{version: "1.0", requires: []string{"Under_Score>=1", "dot.ted>=1", "MiXed-Case>=1", "double_-sep>=1"}}}
	old["marked"] = []lockRelease{{version: "1.0", requires: []string{"under_score>=1" + mark, "Dot.Ted>=1" + mark, `lib_x>=1; extra == "fast"`}}}
	old["extras"] = []lockRelease{{version: "1.0", requires: []string{"With_Extras[Two_B,one]>=1"}}}
	old["with-extras"] = []lockRelease{{version: "1.0", requires: []string{`dot.ted; extra == "one"`, `Under_Score; extra == "two-b"`}}}
	old["quoted"] = []lockRelease{{version: "1.0", summary: `Finds "user data" in C:\dirs`}}
	old["plainly"] = []lockRelease{{version: "1.0"}}
	now := stage1(old, map[string][]lockRelease{
		"user":    {{version: "2.0", requires: []string{"Under_Score<9,>=1", "dot.ted<9,>=1", "MiXed-Case<9,>=1", "double_-sep<9,>=1"}}},
		"marked":  {{version: "2.0", requires: []string{"under_score<9,>=1" + mark, "Dot.Ted<9,>=1" + mark, `Lib.X<9,>=1; extra == "fast"`}}},
		"extras":  {{version: "2.0", requires: []string{"With_Extras[Two_B,one]<9,>=1"}}},
		"quoted":  {{version: "2.0"}},
		"plainly": {{version: "2.0", summary: `Finds "user data" in C:\dirs`}},
	})
	var out []lockScenario
	for _, sc := range []struct {
		name string
		pkgs []string
	}{
		{"names as published", []string{"user"}},
		{"names as published under markers", []string{"marked"}},
		{"names as published with extras", []string{"extras"}},
		{"summaries with quotes", []string{"plainly", "quoted"}},
	} {
		var before, after []string
		var moves []ecosystem.LockMove
		for _, name := range sc.pkgs {
			before, after = append(before, name+"==1.0"), append(after, name+"==2.0")
			moves = append(moves, ecosystem.LockMove{Name: name, Version: "2.0"})
		}
		out = append(out, lockScenario{name: sc.name, stages: []map[string][]lockRelease{old, now}, manifest: deps(before...), after: deps(after...), moves: moves})
	}
	return out
}

// poetryShapes are the shape scenarios with the fake source, and, with
// packages from PyPI, without one. deps writes the manifest with a source.
func poetryShapes(source string, deps func(deps ...string) string) []lockScenario {
	out := shapeScenarios(deps)
	bare := func(list ...string) string {
		s := strings.Replace(deps(list...), source, "", 1)
		if !strings.Contains(s, "[tool.poetry]") {
			s += onPyPI
		}
		return s
	}
	for _, sc := range shapeScenarios(bare) {
		sc.name += " from PyPI"
		out = append(out, sc)
	}
	// A new block of a package that requires one the lock has.
	add := map[string][]lockRelease{"lib": {{version: "1.0"}}, "zzz": {{version: "1.0", requires: []string{"lib>=1", `lib>=1; extra == "fast"`}}}}
	return append(out, lockScenario{name: "add a block with both from PyPI", stages: []map[string][]lockRelease{add, add},
		manifest: bare("lib>=1.0"), after: bare("lib>=1.0", "zzz>=1.0"), moves: []ecosystem.LockMove{{Name: "zzz", Version: "1.0"}}})
}

// poetryApart are projects of Poetry 2 on PyPI, whose API says of app what
// its wheel does not, with a package without a wheel, and with requirements
// that need a package twice.
func poetryApart(source string, deps func(deps ...string) string) []lockScenario {
	bare := func(list ...string) string { return strings.Replace(deps(list...), source, "", 1) + onPyPI }
	r := func(version string, requires ...string) lockRelease {
		return lockRelease{version: version, requires: requires}
	}
	spelled := r("1.0", "low-er>=1", `ex-tra>=1; extra == "fast"`)
	spelled.api = []string{"Low_er>=1", `Ex_tra>=1; extra == "fast"`}
	apart := map[string][]lockRelease{
		"app": {spelled}, "low-er": {r("1.0")}, "solo": {{version: "1.0", sdistOnly: true, api: []string{}}}, "lib": {r("1.0"), r("1.1")},
		"num":    {r("1.0"), r("1.5"), r("2.0", "lib")},
		"frame":  {r("1.0", "num"), r("2.0", `num<2; python_version < "3.11"`, `num>=2; python_version >= "3.11"`)},
		"winapp": {r("1.0", "num<2")}, "linapp": {r("1.0", "num>=2")},
	}
	two := []map[string][]lockRelease{apart, apart}
	pin := func(name, version string) []ecosystem.LockMove {
		return []ecosystem.LockMove{{Name: name, Version: version}}
	}
	return []lockScenario{
		{name: "add a package PyPI spells otherwise", stages: two, manifest: bare("lib"), after: bare("lib", "app"), moves: pin("app", "1.0")},
		{name: "edit beside a package without a wheel", stages: two, manifest: bare("solo", "lib<1.1"), after: bare("solo", "lib>=1.1"), moves: pin("lib", "1.1")},
		{name: "move to a package locked twice", stages: two, manifest: deps("frame<2"), after: deps("frame>=2"), moves: pin("frame", "2.0")},
		{name: "move from a package locked twice", stages: two, manifest: deps("frame>=2", "app"), after: deps("frame<2", "app"), moves: pin("frame", "1.0")},
		{name: "add what conflicts on another platform", stages: two, manifest: deps("winapp; sys_platform == 'win32'"),
			after: deps("winapp; sys_platform == 'win32'", "linapp; sys_platform != 'win32'"), moves: pin("linapp", "1.0")},
	}
}
