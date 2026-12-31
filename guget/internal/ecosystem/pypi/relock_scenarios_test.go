package pypi

import "github.com/nulifyer/guget/internal/ecosystem"

// relockScenarios are edits that bring packages in or leave some without a
// use, through extras, markers and pre-releases. deps writes tool's manifest.
func relockScenarios(tool string, deps func(deps ...string) string) []lockScenario {
	deep := stage1(lockBase(), map[string][]lockRelease{
		"top": {{version: "1.0", requires: []string{"mid[fast]>=1", `never; python_version < "3.8"`, `brotli; platform_python_implementation == "CPython"`, `brotlicffi>=1.0; platform_python_implementation != "CPython"`}, sdist: true}},
		"mid": {{version: "1.0", requires: []string{`idna; extra == "fast"`, `certifi; extra == "slow"`}},
			{version: "1.1", requires: []string{`idna<3.7; extra == "fast"`, "early", "tool"}}},
		"brotli":     {{version: "1.0"}, {version: "1.1", wheels: []string{"cp313-cp313-manylinux_2_17_x86_64"}}},
		"brotlicffi": {{version: "1.0", requires: []string{"cffi"}}},
		"cffi":       {{version: "1.16"}},
		"never":      {{version: "1.0"}},
		"tool":       {{version: "1.0", requires: []string{`colorama; sys_platform == "win32" and python_version >= "3.10"`}}},
		"early":      {{version: "1.0b1"}, {version: "1.0rc1"}},
		"ring":       {{version: "1.0", requires: []string{`ringtwo; sys_platform != "win32"`}}},
		"ringtwo":    {{version: "1.0", requires: []string{"ring>=1", "certifi"}}},
		"web":        {{version: "1.0", requires: []string{"mid[fast,slow]", "rich"}}, {version: "2.0", requires: []string{"mid"}}},
	})
	newer := stage1(deep, map[string][]lockRelease{"early": {{version: "1.0rc2"}}, "idna": {{version: "3.8", day: 70}}, "certifi": {{version: "2024.6.2", day: 72}}})
	pin := func(name, version string) []ecosystem.LockMove {
		return []ecosystem.LockMove{{Name: name, Version: version}}
	}
	two := []map[string][]lockRelease{deep, newer}
	out := []lockScenario{
		{name: "add a package that brings in others", stages: two, manifest: deps("rich"), after: deps("rich", "top"), moves: pin("top", "1.0")},
		{name: "remove a package that brought in others", stages: two, manifest: deps("rich", "top", "idna"), after: deps("rich", "idna")},
		{name: "go back past a package that brought in others", stages: two, manifest: deps("top", "mid"), after: deps("top", "mid<1.1"), moves: pin("mid", "1.0")},
		{name: "edit beside a pre-release", stages: two, manifest: deps("early", "idna<3.7"), after: deps("early", "idna>=3.7"), moves: pin("idna", "3.8")},
		{name: "ask for a newer pre-release", stages: two, manifest: deps("early"), after: deps("early>=1.0rc2"), moves: pin("early", "1.0rc2")},
		{name: "add with a marker", stages: two, manifest: deps("rich", "tomli; python_version < '3.11'"),
			after: deps("rich", "tomli; python_version < '3.11'", "tool; sys_platform != 'linux' or python_version >= '3.12'"), moves: pin("tool", "1.0")},
		{name: "add for one platform", stages: two, manifest: deps("rich"), after: deps("rich", "top; sys_platform == 'win32' and python_version < '3.12'"), moves: pin("top", "1.0")},
		{name: "change a marker", stages: two, manifest: deps("requests; python_version > '3.8'", "idna"),
			after: deps("requests; python_version > '3.10'", "idna")},
		{name: "ask for extras", stages: two, manifest: deps("requests>=2"), after: deps("requests[socks]>=2")},
		{name: "ask for no extras", stages: two, manifest: deps("requests[socks]>=2", "idna"), after: deps("requests>=2", "idna")},
		{name: "move a package with extras", stages: two, manifest: deps("requests[socks]<2.31"), after: deps("requests[socks]>=2.31"), moves: pin("requests", "2.31.0")},
		{name: "add packages in a circle", stages: two, manifest: deps("idna"), after: deps("idna", "ring"), moves: pin("ring", "1.0")},
		{name: "move past what another needs", stages: two, manifest: deps("web<2", "tool"), after: deps("web>=2", "tool"), moves: pin("web", "2.0")},
	}
	if tool == "pdm" {
		out[5].refuse = `whether PDM counts sys_platform != "linux" or python_version >= "3.12" depends on the Python it runs on`
	}
	return out
}
