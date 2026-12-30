package bunlock

import "fmt"

func init() {
	scenarios = append(scenarios, pickedScenarios...)
	for i, version := range []string{"1.0.0", "1.1.0", "1.4.0", "2.0.0", "2.2.0", "3.0.0"} {
		scenarios = append(scenarios, pickedFamily(i, version))
	}
}

// pickedFamily is one project whose lib depends on others that share
// packages with it, with lib picked at version.
func pickedFamily(i int, version string) scenario {
	var refused map[string]string
	if i == 0 || i == 1 || i == 5 {
		// Two versions of util fit a package that is new.
		refused = map[string]string{"1.3": "bun 1.3 dedupes"}
	}
	return scenario{
		refusedFor: refused,
		name:       fmt.Sprintf("picked-family-%d", i),
		registry: []fakePackage{
			pkg("lib", v("1.0.0", 0).with("core", "1.0.0", "util", "^1.0.0"), v("1.1.0", 0).with("core", "1.1.0", "util", "^1.0.0", "x", "^1.0.0"),
				v("1.4.0", 0).with("core", "1.1.0", "util", "^2.0.0"), v("2.0.0", 0).with("core", "2.0.0", "util", "^2.0.0").peers("host", "^1.0.0"),
				v("2.2.0", 1).with("core", "2.0.0", "x", "^2.0.0"), v("3.0.0", 1).with("core", "3.0.0", "util", "^2.1.0")),
			pkg("core", v("1.0.0", 0).with("util", "~1.0.0"), v("1.1.0", 0).with("util", "^1.0.0"), v("2.0.0", 0).with("util", "^2.0.0"), v("3.0.0", 1).with("util", "^2.0.0", "x", "^1.0.0")),
			pkg("util", v("1.0.0", 0), v("1.0.5", 0), v("1.3.0", 0), v("2.0.0", 0), v("2.1.0", 1)),
			pkg("x", v("1.0.0", 0).with("util", "*"), v("2.0.0", 0).with("util", "^1.0.0")),
			pkg("host", v("1.0.0", 0), v("1.2.0", 0)),
			pkg("other", v("1.0.0", 0).with("lib", "^1.0.0", "util", "^1.0.0")),
		},
		pkg:   `{"name":"app","dependencies":{"lib":"^1.1.0","other":"^1.0.0","util":"^2.0.0"},"devDependencies":{"host":"^1.0.0"}}`,
		add:   map[string][]string{"": {"lib@" + version}},
		after: `{"name":"app","dependencies":{"lib":"^` + version + `","other":"^1.0.0","util":"^2.0.0"},"devDependencies":{"host":"^1.0.0"}}`,
	}
}

