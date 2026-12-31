package arbor

import (
	"fmt"
	"math/rand/v2"
	"strings"
)

func init() {
	scenarios = append(scenarios, moreScenarios...)
	scenarios = append(scenarios, overrideScenarios...)
	scenarios = append(scenarios, flagScenarios...)
	for seed := range 40 {
		// npm install refuses these two (ERESOLVE), so no lockfile exists.
		if seed == 25 || seed == 26 {
			continue
		}
		scenarios = append(scenarios, randomScenario(uint64(seed)))
	}
	// A peer and a dependency resolved in one step, in npm's order.
	for _, seed := range []uint64{2681, 3271, 4918} {
		scenarios = append(scenarios, randomScenario(seed))
	}
	// npm install with nothing changed still recomputes the flags and
	// drops what is extraneous: these lockfiles of npm's own first install
	// change on a rerun.
	for _, seed := range rerunChanges {
		sc := randomScenario(seed)
		sc.name = "rerun-" + sc.name
		sc.after, sc.afterWorkspace, sc.update = "", nil, nil
		scenarios = append(scenarios, sc)
	}
}

// rerunChanges are the random scenarios whose first lockfile npm changes
// when it runs again on the same package.json.
var rerunChanges = []uint64{29, 35, 5357}

// devs gives a version devDependencies, which its manifest lists but npm
// installs only for a project's own packages.
func (f fakeVersion) devs(deps ...string) fakeVersion {
	f.extra = map[string]any{"devDependencies": pairs(deps)}
	return f
}

