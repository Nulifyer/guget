package pypi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// lockScenario is one lockfile change the oracle records with the real
// tool and the writer replays: the tool locks manifest against stage 0 of
// the index, then, against stage 1, locks after (the manifest edit) with
// the moves (uv lock --upgrade-package name==version for a Refresh move).
type lockScenario struct {
	name     string
	stages   []map[string][]lockRelease
	manifest string
	after    string // "" keeps manifest
	moves    []ecosystem.LockMove
	// refuse is the writer's why, for a change it leaves to the tool.
	refuse string
	// input is the manifest's file name; "" is pyproject.toml.
	input string
	// compile is the pip-compile command line before the input, for pip-tools.
	compile []string
	// noInput runs pip-compile without naming the input; output is the
	// file it writes, "" for requirements.txt.
	noInput bool
	output  string
}

const lockDemo = "[project]\nname = \"demo\"\nversion = \"0.1.0\"\nrequires-python = \">=3.9\"\n"

// lockBase is the package set most scenarios start from.
func lockBase() map[string][]lockRelease {
	return map[string][]lockRelease{
		"requests": {
			{version: "2.30.0", requires: []string{"idna>=2.5", "urllib3<3,>=1.21.1", "certifi>=2017.4.17", `PySocks!=1.5.7,>=1.5.6; extra == "socks"`}, sdist: true, python: ">=3.7", day: 1},
			{version: "2.31.0", requires: []string{"idna>=2.5", "urllib3<3,>=1.21.1", "certifi>=2017.4.17", `PySocks!=1.5.7,>=1.5.6; extra == "socks"`}, sdist: true, python: ">=3.7", day: 30, micro: 123456},
		},
		"idna":               {{version: "3.6", sdist: true, day: 2}, {version: "3.7", python: ">=3.5", day: 40, micro: 100000}},
		"urllib3":            {{version: "2.2.1", python: ">=3.8", wheels: []string{"py3-none-any"}, sdist: true, day: 5, micro: 120000}},
		"certifi":            {{version: "2024.2.2", day: 6, micro: 1000}},
		"PySocks":            {{version: "1.7.1", wheels: []string{"py27-none-any", "py3-none-any"}, sdist: true}},
		"rich":               {{version: "13.7.0", requires: []string{"markdown-it-py>=2.2.0", "pygments<3.0.0,>=2.13.0", `typing-extensions<5.0,>=4.0.0; python_version < "3.11"`}}, {version: "13.7.1", requires: []string{"markdown-it-py>=2.2.0", "pygments<3.0.0,>=2.13.0", `typing-extensions<5.0,>=4.0.0; python_version < "3.11"`}}},
		"markdown-it-py":     {{version: "3.0.0", requires: []string{"mdurl~=0.1", `pytest; extra == "testing"`}}},
		"mdurl":              {{version: "0.1.2"}},
		"Pygments":           {{version: "2.17.2", requires: []string{`colorama>=0.4.6; extra == "windows-terminal"`}}},
		"typing_extensions":  {{version: "4.10.0", python: ">=3.8"}},
		"click":              {{version: "8.1.7", requires: []string{`colorama; platform_system == "Windows"`, `importlib-metadata; python_version < "3.8"`}}},
		"colorama":           {{version: "0.4.6", wheels: []string{"py2.py3-none-any"}, sdist: true}},
		"importlib-metadata": {{version: "7.0.1"}},
		"pytest":             {{version: "8.0.0", requires: []string{"iniconfig", "packaging", "pluggy<2.0,>=1.3.0", `exceptiongroup>=1.0.0rc8; python_version < "3.11"`, `tomli>=1.0.0; python_version < "3.11"`, `colorama; sys_platform == "win32"`}}},
		"iniconfig":          {{version: "2.0.0"}},
		"packaging":          {{version: "23.2"}, {version: "24.0"}},
		"pluggy":             {{version: "1.4.0"}},
		"exceptiongroup":     {{version: "1.2.0"}},
		"tomli":              {{version: "2.0.1"}},
		"markupsafe":         {{version: "2.1.5", wheels: []string{"cp38-cp38-manylinux_2_17_x86_64", "cp39-cp39-manylinux_2_17_x86_64", "cp39-cp39-win_amd64", "cp310-cp310-manylinux_2_17_x86_64", "cp310-cp310-macosx_10_9_universal2", "cp312-cp312-musllinux_1_1_aarch64", "cp313-cp313t-win_amd64", "pp310-pypy310_pp73-manylinux_2_17_x86_64", "pp38-pypy38_pp73-win_amd64"}, sdist: true, python: ">=3.7"}},
	}
}