// pickedScenarios are bun add NAME@VERSION with the range guget writes in
// package.json: a version picked, lower than the lockfile's or higher.
var pickedScenarios = []scenario{
	{
		name:     "picked-lower-in-range",
		registry: []fakePackage{pkg("a", v("1.1.0", 0), v("1.5.0", 0))},
		pkg:      `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
		add:      map[string][]string{"": {"a@1.1.0"}},
		after:    `{"name":"app","dependencies":{"a":"^1.1.0"}}`,
	},
	{
		name:     "picked-lower-below-range",
		registry: []fakePackage{pkg("a", v("1.1.0", 0), v("1.4.0", 0), v("1.5.0", 0))},
		pkg:      `{"name":"app","dependencies":{"a":"^1.4.0"}}`,
		add:      map[string][]string{"": {"a@1.1.0"}},
		after:    `{"name":"app","dependencies":{"a":"^1.1.0"}}`,
	},
	{
		name:     "picked-higher-not-the-newest",
		registry: []fakePackage{pkg("a", v("0.2.1", 0), v("1.6.0", 0).with("b", "^1.0.0"), v("1.23.0", 0).with("b", "^2.0.0")), pkg("b", v("1.0.0", 0), v("2.0.0", 0))},
		pkg:      `{"name":"app","dependencies":{"a":"^0.2.1"}}`,
		add:      map[string][]string{"": {"a@1.6.0"}},
		after:    `{"name":"app","dependencies":{"a":"^1.6.0"}}`,
	},
	{
		name: "picked-lower-moves-transitive",
		registry: []fakePackage{
			pkg("a", v("1.1.0", 0).with("b", "~1.0.0", "old", "^1.0.0"), v("1.5.0", 0).with("b", "^1.2.0", "new", "^1.0.0")),
			pkg("b", v("1.0.0", 0), v("1.0.7", 0), v("1.3.0", 0)),
			pkg("old", v("1.0.0", 0)),
			pkg("new", v("1.0.0", 0).with("b", "*")),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.2.0"}}`,
		add:   map[string][]string{"": {"a@1.1.0"}},
		after: `{"name":"app","dependencies":{"a":"^1.1.0"}}`,
	},
	{
		name: "picked-lower-another-needs-the-newer",
		registry: []fakePackage{
			pkg("a", v("1.1.0", 0), v("1.5.0", 0)),
			pkg("lib", v("1.0.0", 0).with("a", "^1.4.0")),
			pkg("low", v("1.0.0", 0).with("a", "^1.0.0")),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.4.0","lib":"^1.0.0","low":"^1.0.0"}}`,
		add:   map[string][]string{"": {"a@1.1.0"}},
		after: `{"name":"app","dependencies":{"a":"^1.1.0","lib":"^1.0.0","low":"^1.0.0"}}`,
	},
	{
		name:     "picked-lower-a-dev-dependency",
		registry: []fakePackage{pkg("a", v("1.1.0", 0), v("1.5.0", 0)), pkg("b", v("1.0.0", 0))},
		pkg:      `{"name":"app","dependencies":{"b":"^1.0.0"},"devDependencies":{"a":"^1.4.0"}}`,
		add:      map[string][]string{"": {"a@1.1.0"}},
		after:    `{"name":"app","dependencies":{"b":"^1.0.0"},"devDependencies":{"a":"^1.1.0"}}`,
	},
	{
		name:     "picked-lower-in-one-workspace",
		registry: []fakePackage{pkg("a", v("1.1.0", 0), v("1.5.0", 0))},
		pkg:      `{"name":"app","workspaces":["w","x"]}`,
		workspaces: map[string]string{
			"w": `{"name":"w","version":"1.0.0","dependencies":{"a":"^1.4.0"}}`,
			"x": `{"name":"x","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
		},
		add:            map[string][]string{"w": {"a@1.1.0"}},
		afterWorkspace: map[string]string{"w": `{"name":"w","version":"1.0.0","dependencies":{"a":"^1.1.0"}}`},
	},
	{
		name:     "picked-lower-in-every-workspace",
		registry: []fakePackage{pkg("a", v("1.1.0", 0).with("b", "^1.0.0"), v("1.5.0", 0).with("b", "^2.0.0")), pkg("b", v("1.0.0", 0), v("2.0.0", 0))},
		pkg:      `{"name":"app","workspaces":["w","x"],"dependencies":{"a":"^1.4.0"}}`,
		workspaces: map[string]string{
			"w": `{"name":"w","version":"1.0.0","dependencies":{"a":"^1.4.0"}}`,
			"x": `{"name":"x","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
		},
		add:   map[string][]string{"": {"a@1.1.0"}, "w": {"a@1.1.0"}, "x": {"a@1.1.0"}},
		after: `{"name":"app","workspaces":["w","x"],"dependencies":{"a":"^1.1.0"}}`,
		afterWorkspace: map[string]string{
			"w": `{"name":"w","version":"1.0.0","dependencies":{"a":"^1.1.0"}}`,
			"x": `{"name":"x","version":"1.0.0","dependencies":{"a":"^1.1.0"}}`,
		},
	},
	{
		name:       "picked-lower-in-a-catalog",
		registry:   []fakePackage{pkg("a", v("1.1.0", 0), v("1.5.0", 0))},
		pkg:        `{"name":"app","workspaces":{"packages":["w"],"catalog":{"a":"^1.4.0"}}}`,
		workspaces: map[string]string{"w": `{"name":"w","version":"1.0.0","dependencies":{"a":"catalog:"}}`},
		add:        map[string][]string{"w": {"a@1.1.0"}},
		catalogAdd: `{"name":"app","workspaces":{"packages":["w"],"catalog":{"a":"1.1.0"}}}`,
		after:      `{"name":"app","workspaces":{"packages":["w"],"catalog":{"a":"^1.1.0"}}}`,
	},
}