var moreScenarios = []scenario{
	{
		name: "pinned-family-update-hoists",
		registry: []fakePackage{
			pkg("tse", v("1.0.0", 0).with("plugin", "1.0.0", "parser", "1.0.0", "estree", "1.0.0", "utils", "1.0.0"),
				v("1.1.0", 1).with("plugin", "1.1.0", "parser", "1.1.0", "estree", "1.1.0", "utils", "1.1.0")),
			pkg("plugin", v("1.0.0", 0).with("type-utils", "1.0.0", "utils", "1.0.0"), v("1.1.0", 1).with("type-utils", "1.1.0", "utils", "1.1.0")),
			pkg("parser", v("1.0.0", 0).with("estree", "1.0.0"), v("1.1.0", 1).with("estree", "1.1.0")),
			pkg("type-utils", v("1.0.0", 0).with("estree", "1.0.0", "utils", "1.0.0"), v("1.1.0", 1).with("estree", "1.1.0", "utils", "1.1.0")),
			pkg("utils", v("1.0.0", 0).with("estree", "1.0.0"), v("1.1.0", 1).with("estree", "1.1.0")),
			pkg("estree", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg:    `{"name":"app","version":"1.0.0","devDependencies":{"tse":"^1.0.0","type-utils":"^1.0.0","utils":"^1.0.0"}}`,
		update: []string{"tse"},
	},
	{
		name: "pinned-family-update-hoists-nested-dep",
		registry: []fakePackage{
			pkg("tse", v("1.0.0", 0).with("plugin", "1.0.0", "parser", "1.0.0", "estree", "1.0.0", "utils", "1.0.0"),
				v("1.1.0", 1).with("plugin", "1.1.0", "parser", "1.1.0", "estree", "1.1.0", "utils", "1.1.0")),
			pkg("plugin", v("1.0.0", 0).with("type-utils", "1.0.0", "utils", "1.0.0"), v("1.1.0", 1).with("type-utils", "1.1.0", "utils", "1.1.0")),
			pkg("parser", v("1.0.0", 0).with("estree", "1.0.0"), v("1.1.0", 1).with("estree", "1.1.0")),
			pkg("type-utils", v("1.0.0", 0).with("estree", "1.0.0", "utils", "1.0.0"), v("1.1.0", 1).with("estree", "1.1.0", "utils", "1.1.0")),
			pkg("utils", v("1.0.0", 0).with("estree", "1.0.0"), v("1.1.0", 1).with("estree", "1.1.0")),
			pkg("estree", v("1.0.0", 0).with("mm", "^2.0.0"), v("1.1.0", 1).with("mm", "^2.0.0")),
			pkg("mm", v("1.0.0", 0), v("2.0.0", 0), v("2.1.0", 1)),
		},
		pkg:    `{"name":"app","version":"1.0.0","devDependencies":{"tse":"^1.0.0","type-utils":"^1.0.0","utils":"^1.0.0","mm":"^1.0.0"}}`,
		update: []string{"tse"},
	},
	{
		name: "alias-peer-met-by-linked-package",
		registry: []fakePackage{
			pkg("est", v("1.0.0", 0), fakeVersion{v: "1.1.0", stage: 1, peer: map[string]string{"@t/native": "npm:ts@>=1.0.0-dev.1 || >=1.0.0-beta <1.0.0-dev"}, peerOptional: []string{"@t/native"}}),
			pkg("ts", v("1.0.0", 0), v("1.2.0", 0)),
			pkg("par", v("1.0.0", 0).with("est", "^1.0.0")),
		},
		pkg: `{"name":"root","version":"1.0.0","workspaces":["packages/*"],"devDependencies":{"@t/native":"file:./packages/ts","par":"^1.0.0"}}`,
		workspaces: map[string]string{
			"packages/ts": `{"name":"@t/ts","version":"1.0.0"}`,
		},
		update: []string{"est"},
	},
	{
		name: "add-package-the-tree-has",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0")),
			pkg("b", v("1.0.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","b":"^1.0.0"}}`,
	},
	{
		name: "remove-package-still-needed",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0")),
			pkg("b", v("1.0.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0"},"devDependencies":{"b":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
	},
	{
		name: "workspace-adds-package-the-tree-has",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0")),
			pkg("b", v("1.0.0", 0)),
		},
		pkg: `{"name":"root","version":"1.0.0","workspaces":["packages/*"],"dependencies":{"a":"^1.0.0"}}`,
		workspaces: map[string]string{
			"packages/x": `{"name":"x","version":"1.0.0"}`,
		},
		afterWorkspace: map[string]string{
			"packages/x": `{"name":"x","version":"1.0.0","dependencies":{"b":"^1.0.0"}}`,
		},
	},
	{
		name: "registry-dev-dependencies-not-installed",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).devs("d", "^1.0.0"), v("1.1.0", 1).with("b", "^1.0.0").devs("d", "^1.0.0", "e", "git+https://example.invalid/e.git")),
			pkg("b", v("1.0.0", 0).devs("d", "^1.0.0")),
			pkg("c", v("1.0.0", 0).devs("e", "file:.", "d", "^1.0.0")),
			pkg("d", v("1.0.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.1.0","c":"^1.0.0"}}`,
	},
	{
		name: "peer-meets-root-dependency",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("1.2.0", 0), v("1.3.0", 0), v("2.0.0", 0)),
			pkg("plugin", v("1.0.0", 0).peers("host", "^1.2.0")),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"host":"~1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"host":"^1.0.0","plugin":"^1.0.0"}}`,
	},
	{
		name: "peer-conflict-on-major-bump",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("plugin", v("1.0.0", 0).peers("host", "^1.0.0")),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"host":"^1.0.0","plugin":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"host":"^2.0.0","plugin":"^1.0.0"}}`,
	},
	{
		name: "peer-conflict-error",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("plugin", v("1.0.0", 0).peers("host", "^1.0.0")),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"host":"^2.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"host":"^2.0.0","plugin":"^1.0.0"}}`,
	},
	{
		name: "peer-of-a-transitive-dependency",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("plugin", v("1.0.0", 0).peers("host", "^1.0.0")),
			pkg("framework", v("1.0.0", 0).with("plugin", "^1.0.0"), v("1.1.0", 1).with("plugin", "^1.0.0", "extra", "^1.0.0")),
			pkg("extra", v("1.0.0", 0).peers("host", "*")),
		},
		pkg:    `{"name":"app","version":"1.0.0","dependencies":{"framework":"^1.0.0","host":"^2.0.0"}}`,
		update: []string{"framework"},
	},
	{
		name: "optional-peer",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("2.0.0", 0)),
			{name: "plugin", versions: []fakeVersion{{v: "1.0.0", peer: map[string]string{"host": "^1.0.0", "other": "^1.0.0"}, peerOptional: []string{"other"}}}},
			pkg("other", v("1.0.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"plugin":"^1.0.0"}}`,
	},
	{
		name: "update-transitive-name",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("deep", "^1.0.0")),
			pkg("b", v("1.0.0", 0).with("deep", "~1.0.0")),
			pkg("deep", v("1.0.0", 0), v("1.0.5", 1), v("1.3.0", 1)),
		},
		pkg:    `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","b":"^1.0.0"}}`,
		update: []string{"deep"},
	},
	{
		name: "replace-keeps-children",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0", "c", "^1.0.0"), v("1.1.0", 1).with("b", "^1.0.0", "c", "^2.0.0")),
			pkg("b", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("c", v("1.0.0", 0), v("2.0.0", 0)),
		},
		pkg:    `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","b":"^2.0.0","c":"^2.0.0"}}`,
		update: []string{"a"},
	},
	{
		name: "nested-copies-dedupe",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("shared", "^2.0.0")),
			pkg("b", v("1.0.0", 0).with("shared", "^2.0.0")),
			pkg("shared", v("1.0.0", 0), v("2.0.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","b":"^1.0.0","shared":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","b":"^1.0.0","shared":"^2.0.0"}}`,
	},
	{
		name: "cycle",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0"), v("1.1.0", 1).with("b", "^1.1.0")),
			pkg("b", v("1.0.0", 0).with("a", "^1.0.0"), v("1.1.0", 1).with("a", "^1.0.0")),
		},
		pkg:    `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
		update: []string{"a"},
	},
	{
		name: "dev-optional",
		registry: []fakePackage{
			pkg("x", v("1.0.0", 0).with("both", "^1.0.0")),
			pkg("y", v("1.0.0", 0).optional("both", "^1.0.0")),
			pkg("both", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg:    `{"name":"app","version":"1.0.0","devDependencies":{"x":"^1.0.0"},"optionalDependencies":{"y":"^1.0.0"}}`,
		update: []string{"both"},
	},
	{
		name: "dependency-and-dev-dependency",
		registry: []fakePackage{
			pkg("x", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"x":"^1.0.0"},"devDependencies":{"x":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"x":"^1.1.0"},"devDependencies":{"x":"^1.1.0"}}`,
	},
	{
		name: "missing-optional-dependency",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).optional("gone", "^1.0.0", "here", "^1.0.0")),
			pkg("here", v("1.0.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
	},
	{
		name:            "lockfile-version-2-peer-only-requires",
		lockfileVersion: 2,
		registry: []fakePackage{
			pkg("plugin", v("1.0.0", 0).peers("host", "^1.0.0")),
			pkg("opt", v("1.0.0", 0).peers("host", "^1.0.0")),
			pkg("host", v("1.0.0", 0)),
			pkg("x", v("1.0.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"plugin":"^1.0.0","host":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"plugin":"^1.0.0","host":"^1.0.0","opt":"^1.0.0","x":"^1.0.0"}}`,
	},
	{
		name:            "lockfile-version-2",
		lockfileVersion: 2,
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0", "c", "^1.0.0"), v("2.0.0", 0).with("b", "^2.0.0")),
			pkg("b", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("c", v("1.0.0", 0).with("b", "^1.0.0").peers("p", "^1.0.0")),
			pkg("p", v("1.0.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","c":"^1.0.0"},"devDependencies":{"alias":"npm:b@^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"a":"^2.0.0","c":"^1.0.0"},"devDependencies":{"alias":"npm:b@^1.0.0"}}`,
	},
	{
		name: "overrides",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0")),
			pkg("b", v("1.0.0", 0), v("1.1.0", 0), v("2.0.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0"},"overrides":{"b":"1.1.0"}}`,
	},
	{
		name: "formatting-follows-package-json",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg:    "{\r\n\t\"name\": \"app\",\r\n\t\"version\": \"1.0.0\",\r\n\t\"dependencies\": {\r\n\t\t\"a\": \"^1.0.0\"\r\n\t}\r\n}\r\n",
		update: []string{"a"},
	},
}

// randomScenario is a registry of interlinked packages, a project on some
// of them, then new releases and a change: ranges moved, a dependency
// added and one removed, or an npm update of a few names.
func randomScenario(seed uint64) scenario {
	r := rand.New(rand.NewPCG(seed, 99))
	n := 14 + int(seed%3)*4
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("p%02d", i)
	}
	type ver struct{ major, minor, stage int }
	vers := make([][]ver, n)
	for i := range names {
		for major := 1; major <= 1+r.IntN(3); major++ {
			for minor := 0; minor <= r.IntN(3); minor++ {
				stage := 0
				if r.IntN(4) == 0 && len(vers[i]) > 0 {
					stage = 1
				}
				vers[i] = append(vers[i], ver{major, minor, stage})
			}
		}
	}
	rangeFor := func(t ver) string {
		switch r.IntN(4) {
		case 0:
			return fmt.Sprintf("~%d.%d.0", t.major, t.minor)
		case 1:
			return fmt.Sprintf("%d.x", t.major)
		}
		return fmt.Sprintf("^%d.%d.0", t.major, t.minor)
	}
	// target is a version of package j published by stage.
	target := func(j, stage int) ver {
		var ok []ver
		for _, x := range vers[j] {
			if x.stage <= stage {
				ok = append(ok, x)
			}
		}
		return ok[r.IntN(len(ok))]
	}
	var reg []fakePackage
	for i, name := range names {
		var versions []fakeVersion
		for _, x := range vers[i] {
			fv := fakeVersion{v: fmt.Sprintf("%d.%d.0", x.major, x.minor), stage: x.stage}
			deps := map[string]string{}
			for k := 0; k < r.IntN(4); k++ {
				j := i + 1 + r.IntN(n)
				if j >= n {
					continue
				}
				deps[names[j]] = rangeFor(target(j, x.stage))
			}
			if len(deps) > 0 {
				fv.deps = deps
			}
			if r.IntN(6) == 0 && i+1 < n {
				fv.opt = map[string]string{names[n-1]: "*"}
			}
			// From seed 12 on, some packages peer on a later one.
			if seed >= 12 && r.IntN(5) == 0 && i+2 < n {
				j := i + 2 + r.IntN(n-i-2)
				fv.peer = map[string]string{names[j]: rangeFor(target(j, x.stage))}
				if r.IntN(3) == 0 {
					fv.peerOptional = []string{names[j]}
				}
			}
			versions = append(versions, fv)
		}
		reg = append(reg, fakePackage{name: name, versions: versions})
	}
	rootDeps := func(pick []int, stage int, bump bool) string {
		var deps, dev []string
		for k, i := range pick {
			t := target(i, 0)
			spec := rangeFor(t)
			if bump && k%2 == 0 {
				top := vers[i][len(vers[i])-1]
				spec = fmt.Sprintf("^%d.0.0", top.major)
			}
			entry := fmt.Sprintf("%q:%q", names[i], spec)
			if k%3 == 2 {
				dev = append(dev, entry)
			} else {
				deps = append(deps, entry)
			}
		}
		return fmt.Sprintf(`{"name":"rand","version":"1.0.0","dependencies":{%s},"devDependencies":{%s}}`, strings.Join(deps, ","), strings.Join(dev, ","))
	}
	pick := []int{0, 1, 2 + r.IntN(4), 6 + r.IntN(4)}
	sc := scenario{name: fmt.Sprintf("random-%02d", seed), registry: reg}
	sc.pkg = rootDeps(pick, 0, false)
	switch seed % 3 {
	case 0:
		sc.update = []string{names[pick[0]], names[5+int(seed)%6]}
	case 1:
		sc.after = rootDeps(append(pick[1:], 10+int(seed)%4), 1, true)
	default:
		sc.after = rootDeps(pick, 1, true)
	}
	return sc
}

// overrideScenarios: npm's nested and versioned overrides.
var overrideScenarios = []scenario{
	{
		name: "overrides-nested-under-a-parent",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0")),
			pkg("c", v("1.0.0", 0).with("b", "^1.0.0")),
			pkg("b", v("1.0.0", 0), v("1.1.0", 0), v("1.2.0", 1)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","c":"^1.0.0"},"overrides":{"a":{"b":"1.0.0"}}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","c":"^1.0.0"},"overrides":{"a":{"b":"1.1.0"}}}`,
	},
	{
		name: "overrides-nested-deep-and-dot",
		registry: []fakePackage{
			pkg("x", v("1.0.0", 0).with("a", "^1.0.0")),
			pkg("a", v("1.0.0", 0).with("m", "^1.0.0"), v("1.1.0", 0).with("m", "^1.0.0"), v("1.2.0", 0).with("m", "^1.0.0")),
			pkg("m", v("1.0.0", 0).with("b", "^1.0.0")),
			pkg("b", v("1.0.0", 0), v("1.1.0", 0), v("1.2.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"x":"^1.0.0"},"overrides":{"a":{".":"1.1.0","b":"1.0.0"}}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"x":"^1.0.0"},"overrides":{"a":{".":"1.0.0","b":"1.1.0"}}}`,
	},
	{
		name: "overrides-versioned-key",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0")),
			pkg("c", v("1.0.0", 0).with("b", "^2.0.0")),
			pkg("b", v("1.0.0", 0), v("1.1.0", 0), v("2.0.0", 0), v("2.1.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","c":"^1.0.0"},"overrides":{"b@^1":"1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","c":"^1.0.0"},"overrides":{"b@^1":"1.1.0","b@^2":"2.0.0"}}`,
	},
	{
		name: "overrides-nested-reference-for-a-peer",
		registry: []fakePackage{
			pkg("r", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("p", v("1.0.0", 0).peers("r", "^1.0.0")),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"r":"^2.0.0"},"overrides":{"p":{"r":"$r"}}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"r":"^2.0.0","p":"^1.0.0"},"overrides":{"p":{"r":"$r"}}}`,
	},
	{
		name: "overrides-nested-reach-a-shared-package",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("s", "^1.0.0")),
			pkg("c", v("1.0.0", 0).with("s", "^1.0.0")),
			pkg("s", v("1.0.0", 0).with("d", "^1.0.0")),
			pkg("d", v("1.0.0", 0), v("1.1.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","c":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","c":"^1.0.0"},"overrides":{"a":{"d":"1.0.0"}}}`,
	},
	{
		name: "overrides-nested-reach-a-shared-package-reversed",
		registry: []fakePackage{
			pkg("z", v("1.0.0", 0).with("s", "^1.0.0")),
			pkg("c", v("1.0.0", 0).with("s", "^1.0.0")),
			pkg("s", v("1.0.0", 0).with("d", "^1.0.0")),
			pkg("d", v("1.0.0", 0), v("1.1.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"z":"^1.0.0","c":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"z":"^1.0.0","c":"^1.0.0"},"overrides":{"z":{"d":"1.0.0"}}}`,
	},
	{
		name: "overrides-nested-new-parent-reaches-a-shared-package",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("s", "^1.0.0")),
			pkg("c", v("1.0.0", 0).with("s", "^1.0.0")),
			pkg("s", v("1.0.0", 0).with("d", "^1.0.0")),
			pkg("d", v("1.0.0", 0), v("1.1.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"c":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","c":"^1.0.0"},"overrides":{"a":{"d":"1.0.0"}}}`,
	},
	{
		name: "overrides-nested-two-parents-reach-a-shared-package",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("s", "^1.0.0")),
			pkg("c", v("1.0.0", 0).with("s", "^1.0.0")),
			pkg("s", v("1.0.0", 0).with("d", "^1.0.0")),
			pkg("d", v("1.0.0", 0), v("1.1.0", 0), v("1.2.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","c":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","c":"^1.0.0"},"overrides":{"a":{"d":"1.0.0"},"c":{"d":"1.1.0"}}}`,
		// npm keeps the set of whichever edge reached s first.
		refuses: "npm's order decides what node_modules/s asks for d",
	},
	{
		name: "overrides-nested-in-a-workspace",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0")),
			pkg("b", v("1.0.0", 0), v("1.1.0", 0), v("1.2.0", 0)),
		},
		pkg:        `{"name":"app","version":"1.0.0","workspaces":["w"],"overrides":{"a":{"b":"1.0.0"}}}`,
		workspaces: map[string]string{"w": `{"name":"w","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`},
		after:      `{"name":"app","version":"1.0.0","workspaces":["w"],"overrides":{"a":{"b":"1.1.0"}}}`,
	},
	{
		name: "overrides-nested-update-below",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0")),
			pkg("c", v("1.0.0", 0).with("b", "^1.0.0")),
			pkg("b", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg:    `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","c":"^1.0.0"},"overrides":{"a":{"b":"1.0.0"}}}`,
		update: []string{"b"},
	},
	{
		name: "overrides-versioned-key-with-children",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0"), v("2.0.0", 0).with("b", "^1.0.0")),
			pkg("x", v("1.0.0", 0).with("a", "^1.0.0")),
			pkg("y", v("1.0.0", 0).with("a", "^2.0.0")),
			pkg("b", v("1.0.0", 0), v("1.1.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"x":"^1.0.0","y":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"x":"^1.0.0","y":"^1.0.0"},"overrides":{"a@^1":{"b":"1.0.0"}}}`,
	},
	{
		name: "overrides-plain-in-a-workspace",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0")),
			pkg("b", v("1.0.0", 0), v("1.1.0", 0), v("1.2.0", 0)),
		},
		pkg:        `{"name":"app","version":"1.0.0","workspaces":["w"],"overrides":{"b":"1.0.0"}}`,
		workspaces: map[string]string{"w": `{"name":"w","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`},
		after:      `{"name":"app","version":"1.0.0","workspaces":["w"],"overrides":{"b":"1.1.0"}}`,
	},
	{
		name: "overrides-versioned-key-on-a-root-dependency",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0")),
			pkg("b", v("1.0.0", 0), v("1.1.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0"},"overrides":{"a@^1":{"b":"1.0.0"}}}`,
	},
	{
		name: "overrides-nested-reference-below-a-dependency",
		registry: []fakePackage{
			pkg("r", v("1.0.0", 0), v("2.0.0", 0), v("2.1.0", 0)),
			pkg("n", v("1.0.0", 0).with("r", "^1.0.0")),
			pkg("x", v("1.0.0", 0).with("n", "^1.0.0")),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"r":"~2.0.0","x":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"r":"~2.0.0","x":"^1.0.0"},"overrides":{"n":{"r":"$r"}}}`,
	},
}

// flagScenarios change what a package's flags are without moving it.
var flagScenarios = []scenario{
	{
		name: "workspace-takes-a-dev-package",
		registry: []fakePackage{
			pkg("b", v("1.0.0", 0)),
		},
		pkg:            `{"name":"app","version":"1.0.0","workspaces":["w"],"devDependencies":{"b":"^1.0.0"}}`,
		workspaces:     map[string]string{"w": `{"name":"w","version":"1.0.0"}`},
		afterWorkspace: map[string]string{"w": `{"name":"w","version":"1.0.0","dependencies":{"b":"^1.0.0"}}`},
	},
}
