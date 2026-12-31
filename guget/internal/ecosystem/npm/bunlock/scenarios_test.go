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
			pkg("bin-linux-x64-musl", func() fakeVersion {
				f := v("1.0.0", 0)
				f.os = []string{"linux"}
				f.cpu = []string{"x64"}
				f.libc = []string{"musl"}
				return f
			}()),
			pkg("dirbin", func() fakeVersion { f := v("1.0.0", 0); f.dirBin = "./bin"; f.shasumOnly = true; return f }()),
			pkg("dep", v("1.0.0", 0)),
			pkg("fsevents", func() fakeVersion { f := v("2.3.0", 0); f.os = []string{"darwin"}; return f }()),
			pkg("@scope/pkg", v("1.0.0", 0).with("dep", "^1.0.0")),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"a":"^1.0.0","cli":"^1.0.0","one":"1.0.0","named":"~1.0.0","dirbin":"^1.0.0","@scope/pkg":"^1.0.0","bin-linux-x64-musl":"^1.0.0"}}`,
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
		pkg:   `{"name":"app","dependencies":{"dbg":"^1.0.0","sc":"^2.0.0"}}`,
		after: `{"name":"app","dependencies":{"dbg":"^1.1.0","sc":"^2.0.0"}}`,
		moves: [][2]string{{"dbg", "1.1.0"}},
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
	{
		name: "peer-unrelated-update",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0)),
			pkg("plugin", v("1.0.0", 0).with("util", "^1.0.0").peers("host", "^1.0.0")),
			pkg("util", v("1.0.0", 0)),
			pkg("a", v("1.0.0", 0), v("1.1.0", 1).with("util", "^1.0.0")),
		},
		pkg:   `{"name":"app","dependencies":{"host":"^1.0.0","plugin":"^1.0.0","a":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"host":"^1.0.0","plugin":"^1.0.0","a":"^1.1.0"}}`,
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name: "peer-target-moves-in-range",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("1.1.0", 1)),
			pkg("plugin", v("1.0.0", 0).peers("host", "^1.0.0")),
		},
		pkg:   `{"name":"app","dependencies":{"host":"^1.0.0","plugin":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"host":"^1.1.0","plugin":"^1.0.0"}}`,
		moves: [][2]string{{"host", "1.1.0"}},
	},
	{
		name: "peer-target-moves-out-of-range",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("plugin", v("1.0.0", 0).peers("host", "^1.0.0")),
		},
		pkg:   `{"name":"app","dependencies":{"host":"^1.0.0","plugin":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"host":"^2.0.0","plugin":"^1.0.0"}}`,
		moves: [][2]string{{"host", "2.0.0"}},
	},
	{
		name: "peer-target-downgrades",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("1.1.0", 0)),
			pkg("plugin", v("1.0.0", 0).peers("host", "^1.0.0")),
		},
		pkg:   `{"name":"app","dependencies":{"host":"^1.1.0","plugin":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"host":"1.0.0","plugin":"^1.0.0"}}`,
		moves: [][2]string{{"host", "1.0.0"}},
	},
	{
		name: "peer-on-a-transitive-package",
		registry: []fakePackage{
			pkg("plugin", v("1.0.0", 0).peers("core", "^1.0.0")),
			pkg("tool", v("1.0.0", 0).with("core", "1.0.0")),
			pkg("core", v("1.0.0", 0).with("dep", "^1.0.0"), v("1.1.0", 1).with("dep", "^2.0.0")),
			pkg("dep", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("other", v("1.0.0", 0).with("dep", "^2.0.0")),
		},
		pkg:   `{"name":"app","dependencies":{"plugin":"^1.0.0","tool":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"plugin":"^1.0.0","tool":"^1.0.0","other":"^1.0.0"}}`,
	},
	{
		name: "peer-out-of-range-shared",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("plugin", v("1.0.0", 0).peers("host", "^2.0.0")),
			pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg:   `{"name":"app","dependencies":{"host":"^1.0.0","plugin":"^1.0.0","a":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"host":"^1.0.0","plugin":"^1.0.0","a":"^1.1.0"}}`,
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name: "add-package-with-a-peer",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("1.2.0", 0)),
			pkg("plugin", v("1.0.0", 0).with("util", "^1.0.0").peers("host", "^1.0.0")),
			pkg("util", v("1.0.0", 0)),
		},
		pkg:   `{"name":"app","dependencies":{"host":"1.0.0"}}`,
		after: `{"name":"app","dependencies":{"host":"1.0.0","plugin":"^1.0.0"}}`,
		moves: [][2]string{{"plugin", "1.0.0"}},
	},
	{
		name: "add-package-with-a-missing-peer",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0)),
			pkg("plugin", v("1.0.0", 0).peers("host", "^1.0.0")),
			pkg("a", v("1.0.0", 0)),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"a":"^1.0.0","plugin":"^1.0.0"}}`,
		moves: [][2]string{{"plugin", "1.0.0"}},
	},
	{
		name: "remove-a-peer-target",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0)),
			pkg("plugin", v("1.0.0", 0).peers("host", "^1.0.0")),
		},
		pkg:   `{"name":"app","dependencies":{"host":"^1.0.0","plugin":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"plugin":"^1.0.0"}}`,
	},
	{
		name: "peer-with-two-copies",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("tool", v("1.0.0", 0).with("host", "^2.0.0")),
			pkg("plugin", v("1.0.0", 0).peers("host", "^2.0.0")),
			pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg:   `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","plugin":"^1.0.0","a":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","plugin":"^1.0.0","a":"^1.1.0"}}`,
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name: "workspace-peer",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0)),
			pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg: `{"name":"root","workspaces":["packages/*"],"dependencies":{"host":"^1.0.0"}}`,
		workspaces: map[string]string{
			"packages/ui": `{"name":"ui","version":"1.0.0","dependencies":{"a":"^1.0.0"},"peerDependencies":{"host":"^1.0.0"}}`,
		},
		afterWorkspace: map[string]string{
			"packages/ui": `{"name":"ui","version":"1.0.0","dependencies":{"a":"^1.1.0"},"peerDependencies":{"host":"^1.0.0"}}`,
		},
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name: "remove-a-peer-target-newer-published",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("1.1.0", 1)),
			pkg("plugin", v("1.0.0", 0).peers("host", "^1.0.0")),
		},
		pkg:   `{"name":"app","dependencies":{"host":"^1.0.0","plugin":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"plugin":"^1.0.0"}}`,
	},
	{
		name: "remove-a-peer-target-two-loaded",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("1.5.0", 0)),
			pkg("plugin", v("1.0.0", 0).peers("host", "^1.0.0")),
			pkg("tool", v("1.0.0", 0).with("host", "1.5.0")),
		},
		pkg:   `{"name":"app","dependencies":{"host":"1.0.0","plugin":"^1.0.0","tool":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"plugin":"^1.0.0","tool":"^1.0.0"}}`,
	},
	{
		name: "remove-the-dependent-of-a-peer-target",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("1.1.0", 1)),
			pkg("plugin", v("1.0.0", 0).peers("host", "^1.0.0")),
			pkg("tool", v("1.0.0", 0).with("host", "^1.0.0")),
		},
		pkg:   `{"name":"app","dependencies":{"plugin":"^1.0.0","tool":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"plugin":"^1.0.0"}}`,
	},
	{
		name: "trusted-dependencies",
		registry: []fakePackage{
			pkg("q", v("1.0.0", 0)),
			pkg("qrs", v("1.0.0", 0)),
			pkg("pc-x", v("1.0.0", 0)),
			pkg("pd-xxxx", v("1.0.0", 0)),
			pkg("pe-xxxxxx", v("1.0.0", 0)),
			pkg("pf-xxxxxxxxx", v("1.0.0", 0)),
			pkg("pg-xxxxxxxxxxxx", v("1.0.0", 0)),
			pkg("ph-xxxxxxxxxxxxxx", v("1.0.0", 0)),
			pkg("pi-xxxxxxxxxxxxxxxx", v("1.0.0", 0)),
			pkg("pj-xxxxxxxxxxxxxxxxx", v("1.0.0", 0)),
			pkg("pk-xxxxxxxxxxxxxxxxxxxxx", v("1.0.0", 0)),
			pkg("pl-xxxxxxxxxxxxxxxxxxxxxxxx", v("1.0.0", 0)),
			pkg("pm-xxxxxxxxxxxxxxxxxxxxxxxxxxxx", v("1.0.0", 0)),
			pkg("pn-xxxxxxxxxxxxxxxxxxxxxxxxxxxxx", v("1.0.0", 0)),
			pkg("po-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", v("1.0.0", 0)),
			pkg("pp-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", v("1.0.0", 0)),
			pkg("pq-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", v("1.0.0", 0)),
			pkg("pr-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", v("1.0.0", 0)),
			pkg("ps-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", v("1.0.0", 0)),
			pkg("pt-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", v("1.0.0", 0)),
			pkg("pu-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", v("1.0.0", 0)),
			pkg("pv-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", v("1.0.0", 0)),
			pkg("pw-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", v("1.0.0", 0)),
		},
		pkg:   `{"name":"app","dependencies":{"q":"^1.0.0","qrs":"^1.0.0","pc-x":"^1.0.0","pd-xxxx":"^1.0.0","pe-xxxxxx":"^1.0.0","pf-xxxxxxxxx":"^1.0.0","pg-xxxxxxxxxxxx":"^1.0.0","ph-xxxxxxxxxxxxxx":"^1.0.0","pi-xxxxxxxxxxxxxxxx":"^1.0.0","pj-xxxxxxxxxxxxxxxxx":"^1.0.0","pk-xxxxxxxxxxxxxxxxxxxxx":"^1.0.0","pl-xxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","pm-xxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","pn-xxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","po-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","pp-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","pq-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","pr-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","ps-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","pt-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0"},"trustedDependencies":["q","qrs","pc-x","pd-xxxx","pe-xxxxxx","pf-xxxxxxxxx","pg-xxxxxxxxxxxx","ph-xxxxxxxxxxxxxx","pi-xxxxxxxxxxxxxxxx","pj-xxxxxxxxxxxxxxxxx","pk-xxxxxxxxxxxxxxxxxxxxx","pl-xxxxxxxxxxxxxxxxxxxxxxxx","pm-xxxxxxxxxxxxxxxxxxxxxxxxxxxx","pn-xxxxxxxxxxxxxxxxxxxxxxxxxxxxx","po-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","pp-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","pq-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","pr-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","ps-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","pt-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","pu-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","pv-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","pw-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","not-installed","also-missing"]}`,
		after: `{"name":"app","dependencies":{"q":"^1.0.0","qrs":"^1.0.0","pd-xxxx":"^1.0.0","pe-xxxxxx":"^1.0.0","pf-xxxxxxxxx":"^1.0.0","pg-xxxxxxxxxxxx":"^1.0.0","ph-xxxxxxxxxxxxxx":"^1.0.0","pi-xxxxxxxxxxxxxxxx":"^1.0.0","pj-xxxxxxxxxxxxxxxxx":"^1.0.0","pk-xxxxxxxxxxxxxxxxxxxxx":"^1.0.0","pl-xxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","pm-xxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","pn-xxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","po-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","pp-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","pq-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","pr-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","ps-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","pt-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","pu-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","pv-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0","pw-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"^1.0.0"},"trustedDependencies":["q","qrs","pc-x","pd-xxxx","pe-xxxxxx","pf-xxxxxxxxx","pg-xxxxxxxxxxxx","ph-xxxxxxxxxxxxxx","pi-xxxxxxxxxxxxxxxx","pj-xxxxxxxxxxxxxxxxx","pk-xxxxxxxxxxxxxxxxxxxxx","pl-xxxxxxxxxxxxxxxxxxxxxxxx","pm-xxxxxxxxxxxxxxxxxxxxxxxxxxxx","pn-xxxxxxxxxxxxxxxxxxxxxxxxxxxxx","po-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","pp-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","pq-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","pr-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","ps-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","pt-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","pu-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","pv-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","pw-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","not-installed","also-missing"]}`,
	},
	{
		name: "trusted-grows-on-a-second-copy",
		registry: []fakePackage{
			pkg("t1", v("1.0.0", 0)),
			pkg("t2", v("1.0.0", 0)),
			pkg("t3", v("1.0.0", 0)),
			pkg("t4", v("1.0.0", 0)),
			pkg("t5", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("t6", v("1.0.0", 0)),
			pkg("nest", v("1.0.0", 0).with("t5", "^2.0.0")),
			pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0","t1":"1.0.0","t2":"1.0.0","t3":"1.0.0","t4":"1.0.0","t5":"1.0.0","t6":"1.0.0","nest":"1.0.0"},"trustedDependencies":["t1","t2","t3","t4","t5","t6"]}`,
		after: `{"name":"app","dependencies":{"a":"^1.1.0","t1":"1.0.0","t2":"1.0.0","t3":"1.0.0","t4":"1.0.0","t5":"1.0.0","t6":"1.0.0","nest":"1.0.0"},"trustedDependencies":["t1","t2","t3","t4","t5","t6"]}`,
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name: "trusted-empty",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg:   `{"name":"app","dependencies":{"a":"^1.0.0"},"trustedDependencies":[]}`,
		after: `{"name":"app","dependencies":{"a":"^1.1.0"},"trustedDependencies":[]}`,
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name: "trusted-in-a-workspace",
		registry: []fakePackage{
			pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
			pkg("b", v("1.0.0", 0)),
			pkg("c", v("1.0.0", 0)),
		},
		pkg: `{"name":"root","workspaces":["packages/*"],"dependencies":{"a":"^1.0.0","c":"^1.0.0"},"trustedDependencies":["c"]}`,
		workspaces: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"b":"^1.0.0"},"trustedDependencies":["b","one"]}`,
		},
		after: `{"name":"root","workspaces":["packages/*"],"dependencies":{"a":"^1.1.0","c":"^1.0.0"},"trustedDependencies":["c"]}`,
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name:     "bundle-unrelated-update",
		registry: bundleRegistry(),
		pkg:      `{"name":"app","dependencies":{"oxide":"^1.0.0","other":"^1.0.0","a":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"oxide":"^1.0.0","other":"^1.0.0","a":"^1.1.0"}}`,
		moves:    [][2]string{{"a", "1.1.0"}},
	},
	{
		name:     "add-a-bundling-package",
		registry: bundleRegistry(),
		pkg:      `{"name":"app","dependencies":{"other":"^1.0.0","a":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"other":"^1.0.0","a":"^1.0.0","oxide":"^1.0.0"}}`,
		moves:    [][2]string{{"oxide", "1.0.0"}},
	},
	{
		name:     "bundling-package-moves",
		registry: bundleRegistry(),
		pkg:      `{"name":"app","dependencies":{"oxide":"1.0.0","other":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"oxide":"^1.1.0","other":"^1.0.0"}}`,
		moves:    [][2]string{{"oxide", "1.1.0"}},
	},
	{
		name: "bundle-nests-a-conflict",
		registry: []fakePackage{
			pkg("wasm", v("1.0.0", 0).with("core", "^1.0.0", "lib", "^2.0.0").bundles("core", "lib")),
			pkg("core", v("1.0.0", 0).with("lib", "^1.0.0")),
			pkg("lib", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg:   `{"name":"app","dependencies":{"wasm":"^1.0.0","lib":"^1.0.0","a":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"wasm":"^1.0.0","lib":"^1.0.0","a":"^1.1.0"}}`,
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name: "bundle-everything",
		registry: []fakePackage{
			pkg("wasm", func() fakeVersion { f := v("1.0.0", 0).with("core", "^1.0.0"); f.bundleAll = true; return f }()),
			pkg("core", v("1.0.0", 0)),
			pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg:   `{"name":"app","dependencies":{"wasm":"^1.0.0","a":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"wasm":"^1.0.0","a":"^1.1.0"}}`,
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name: "bundle-some-dependencies",
		registry: []fakePackage{
			pkg("wasm", v("1.0.0", 0).with("core", "^1.0.0", "lib", "^1.0.0").bundles("core")),
			pkg("core", v("1.0.0", 0)),
			pkg("lib", v("1.0.0", 0)),
			pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg:     `{"name":"app","dependencies":{"wasm":"^1.0.0","a":"^1.0.0"}}`,
		after:   `{"name":"app","dependencies":{"wasm":"^1.0.0","a":"^1.1.0"}}`,
		moves:   [][2]string{{"a", "1.1.0"}},
		refused: "bundles some of its dependencies",
	},
	{
		name: "add-a-package-bundling-some",
		registry: []fakePackage{
			pkg("wasm", v("1.0.0", 0).with("core", "^1.0.0", "lib", "^1.0.0").bundles("core")),
			pkg("core", v("1.0.0", 0)),
			pkg("lib", v("1.0.0", 0)),
			pkg("a", v("1.0.0", 0)),
		},
		pkg:     `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
		after:   `{"name":"app","dependencies":{"a":"^1.0.0","wasm":"^1.0.0"}}`,
		moves:   [][2]string{{"wasm", "1.0.0"}},
		refused: "bundles some of its dependencies",
	},
	{
		name:     "override-unrelated-update",
		registry: overrideRegistry(),
		pkg:      `{"name":"app","dependencies":{"a":"^1.0.0","b":"^1.0.0"},"overrides":{"c":"1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"a":"^1.0.0","b":"^1.1.0"},"overrides":{"c":"1.0.0"}}`,
		moves:    [][2]string{{"b", "1.1.0"}},
	},
	{
		name:     "resolutions-unrelated-update",
		registry: overrideRegistry(),
		pkg:      `{"name":"app","dependencies":{"a":"^1.0.0","b":"^1.0.0"},"resolutions":{"c":"1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"a":"^1.0.0","b":"^1.1.0"},"resolutions":{"c":"1.0.0"}}`,
		moves:    [][2]string{{"b", "1.1.0"}},
	},
	{
		name:     "override-for-a-new-package",
		registry: overrideRegistry(),
		pkg:      `{"name":"app","dependencies":{"a":"^1.0.0"},"overrides":{"c":"1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"a":"^1.0.0","d":"^1.0.0"},"overrides":{"c":"1.0.0"}}`,
		moves:    [][2]string{{"d", "1.0.0"}},
	},
	{
		name:     "override-out-of-range",
		registry: overrideRegistry(),
		pkg:      `{"name":"app","dependencies":{"a":"^1.0.0"},"overrides":{"c":"2.0.0"}}`,
		after:    `{"name":"app","dependencies":{"a":"^1.0.0","d":"^1.0.0"},"overrides":{"c":"2.0.0"}}`,
		moves:    [][2]string{{"d", "1.0.0"}},
	},
	{
		name:     "override-a-name-not-installed",
		registry: overrideRegistry(),
		pkg:      `{"name":"app","dependencies":{"b":"^1.0.0"},"overrides":{"c":"~1.0.0","zz":"1.0.0","@s/e":"1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"b":"^1.0.0","d":"^1.0.0","@s/e":"^1.0.0"},"overrides":{"c":"~1.0.0","zz":"1.0.0","@s/e":"1.0.0"}}`,
		moves:    [][2]string{{"d", "1.0.0"}, {"@s/e", "1.1.0"}},
	},
	{
		name:     "override-a-direct-dependency",
		registry: overrideRegistry(),
		pkg:      `{"name":"app","dependencies":{"c":"^1.0.0","b":"^1.0.0"},"overrides":{"c":"1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"c":"^1.1.0","b":"^1.0.0"},"overrides":{"c":"1.0.0"}}`,
		moves:    [][2]string{{"c", "1.1.0"}},
	},
	{
		name:     "override-changes",
		registry: overrideRegistry(),
		pkg:      `{"name":"app","dependencies":{"a":"^1.0.0","b":"^1.0.0"},"overrides":{"c":"1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"a":"^1.0.0","b":"^1.1.0"},"overrides":{"c":"1.1.0"}}`,
		moves:    [][2]string{{"b", "1.1.0"}},
	},
	{
		name:     "override-a-peer",
		registry: overrideRegistry(),
		pkg:      `{"name":"app","dependencies":{"plugin":"^1.0.0","c":"^1.0.0","b":"^1.0.0"},"overrides":{"c":"1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"plugin":"^1.0.0","c":"^1.0.0","b":"^1.1.0"},"overrides":{"c":"1.0.0"}}`,
		moves:    [][2]string{{"b", "1.1.0"}},
		refused:  "peer c is overridden",
	},
	{
		name:     "override-added",
		registry: overrideRegistry(),
		pkg:      `{"name":"app","dependencies":{"a":"^1.0.0","c":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"a":"^1.0.0","c":"^1.0.0"},"overrides":{"c":"2.0.0"}}`,
	},
	{
		name:     "override-removed",
		registry: overrideRegistry(),
		pkg:      `{"name":"app","dependencies":{"a":"^1.0.0"},"overrides":{"c":"2.0.0"}}`,
		after:    `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
		refused:  "no longer overrides c",
	},
	{
		name:     "override-added-to-a-range",
		registry: overrideRegistry(),
		pkg:      `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"a":"^1.0.0"},"overrides":{"c":"~1.0.0"}}`,
	},
	{
		name:     "override-added-over-a-peer",
		registry: overrideRegistry(),
		pkg:      `{"name":"app","dependencies":{"plugin":"^1.0.0","c":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"plugin":"^1.0.0","c":"^1.0.0"},"overrides":{"c":"2.0.0"}}`,
		refused:  "peer c is overridden",
	},
	{
		// a's range needs a new c, and w's, which the old one fits, moves too.
		name:     "override-removed-with-a-range-the-copy-fits",
		registry: append(overrideRegistry(), pkg("w", v("1.0.0", 0).with("c", ">=1.0.0"))),
		pkg:      `{"name":"app","dependencies":{"a":"^1.0.0","w":"^1.0.0"},"overrides":{"c":"2.0.0"}}`,
		after:    `{"name":"app","dependencies":{"a":"^1.0.0","w":"^1.0.0"}}`,
		refused:  "no longer overrides c",
	},
	{
		name:     "override-removed-over-a-peer",
		registry: overrideRegistry(),
		pkg:      `{"name":"app","dependencies":{"plugin":"^1.0.0"},"overrides":{"c":"2.0.0"}}`,
		after:    `{"name":"app","dependencies":{"plugin":"^1.0.0"}}`,
		refused:  "no longer overrides c",
	},
	{
		// bun 1.3 writes the new range here, and keeps the old one of a
		// workspace when only the text of a range changes.
		name:           "override-added-beside-a-range-that-means-the-same",
		registry:       []fakePackage{pkg("a", v("0.9.0", 0)), pkg("b", v("1.0.0", 0))},
		pkg:            `{"name":"root","workspaces":["packages/*"],"dependencies":{"b":"^1.0.0"}}`,
		after:          `{"name":"root","workspaces":["packages/*"],"dependencies":{"b":"^1.0.0"},"overrides":{"a":"0.9.0"}}`,
		workspaces:     map[string]string{"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"a":"^0.9.0"}}`},
		afterWorkspace: map[string]string{"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"a":"~0.9.0"}}`},
		refusedFor:     map[string]string{"1.3": "overrides change, and bun 1.3 may keep the ranges of one"},
	},
	{
		name:     "override-for-a-new-peer",
		registry: overrideRegistry(),
		pkg:      `{"name":"app","dependencies":{"a":"^1.0.0"},"overrides":{"c":"2.0.0"}}`,
		after:    `{"name":"app","dependencies":{"a":"^1.0.0","plugin":"^1.0.0"},"overrides":{"c":"2.0.0"}}`,
		refused:  "peer c is overridden",
	},
	{
		name:     "remove-an-optional-peer-target",
		registry: optionalPeerRegistry(),
		pkg:      `{"name":"app","dependencies":{"obug":"^1.0.0","ms":"^2.0.0","a":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"obug":"^1.0.0","a":"^1.1.0"}}`,
		moves:    [][2]string{{"a", "1.1.0"}},
	},
	{
		name:     "optional-peer-keeps-a-package",
		registry: optionalPeerRegistry(),
		before:   `{"name":"app","dependencies":{"obug":"^1.0.0","ms":"^2.0.0","a":"^1.0.0"}}`,
		pkg:      `{"name":"app","dependencies":{"obug":"^1.0.0","a":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"obug":"^1.0.0","a":"^1.1.0"}}`,
		moves:    [][2]string{{"a", "1.1.0"}},
	},
	{
		name:     "optional-peer-keeps-a-package-out-of-range",
		registry: optionalPeerRegistry(),
		before:   `{"name":"app","dependencies":{"obug":"^1.0.0","ms":"^1.0.0","a":"^1.0.0"}}`,
		pkg:      `{"name":"app","dependencies":{"obug":"^1.0.0","a":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"obug":"^1.0.0","a":"^1.1.0"}}`,
		moves:    [][2]string{{"a", "1.1.0"}},
	},
	{
		name:     "optional-peer-keeps-a-nested-package",
		registry: optionalPeerRegistry(),
		before:   `{"name":"app","dependencies":{"obug":"^1.0.0","holder":"^1.0.0","a":"^1.0.0"}}`,
		pkg:      `{"name":"app","dependencies":{"obug":"^1.0.0","a":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"obug":"^1.0.0","a":"^1.1.0"}}`,
		moves:    [][2]string{{"a", "1.1.0"}},
	},
	{
		name: "bundle-peer-on-a-prerelease",
		registry: []fakePackage{
			pkg("core", v("1.1.0", 0), v("2.0.0-beta.2", 0)),
			pkg("rt", v("1.0.0", 0).peers("core", "^1.0.0 || ^2.0.0-alpha.1")),
			pkg("wasm", v("1.0.0", 0).with("core", "^1.0.0", "rt", "^1.0.0").bundles("core", "rt")),
			pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg:   `{"name":"app","dependencies":{"wasm":"^1.0.0","core":"2.0.0-beta.2","rt":"^1.0.0","a":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"wasm":"^1.0.0","core":"2.0.0-beta.2","rt":"^1.0.0","a":"^1.1.0"}}`,
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name: "peer-on-a-prerelease",
		registry: []fakePackage{
			pkg("core", v("1.1.0", 0), v("2.0.0-beta.2", 0)),
			pkg("rt", v("1.0.0", 0).peers("core", "^1.0.0 || ^2.0.0-alpha.1")),
			pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
		},
		pkg:   `{"name":"app","dependencies":{"core":"2.0.0-beta.2","rt":"^1.0.0","a":"^1.0.0"}}`,
		after: `{"name":"app","dependencies":{"core":"2.0.0-beta.2","rt":"^1.0.0","a":"^1.1.0"}}`,
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name:     "scoped-override",
		registry: overrideRegistry(),
		pkg:      `{"name":"app","dependencies":{"a":"^1.0.0","b":"^1.0.0"},"overrides":{"a":{"c":"1.0.0"}}}`,
		after:    `{"name":"app","dependencies":{"a":"^1.0.0","b":"^1.1.0"},"overrides":{"a":{"c":"1.0.0"}}}`,
		moves:    [][2]string{{"b", "1.1.0"}},
		refused:  "scoped overrides",
	},
	{
		name:     "root-peer-moves",
		registry: rootPeerRegistry(),
		pkg:      `{"name":"app","devDependencies":{"b":"^1.0.0"},"peerDependencies":{"ts":"^5.0.0"}}`,
		after:    `{"name":"app","devDependencies":{"b":"^1.0.0"},"peerDependencies":{"ts":"^5.1.0"}}`,
		moves:    [][2]string{{"ts", "5.1.0"}},
	},
	{
		name:     "root-peer-moves-shared",
		registry: rootPeerRegistry(),
		pkg:      `{"name":"app","dependencies":{"x":"^1.0.0"},"peerDependencies":{"ts":"^5.0.0"}}`,
		after:    `{"name":"app","dependencies":{"x":"^1.0.0"},"peerDependencies":{"ts":"^5.1.0"}}`,
		moves:    [][2]string{{"ts", "5.1.0"}},
	},
	{
		name:     "root-peer-moves-a-major",
		registry: rootPeerRegistry(),
		pkg:      `{"name":"app","dependencies":{"x":"^1.0.0"},"peerDependencies":{"ts":"^5.0.0"}}`,
		after:    `{"name":"app","dependencies":{"x":"^1.0.0"},"peerDependencies":{"ts":"^6.0.0"}}`,
		moves:    [][2]string{{"ts", "6.0.0"}},
	},
	{
		name:     "root-peer-moves-a-major-alone",
		registry: rootPeerRegistry(),
		pkg:      `{"name":"app","devDependencies":{"b":"^1.0.0"},"peerDependencies":{"ts":"^5.0.0"}}`,
		after:    `{"name":"app","devDependencies":{"b":"^1.0.0"},"peerDependencies":{"ts":"^6.0.0"}}`,
		moves:    [][2]string{{"ts", "6.0.0"}},
	},
	{
		name:     "add-a-root-peer",
		registry: rootPeerRegistry(),
		pkg:      `{"name":"app","devDependencies":{"b":"^1.0.0"}}`,
		after:    `{"name":"app","devDependencies":{"b":"^1.0.0"},"peerDependencies":{"ts":"^5.0.0"}}`,
		moves:    [][2]string{{"ts", "5.1.0"}},
	},
	{
		name:     "root-peer-moves-with-a-peer-on-it",
		registry: rootPeerRegistry(),
		pkg:      `{"name":"app","devDependencies":{"lint":"^1.0.0"},"peerDependencies":{"ts":"^5.0.0"}}`,
		after:    `{"name":"app","devDependencies":{"lint":"^1.0.0"},"peerDependencies":{"ts":"^5.1.0"}}`,
		moves:    [][2]string{{"ts", "5.1.0"}},
	},
	{
		name:     "workspace-peer-moves",
		registry: rootPeerRegistry(),
		pkg:      `{"name":"root","workspaces":["packages/*"],"devDependencies":{"b":"^1.0.0"}}`,
		workspaces: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","peerDependencies":{"ts":"^5.0.0"}}`,
		},
		afterWorkspace: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","peerDependencies":{"ts":"^5.1.0"}}`,
		},
		moves: [][2]string{{"ts", "5.1.0"}},
	},
	{
		name:     "peer-copies-any-range",
		registry: peerCopiesRegistry(">=1.0.0"),
		pkg:      `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","a":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","a":"^1.1.0"}}`,
		moves:    [][2]string{{"a", "1.1.0"}},
	},
	{
		name:     "peer-copies-both-sides",
		registry: peerCopiesRegistry(">=1.0.0"),
		pkg:      `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","plugin":"^1.0.0","a":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","plugin":"^1.0.0","a":"^1.1.0"}}`,
		moves:    [][2]string{{"a", "1.1.0"}},
	},
	{
		name:     "peer-copies-lower-range",
		registry: peerCopiesRegistry("^1.0.0"),
		pkg:      `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","plugin":"^1.0.0","a":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","plugin":"^1.0.0","a":"^1.1.0"}}`,
		moves:    [][2]string{{"a", "1.1.0"}},
	},
	{
		name:     "peer-copies-upper-range",
		registry: peerCopiesRegistry("^2.0.0"),
		pkg:      `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","a":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","a":"^1.1.0"}}`,
		moves:    [][2]string{{"a", "1.1.0"}},
	},
	{
		name:     "peer-copies-upper-range-both-sides",
		registry: peerCopiesRegistry("^2.0.0"),
		pkg:      `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","plugin":"^1.0.0","a":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","plugin":"^1.0.0","a":"^1.1.0"}}`,
		moves:    [][2]string{{"a", "1.1.0"}},
	},
	{
		name:     "peer-copies-add-the-plugin",
		registry: peerCopiesRegistry(">=1.0.0"),
		pkg:      `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","plugin":"^1.0.0"}}`,
		moves:    [][2]string{{"plugin", "1.0.0"}},
	},
	{
		name:     "peer-copies-host-moves-a-major",
		registry: peerCopiesRegistry(">=1.0.0"),
		pkg:      `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","plugin":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"host":"^2.0.0","tool":"^1.0.0","plugin":"^1.0.0"}}`,
		moves:    [][2]string{{"host", "2.0.0"}},
	},
	{
		name:     "peer-copies-optional-peer",
		registry: peerCopiesRegistry(">=1.0.0", "optional"),
		pkg:      `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","plugin":"^1.0.0","a":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","plugin":"^1.0.0","a":"^1.1.0"}}`,
		moves:    [][2]string{{"a", "1.1.0"}},
	},
	{
		name:     "root-dev-and-peer",
		registry: peerCopiesRegistry(">=1.0.0"),
		pkg:      `{"name":"app","devDependencies":{"host":"^1.0.0","a":"^1.0.0"},"peerDependencies":{"host":"^1.0.0"},"dependencies":{"tool":"^1.0.0"}}`,
		after:    `{"name":"app","devDependencies":{"host":"^1.0.0","a":"^1.1.0"},"peerDependencies":{"host":"^1.0.0"},"dependencies":{"tool":"^1.0.0"}}`,
		moves:    [][2]string{{"a", "1.1.0"}},
	},
	{
		name:     "root-dev-and-prod",
		registry: peerCopiesRegistry(">=1.0.0"),
		pkg:      `{"name":"app","dependencies":{"host":"^1.0.0","plugin":"^1.0.0"},"devDependencies":{"host":"^1.0.0","a":"^1.0.0"}}`,
		after:    `{"name":"app","dependencies":{"host":"^1.0.0","plugin":"^1.0.0"},"devDependencies":{"host":"^1.0.0","a":"^1.1.0"}}`,
		moves:    [][2]string{{"a", "1.1.0"}},
	},
	{
		name:     "root-optional-peer-meta",
		registry: peerCopiesRegistry(">=1.0.0"),
		pkg:      `{"name":"app","dependencies":{"tool":"^1.0.0","a":"^1.0.0"},"peerDependencies":{"host":"^1.0.0"},"peerDependenciesMeta":{"host":{"optional":true}}}`,
		after:    `{"name":"app","dependencies":{"tool":"^1.0.0","a":"^1.1.0"},"peerDependencies":{"host":"^1.0.0"},"peerDependenciesMeta":{"host":{"optional":true}}}`,
		moves:    [][2]string{{"a", "1.1.0"}},
	},
	{
		name:     "workspaces-peer-copies",
		registry: peerCopiesRegistry(">=1.0.0"),
		pkg:      `{"name":"root","workspaces":["packages/*"],"dependencies":{"host":"^1.0.0"}}`,
		workspaces: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"host":"^2.0.0","plugin":"^1.0.0","a":"^1.0.0"}}`,
			"packages/two": `{"name":"two","version":"1.0.0","dependencies":{"plugin":"^1.0.0"}}`,
		},
		afterWorkspace: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"host":"^2.0.0","plugin":"^1.0.0","a":"^1.1.0"}}`,
			"packages/two": `{"name":"two","version":"1.0.0","dependencies":{"plugin":"^1.0.0"}}`,
		},
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name:     "patches-kept",
		registry: patchRegistry(),
		pkg:      `{"name":"app","dependencies":{"b":"1.0.0","c":"^1.0.0","e":"^1.0.0","a":"^1.0.0"},"patchedDependencies":{"b@1.0.0":"patches/b@1.0.0.patch","c@1.0.0":"patches/c.patch","d@2.0.0":"patches/d.patch","e@1.0.0":"patches/e.patch"}}`,
		after:    `{"name":"app","dependencies":{"b":"1.0.0","c":"^1.0.0","e":"^1.0.0","a":"^1.1.0"},"patchedDependencies":{"b@1.0.0":"patches/b@1.0.0.patch","c@1.0.0":"patches/c.patch","d@2.0.0":"patches/d.patch","e@1.0.0":"patches/e.patch"}}`,
		files:    patchFiles("b@1.0.0.patch", "c.patch", "d.patch", "e.patch"),
		moves:    [][2]string{{"a", "1.1.0"}},
	},
	{
		name:     "patches-add-a-patched-package",
		registry: patchRegistry(),
		pkg:      `{"name":"app","dependencies":{"b":"1.0.0","a":"^1.0.0"},"patchedDependencies":{"b@1.0.0":"patches/b@1.0.0.patch","d@2.0.0":"patches/d.patch"}}`,
		after:    `{"name":"app","dependencies":{"b":"1.0.0","a":"^1.0.0","d":"^2.0.0"},"patchedDependencies":{"b@1.0.0":"patches/b@1.0.0.patch","d@2.0.0":"patches/d.patch"}}`,
		files:    patchFiles("b@1.0.0.patch", "d.patch"),
		moves:    [][2]string{{"d", "2.0.0"}},
	},
	{
		name:     "patches-the-patched-package-moves",
		registry: patchRegistry(),
		pkg:      `{"name":"app","dependencies":{"b":"1.0.0","c":"^1.0.0"},"patchedDependencies":{"b@1.0.0":"patches/b@1.0.0.patch","c@1.0.0":"patches/c.patch"}}`,
		after:    `{"name":"app","dependencies":{"b":"1.1.0","c":"^1.0.0"},"patchedDependencies":{"b@1.0.0":"patches/b@1.0.0.patch","c@1.0.0":"patches/c.patch"}}`,
		files:    patchFiles("b@1.0.0.patch", "c.patch"),
		moves:    [][2]string{{"b", "1.1.0"}},
	},
	{
		name:       "catalog-kept",
		registry:   catalogRegistry(),
		pkg:        `{"name":"root","workspaces":["packages/*"],"catalog":{"c":"^1.0.0","b":"^1.0.0"}}`,
		workspaces: map[string]string{"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"b":"catalog:","c":"catalog:","a":"^1.0.0"}}`},
		afterWorkspace: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"b":"catalog:","c":"catalog:","a":"^1.1.0"}}`,
		},
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name:       "catalog-entry-moves",
		registry:   catalogRegistry(),
		pkg:        `{"name":"root","workspaces":["packages/*"],"catalog":{"c":"^1.0.0","b":"^1.0.0"}}`,
		after:      `{"name":"root","workspaces":["packages/*"],"catalog":{"c":"^1.0.0","b":"^2.0.0"}}`,
		workspaces: map[string]string{"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"b":"catalog:","c":"catalog:","a":"^1.0.0"}}`},
		moves:      [][2]string{{"b", "2.0.0"}},
	},
	{
		name:       "catalog-add-a-dependency",
		registry:   catalogRegistry(),
		pkg:        `{"name":"root","workspaces":["packages/*"],"catalog":{"c":"^1.0.0","b":"^1.0.0","d":"^1.0.0"}}`,
		workspaces: map[string]string{"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"b":"catalog:","c":"catalog:","a":"^1.0.0"}}`},
		afterWorkspace: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"b":"catalog:","c":"catalog:","a":"^1.0.0","d":"catalog:"}}`,
		},
		moves: [][2]string{{"d", "1.0.0"}},
	},
	{
		name:       "catalog-named-under-workspaces",
		registry:   catalogRegistry(),
		pkg:        `{"name":"root","workspaces":{"packages":["packages/*"],"catalog":{"b":"^1.0.0"},"catalogs":{"old":{"c":"^1.0.0"},"empty":{}}},"catalog":{"b":"^2.0.0"},"dependencies":{"c":"catalog:old"}}`,
		workspaces: map[string]string{"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"b":"catalog:","a":"^1.0.0"}}`},
		afterWorkspace: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"b":"catalog:","a":"^1.1.0"}}`,
		},
		moves: [][2]string{{"a", "1.1.0"}},
	},
	{
		name:       "catalog-replaces-a-range",
		registry:   catalogRegistry(),
		pkg:        `{"name":"root","workspaces":["packages/*"],"catalog":{"c":"^1.0.0","b":"^1.0.0"}}`,
		workspaces: map[string]string{"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"b":"^1.0.0","c":"catalog:"}}`},
		afterWorkspace: map[string]string{
			"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"b":"catalog:","c":"catalog:"}}`,
		},
		moves: [][2]string{{"b", "1.0.0"}},
	},
	{
		name:            "no-config-version",
		registry:        peerCopiesRegistry(">=1.0.0"),
		pkg:             `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","plugin":"^1.0.0","a":"^1.0.0"}}`,
		after:           `{"name":"app","dependencies":{"host":"^1.0.0","tool":"^1.0.0","plugin":"^1.0.0","a":"^1.1.0"}}`,
		moves:           [][2]string{{"a", "1.1.0"}},
		noConfigVersion: true,
	},
	{
		name:            "no-config-version-workspaces",
		registry:        catalogRegistry(),
		pkg:             `{"name":"root","workspaces":["packages/*"],"dependencies":{"b":"^1.0.0"}}`,
		workspaces:      map[string]string{"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"c":"^1.0.0","a":"^1.0.0"}}`},
		afterWorkspace:  map[string]string{"packages/one": `{"name":"one","version":"1.0.0","dependencies":{"c":"^1.0.0","a":"^1.1.0"}}`},
		moves:           [][2]string{{"a", "1.1.0"}},
		noConfigVersion: true,
	},
}

