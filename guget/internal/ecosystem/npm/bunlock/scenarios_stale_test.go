package bunlock

func init() { scenarios = append(scenarios, staleScenarios...) }

// staleScenarios are edits whose new packages ask for versions bun.lock
// does not have, next to entries locked for the old ones.
var staleScenarios = []scenario{
	{
		// Both new packages take one new version of t.
		name:       "stale-dedupe-one-version",
		refusedFor: map[string]string{"1.3": "bun 1.3 dedupes"},
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("t", "^1.0.0"), v("2.0.0", 1).with("t", "^1.3.0")),
			pkg("b", v("1.0.0", 0).with("t", "^1.0.0"), v("2.0.0", 1).with("t", "^1.0.0")),
			pkg("t", v("1.0.0", 0), v("1.3.0", 1), v("2.0.0", 1)),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0","b":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"a":"^2.0.0","b":"^2.0.0"}}`,
		moves: [][2]string{{"a", "2.0.0"}, {"b", "2.0.0"}},
	},
	{
		// c is locked and keeps its t.
		name:       "stale-dedupe-beside-a-locked-package",
		refusedFor: map[string]string{"1.3": "bun 1.3 dedupes"},
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("t", "^1.0.0"), v("2.0.0", 1).with("t", "^1.3.0")),
			pkg("b", v("1.0.0", 0).with("t", "^1.0.0"), v("2.0.0", 1).with("t", "*")),
			pkg("c", v("1.0.0", 0).with("t", "^1.0.0")),
			pkg("t", v("1.0.0", 0), v("1.3.0", 1), v("2.0.0", 1)),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0","b":"^1.0.0","c":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"a":"^2.0.0","b":"^2.0.0","c":"^1.0.0"}}`,
		moves: [][2]string{{"a", "2.0.0"}, {"b", "2.0.0"}},
	},
	{
		// The version of t that serves the most packages goes with u, which
		// only a version of t that leaves asks for.
		name:       "stale-dedupe-drops-a-voter",
		refusedFor: map[string]string{"1.3": "bun 1.3 dedupes"},
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0), v("2.0.0", 1).with("t", ">=1.0.0", "u", "^1.0.0")),
			pkg("b", v("1.0.0", 0), v("2.0.0", 1).with("t", "^1.0.0")),
			pkg("t", v("1.0.0", 0), v("1.5.0", 1).with("u", "^1.0.0"), v("2.0.0", 1).with("u", "^2.0.0")),
			pkg("u", v("1.0.0", 0), v("2.0.0", 1).with("w", "^1.0.0")),
			pkg("w", v("1.0.0", 0)),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0","b":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"a":"^2.0.0","b":"^2.0.0"}}`,
		moves: [][2]string{{"a", "2.0.0"}, {"b", "2.0.0"}},
	},
	{
		// A package added to a stale lockfile whose old entries it conflicts with.
		name: "stale-dedupe-added-package",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("t", "~1.0.0")),
			pkg("n", v("1.0.0", 1).with("t", "^1.3.0", "m", "^1.0.0")),
			pkg("m", v("1.0.0", 1).with("t", ">=1.3.0")),
			pkg("t", v("1.0.0", 0), v("1.3.0", 1), v("2.0.0", 1)),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"a":"^1.0.0","n":"^1.0.0"}}`,
		moves: [][2]string{{"n", "1.0.0"}},
	},
	{
		// bun.lock does not list two yet, and one moves.
		name: "stale-workspace-added",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("t", "^1.0.0"), v("2.0.0", 1).with("t", "^1.3.0")),
			pkg("b", v("1.0.0", 0).with("t", "^1.0.0")),
			pkg("t", v("1.0.0", 0), v("1.3.0", 1)),
		},
		pkg: `{"name":"root","workspaces":["packages/*"]}`,
		workspaces: map[string]string{
			"packages/one":   `{"name":"one","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
			"packages/three": `{"name":"three","version":"1.0.0","dependencies":{"b":"^1.0.0"}}`,
		},
		afterWorkspace: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"a":"^2.0.0"}}`,
			"packages/new": `{"name":"new","dependencies":{"a":"^1.0.0","b":"^1.0.0"}}`,
			"packages/two": `{"name":"zed","version":"0.1.0","dependencies":{"b":"^1.0.0"}}`,
		},
		moves: [][2]string{{"a", "2.0.0"}},
	},
	{
		// bun resolves a project's dependencies by name, whatever their
		// order in package.json: b finds the t bun.lock has.
		name:       "stale-order-by-name",
		refusedFor: map[string]string{"1.3": "bun 1.3 dedupes"},
		registry: []fakePackage{
			pkg("b", v("1.0.0", 0).with("t", "~1.0.0"), v("2.0.0", 1).with("t", "^1.0.0")),
			pkg("z", v("1.0.0", 0), v("2.0.0", 1).with("t", "^1.1.0")),
			pkg("t", v("1.0.0", 0), v("1.2.0", 1)),
		},
		pkg:   `{"name":"app","dependencies":{"z":"^1.0.0","b":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"z":"^2.0.0","b":"^2.0.0"}}`,
		moves: [][2]string{{"b", "2.0.0"}, {"z", "2.0.0"}},
	},
	{
		// one moves a within the range two still has, and so does c.
		name: "stale-workspace-keeps-the-range",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("t", "^1.0.0"), v("1.1.0", 1).with("t", "^1.0.0")),
			pkg("c", v("1.0.0", 0).with("a", "^1.0.0")),
			pkg("t", v("1.0.0", 0)),
		},
		pkg: `{"name":"root","workspaces":["packages/*"]}`,
		workspaces: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
			"packages/two": `{"name":"two","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
			"packages/six": `{"name":"six","version":"1.0.0","dependencies":{"c":"^1.0.0"}}`,
		},
		afterWorkspace: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"a":"^1.1.0"}}`,
		},
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		// The same with two before the project that moves, and c beside it.
		name: "stale-workspace-keeps-the-range-before",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("t", "^1.0.0"), v("1.1.0", 1).with("t", "^1.0.0")),
			pkg("c", v("1.0.0", 0).with("a", "^1.0.0")),
			pkg("t", v("1.0.0", 0)),
		},
		pkg: `{"name":"root","workspaces":["packages/*"],"dependencies":{"a":"^1.0.0"}}`,
		workspaces: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
			"packages/two": `{"name":"two","version":"1.0.0","dependencies":{"a":"^1.0.0","c":"^1.0.0"}}`,
		},
		afterWorkspace: map[string]string{
			"packages/two": `{"name":"two","version":"1.0.0","dependencies":{"a":"^1.1.0","c":"^1.0.0"}}`,
		},
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		// bun 1.3 moves m2's a here, whose path is short.
		name:       "stale-workspace-keeps-the-range-short-path",
		refusedFor: map[string]string{"1.3": "bun 1.3 moves m2@workspace:m2's a too"},
		registry:   []fakePackage{pkg("a", v("1.0.0", 0), v("1.1.0", 1))},
		pkg:        `{"name":"root","workspaces":["m*"]}`,
		workspaces: map[string]string{
			"m1": `{"name":"m1","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
			"m2": `{"name":"m2","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
		},
		afterWorkspace: map[string]string{
			"m1": `{"name":"m1","version":"1.0.0","dependencies":{"a":"^1.1.0"}}`,
		},
		moves: [][2]string{{"a", "1.1.0"}},
	},
}
