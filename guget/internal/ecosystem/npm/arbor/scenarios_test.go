package arbor

func v(version string, stage int) fakeVersion { return fakeVersion{v: version, stage: stage} }

func (f fakeVersion) with(deps ...string) fakeVersion {
	f.deps = pairs(deps)
	return f
}

func (f fakeVersion) optional(deps ...string) fakeVersion {
	f.opt = pairs(deps)
	return f
}

func (f fakeVersion) peers(deps ...string) fakeVersion {
	f.peer = pairs(deps)
	return f
}

func pairs(kv []string) map[string]string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

func pkg(name string, versions ...fakeVersion) fakePackage {
	return fakePackage{name: name, versions: versions}
}

// scenarios are the cases the builder must write as npm does. Their
// lockfiles under testdata/<name> come from npm (oracle_integration_test.go
// with GUGET_ORACLE_RECORD=1).
var scenarios = []scenario{
	{
		name: "add-dependency",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0")),
			pkg("b", v("1.0.0", 0), v("1.2.0", 0)),
			pkg("c", v("2.0.0", 0).with("b", "^1.1.0")),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","c":"^2.0.0"}}`,
	},
	{
		name: "update-in-range",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0"), v("1.1.0", 1).with("b", "^1.0.0", "d", "^1.0.0")),
			pkg("b", v("1.0.0", 0), v("1.5.0", 1)),
			pkg("d", v("1.0.0", 0)),
		},
		pkg:    `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
		update: []string{"a"},
	},
	{
		name: "major-bump-nests-the-old-copy",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0"), v("2.0.0", 0).with("b", "^2.0.0")),
			pkg("b", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("c", v("1.0.0", 0).with("b", "^1.0.0")),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","c":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"a":"^2.0.0","c":"^1.0.0"}}`,
	},
	{
		name: "remove-dependency-prunes",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0")),
			pkg("b", v("1.0.0", 0)),
			pkg("c", v("1.0.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","c":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"c":"^1.0.0"}}`,
	},
	{
		name: "dev-and-optional-flags",
		registry: []fakePackage{
			pkg("shared", v("1.0.0", 0), v("1.1.0", 1)),
			pkg("tool", v("1.0.0", 0).with("shared", "^1.0.0"), v("1.1.0", 1).with("shared", "^1.1.0", "helper", "^1.0.0")),
			pkg("helper", v("1.0.0", 0)),
			pkg("lib", v("1.0.0", 0).with("shared", "^1.0.0").optional("native-linux", "1.0.0")),
			pkg("native-linux", fakeVersion{v: "1.0.0", os: []string{"linux"}, cpu: []string{"x64"}}),
		},
		pkg:    `{"name":"app","version":"1.0.0","dependencies":{"lib":"^1.0.0"},"devDependencies":{"tool":"^1.0.0"}}`,
		update: []string{"tool"},
	},
	{
		name: "fields-npm-keeps",
		registry: []fakePackage{
			pkg("cli", fakeVersion{v: "1.0.0", bin: "./bin/cli.js", funding: "https://example.com/fund",
				engines: map[string]string{"node": ">=18"}, installScript: true, license: map[string]any{"type": "ISC"}},
				fakeVersion{v: "1.1.0", stage: 1, bin: map[string]any{"cli": "bin/cli.js", "cli2": "./bin/two.js"},
					engines: map[string]string{"node": ">=20"}, deprecated: "use cli 2"}),
			pkg("@scope/thing", v("3.1.0", 0), v("3.2.0", 1)),
		},
		pkg:    `{"name":"app","version":"1.0.0","dependencies":{"cli":"^1.0.0","@scope/thing":"^3.0.0"}}`,
		update: []string{"cli", "@scope/thing"},
	},
	{
		name: "peer-dependency-installed",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("1.4.0", 0), v("2.0.0", 0)),
			pkg("plugin", v("1.0.0", 0).peers("host", "^1.0.0")),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"plugin":"^1.0.0"}}`,
	},
	{
		name: "deprecated-and-latest-tag",
		registry: []fakePackage{
			{name: "x", versions: []fakeVersion{v("1.0.0", 0), v("1.2.0", 0), {v: "1.3.0", deprecated: "broken"}, v("1.4.0-beta.1", 0)},
				latest: map[int]string{0: "1.2.0"}},
			pkg("y", v("1.0.0", 0), v("1.1.0", 0), fakeVersion{v: "1.2.0", deprecated: "oops"}),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"x":"^1.0.0","y":"^1.0.0"}}`,
	},
	{
		name: "alias",
		registry: []fakePackage{
			pkg("real", v("1.0.0", 0), v("2.0.0", 0)),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"real":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"real":"^1.0.0","real2":"npm:real@^2.0.0"}}`,
	},
	{
		name: "workspaces",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0), v("1.1.0", 1), v("2.0.0", 1)),
			pkg("b", v("1.0.0", 0).with("a", "^1.0.0")),
		},
		pkg: `{"name":"root","version":"1.0.0","workspaces":["packages/*"],"devDependencies":{"b":"^1.0.0"}}`,
		workspaces: map[string]string{
			"packages/x": `{"name":"x","version":"1.0.0","dependencies":{"a":"^1.0.0","@w/y-pkg":"^1.0.0"}}`,
			"packages/y": `{"name":"@w/y-pkg","version":"1.0.0","dependencies":{"a":"^1.0.0"}}`,
		},
		afterWorkspace: map[string]string{
			"packages/x": `{"name":"x","version":"1.0.0","dependencies":{"a":"^2.0.0"}}`,
		},
	},
	{
		name: "hoisting-conflicts",
		registry: []fakePackage{
			pkg("p", v("1.0.0", 0).with("q", "^1.0.0", "r", "^1.0.0")),
			pkg("q", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("r", v("1.0.0", 0).with("q", "^2.0.0")),
			pkg("s", v("1.0.0", 0).with("q", "^2.0.0", "r", "^1.0.0")),
		},
		pkg:   `{"name":"app","version":"1.0.0","dependencies":{"q":"^1.0.0"}}`,
		after: `{"name":"app","version":"1.0.0","dependencies":{"q":"^1.0.0","p":"^1.0.0","s":"^1.0.0"}}`,
	},
}