// catalogRegistry has b at 1 and 2, and c with a newer 1.x published at
// stage 1, which bun takes when it resolves catalog dependencies again.
func catalogRegistry() []fakePackage {
	return []fakePackage{
		pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
		pkg("b", v("1.0.0", 0), v("2.0.0", 0)),
		pkg("c", v("1.0.0", 0), v("1.1.0", 1)),
		pkg("d", v("1.0.0", 0)),
	}
}

// patchRegistry has packages to patch, a nested copy of c, and a.
func patchRegistry() []fakePackage {
	return []fakePackage{
		pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
		pkg("b", v("1.0.0", 0), v("1.1.0", 1)),
		pkg("c", v("1.0.0", 0), v("2.0.0", 0)),
		pkg("d", v("2.0.0", 0).with("c", "^2.0.0")),
		pkg("e", v("1.0.0", 0).with("c", "^2.0.0")),
	}
}

// patchFiles are patches under patches/ that add a file to a package.
func patchFiles(names ...string) map[string]string {
	out := map[string]string{}
	for _, n := range names {
		out["patches/"+n] = "diff --git a/patched.txt b/patched.txt\nnew file mode 100644\nindex 0000000..2ba2bd4\n--- /dev/null\n+++ b/patched.txt\n@@ -0,0 +1 @@\n+patched\n"
	}
	return out
}

