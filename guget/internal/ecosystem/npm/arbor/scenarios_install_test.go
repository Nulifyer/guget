package arbor

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// installScenarios are npm install NAME@VERSION: a version picked by hand,
// lower than the one the lockfile holds or higher.
var installScenarios = []scenario{
	{
		name: "install-lower-in-range",
		registry: []fakePackage{
			pkg("a", v("1.1.0", 0), v("1.5.0", 0)),
		},
		pkg:     `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
		install: map[string][]string{"": {"a@1.1.0"}},
		after:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.1.0"}}`,
	},
	{
		name: "install-lower-below-range",
		registry: []fakePackage{
			pkg("a", v("1.1.0", 0), v("1.4.0", 0), v("1.5.0", 0)),
		},
		pkg:     `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.4.0"}}`,
		install: map[string][]string{"": {"a@1.1.0"}},
		after:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.1.0"}}`,
	},
	{
		name: "install-lower-major",
		registry: []fakePackage{
			pkg("a", v("1.1.0", 0), v("1.5.0", 0), v("2.0.0", 0)),
		},
		pkg:     `{"name":"app","version":"1.0.0","dependencies":{"a":"^2.0.0"}}`,
		install: map[string][]string{"": {"a@1.1.0"}},
		after:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.1.0"}}`,
	},
	{
		name: "install-higher-not-the-newest",
		registry: []fakePackage{
			pkg("a", v("1.1.0", 0).with("b", "^1.0.0"), v("2.0.0", 0).with("b", "^2.0.0"), v("2.5.0", 0)),
			pkg("b", v("1.0.0", 0), v("2.0.0", 0)),
		},
		pkg:     `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
		install: map[string][]string{"": {"a@2.0.0"}},
		after:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^2.0.0"}}`,
	},
	{
		name: "install-lower-moves-transitive",
		registry: []fakePackage{
			pkg("a", v("1.1.0", 0).with("b", "~1.0.0", "old", "^1.0.0"), v("1.5.0", 0).with("b", "^1.2.0", "new", "^1.0.0")),
			pkg("b", v("1.0.0", 0), v("1.0.7", 0), v("1.3.0", 0)),
			pkg("old", v("1.0.0", 0)),
			pkg("new", v("1.0.0", 0).with("b", "*")),
		},
		pkg:     `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.2.0"}}`,
		install: map[string][]string{"": {"a@1.1.0"}},
		after:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.1.0"}}`,
	},
	{
		name: "install-lower-another-needs-the-newer",
		registry: []fakePackage{
			pkg("a", v("1.1.0", 0), v("1.5.0", 0)),
			pkg("lib", v("1.0.0", 0).with("a", "^1.4.0")),
			pkg("low", v("1.0.0", 0).with("a", "^1.0.0")),
		},
		pkg:     `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.4.0","lib":"^1.0.0","low":"^1.0.0"}}`,
		install: map[string][]string{"": {"a@1.1.0"}},
		after:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.1.0","lib":"^1.0.0","low":"^1.0.0"}}`,
	},
	{
		name: "install-takes-the-place-of-a-nested-newer",
		registry: []fakePackage{
			pkg("a", v("1.1.0", 0), v("1.3.0", 0), v("1.5.0", 0)),
			pkg("lib", v("1.0.0", 0).with("a", "^1.3.0")),
		},
		pkg:     `{"name":"app","version":"1.0.0","dependencies":{"a":"~1.1.0","lib":"^1.0.0"}}`,
		install: map[string][]string{"": {"a@1.3.0"}},
		after:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.3.0","lib":"^1.0.0"}}`,
	},
	{
		name: "install-lower-with-a-peer",
		registry: []fakePackage{
			pkg("a", v("1.1.0", 0).peers("p", "^1.0.0"), v("2.0.0", 0).peers("p", "^2.0.0")),
			pkg("p", v("1.0.0", 0), v("1.2.0", 0), v("2.0.0", 0)),
		},
		pkg:     `{"name":"app","version":"1.0.0","dependencies":{"a":"^2.0.0"}}`,
		install: map[string][]string{"": {"a@1.1.0"}},
		after:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.1.0"}}`,
	},
	{
		name: "install-lower-peer-conflict",
		registry: []fakePackage{
			pkg("a", v("1.1.0", 0), v("1.5.0", 0)),
			pkg("plugin", v("1.0.0", 0).peers("a", "^1.4.0")),
		},
		pkg:     `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.4.0","plugin":"^1.0.0"}}`,
		install: map[string][]string{"": {"a@1.1.0"}},
		after:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.1.0","plugin":"^1.0.0"}}`,
	},
	{
		name: "install-lower-an-alias",
		registry: []fakePackage{
			pkg("a", v("1.1.0", 0), v("1.5.0", 0)),
		},
		pkg:     `{"name":"app","version":"1.0.0","devDependencies":{"x":"npm:a@^1.4.0"}}`,
		install: map[string][]string{"": {"x@npm:a@1.1.0"}},
		after:   `{"name":"app","version":"1.0.0","devDependencies":{"x":"npm:a@^1.1.0"}}`,
	},
	{
		name: "install-lower-in-one-workspace",
		registry: []fakePackage{
			pkg("a", v("1.1.0", 0), v("1.5.0", 0)),
		},
		pkg: `{"name":"app","version":"1.0.0","workspaces":["w","x"]}`,
		workspaces: map[string]string{
			"w": `{"name":"w","version":"1.0.0","dependencies":{"a":"^1.4.0"}}`,
			"x": `{"name":"x","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
		},
		install:        map[string][]string{"w": {"a@1.1.0"}},
		after:          `{"name":"app","version":"1.0.0","workspaces":["w","x"]}`,
		afterWorkspace: map[string]string{"w": `{"name":"w","version":"1.0.0","dependencies":{"a":"^1.1.0"}}`},
	},
	{
		name: "install-lower-in-every-workspace",
		registry: []fakePackage{
			pkg("a", v("1.1.0", 0).with("b", "^1.0.0"), v("1.5.0", 0).with("b", "^2.0.0")),
			pkg("b", v("1.0.0", 0), v("2.0.0", 0)),
		},
		pkg: `{"name":"app","version":"1.0.0","workspaces":["w","x"],"dependencies":{"a":"^1.4.0"}}`,
		workspaces: map[string]string{
			"w": `{"name":"w","version":"1.0.0","dependencies":{"a":"^1.4.0"}}`,
			"x": `{"name":"x","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
		},
		install: map[string][]string{"": {"a@1.1.0"}, "w": {"a@1.1.0"}, "x": {"a@1.1.0"}},
		after:   `{"name":"app","version":"1.0.0","workspaces":["w","x"],"dependencies":{"a":"^1.1.0"}}`,
		afterWorkspace: map[string]string{
			"w": `{"name":"w","version":"1.0.0","dependencies":{"a":"^1.1.0"}}`,
			"x": `{"name":"x","version":"1.0.0","dependencies":{"a":"^1.1.0"}}`,
		},
	},
}

func init() {
	scenarios = append(scenarios, installScenarios...)
	for seed := range 30 {
		scenarios = append(scenarios, randomInstall(uint64(100+seed)))
	}
}

// randomInstall is randomScenario's project with one of its dependencies
// installed at any version published by then.
func randomInstall(seed uint64) scenario {
	sc := randomScenario(seed)
	sc.name, sc.update, sc.afterWorkspace = fmt.Sprintf("install-random-%d", seed), nil, nil
	var pkg struct{ Dependencies, DevDependencies map[string]string }
	if err := json.Unmarshal([]byte(sc.pkg), &pkg); err != nil {
		panic(err)
	}
	deps := pkg.Dependencies
	maps.Copy(deps, pkg.DevDependencies)
	names := slices.Sorted(maps.Keys(deps))
	name := names[int(seed)%len(names)]
	at := slices.IndexFunc(sc.registry, func(p fakePackage) bool { return p.name == name })
	version := sc.registry[at].versions[int(seed/4)%len(sc.registry[at].versions)].v
	sc.install = map[string][]string{"": {name + "@" + version}}
	sc.after = strings.Replace(sc.pkg, fmt.Sprintf("%q:%q", name, deps[name]), fmt.Sprintf("%q:%q", name, "^"+version), 1)
	return sc
}