// stage1 is stage 0 with new releases.
func stage1(base map[string][]lockRelease, add map[string][]lockRelease) map[string][]lockRelease {
	out := map[string][]lockRelease{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range add {
		out[k] = append(append([]lockRelease(nil), out[k]...), v...)
	}
	return out
}

// yankedNow is base with version of name yanked.
func yankedNow(base map[string][]lockRelease, name, version string) map[string][]lockRelease {
	out := stage1(base, nil)
	out[name] = slices.Clone(out[name])
	for i := range out[name] {
		if out[name][i].version == version {
			out[name][i].yanked = true
		}
	}
	return out
}

func uvScenarios() []lockScenario {
	b := lockBase()
	newer := stage1(b, map[string][]lockRelease{
		"requests":           {{version: "2.32.0", requires: []string{"idna>=2.5", "urllib3<3,>=1.21.1", "certifi>=2017.4.17", "charset-normalizer<4,>=2", `PySocks!=1.5.7,>=1.5.6; extra == "socks"`}, sdist: true, python: ">=3.8", day: 60}},
		"idna":               {{version: "3.8", day: 70}},
		"urllib3":            {{version: "2.2.2", python: ">=3.8", sdist: true, day: 71}},
		"certifi":            {{version: "2024.6.2", day: 72}},
		"rich":               {{version: "14.0.0", requires: []string{"markdown-it-py>=2.2.0", "pygments<3.0.0,>=2.13.0"}}},
		"packaging":          {{version: "24.1"}},
		"charset-normalizer": {{version: "3.3.2", wheels: []string{"py3-none-any", "cp39-cp39-win_amd64", "cp37-cp37m-win_amd64"}}},
	})
	deps := func(list ...string) string {
		if len(list) == 0 {
			return lockDemo + "dependencies = []\n"
		}
		return lockDemo + "dependencies = [\n    \"" + strings.Join(list, "\",\n    \"") + "\",\n]\n"
	}
	two := []map[string][]lockRelease{b, newer}
	// forked locks: idna's newest needs Python 3.10, so uv solves >=3.10
	// and <3.10 apart.
	fb := stage1(b, map[string][]lockRelease{"idna": {{version: "3.8", day: 70}, {version: "3.9", python: ">=3.10", day: 80}}})
	forked := []map[string][]lockRelease{fb, stage1(fb, map[string][]lockRelease{
		"certifi": {{version: "2024.6.2", day: 72}},
		"idna":    {{version: "3.10", python: ">=3.10", day: 90}},
		"rich":    {{version: "14.0.0", requires: []string{"markdown-it-py>=2.2.0", "pygments<3.0.0,>=2.13.0"}}},
	})}
	// a fork by platform: plat needs dep 2 on Windows only.
	pb := stage1(b, map[string][]lockRelease{
		"plat": {{version: "1.0", requires: []string{`dep>=2; sys_platform == "win32"`, `dep<2; sys_platform != "win32"`}}},
		"dep":  {{version: "1.0"}, {version: "2.0"}},
	})
	platform := []map[string][]lockRelease{pb, stage1(pb, map[string][]lockRelease{"dep": {{version: "1.1"}}})}
	wb := stage1(b, map[string][]lockRelease{
		"winonly":  {{version: "1.0", wheels: []string{"cp39-cp39-win_amd64", "cp39-cp39-win32", "cp39-cp39-manylinux_2_17_x86_64", "cp39-cp39-macosx_11_0_arm64", "cp39-abi3-macosx_10_9_universal2", "cp39-cp39-ios_13_0_arm64_iphoneos", "cp39-cp39-ios_13_0_x86_64_iphonesimulator"}, sdist: true}},
		"linuxarm": {{version: "1.0", wheels: []string{"cp39-cp39-manylinux_2_17_aarch64", "cp39-cp39-manylinux_2_17_x86_64", "cp39-cp39-win_amd64", "cp39-cp39-macosx_11_0_arm64", "cp39-cp39-ios_13_0_arm64_iphonesimulator", "cp39-cp39-ios_13_0_x86_64_iphonesimulator", "cp39-cp39-pyemscripten_2026_0_wasm32", "cp39-cp39-pyodide_2024_0_wasm32"}, sdist: true}},
	})
	// cov[toml] brings in tomli below Python 3.10 only, so its extra is
	// empty in the >=3.10 fork.
	fx := stage1(fb, map[string][]lockRelease{
		"cov":    {{version: "7.0", requires: []string{`tomli; python_version < "3.10" and extra == "toml"`}}},
		"pponly": {{version: "1.0", wheels: []string{"pp38-none-any", "pp39.pp310-none-any", "pp311-pypy311_pp73-manylinux_2_17_x86_64"}, sdist: true}},
	})
	stale := staleScenarios("uv", deps)
	forkedStale := stale[4]
	forkedStale.name = "forked " + forkedStale.name
	forkedStale.manifest, forkedStale.after = deps("idna", "left>=1", "right>=1"), deps("idna", "left>=2.0", "right>=1")
	forkedStale.stages = []map[string][]lockRelease{stage1(fb, forkedStale.stages[0]), stage1(fb, forkedStale.stages[1])}
	forkedExtra := []map[string][]lockRelease{fx, stage1(fx, nil)}
	twoExtras := lockDemo + "dependencies = [\"rich\"]\n\n[project.optional-dependencies]\ntest = [\"pytest\", \"packaging\"]\ntype = [\"pytest\"]\n\n[tool.uv.build-backend]\nmodule-name = \"demo\"\n"
	upper := strings.Replace(lockDemo, `">=3.9"`, `">=3.9,<3.13"`, 1)
	// exclude-newer: idna 3.8 is from 2024-03-11, 3.9 from 2024-03-21.
	eb := stage1(b, map[string][]lockRelease{"idna": {{version: "3.8", day: 70}, {version: "3.9", day: 80}}})
	excluded := []map[string][]lockRelease{eb, stage1(eb, map[string][]lockRelease{"idna": {{version: "3.10", day: 90}}})}
	cutoff := "\n[tool.uv]\nexclude-newer = \"2024-03-15T00:00:00Z\"\n"
	perPackage := "\n[tool.uv]\nexclude-newer = \"2024-03-12T00:00:00Z\"\n\n[tool.uv.exclude-newer-package]\nidna = false\ncertifi = \"2024-04-01T00:00:00Z\"\n"
	spans := "\n[tool.uv]\nexclude-newer = \"1 week\"\n\n[tool.uv.exclude-newer-package]\ncertifi = \"2 days\"\nidna = \"2024-03-15T00:00:00Z\"\n"
	return append([]lockScenario{
		{name: "exclude-newer add", stages: excluded, manifest: deps("rich") + cutoff, after: deps("idna", "rich") + cutoff,
			moves: []ecosystem.LockMove{{Name: "idna", Version: "3.8"}}},
		{name: "exclude-newer as an age", stages: two,
			manifest: deps("requests") + spans, after: deps("requests", "rich") + spans,
			moves: []ecosystem.LockMove{{Name: "rich", Version: "14.0.0"}}},
		{name: "exclude-newer per package", stages: []map[string][]lockRelease{b, stage1(newer, map[string][]lockRelease{"idna": {{version: "3.10", day: 90}}})},
			manifest: deps("requests") + perPackage, after: deps("requests", "rich") + perPackage,
			moves: []ecosystem.LockMove{{Name: "rich", Version: "14.0.0"}}},
		{name: "forked transitive move", stages: forked, manifest: deps("idna", "requests"),
			moves: []ecosystem.LockMove{{Name: "certifi", Version: "2024.6.2", Refresh: true}}},
		{name: "forked add", stages: forked, manifest: deps("idna"), after: deps("click>=8", "idna"),
			moves: []ecosystem.LockMove{{Name: "click", Version: "8.1.7"}}},
		{name: "forked move inside a fork", stages: forked, manifest: deps("idna", "rich"),
			moves:  []ecosystem.LockMove{{Name: "idna", Version: "3.10", Refresh: true}},
			refuse: "needs a full resolution: no version of idna fits"},
		{name: "forked manifest edit", stages: forked, manifest: deps("idna", "rich>=13,<14"), after: deps("idna", "rich>=14,<15"),
			moves: []ecosystem.LockMove{{Name: "rich", Version: "14.0.0"}}},
		{name: "forked remove the cause of the fork", stages: forked, manifest: deps("idna", "rich"), after: deps("rich")},
		{name: "forked remove a dependency", stages: forked, manifest: deps("idna", "requests", "rich"), after: deps("idna", "rich")},
		{name: "platform fork add", stages: platform, manifest: deps("plat"), after: deps("click>=8", "plat"),
			moves: []ecosystem.LockMove{{Name: "click", Version: "8.1.7"}}},
		{name: "platform fork move", stages: platform, manifest: deps("plat"),
			moves:  []ecosystem.LockMove{{Name: "dep", Version: "1.1", Refresh: true}},
			refuse: "needs a full resolution: no version of dep fits"},
		{name: "wheels by platform", stages: []map[string][]lockRelease{wb, stage1(wb, nil)},
			manifest: deps("rich", "winonly; sys_platform == 'win32'", "linuxarm; platform_machine == 'aarch64' and sys_platform == 'linux'"),
			after:    deps("click", "rich", "winonly; sys_platform == 'win32'", "linuxarm; platform_machine == 'aarch64' and sys_platform == 'linux'")},
		{name: "forked extra empty in one fork", stages: forkedExtra, manifest: deps("cov[toml]", "idna"),
			after: deps("cov[toml]", "idna", "pponly")},
		{name: "one requirement in two extras", stages: two, manifest: twoExtras,
			after: strings.Replace(twoExtras, `"rich"`, `"click", "rich"`, 1)},
		{name: "default groups", stages: two,
			manifest: deps("rich") + "\n[dependency-groups]\ndev = [\"pytest\"]\ndocs = [\"pygments\"]\n\n[tool.uv]\ndefault-groups = [\"docs\", \"dev\"]\n",
			after:    deps("click", "rich") + "\n[dependency-groups]\ndev = [\"pytest\"]\ndocs = [\"pygments\"]\n\n[tool.uv]\ndefault-groups = [\"docs\", \"dev\"]\n"},
		{name: "upper-bounded python", stages: two,
			manifest: upper + "dependencies = [\"markupsafe\", \"requests\"]\n",
			moves:    []ecosystem.LockMove{{Name: "requests", Version: "2.32.0", Refresh: true}}},
		{name: "move inside range", stages: two, manifest: deps("requests>=2", "rich>=13"),
			moves: []ecosystem.LockMove{{Name: "requests", Version: "2.32.0", Refresh: true}}},
		{name: "move to an older version than newest", stages: two, manifest: deps("idna>=3"),
			moves: []ecosystem.LockMove{{Name: "idna", Version: "3.7", Refresh: true}}},
		{name: "transitive move", stages: two, manifest: deps("requests>=2"),
			moves: []ecosystem.LockMove{{Name: "urllib3", Version: "2.2.2", Refresh: true}}},
		{name: "two moves", stages: two, manifest: deps("requests>=2", "rich>=13"),
			moves: []ecosystem.LockMove{{Name: "certifi", Version: "2024.6.2", Refresh: true}, {Name: "rich", Version: "13.7.1", Refresh: true}}},
		{name: "manifest edit past range", stages: two, manifest: deps("requests>=2", "rich>=13,<14"), after: deps("requests>=2", "rich>=14,<15"),
			moves: []ecosystem.LockMove{{Name: "rich", Version: "14.0.0"}}},
		{name: "manifest edit the lock already meets", stages: two, manifest: deps("rich>=13.7.0"), after: deps("rich>=13.7.1"),
			moves: []ecosystem.LockMove{{Name: "rich", Version: "13.7.1"}}},
		{name: "add a dependency", stages: two, manifest: deps("rich>=13"), after: deps("click>=8", "rich>=13"),
			moves: []ecosystem.LockMove{{Name: "click", Version: "8.1.7"}}},
		{name: "add with extras", stages: two, manifest: deps("rich>=13"), after: deps("requests[socks]>=2", "rich>=13"),
			moves: []ecosystem.LockMove{{Name: "requests", Version: "2.32.0"}}},
		{name: "remove a dependency", stages: two, manifest: deps("click>=8", "requests>=2", "rich>=13"), after: deps("click>=8", "rich>=13")},
		{name: "remove the last dependency", stages: two, manifest: deps("rich>=13"), after: deps()},
		{name: "groups and extras", stages: two,
			manifest: lockDemo + "dependencies = [\"rich>=13\"]\n\n[project.optional-dependencies]\nweb = [\"requests>=2\"]\ncli = [\"click\", \"colorama; os_name == 'nt'\"]\n\n[dependency-groups]\ndev = [\"pytest>=8\"]\nlint = [\"packaging\"]\n",
			moves:    []ecosystem.LockMove{{Name: "packaging", Version: "24.1", Refresh: true}}},
		{name: "legacy dev-dependencies", stages: two,
			manifest: lockDemo + "dependencies = [\"rich>=13\"]\n\n[tool.uv]\ndev-dependencies = [\"pytest>=8\"]\n",
			moves:    []ecosystem.LockMove{{Name: "packaging", Version: "24.1", Refresh: true}}},
		{name: "markers", stages: two,
			manifest: deps("click", "colorama ; platform_system == 'Windows'", "tomli; python_version < '3.11'", "exceptiongroup; python_version <= '3.10' and sys_platform != 'win32'", "iniconfig; python_version >= '3.8'", "pluggy ; implementation_name == 'cpython'"),
			moves:    []ecosystem.LockMove{{Name: "click", Version: "8.1.7", Refresh: true}}},
		{name: "parenthesized markers", stages: []map[string][]lockRelease{stage1(b, map[string][]lockRelease{
			"server": {{version: "1.0", requires: []string{"click>=7.0", `colorama>=0.4; (sys_platform == 'win32') and extra == 'standard'`, `uvloop!=0.15.0,>=0.14.0; (sys_platform != "win32" and (sys_platform != "cygwin" and platform_python_implementation != "PyPy")) and extra == "standard"`, `tomli; python_version < "3.11"`}}},
			"uvloop": {{version: "0.21.0"}},
		})}, manifest: deps("server[standard]")},
		{name: "wheel tags", stages: two, manifest: deps("markupsafe", "requests"),
			moves: []ecosystem.LockMove{{Name: "requests", Version: "2.32.0", Refresh: true}}},
		{name: "editable project", stages: two,
			manifest: deps("requests>=2") + "\n[build-system]\nrequires = [\"hatchling\"]\nbuild-backend = \"hatchling.build\"\n",
			moves:    []ecosystem.LockMove{{Name: "requests", Version: "2.32.0", Refresh: true}}},
		{name: "newest needs a newer python", stages: []map[string][]lockRelease{b, stage1(b, map[string][]lockRelease{
			"idna": {{version: "3.8", day: 70}, {version: "3.9", python: ">=3.10", day: 80}},
		})}, manifest: deps("rich"), after: deps("idna", "rich"), moves: []ecosystem.LockMove{{Name: "idna", Version: "3.8"}}},
		{name: "locked below a release for a newer python", stages: []map[string][]lockRelease{b, stage1(b, map[string][]lockRelease{
			"idna":    {{version: "3.9", python: ">=3.10", day: 80}},
			"certifi": {{version: "2024.6.2", day: 72}},
		})}, manifest: deps("requests"), moves: []ecosystem.LockMove{{Name: "certifi", Version: "2024.6.2", Refresh: true}}},
		{name: "newest is yanked or a pre-release", stages: []map[string][]lockRelease{b, stage1(b, map[string][]lockRelease{
			"idna": {{version: "3.8", day: 70}, {version: "3.9", yanked: true, day: 80}, {version: "4.0b1", day: 81}},
		})}, manifest: deps("rich"), after: deps("idna", "rich"), moves: []ecosystem.LockMove{{Name: "idna", Version: "3.8"}}},
		// uv keeps a yanked version the lockfile has.
		{name: "locked version is yanked", stages: []map[string][]lockRelease{b, stage1(yankedNow(b, "idna", "3.7"), map[string][]lockRelease{
			"idna":    {{version: "3.8", day: 70}},
			"certifi": {{version: "2024.6.2", day: 72}},
		})}, manifest: deps("requests"), moves: []ecosystem.LockMove{{Name: "certifi", Version: "2024.6.2", Refresh: true}}},
		{name: "fork on a python marker", stages: two, manifest: deps("rich"), after: deps("rich", "idna; python_version >= '3.10'")},
		{name: "included groups", stages: two,
			manifest: lockDemo + "dependencies = [\"rich>=13\"]\n\n[dependency-groups]\ndev = [\n    { include-group = \"test\" },\n    \"click\",\n]\ntest = [\"pytest>=8\", \"click\"]\n",
			moves:    []ecosystem.LockMove{{Name: "packaging", Version: "24.1", Refresh: true}}},
		{name: "extra that brings nothing", stages: []map[string][]lockRelease{stage1(b, map[string][]lockRelease{
			"cov": {{version: "7.0", provides: []string{"toml"}}},
		})}, manifest: lockDemo + "dependencies = [\"cov[toml]\", \"requests>=2\"]\n\n[project.optional-dependencies]\nsocks = [\"requests[socks]\"]\n\n[dependency-groups]\ndev = [\"cov[toml]\"]\n"},
		{name: "extra ruled out by python", stages: []map[string][]lockRelease{stage1(b, map[string][]lockRelease{
			"cov": {{version: "7.0", requires: []string{`tomli; python_version < "3.11" and extra == "toml"`}}},
		})}, manifest: strings.Replace(lockDemo, ">=3.9", ">=3.11", 1) + "dependencies = [\"cov[toml]\"]\n"},
		{name: "python bounds uv trims", stages: []map[string][]lockRelease{stage1(b, map[string][]lockRelease{
			"cov": {{version: "7.0", requires: []string{`tomli; python_full_version <= "3.11.0a6" and extra == "toml"`, `exceptiongroup; python_full_version < "3.11.0"`, `iniconfig; python_full_version > "3.8"`}}},
		})}, manifest: deps("cov[toml]")},
		{name: "graalpy wheels", stages: []map[string][]lockRelease{stage1(b, map[string][]lockRelease{
			"fastcore": {{version: "2.0", wheels: []string{"cp39-cp39-manylinux_2_17_x86_64", "graalpy38-graalpy240_38_native-manylinux_2_17_x86_64", "graalpy311-graalpy242_311_native-manylinux_2_17_x86_64", "graalpy312-graalpy250_312_native-macosx_10_12_x86_64"}, sdist: true}},
		})}, manifest: deps("fastcore")},
		{name: "move that conflicts", stages: two, manifest: deps("requests>=2", "urllib3<2.2.2"),
			moves:  []ecosystem.LockMove{{Name: "urllib3", Version: "2.2.2", Refresh: true}},
			refuse: "needs a full resolution: no version of urllib3 fits"},
	}, append(append(pickScenarios("uv", deps), uvSplitScenarios(deps)...), append(stale, forkedStale)...)...)
}

// uvSplitScenarios are edits after which uv splits the resolution by Python,
// or takes uv.lock as up to date.
func uvSplitScenarios(deps func(deps ...string) string) []lockScenario {
	r := func(version, python string, requires ...string) lockRelease {
		return lockRelease{version: version, python: python, requires: requires}
	}
	index := map[string][]lockRelease{
		"base": {r("1.0", "")},
		"app":  {r("1.0", "", "lib"), r("2.0", ">=3.10", "lib", "tail")},
		"lib":  {r("1.0", ""), r("2.0", ">=3.12"), r("3.0", ">=3.13")},
		"tail": {r("1.0", ">=3.10")},
		"old":  {r("1.0", "", "lib<3"), r("2.0", ">=3.11", "base>=2")},
		"late": {r("1.0", "", "base", `tail; python_version >= "3.10"`)},
		"beta": {r("1.0", ""), r("2.0rc1", ""), r("2.0", "", "base>=2")},
	}
	two := []map[string][]lockRelease{index, index}
	// uv decides elk under its marker apart, and meets elk 1.2 on the way.
	marked := map[string][]lockRelease{
		"cat": {r("1.1", "", "dog<2.0")},
		"dog": {r("1.2", "", `elk>=1.0,<2.1; sys_platform != "win32"`)},
		"elk": {r("1.1", ""), r("1.2", ">=3.13"), r("2.0", "")},
	}
	// dog keeps conflicting until uv decides elk before bee.
	often := map[string][]lockRelease{
		"ant": {r("1.2", "")},
		"bee": {r("1.2", ""), r("2.0", "", "dog>=1.0", "fox>=2.1"), r("2.1", "", "dog>=1.0,<2.0", "fox")},
		"cat": {r("2.1", "", "elk", "ant", `bee; extra == "y"`)},
		"dog": {r("1.0", "", "fox<1.1"), r("1.1", "", "bee~=1.1"), r("2.0", "", "elk==3.*", "fox<1.1"), r("2.1", "", "elk<1.2"), r("3.0", "", "fox==1.1", "elk>=1.1")},
		"elk": {r("1.0", ""), r("1.2", "", "dog"), r("2.1", "")},
		"fox": {r("1.0", ""), r("1.1", ""), r("3.0", "")},
	}
	// What bee[y] requires is decided after what bee does.
	extra := map[string][]lockRelease{
		"bee": {r("1.2", "", `cat>=2.0; extra == "y"`), r("2.1", "", "dog", `elk<2.1; extra == "y"`)},
		"cat": {r("1.1", ""), r("3.0", "", "elk")},
		"dog": {r("1.0", ""), r("2.0", ""), r("3.0", "", "elk>=1.1,<2.0")},
		"elk": {r("1.0", ""), r("1.1", ""), r("2.0", "")},
	}
	// Both extras of one requirement bring in lib.
	both := map[string][]lockRelease{
		"app":  {r("1.0", "", `lib<3; extra == "x"`, `base; extra == "y"`), r("2.0", "", `lib<2; extra == "x"`, `lib>=2; extra == "y"`)},
		"base": {r("1.0", "")},
		"lib":  {r("1.0", ""), r("2.0", ""), r("3.0", "")},
	}
	twice := func(index map[string][]lockRelease) []map[string][]lockRelease {
		return []map[string][]lockRelease{index, index}
	}
	pin := func(name, version string) []ecosystem.LockMove {
		return []ecosystem.LockMove{{Name: name, Version: version}}
	}
	return []lockScenario{
		{name: "add what splits more than once", stages: two, manifest: deps("base"), after: deps("app", "base"), moves: pin("app", "2.0")},
		{name: "add what conflicts in one part of a split", stages: two, manifest: deps("base"), after: deps("base", "lib", "old"), moves: pin("old", "1.0")},
		{name: "add what requires another on newer Pythons", stages: two, manifest: deps("base"), after: deps("base", "late"), moves: pin("late", "1.0")},
		{name: "add what only fits as a pre-release", stages: two, manifest: deps("base"), after: deps("base", "beta>1"), moves: pin("beta", "2.0rc1")},
		{name: "move down to where a marker splits", stages: twice(marked), manifest: deps("cat", "dog", "elk==2.0"), after: deps("cat", "dog", "elk<1.2"), moves: pin("elk", "1.1")},
		{name: "ask for an extra whose packages keep conflicting", stages: twice(often), manifest: deps("cat>=2.0", "fox"), after: deps("cat[y]>=1.0", "fox"), moves: pin("cat", "2.1")},
		{name: "add what an extra conflicts with", stages: twice(extra), manifest: deps("bee[y]"), after: deps("bee[y]", "cat<3.0"), moves: pin("cat", "1.1")},
		{name: "add with two extras that conflict", stages: twice(both), manifest: deps("base"), after: deps("app[x,y]", "base"), moves: pin("app", "1.0")},
		{name: "add the first package", stages: two, manifest: deps(), after: deps("base"), moves: pin("base", "1.0")},
		{name: "write a range otherwise", stages: two, manifest: deps("base>=1.0,<2.0"), after: deps("base~=1.0"), moves: pin("base", "1.0")},
		{name: "drop a marker every Python meets", stages: two, manifest: deps("base; python_version >= '3.8'"), after: deps("base"), moves: pin("base", "1.0")},
	}
}

// lockGolden is where a scenario's recording lives.
func lockGolden(tool, name string) string {
	return filepath.Join("testdata", "lockwrite", tool, strings.ReplaceAll(name, " ", "-"))
}

// indexPlaceholder stands for the index's address in recordings.
const indexPlaceholder = "http://index.test/"

// TestUVLockScenarios replays each recorded uv lock: the writer, given the
// first lockfile, the edit, and the moves, must write what uv wrote byte
// for byte, or refuse what the scenario says it refuses.
func TestUVLockScenarios(t *testing.T) {
	for _, sc := range uvScenarios() {
		t.Run(sc.name, func(t *testing.T) { replayLockScenario(t, "uv", "uv.lock", sc) })
	}
}

func replayLockScenario(t *testing.T, tool, lockName string, sc lockScenario) {
	golden := lockGolden(tool, sc.name)
	lock0, err := os.ReadFile(filepath.Join(golden, "lock0"))
	if err != nil {
		t.Skipf("not recorded: %v", err)
	}
	want, wantErr := os.ReadFile(filepath.Join(golden, "lock1"))
	toolErr, _ := os.ReadFile(filepath.Join(golden, "error.txt"))
	replayLock(t, lockName, sc, lock0, want, wantErr, toolErr)
}

// replayLock is replayLockScenario with the recordings given: lock0, and
// want (or wantErr when the tool refused, with toolErr its output).
func replayLock(t *testing.T, lockName string, sc lockScenario, lock0, want []byte, wantErr error, toolErr []byte) {
	x := &lockIndex{stages: sc.stages[len(sc.stages)-1:]}
	base := serveLockIndex(t, x)
	dir := filepath.Join(t.TempDir(), "demo")
	manifest := filepath.Join(dir, "pyproject.toml")
	putFile(t, manifest, sc.manifest)
	lockfile := filepath.Join(dir, lockName)
	putFile(t, lockfile, strings.ReplaceAll(string(lock0), indexPlaceholder, base))
	a := New(Options{Index: base + "simple/", Env: func(string) string { return "" },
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
	change, held, ok, why, err := a.WriteLock(context.Background(), lockfile, changes, sc.moves)
	if sc.refuse != "" {
		if ok || why != sc.refuse {
			t.Fatalf("ok=%v why=%q err=%v, want refusal %q", ok, why, err, sc.refuse)
		}
		return
	}
	if err != nil || !ok {
		t.Fatalf("ok=%v why=%q err=%v (uv: %s)", ok, why, err, toolErr)
	}
	if errors.Is(wantErr, os.ErrNotExist) {
		t.Fatalf("uv refused but guget wrote: %s", toolErr)
	}
	got := lock0
	if change.Path != "" {
		got = []byte(strings.ReplaceAll(string(change.After), base, indexPlaceholder))
	}
	if string(got) != string(want) {
		t.Errorf("held %v\n%s", held, lineDiff(string(want), string(got)))
	}
}

// TestUVLockDynamicVersion replays "included groups" with the project's
// version dynamic. uv leaves a dynamic version out of uv.lock (as in
// fastapi/sqlmodel's), so the recordings lose the demo version line; a
// uv.lock that still records one is refused.
func TestUVLockDynamicVersion(t *testing.T) {
	var sc lockScenario
	for _, s := range uvScenarios() {
		if s.name == "included groups" {
			sc = s
		}
	}
	golden := lockGolden("uv", sc.name)
	lock0, err := os.ReadFile(filepath.Join(golden, "lock0"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join(golden, "lock1"))
	if err != nil {
		t.Fatal(err)
	}
	const static = "name = \"demo\"\nversion = \"0.1.0\"\n"
	sc.manifest = strings.Replace(sc.manifest, "version = \"0.1.0\"\n", "dynamic = [\"version\"]\n", 1)
	unversioned := func(b []byte) []byte {
		if !strings.Contains(string(b), static) {
			t.Fatalf("no demo version in %s", b)
		}
		return []byte(strings.Replace(string(b), static, "name = \"demo\"\n", 1))
	}
	t.Run("left out", func(t *testing.T) {
		replayLock(t, "uv.lock", sc, unversioned(lock0), unversioned(want), nil, nil)
	})
	t.Run("still recorded", func(t *testing.T) {
		sc := sc
		sc.refuse = "the project's version changed since uv.lock was written"
		replayLock(t, "uv.lock", sc, lock0, nil, nil, nil)
	})
}

// lineDiff shows the first lines where want and got part.
func lineDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var a, b string
		if i < len(w) {
			a = w[i]
		}
		if i < len(g) {
			b = g[i]
		}
		if a != b {
			lo := max(0, i-3)
			var out strings.Builder
			for j := lo; j < i+4; j++ {
				if j < len(w) {
					out.WriteString("want " + w[j] + "\n")
				}
			}
			for j := lo; j < i+4; j++ {
				if j < len(g) {
					out.WriteString("got  " + g[j] + "\n")
				}
			}
			return "line " + strconv.Itoa(i+1) + ":\n" + out.String()
		}
	}
	return "equal"
}

func putFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestUVRegistry has what uv 0.14 records in uv.lock for an index.
func TestUVRegistry(t *testing.T) {
	for _, c := range []struct {
		ref  indexRef
		want string
	}{
		{indexRef{url: DefaultIndex}, "https://pypi.org/simple"},
		{indexRef{url: "http://127.0.0.1/simple", from: "UV_INDEX_URL"}, "http://127.0.0.1/simple"},
		{indexRef{url: "http://127.0.0.1/simple/", from: "UV_INDEX_URL"}, "http://127.0.0.1/simple/"},
		{indexRef{url: "http://u:p@127.0.0.1/simple/", from: "pyproject.toml"}, "http://127.0.0.1/simple/"},
		{indexRef{url: "http://u@127.0.0.1/simple", from: "pyproject.toml"}, "http://127.0.0.1/simple"},
	} {
		if got := uvRegistry(c.ref); got != c.want {
			t.Errorf("%s: %s, want %s", c.ref.url, got, c.want)
		}
	}
}