// peerCopiesRegistry has host at 1 and 2, tool, which wants host ^2 and
// plugin, and plugin, whose peer on host has the given range ("optional"
// makes it an optional peer).
func peerCopiesRegistry(rng string, flags ...string) []fakePackage {
	plugin := v("1.0.0", 0).with("util", "^1.0.0").peers("host", rng)
	if len(flags) > 0 && flags[0] == "optional" {
		plugin.peerOptional = []string{"host"}
	}
	return []fakePackage{
		pkg("host", v("1.0.0", 0).with("util", "^1.0.0"), v("2.0.0", 0).with("util", "^2.0.0")),
		pkg("tool", v("1.0.0", 0).with("host", "^2.0.0", "plugin", "^1.0.0")),
		pkg("plugin", plugin),
		pkg("util", v("1.0.0", 0), v("2.0.0", 0)),
		pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
	}
}

// rootPeerRegistry has ts at 5.0.0, with 5.1.0 and 6.0.0 published at
// stage 1, and x and lint, which want it at ^5.0.0.
func rootPeerRegistry() []fakePackage {
	return []fakePackage{
		pkg("ts", v("5.0.0", 0), v("5.1.0", 1), v("6.0.0", 1)),
		pkg("x", v("1.0.0", 0).with("ts", "^5.0.0")),
		pkg("lint", v("1.0.0", 0).peers("ts", "^5.0.0")),
		pkg("b", v("1.0.0", 0)),
	}
}

