package bunlock

// scenarios are the cases the builder must write as bun does. Their
// lockfiles under testdata/<name> come from bun (oracle_integration_test.go
// with GUGET_ORACLE_RECORD=1).
var scenarios = []scenario{
	{
		name: "update-in-range",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0"), v("1.1.0", 1).with("b", "^1.0.0", "d", "^1.0.0")),
			pkg("b", v("1.0.0", 0), v("1.5.0", 1)),
			pkg("d", v("1.0.0", 0)),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"a":"^1.1.0"}}`,
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name: "major-bump-nests-the-old-copy",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0"), v("2.0.0", 0).with("b", "^2.0.0")),
			pkg("b", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("c", v("1.0.0", 0).with("b", "^1.0.0")),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0","c":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"a":"^2.0.0","c":"^1.0.0"}}`,
		moves: [][2]string{{"a", "2.0.0"}},
	},
	{
		name: "add-dependency",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0")),
			pkg("b", v("1.0.0", 0), v("1.2.0", 1)),
			pkg("c", v("2.0.0", 0).with("b", "^1.1.0", "e", "^1.0.0")),
			pkg("e", v("1.0.0", 0)),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"a":"^1.0.0","c":"^2.0.0"}}`,
		moves: [][2]string{{"c", "2.0.0"}},
	},
	{
		name: "remove-dependency-prunes",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "^1.0.0")),
			pkg("b", v("1.0.0", 0)),
			pkg("c", v("1.0.0", 0)),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0","c":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"c":"^1.0.0"}}`,
	},
	{
		name: "dev-optional-peer-groups",
		registry: []fakePackage{
			pkg("tool", v("1.0.0", 0).with("shared", "^1.0.0"), v("1.1.0", 1).with("shared", "^1.0.0", "helper", "^1.0.0")),
			pkg("shared", v("1.0.0", 0), v("1.1.0", 1)),
			pkg("helper", v("1.0.0", 0)),
			pkg("opt", v("1.0.0", 0)),
		},
		pkg:   `{"name":"app","devDependencies":{"tool":"^1.0.0"},"optionalDependencies":{"opt":"^1.0.0"}}`,
		after: `{"name":"app","devDependencies":{"tool":"^1.1.0"},"optionalDependencies":{"opt":"^1.0.0"}}`,
		moves: [][2]string{{"tool", "1.1.0"}},
	},
	{
		name: "fields-bun-keeps",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0)),
			pkg("cli", func() fakeVersion {
				f := v("1.0.0", 0).with("dep", "^1.0.0").optional("fsevents", "^2.0.0")
				f.bin = map[string]any{"cli": "./bin/cli.js", "cli2": "bin/two.js"}
				f.installScript = true
				return f
			}()),
			pkg("one", func() fakeVersion {
				f := v("1.0.0", 0)
				f.bin = "./one.js"
				f.os = []string{"darwin"}
				f.cpu = []string{"arm64", "x64"}
				return f
			}()),
			pkg("named", func() fakeVersion {
				f := v("1.0.0", 0)
				f.bin = map[string]any{"named": "x.js"}
				f.os = []string{"!win32"}
				f.libc = []string{"musl"}
				return f
			}()),
			pkg("dirbin", func() fakeVersion { f := v("1.0.0", 0); f.dirBin = "./bin"; f.shasumOnly = true; return f }()),
			pkg("dep", v("1.0.0", 0)),
			pkg("fsevents", func() fakeVersion { f := v("2.3.0", 0); f.os = []string{"darwin"}; return f }()),
			pkg("@scope/pkg", v("1.0.0", 0).with("dep", "^1.0.0")),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"a":"^1.0.0","cli":"^1.0.0","one":"1.0.0","named":"~1.0.0","dirbin":"^1.0.0","@scope/pkg":"^1.0.0"}}`,
	},
	{
		name: "hoisting-conflicts",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("x", "^1.0.0", "y", "^1.0.0")),
			pkg("b", v("1.0.0", 0).with("x", "^2.0.0")),
			pkg("c", v("1.0.0", 0).with("b", "^1.0.0", "y", "^2.0.0")),
			pkg("x", v("1.0.0", 0), v("2.0.0", 0).with("y", "^2.0.0")),
			pkg("y", v("1.0.0", 0), v("2.0.0", 0)),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"a":"^1.0.0","c":"^1.0.0"}}`,
	},
	{
		name: "workspaces",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
			pkg("b", v("1.0.0", 0), v("2.0.0", 0)),
		},
		pkg: `{"name":"root","workspaces":["packages/*"],"dependencies":{"b":"^1.0.0"}}`,
		workspaces: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"a":"^1.0.0","b":"^2.0.0"}}`,
			"packages/two": `{"name":"two","version":"0.1.0","dependencies":{"one":"workspace:*"},"devDependencies":{"a":"^1.0.0"}}`,
		},
		afterWorkspace: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"a":"^1.1.0","b":"^2.0.0"}}`,
		},
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name: "latest-tag-and-deprecated",
		registry: []fakePackage{
			{name: "a", versions: []fakeVersion{v("1.0.0", 0), v("1.1.0", 0), v("1.2.0", 1)}, latest: map[int]string{1: "1.1.0"}},
			pkg("b", v("1.0.0", 0), v("1.2.0", 1), func() fakeVersion { f := v("1.3.0", 1); f.deprecated = "bad"; return f }()),
			{name: "c", versions: []fakeVersion{v("1.0.0", 0), func() fakeVersion { f := v("1.1.0", 1); f.deprecated = "old"; return f }()}, latest: map[int]string{1: "1.1.0"}},
		},
		pkg:   `{"name":"app","dependencies":{"a":"1.0.0","b":"1.0.0","c":"1.0.0"}}`,
		after: `{"name":"app","dependencies":{"a":"^1.1.0","b":"^1.1.0","c":"^1.0.1"}}`,
		moves: [][2]string{{"a", "1.2.0"}, {"b", "1.3.0"}, {"c", "1.1.0"}},
	},
	{
		name: "reuses-a-locked-version",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("b", "1.0.0")),
			pkg("b", v("1.0.0", 0), v("1.4.0", 0)),
			pkg("c", v("1.0.0", 0).with("b", "^1.0.0")),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"a":"^1.0.0","c":"^1.0.0"}}`,
	},
	{
		name: "unnamed-root",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0), v("1.0.1", 1)),
		},
		pkg:   `{"dependencies":{"a":"~1.0.0"}}`,
		after: `{"dependencies":{"a":"~1.0.1"}}`,
	},
	{
		name: "nests-below-a-conflict",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("c", "^2.0.0")),
			pkg("c", v("1.0.0", 0), v("2.0.0", 0).with("x", "^2.0.0")),
			pkg("x", v("1.0.0", 0), v("2.0.0", 0)),
		},
		pkg:   `{"name":"app","dependencies":{"x":"^1.0.0","c":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"x":"^1.0.0","c":"^1.0.0","a":"^1.0.0"}}`,
	},
	{
		name: "scoped-nesting",
		registry: []fakePackage{
			pkg("@s/a", v("1.0.0", 0).with("@s/b", "^2.0.0"), v("1.1.0", 1).with("@s/b", "^2.0.0", "@t/c", "^1.0.0")),
			pkg("@s/b", v("1.0.0", 0).with("@t/c", "^1.0.0"), v("2.0.0", 0).with("@t/c", "^2.0.0")),
			pkg("@t/c", v("1.0.0", 0), v("2.0.0", 0)),
		},
		pkg:   `{"name":"app","dependencies":{"@s/a":"^1.0.0","@s/b":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"@s/a":"^1.1.0","@s/b":"^1.0.0"}}`,
		moves: [][2]string{{"@s/a", "1.1.0"}},
	},
	{
		name: "optional-replaces-dependency",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0), func() fakeVersion {
				f := v("1.1.0", 1).with("b", "^1.0.0", "c", "^1.0.0").optional("b", "^1.0.0")
				f.peerOptional = nil
				return f
			}()),
			pkg("b", func() fakeVersion {
				f := v("1.0.0", 0)
				f.cpu = []string{"x64"}
				f.os = []string{"linux", "darwin"}
				return f
			}()),
			pkg("c", func() fakeVersion { f := v("1.0.0", 0); f.cpu = []string{"!arm", "!ia32", "!mips"}; return f }()),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"a":"^1.1.0"}}`,
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name: "workspace-removes-a-dependency",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0).with("d", "^1.0.0")),
			pkg("b", v("1.0.0", 0)),
			pkg("d", v("1.0.0", 0)),
		},
		pkg: `{"name":"root","workspaces":["packages/*"],"devDependencies":{"b":"^1.0.0"}}`,
		workspaces: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"a":"^1.0.0","b":"^1.0.0"}}`,
		},
		afterWorkspace: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"b":"^1.0.0"}}`,
		},
	},
	{
		name: "workspace-bins",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg: `{"name":"root","bin":{"r":"r.js"},"workspaces":["packages/*"],"dependencies":{"a":"^1.0.0"}}`,
		workspaces: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","bin":"dist/one.js","dependencies":{"a":"^1.0.0"}}`,
			"packages/two": `{"name":"two","version":"1.0.0","bin":{"z":"./z.js","b":"b.js"}}`,
		},
		after: `{"name":"root","bin":{"r":"r.js"},"workspaces":["packages/*"],"dependencies":{"a":"^1.1.0"}}`,
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name: "workspace-bin-changes",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg: `{"name":"root","workspaces":["packages/*"],"dependencies":{"a":"^1.0.0"}}`,
		workspaces: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","bin":"dist/one.js"}`,
		},
		afterWorkspace: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","bin":{"one":"dist/one.js"},"dependencies":{"a":"^1.1.0"}}`,
		},
		moves:   [][2]string{{"a", "1.1.0"}},
		refused: "bin changed",
	},
	{
		name: "add-in-a-workspace-nests",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0), v("2.0.0", 0).with("e", "^1.0.0")),
			pkg("e", v("1.0.0", 0)),
		},
		pkg: `{"name":"root","workspaces":["packages/*"],"dependencies":{"a":"^1.0.0"}}`,
		workspaces: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0"}`,
		},
		afterWorkspace: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"a":"^2.0.0"}}`,
		},
		moves: [][2]string{{"a", "2.0.0"}},
	},
	{
		name: "optional-peer-absent",
		registry: []fakePackage{
			pkg("dbg", v("1.0.0", 0).with("ms", "^1.0.0"), func() fakeVersion {
				f := v("1.1.0", 1).with("ms", "^1.0.0").peers("sc", "*", "other", "^2.0.0")
				f.peerOptional = []string{"sc", "metaonly", "other"}
				return f
			}()),
			pkg("ms", v("1.0.0", 0)),
			pkg("sc", v("1.0.0", 0)),
			pkg("other", v("2.0.0", 0)),
		},
		pkg:   `{"name":"app","dependencies":{"dbg":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"dbg":"^1.1.0"}}`,
		moves: [][2]string{{"dbg", "1.1.0"}},
	},
	{
		name: "optional-peer-kept",
		registry: []fakePackage{
			pkg("dbg", func() fakeVersion {
				f := v("1.0.0", 0).with("ms", "^1.0.0").peers("sc", "*")
				f.peerOptional = []string{"sc"}
				return f
			}()),
			pkg("ms", v("1.0.0", 0)),
			pkg("sc", v("1.0.0", 0)),
			pkg("b", v("1.0.0", 0).with("ms", "^1.0.0")),
		},
		pkg:   `{"name":"app","dependencies":{"dbg":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"b":"^1.0.0","dbg":"^1.0.0"}}`,
	},
	{
		name: "optional-peer-present",
		registry: []fakePackage{
			pkg("dbg", v("1.0.0", 0).with("ms", "^1.0.0"), func() fakeVersion {
				f := v("1.1.0", 1).with("ms", "^1.0.0").peers("sc", "^1.0.0")
				f.peerOptional = []string{"sc"}
				return f
			}()),
			pkg("ms", v("1.0.0", 0)),
			pkg("sc", v("1.0.0", 0), v("2.0.0", 0)),
		},
		pkg:     `{"name":"app","dependencies":{"dbg":"^1.0.0","sc":"^2.0.0"}}`,
		after:   `{"name":"app","dependencies":{"dbg":"^1.1.0","sc":"^2.0.0"}}`,
		moves:   [][2]string{{"dbg", "1.1.0"}},
		refused: "optional peer sc is in the lockfile",
	},
	{
		name: "root-renamed",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
		after: `{"name":"web","dependencies":{"a":"^1.1.0"}}`,
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name: "root-renamed-only",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0)),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
		after: `{"name":"web","dependencies":{"a":"^1.0.0"}}`,
	},
	{
		name: "root-name-removed",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
		after: `{"dependencies":{"a":"^1.1.0"}}`,
		moves: [][2]string{{"a", "1.1.0"}},
	},
}
