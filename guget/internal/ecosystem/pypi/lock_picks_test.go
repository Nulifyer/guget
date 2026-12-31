package pypi

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// pickScenarios are versions the user picked, for the tool named: deps
// writes its manifest. The oracle runs the tool's own command for the
// version: uv lock and pip-compile --upgrade-package NAME==VERSION, poetry
// add and pdm add NAME==VERSION.
func pickScenarios(tool string, deps func(deps ...string) string) []lockScenario {
	b := stage1(lockBase(), map[string][]lockRelease{
		"idna":  {{version: "3.8", day: 70}},
		"rich":  {{version: "14.0.0", requires: []string{"markdown-it-py>=2.2.0", "pygments<3.0.0,>=2.13.0"}}},
		"needy": {{version: "1.0", requires: []string{"idna>=3.7"}}},
		"urlkit": {
			{version: "1.0"},
			{version: "1.1", provides: []string{"security"}, requires: []string{
				`brotli>=1.0.9; (platform_python_implementation == "CPython") and extra == "brotli"`,
				`pysocks!=1.5.7,<2.0,>=1.5.6; extra == "socks_proxy"`, `h2<5,>=4; extra == "h2"`, `anyio; extra == "h2"`}},
			{version: "2.0", requires: []string{`h2<6,>=5; extra == "h2"`, `idna>=3.6; extra == "all"`}},
		},
	})
	stages := []map[string][]lockRelease{b, b}
	pick := func(name, version string) []ecosystem.LockMove {
		return []ecosystem.LockMove{{Name: name, Version: version, Picked: "pyproject.toml"}}
	}
	out := []lockScenario{
		{name: "pick lower, range as written", manifest: deps("idna>=3.6", "rich>=13"), moves: pick("idna", "3.6")},
		{name: "pick lower past the range", manifest: deps("idna>=3.7", "rich>=13"), after: deps("idna>=3.6", "rich>=13"), moves: pick("idna", "3.6")},
		{name: "pick lower of a package another needs", manifest: deps("idna>=3.8", "requests>=2"), after: deps("idna>=3.7", "requests>=2"), moves: pick("idna", "3.7")},
		{name: "pick lower with requirements", manifest: deps("requests>=2.31"), after: deps("requests>=2.30.0"), moves: pick("requests", "2.30.0")},
		{name: "pick higher below the newest", manifest: deps("idna>=3.6,<3.7"), after: deps("idna>=3.7"), moves: pick("idna", "3.7")},
		{name: "pick lower that requires other packages", manifest: deps("rich>=14"), after: deps("rich>=13.7.1"), moves: pick("rich", "13.7.1")},
		{name: "pick lower than another package allows", manifest: deps("idna>=3.7", "needy"), after: deps("idna>=3.6", "needy"), moves: pick("idna", "3.6")},
		{name: "pick lower with other extras", manifest: deps("urlkit>=2"), after: deps("urlkit>=1.1"), moves: pick("urlkit", "1.1")},
		{name: "pick lower without extras", manifest: deps("urlkit>=2"), after: deps("urlkit>=1.0"), moves: pick("urlkit", "1.0")},
		{name: "pick higher with extras", manifest: deps("urlkit<1.1"), after: deps("urlkit>=1.1"), moves: pick("urlkit", "1.1")},
	}
	for i := range out {
		out[i].stages = stages
	}
	changes, blocked := &out[5], &out[6]
	blocked.refuse = "needy needs idna >=3.7"
	// urlkit 1.1 names an extra socks_proxy, which Poetry 1.1 keeps
	// and 1.2 normalizes in one lock version.
	if tool == "poetry-1.1.15" || tool == "poetry-1.2.2" {
		out[7].refuse, out[9].refuse = "urlkit 1.1 has other extras than 2.0", "urlkit 1.1 has other extras than 1.0"
	}
	switch tool {
	case "uv":
		blocked.refuse = "needs a full resolution: idna 3.6 is ruled out later"
	case "pip-tools", "pdm":
	default:
		changes.refuse = "rich 13.7.1 requires other packages than 14.0.0: typing-extensions is not locked"
		if poetry, is1 := strings.CutPrefix(tool, "poetry-1."); is1 && poetry < "5" {
			changes.refuse = "rich 13.7.1 requires other packages than 14.0.0: guget does not search as this version of Poetry does"
		} else if is1 {
			changes.refuse = "rich 13.7.1 requires other packages than 14.0.0: rich requires a package under a marker"
		}
	}
	return out
}

// pickedArgs are sc's picked versions as the tools' commands take them,
// NAME==VERSION.
func pickedArgs(sc lockScenario) []string {
	var args []string
	for _, m := range sc.moves {
		if m.Picked != "" {
			args = append(args, m.Name+"=="+m.Version)
		}
	}
	return args
}

var lockHashLine = regexp.MustCompile(`(?m)^(content[-_]hash = ")(sha256:)?[0-9a-f]+"$`)

// rangedHash is want, a lockfile poetry add or pdm add wrote for the exact
// version, with the hash of sc's manifest as guget leaves it. A lockfile
// without a hash is want.
func rangedHash(t *testing.T, lockName string, sc lockScenario, want string) string {
	t.Helper()
	if len(pickedArgs(sc)) == 0 || !lockHashLine.MatchString(want) {
		return want
	}
	manifest := sc.after
	if manifest == "" {
		manifest = sc.manifest
	}
	hash := ""
	if lockName == "pdm.lock" {
		p, why, err := readPDMProject([]byte(manifest))
		if err != nil || why != "" {
			t.Fatal(why, err)
		}
		hash = p.hash
	} else {
		l, why, err := parsePoetryLock([]byte(want))
		if err != nil || why != "" {
			t.Fatal(why, err)
		}
		p, why, err := readPoetryProject([]byte(manifest), l.v1)
		if err != nil || why != "" {
			t.Fatal(why, err)
		}
		hash = p.hash
	}
	return lockHashLine.ReplaceAllString(want, "${1}${2}"+hash+`"`)
}

// Each tool's scenarios end with the picks its writer covers.
func TestPickScenariosAreRecorded(t *testing.T) {
	for tool, scs := range map[string][]lockScenario{"uv": uvScenarios(), "poetry": poetryScenarios(), "pdm": pdmScenarios(), "pip-tools": pipScenarios()} {
		n := 0
		for _, sc := range scs {
			if len(pickedArgs(sc)) == 0 {
				continue
			}
			n++
			if data := lockGolden(tool, sc.name); !slices.ContainsFunc([]string{"lock1", "error.txt"}, func(f string) bool { return fileExists(data + "/" + f) }) {
				t.Errorf("%s: %q is not recorded", tool, sc.name)
			}
		}
		if n < 10 {
			t.Errorf("%s has %d picks", tool, n)
		}
	}
}

// poetry1Deps is a Poetry 1 dependency table's lines for deps
// ("idna>=3.6").
func poetry1Deps(deps []string) []string {
	var out []string
	for _, d := range deps {
		name, spec := d, "*"
		if at := strings.IndexAny(d, "<>="); at > 0 {
			name, spec = d[:at], d[at:]
		}
		out = append(out, name+` = "`+spec+`"`)
	}
	return out
}
