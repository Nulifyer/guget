package pnpmlock

import "slices"

// The scenarios real pnpm is recorded on (oracle_integration_test.go) and
// the writer is compared with (scenarios_compare_test.go).

func app(deps string) string {
	return `{"name":"app","version":"1.0.0","dependencies":{` + deps + `}}` + "\n"
}

var baseRegistry = []fakePackage{
	pkg("a", ver("1.0.0", "b", "^1.0.0"), ver("1.1.0", "b", "^1.1.0"), ver("1.2.0", "b", "^1.1.0", "d", "^1.0.0").at(1),
		ver("2.0.0", "c", "^1.0.0").at(1)),
	pkg("b", ver("1.0.0"), ver("1.1.0"), ver("1.2.0").at(1)),
	pkg("c", ver("1.0.0", "d", "^1.0.0"), ver("1.1.0", "d", "^1.0.0").at(1)),
	pkg("d", ver("1.0.0"), ver("1.0.1").at(1)),
	pkg("e", ver("1.0.0", "b", "^1.0.0")),
}

var scenarios = []scenario{
	{
		name:     "in-range-pin",
		registry: baseRegistry,
		files:    map[string]string{"package.json": app(`"a":"^1.0.0","e":"^1.0.0"`)},
		command:  []string{"add", "a@1.2.0"},
		pins:     map[string]string{"a": "1.2.0"},
	},
	{
		name:     "past-range-pin",
		registry: baseRegistry,
		files:    map[string]string{"package.json": app(`"a":"^1.0.0","e":"^1.0.0"`)},
		command:  []string{"add", "a@2.0.0"},
		pins:     map[string]string{"a": "2.0.0"},
	},
	{
		name:     "past-range-install",
		registry: baseRegistry,
		files:    map[string]string{"package.json": app(`"a":"^1.0.0","e":"^1.0.0"`)},
		after:    map[string]string{"package.json": app(`"a":"^2.0.0","e":"^1.0.0"`)},
		pins:     map[string]string{"a": "2.0.0"},
	},
	{
		name:     "add",
		registry: baseRegistry,
		files:    map[string]string{"package.json": app(`"a":"^1.0.0"`)},
		command:  []string{"add", "c@1.1.0"},
		pins:     map[string]string{"c": "1.1.0"},
	},
	{
		name:     "add-reuses-locked",
		registry: baseRegistry,
		files:    map[string]string{"package.json": app(`"a":"^1.0.0"`)},
		command:  []string{"add", "e@1.0.0"},
		pins:     map[string]string{"e": "1.0.0"},
	},
	{
		name:     "remove",
		registry: baseRegistry,
		files:    map[string]string{"package.json": app(`"a":"^1.0.0","c":"^1.0.0","e":"^1.0.0"`)},
		after:    map[string]string{"package.json": app(`"a":"^1.0.0","e":"^1.0.0"`)},
	},
	{
		name:     "remove-shared",
		registry: baseRegistry,
		files:    map[string]string{"package.json": app(`"a":"^1.0.0","b":"^1.0.0","e":"^1.0.0"`)},
		after:    map[string]string{"package.json": app(`"a":"^1.0.0","e":"^1.0.0"`)},
	},
	{
		name:     "dedupe-to-direct",
		registry: baseRegistry,
		files:    map[string]string{"package.json": app(`"b":"^1.0.0","e":"^1.0.0"`)},
		command:  []string{"add", "b@1.2.0"},
		pins:     map[string]string{"b": "1.2.0"},
	},
	{
		name:     "dev-and-optional",
		registry: baseRegistry,
		files: map[string]string{"package.json": `{"name":"app","version":"1.0.0","dependencies":{"e":"^1.0.0"},` +
			`"devDependencies":{"a":"^1.0.0"},"optionalDependencies":{"c":"^1.0.0"}}` + "\n"},
		command: []string{"add", "-D", "a@2.0.0"},
		pins:    map[string]string{"a": "2.0.0"},
	},
}

// dupeRegistry has q twice in one tree: x takes the q the project's ~1.0.0
// prefers, r a later one.
var dupeRegistry = []fakePackage{
	pkg("x", ver("1.0.0", "q", "^1.0.0")),
	pkg("r", ver("1.0.0", "q", "^1.1.0")),
	pkg("q", ver("1.0.0"), ver("1.1.0")),
	pkg("c", ver("1.0.0", "d", "^1.0.0")),
	pkg("d", ver("1.0.0"), ver("1.0.1").at(1)),
}