// optionalPeerRegistry has obug, whose only tie to ms is an optional peer.
func optionalPeerRegistry() []fakePackage {
	obug := v("1.0.0", 0).peers("ms", "^2.0.0")
	obug.peerOptional = []string{"ms"}
	return []fakePackage{
		pkg("obug", obug),
		pkg("ms", v("1.0.0", 0), v("2.1.3", 0).with("dep-of-ms", "^1.0.0")),
		pkg("dep-of-ms", v("1.0.0", 0)),
		pkg("holder", v("1.0.0", 0).with("ms", "^2.0.0")),
		pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
	}
}

// overrideRegistry has c at several versions, wanted at ^1 by a and d.
func overrideRegistry() []fakePackage {
	return []fakePackage{
		pkg("a", v("1.0.0", 0).with("c", "^1.0.0")),
		pkg("b", v("1.0.0", 0), v("1.1.0", 1)),
		pkg("c", v("1.0.0", 0), v("1.0.5", 0), v("1.1.0", 0), v("2.0.0", 0)),
		pkg("d", v("1.0.0", 0).with("c", "^1.0.0", "@s/e", "^1.0.0")),
		pkg("@s/e", v("1.0.0", 0), v("1.1.0", 0)),
		pkg("zz", v("1.0.0", 0)),
		pkg("plugin", v("1.0.0", 0).peers("c", "^1.0.0")),
	}
}