// lateRegistry is baseRegistry with z, deprecated after the lockfile is
// written, and y, no longer deprecated.
var lateRegistry = append(slices.Clone(baseRegistry),
	pkg("z", fakeVersion{v: "1.0.0", lateDeprecated: "z is unmaintained"}),
	pkg("zp", ver("1.0.0", "zt", "^1.0.0")),
	pkg("zt", fakeVersion{v: "1.0.0", lateDeprecated: "zt is unmaintained"}),
	pkg("y", fakeVersion{v: "1.0.0", deprecated: "y is old"}, fakeVersion{v: "1.1.0", deprecated: "y is old"}))

func init() {
	scenarios = append(scenarios, moreScenarios()...)
	scenarios = append(scenarios, randomScenarios()...)
}

func withLatest(p fakePackage, stage int, v string) fakePackage {
	p.latest = map[int]string{stage: v}
	return p
}

func moreScenarios() []scenario {
	fields := fakeVersion{v: "1.0.0", engines: map[string]any{"node": ">=14", "npm": "*"}, os: []string{"linux", "darwin"},
		cpu: []string{"x64"}, bin: map[string]any{"m": "bin.js"}, deprecated: "use n instead", deps: map[string]string{"b": "^1.0.0"}}
	multiline := fakeVersion{v: "1.1.0", deprecated: "line one\nline two: see #1\n", stage: 1}
	return []scenario{
		{
			name: "fields-pnpm-records",
			registry: append(slices.Clone(baseRegistry), pkg("m", fields, multiline, fakeVersion{v: "1.2.0", deprecated: "old", stage: 1}),
				pkg("w", fakeVersion{v: "1.0.0", stage: 1, engines: map[string]any{"node": "*"}, bin: "w.js", opt: map[string]string{"d": "^1.0.0"}})),
			files:   map[string]string{"package.json": app(`"a":"^1.0.0"`)},
			after:   map[string]string{"package.json": app(`"a":"^1.0.0","m":"^1.0.0","w":"^1.0.0"`)},
			command: nil,
		},
		{
			name:     "latest-tag-below-newest",
			registry: append(slices.Clone(baseRegistry), withLatest(pkg("t", ver("1.0.0"), ver("1.1.0").at(1), ver("1.2.0").at(1)), 1, "1.1.0")),
			files:    map[string]string{"package.json": app(`"a":"^1.0.0"`)},
			after:    map[string]string{"package.json": app(`"a":"^1.0.0","t":"^1.0.0"`)},
		},
		{
			name: "prefers-heaviest-locked",
			registry: []fakePackage{
				pkg("p", ver("1.0.0", "q", "~1.0.0")),
				pkg("r", ver("1.0.0", "q", "^1.1.0")),
				pkg("q", ver("1.0.0"), ver("1.1.0"), ver("1.2.0").at(1)),
				pkg("s", ver("1.0.0", "q", "^1.0.0").at(1)),
			},
			files:   map[string]string{"package.json": app(`"p":"^1.0.0","r":"^1.0.0"`)},
			command: []string{"add", "s@1.0.0"},
			pins:    map[string]string{"s": "1.0.0"},
		},
		{
			name: "direct-spec-weighs-in",
			registry: []fakePackage{
				pkg("q", ver("1.0.0"), ver("1.1.0"), ver("1.2.0").at(1)),
				pkg("r", ver("1.0.0", "q", "^1.1.0")),
				pkg("s", ver("1.0.0", "q", "^1.0.0").at(1)),
			},
			files:   map[string]string{"package.json": app(`"q":"~1.0.0","r":"^1.0.0"`)},
			command: []string{"add", "s@1.0.0"},
			pins:    map[string]string{"s": "1.0.0"},
		},
		{
			name:     "pin-below-latest",
			registry: baseRegistry,
			files:    map[string]string{"package.json": app(`"a":"^1.0.0","e":"^1.0.0"`)},
			command:  []string{"add", "a@1.1.0"},
			pins:     map[string]string{"a": "1.1.0"},
		},
		{
			name:     "in-range-edit-keeps-lock",
			registry: baseRegistry,
			files:    map[string]string{"package.json": app(`"a":"^1.0.0","e":"^1.0.0"`)},
			after:    map[string]string{"package.json": app(`"a":"^1.1.0","e":"^1.0.0"`)},
			pins:     map[string]string{"a": "1.1.0"},
		},
		{
			name:     "remove-last",
			registry: baseRegistry,
			files:    map[string]string{"package.json": app(`"a":"^1.0.0"`)},
			after:    map[string]string{"package.json": `{"name":"app","version":"1.0.0","dependencies":{}}` + "\n"},
		},
		{
			name:     "workspace-update",
			registry: baseRegistry,
			files: map[string]string{
				"package.json":            `{"name":"root","private":true,"devDependencies":{"b":"^1.0.0"}}` + "\n",
				"pnpm-workspace.yaml":     "packages:\n  - packages/*\n",
				"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"a":"^1.0.0","y":"workspace:*"}}` + "\n",
				"packages/y/package.json": `{"name":"y","version":"1.0.0","dependencies":{"e":"^1.0.0","c":"^1.0.0"}}` + "\n",
			},
			after: map[string]string{"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"a":"^2.0.0","y":"workspace:*"}}` + "\n"},
			pins:  map[string]string{"a": "2.0.0"},
		},
		{
			name:     "workspace-dedupe-across",
			registry: baseRegistry,
			files: map[string]string{
				"package.json":            `{"name":"root","private":true}` + "\n",
				"pnpm-workspace.yaml":     "packages:\n  - packages/*\n",
				"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"b":"^1.0.0"}}` + "\n",
				"packages/y/package.json": `{"name":"y","version":"1.0.0","dependencies":{"e":"^1.0.0"}}` + "\n",
			},
			after: map[string]string{"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"b":"1.2.0"}}` + "\n"},
			pins:  map[string]string{"b": "1.2.0"},
			// pnpm resolves the projects at once: whether e's b moves
			// depends on which gets there first.
			refused: []int{9, 10, 11, 12},
		},
		{
			name:     "catalog-change",
			registry: baseRegistry,
			files: map[string]string{
				"package.json":        `{"name":"app","version":"1.0.0","dependencies":{"a":"catalog:","e":"^1.0.0"}}` + "\n",
				"pnpm-workspace.yaml": "catalog:\n  a: ^1.0.0\n  b: ^1.0.0\n",
			},
			after: map[string]string{"pnpm-workspace.yaml": "catalog:\n  a: ^2.0.0\n  b: ^1.0.0\n"},
			pins:  map[string]string{"a": "2.0.0"},
			// pnpm 9 reads catalogs only with a packages list.
			majors: []int{10, 11, 12},
		},
		{
			name:     "override-added",
			registry: baseRegistry,
			files: map[string]string{
				"package.json":        app(`"a":"^1.0.0","c":"^1.0.0"`),
				"pnpm-workspace.yaml": "packages:\n  - .\n",
			},
			after: map[string]string{"pnpm-workspace.yaml": "packages:\n  - .\noverrides:\n  d: 1.0.1\n"},
		},
		{
			name:     "override-changed",
			registry: baseRegistry,
			files: map[string]string{
				"package.json":        app(`"a":"^1.0.0","c":"^1.0.0"`),
				"pnpm-workspace.yaml": "packages:\n  - .\noverrides:\n  d: 1.0.0\n",
			},
			after: map[string]string{"pnpm-workspace.yaml": "packages:\n  - .\noverrides:\n  d: 1.0.1\n"},
		},
		{
			name:     "override-removed",
			registry: baseRegistry,
			files: map[string]string{
				"package.json":        app(`"a":"^1.0.0","c":"^1.0.0"`),
				"pnpm-workspace.yaml": "packages:\n  - .\noverrides:\n  d: 1.0.0\n",
			},
			after: map[string]string{"pnpm-workspace.yaml": "packages:\n  - .\n"},
			// pnpm 9 reads no overrides from pnpm-workspace.yaml.
			refused: []int{10, 11, 12},
		},
		{
			name:     "override-range",
			registry: baseRegistry,
			files: map[string]string{
				"package.json":        app(`"a":"^1.0.0","c":"^1.0.0"`),
				"pnpm-workspace.yaml": "packages:\n  - .\n",
			},
			after: map[string]string{"pnpm-workspace.yaml": "packages:\n  - .\noverrides:\n  d: ^1.0.0\n  b: ~1.1.0\n"},
			// pnpm 9 reads no overrides from pnpm-workspace.yaml.
			refused: []int{10, 11, 12},
		},
		{
			name:     "override-direct",
			registry: baseRegistry,
			files: map[string]string{
				"package.json":        app(`"a":"^1.0.0","b":"^1.0.0"`),
				"pnpm-workspace.yaml": "packages:\n  - .\n",
			},
			after: map[string]string{"pnpm-workspace.yaml": "packages:\n  - .\noverrides:\n  b: 1.2.0\n"},
		},
		{
			name:     "override-held-for-new",
			registry: baseRegistry,
			files: map[string]string{
				"package.json":        app(`"a":"^1.0.0"`),
				"pnpm-workspace.yaml": "packages:\n  - .\noverrides:\n  d: 1.0.0\n",
			},
			command: []string{"add", "c@1.1.0"},
			pins:    map[string]string{"c": "1.1.0"},
			// pnpm 9 refuses to add to the workspace root without -w.
			majors: []int{10, 11, 12},
		},
		{
			name: "peer-parent-child-moves",
			registry: []fakePackage{
				pkg("pv", fakeVersion{v: "1.0.0", peer: map[string]string{"pp": "^1.0.0"}, deps: map[string]string{"x": "^1.0.0"}}),
				pkg("tv", ver("1.0.0", "pv", "^1.0.0", "x", "^1.0.0")),
				pkg("pp", ver("1.0.0")),
				pkg("x", ver("1.0.0"), ver("1.1.0").at(1)),
			},
			files:   map[string]string{"package.json": app(`"pp":"^1.0.0","pv":"^1.0.0","tv":"^1.0.0","x":"^1.0.0"`)},
			command: []string{"add", "x@1.1.0"},
			pins:    map[string]string{"x": "1.1.0"},
		},
		{
			name: "peer-parent-optional-peer",
			registry: []fakePackage{
				pkg("pv", fakeVersion{v: "1.0.0", peer: map[string]string{"pp": "^1.0.0"}, peerOptional: []string{"pp"}, deps: map[string]string{"x": "^1.0.0"}}),
				pkg("tv", ver("1.0.0", "pv", "^1.0.0", "x", "^1.0.0")),
				pkg("x", ver("1.0.0"), ver("1.1.0").at(1)),
			},
			files:   map[string]string{"package.json": app(`"tv":"^1.0.0","x":"^1.0.0"`)},
			command: []string{"add", "x@1.1.0"},
			pins:    map[string]string{"x": "1.1.0"},
		},
		{
			name:     "late-deprecation-pin",
			registry: lateRegistry,
			files:    map[string]string{"package.json": app(`"a":"^1.0.0","c":"^1.0.0","z":"^1.0.0","zp":"^1.0.0"`)},
			command:  []string{"add", "a@1.2.0"},
			pins:     map[string]string{"a": "1.2.0"},
		},
		{
			name:     "late-deprecation-override",
			registry: lateRegistry,
			files: map[string]string{
				"package.json":        app(`"a":"^1.0.0","c":"^1.0.0","z":"^1.0.0","zp":"^1.0.0"`),
				"pnpm-workspace.yaml": "packages:\n  - .\n",
			},
			after: map[string]string{"pnpm-workspace.yaml": "packages:\n  - .\noverrides:\n  d: 1.0.1\n"},
			// pnpm 11 does not always read deprecations again here.
			// pnpm 12 may resolve everything again after an override change.
			refused: []int{11, 12},
		},
		{
			name:     "late-deprecation-catalog",
			registry: lateRegistry,
			files: map[string]string{
				"package.json":        `{"name":"app","version":"1.0.0","dependencies":{"a":"catalog:","z":"^1.0.0","zp":"^1.0.0"}}` + "\n",
				"pnpm-workspace.yaml": "catalog:\n  a: ^1.0.0\n",
			},
			after: map[string]string{"pnpm-workspace.yaml": "catalog:\n  a: ^2.0.0\n"},
			pins:  map[string]string{"a": "2.0.0"},
			// pnpm 12 may resolve everything again after a catalog change.
			refused: []int{12},
			// pnpm 9 reads catalogs only with a packages list.
			majors: []int{10, 11, 12},
		},
		{
			name:     "late-deprecation-remove",
			registry: lateRegistry,
			files:    map[string]string{"package.json": app(`"a":"^1.0.0","c":"^1.0.0","z":"^1.0.0","zp":"^1.0.0"`)},
			after:    map[string]string{"package.json": app(`"a":"^1.0.0","z":"^1.0.0","zp":"^1.0.0"`)},
			// pnpm 11 does not always read deprecations again here.
			refused: []int{11},
		},
		{
			name:     "late-deprecation-install",
			registry: lateRegistry,
			files:    map[string]string{"package.json": app(`"a":"^1.0.0","c":"^1.0.0","z":"^1.0.0","zp":"^1.0.0"`)},
			after:    map[string]string{"package.json": app(`"a":"^2.0.0","c":"^1.0.0","z":"^1.0.0","zp":"^1.0.0"`)},
			pins:     map[string]string{"a": "2.0.0"},
		},
		{
			name:     "late-deprecation-add",
			registry: lateRegistry,
			files:    map[string]string{"package.json": app(`"a":"^1.0.0","z":"^1.0.0","zp":"^1.0.0"`)},
			command:  []string{"add", "e@1.0.0"},
			pins:     map[string]string{"e": "1.0.0"},
		},
		{
			name:     "late-deprecation-workspace",
			registry: lateRegistry,
			files: map[string]string{
				"package.json":            `{"name":"root","private":true,"dependencies":{"z":"^1.0.0","zp":"^1.0.0"}}` + "\n",
				"pnpm-workspace.yaml":     "packages:\n  - packages/*\n",
				"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"a":"^1.0.0"}}` + "\n",
			},
			after: map[string]string{"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"a":"^2.0.0"}}` + "\n"},
			pins:  map[string]string{"a": "2.0.0"},
		},
		{
			name:     "override-full-resolution",
			registry: dupeRegistry,
			files: map[string]string{
				"package.json":        app(`"c":"^1.0.0","q":"~1.0.0","r":"^1.0.0","x":"^1.0.0"`),
				"pnpm-workspace.yaml": "packages:\n  - .\n",
			},
			after: map[string]string{
				"package.json":        app(`"c":"^1.0.0","r":"^1.0.0","x":"^1.0.0"`),
				"pnpm-workspace.yaml": "packages:\n  - .\noverrides:\n  d: 1.0.1\n",
			},
		},
		{
			name:     "remove-keeps-duplicate",
			registry: dupeRegistry,
			files: map[string]string{
				"package.json":        app(`"c":"^1.0.0","q":"~1.0.0","r":"^1.0.0","x":"^1.0.0"`),
				"pnpm-workspace.yaml": "packages:\n  - .\n",
			},
			after: map[string]string{"package.json": app(`"c":"^1.0.0","r":"^1.0.0","x":"^1.0.0"`)},
		},
		{
			name:     "override-package-json",
			registry: baseRegistry,
			files:    map[string]string{"package.json": app(`"a":"^1.0.0","c":"^1.0.0"`)},
			after: map[string]string{"package.json": `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","c":"^1.0.0"},` +
				`"pnpm":{"overrides":{"d":"1.0.1"}}}` + "\n"},
			majors: []int{10},
		},
		{
			name: "peer-of-new-dependency",
			registry: append(slices.Clone(baseRegistry),
				pkg("pp", fakeVersion{v: "1.0.0", peer: map[string]string{"b": "^1.0.0"}, stage: 1})),
			files: map[string]string{"package.json": app(`"b":"^1.0.0"`)},
			after: map[string]string{"package.json": app(`"b":"^1.0.0","pp":"^1.0.0"`)},
		},
		{
			name: "update-of-a-peer",
			registry: append(slices.Clone(baseRegistry),
				pkg("pp", fakeVersion{v: "1.0.0", peer: map[string]string{"b": "^1.0.0"}})),
			files:   map[string]string{"package.json": app(`"b":"^1.0.0","pp":"^1.0.0"`)},
			command: []string{"add", "b@1.2.0"},
			pins:    map[string]string{"b": "1.2.0"},
		},
		{
			name: "optional-peer-unrelated",
			registry: append(slices.Clone(baseRegistry),
				pkg("dbg", fakeVersion{v: "1.0.0", deps: map[string]string{"d": "^1.0.0"}, peer: map[string]string{"sc": "*"}, peerOptional: []string{"sc"}}),
				pkg("sc", ver("1.0.0"))),
			files:   map[string]string{"package.json": app(`"dbg":"^1.0.0","a":"^1.0.0"`)},
			command: []string{"add", "a@2.0.0"},
			pins:    map[string]string{"a": "2.0.0"},
		},
	}
}