// bundleRegistry is shaped like tailwind's oxide: an optional wasm
// build that bundles its runtime, whose helper has the runtime as peers,
// next to copies of the same packages outside the bundle.
func bundleRegistry() []fakePackage {
	wasm := func(ver string, stage int) fakeVersion {
		f := v(ver, stage).with("core", "^1.0.0", "rt", "^1.0.0", "helper", "^1.0.0", "lib", "^2.0.0").bundles("core", "rt", "helper", "lib")
		f.cpu = []string{"wasm32"}
		return f
	}
	return []fakePackage{
		pkg("oxide", v("1.0.0", 0).optional("oxide-wasm", "1.0.0"), v("1.1.0", 0).optional("oxide-wasm", "1.1.0")),
		pkg("oxide-wasm", wasm("1.0.0", 0), wasm("1.1.0", 0)),
		pkg("core", v("1.0.0", 0).with("lib", "^2.0.0", "threads", "1.0.0"), v("1.2.0", 0).with("lib", "^2.0.0", "threads", "1.0.0")),
		pkg("threads", v("1.0.0", 0).with("lib", "^2.0.0")),
		pkg("rt", v("1.0.0", 0).with("lib", "^2.0.0")),
		pkg("helper", v("1.0.0", 0).with("lib", "^2.0.0").peers("core", "^1.0.0", "rt", "^1.0.0")),
		pkg("lib", v("2.0.0", 0), v("2.1.0", 0)),
		pkg("other", v("1.0.0", 0).with("core", "1.0.0", "rt", "^1.0.0", "helper", "^1.0.0")),
		pkg("a", v("1.0.0", 0), v("1.1.0", 1)),
	}
}
