package npm

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

func pin(name, version string) ecosystem.LockMove {
	return ecosystem.LockMove{Name: name, Version: version}
}

func refresh(name, version string) ecosystem.LockMove {
	return ecosystem.LockMove{Name: name, Version: version, Refresh: true}
}

func pkgJSON(deps string) string {
	return `{"name":"app","version":"1.0.0","private":true,` + deps + "}\n"
}

// yarnScenarios are the changes the yarn writers must write as yarn does,
// for yarn 1 and yarn 2+ alike; each tool's set adds its own.
var yarnScenarios = []lockScenario{
	{
		name: "edit-inside-range",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0"), rel("1.1.0", 1).with("b", "^1.0.0", "d", "^1.0.0")),
			fpkg("b", rel("1.0.0", 0), rel("1.5.0", 1)),
			fpkg("d", rel("1.0.0", 0)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.1.0"}`)},
		moves: []ecosystem.LockMove{pin("a", "1.1.0")},
	},
	{
		name: "edit-past-range",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0"), rel("2.0.0", 0).with("b", "^2.0.0")),
			fpkg("b", rel("1.0.0", 0), rel("2.0.0", 0)),
			fpkg("c", rel("1.0.0", 0).with("b", "^1.0.0")),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","c":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^2.0.0","c":"^1.0.0"}`)},
		moves: []ecosystem.LockMove{pin("a", "2.0.0")},
	},
	{
		name: "add-dependency",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0")),
			fpkg("b", rel("1.0.0", 0), rel("1.2.0", 0)),
			fpkg("c", rel("2.0.0", 0).with("b", "^1.1.0", "e", "~1.0.0")),
			fpkg("e", rel("1.0.0", 0), rel("1.0.3", 0), rel("1.1.0", 0)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","c":"^2.0.0"}`)},
		moves: []ecosystem.LockMove{pin("c", "2.0.0")},
	},
	{
		name: "add-takes-the-newest-over-a-locked-version",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "1.0.0")),
			fpkg("b", rel("1.0.0", 0), rel("1.2.0", 0)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","b":"^1.0.0"}`)},
		moves: []ecosystem.LockMove{pin("b", "1.2.0")},
	},
	{
		name: "remove-dependency-prunes",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0")),
			fpkg("b", rel("1.0.0", 0)),
			fpkg("c", rel("1.0.0", 0).with("b", "^1.0.0")),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","c":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"c":"^1.0.0"}`)},
	},
	{
		name: "scoped-dev-optional-and-bin",
		registry: []fakePkg{
			fpkg("@scope/tool", rel("1.0.0", 0), rel("1.1.0", 1).with("@scope/util", "^2.0.0")),
			fpkg("@scope/util", rel("2.0.0", 0), rel("2.3.1", 0)),
			fpkg("cli", fakeRelease{v: "3.0.0", bin: map[string]string{"cli": "bin/cli.js"}}, fakeRelease{v: "3.1.0", stage: 1, bin: map[string]string{"cli": "bin/cli.js", "cli-two": "./bin/two.js"}, deps: map[string]string{"helper": ">=1.0.0 <2"}}),
			fpkg("helper", rel("1.0.0", 0), rel("1.0.1", 0)),
			fpkg("native", fakeRelease{v: "1.0.0", os: []string{"linux"}, cpu: []string{"x64"}}),
			fpkg("lib", rel("1.0.0", 0).optional("native", "1.0.0"), rel("1.2.0", 1).optional("native", "1.0.0").with("helper", "^1.0.0")),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"lib":"^1.0.0"},"devDependencies":{"@scope/tool":"^1.0.0","cli":"^3.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"lib":"^1.2.0"},"devDependencies":{"@scope/tool":"^1.1.0","cli":"^3.1.0"}`)},
		moves: []ecosystem.LockMove{pin("lib", "1.2.0"), pin("@scope/tool", "1.1.0"), pin("cli", "3.1.0")},
	},
	{
		name: "shared-entry-splits-and-joins",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("s", "^1.0.0"), rel("1.1.0", 1).with("s", "^1.2.0")),
			fpkg("b", rel("1.0.0", 0).with("s", "^1.1.0")),
			fpkg("s", rel("1.0.0", 0), rel("1.1.0", 0), rel("1.2.0", 1), rel("1.3.0-beta.1", 1)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","b":"^1.0.0","s":"1.x"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.1.0","b":"^1.0.0","s":"1.x"}`)},
		moves: []ecosystem.LockMove{pin("a", "1.1.0")},
	},
	{
		name: "latest-tag-and-deprecated",
		registry: []fakePkg{
			{name: "x", releases: []fakeRelease{rel("1.0.0", 0), rel("1.2.0", 0), {v: "1.3.0", deprecated: "broken"}, rel("1.4.0-beta.1", 0)}, latest: map[int]string{0: "1.2.0"}},
			fpkg("y", rel("1.0.0", 0), rel("1.1.0", 0), fakeRelease{v: "1.2.0", deprecated: "oops"}),
			fpkg("old", fakeRelease{v: "0.1.0", noIntegrity: true}),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"x":"^1.0.0","y":"^1.0.0","old":"*"}`)},
		moves: []ecosystem.LockMove{pin("x", "1.2.0"), pin("old", "0.1.0")},
	},
	{
		name: "new-range-joins-an-entry",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("s", "^1.0.0"), rel("1.1.0", 1).with("s", ">=1.0.0", "t", "1")),
			fpkg("s", rel("1.0.0", 0), rel("1.1.0", 0), rel("2.0.0-rc.1", 0)),
			fpkg("t", rel("1.0.0", 0).with("s", "~1.1.0")),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","s":"^1.1.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.1.0","s":"^1.1.0"}`)},
		moves: []ecosystem.LockMove{pin("a", "1.1.0")},
	},
	{
		name: "optional-listed-twice-and-alias",
		registry: []fakePkg{
			fpkg("watch", rel("2.0.0", 0).with("fsx", "^1.0.0", "glob", "^7.0.0").optional("fsx", "^1.0.0")),
			fpkg("fsx", fakeRelease{v: "1.2.0", os: []string{"darwin"}}),
			fpkg("glob", rel("7.0.0", 0), rel("7.1.0", 0)),
			fpkg("real", rel("1.0.0", 0), rel("2.0.0", 0).with("glob", "7.0.0")),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"real":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"real":"^1.0.0","real2":"npm:real@^2.0.0","watch":"2"}`)},
		moves: []ecosystem.LockMove{pin("real2", "2.0.0"), pin("watch", "2.0.0")},
	},
	{
		// yarn writes its own field names first in every object, a
		// dependencies list too.
		name: "dependencies-named-like-fields",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0"), rel("1.1.0", 1).with("uid", "^1.0.0", "b", "^1.0.0", "version", "1.0.0", "registry", "^1.0.0", "zz", "1")),
			fpkg("b", rel("1.0.0", 0)),
			fpkg("uid", rel("1.0.0", 0)),
			fpkg("version", rel("1.0.0", 0)),
			fpkg("registry", rel("1.0.0", 0)),
			fpkg("zz", rel("1.0.0", 0)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.1.0"}`)},
		moves: []ecosystem.LockMove{pin("a", "1.1.0")},
	},
	{
		name: "workspaces",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0), rel("1.1.0", 1), rel("2.0.0", 1)),
			fpkg("b", rel("1.0.0", 0).with("a", "^1.0.0")),
		},
		files: map[string]string{
			"package.json":            `{"name":"root","version":"1.0.0","private":true,"workspaces":["packages/*"],"devDependencies":{"b":"^1.0.0"}}` + "\n",
			"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"a":"^1.0.0","@w/y-pkg":"^1.0.0"}}` + "\n",
			"packages/y/package.json": `{"name":"@w/y-pkg","version":"1.0.0","dependencies":{"a":"^1.0.0"}}` + "\n",
		},
		after: map[string]string{
			"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"a":"^2.0.0","@w/y-pkg":"^1.0.0"}}` + "\n",
		},
		moves: []ecosystem.LockMove{pin("a", "2.0.0")},
	},
}

// yarn1Scenarios are yarn 1's own: a lockfile with CRLF line endings.
var yarn1Scenarios = []lockScenario{
	{
		name:     "crlf-line-endings",
		registry: []fakePkg{fpkg("a", rel("1.0.0", 0), rel("1.1.0", 1))},
		files: map[string]string{
			"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0"}`),
			"yarn.lock":    strings.ReplaceAll(yarnV1Header+"\n\n", "\n", "\r\n"),
		},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.1.0"}`)},
		moves: []ecosystem.LockMove{pin("a", "1.1.0")},
	},
	{
		// yarn before 1.10 wrote no integrity; yarn keeps such entries.
		name:     "entries-without-integrity",
		registry: []fakePkg{fpkg("a", rel("1.0.0", 0), rel("1.1.0", 1)), fpkg("b", rel("1.0.0", 0)), fpkg("c", rel("1.0.0", 0))},
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","b":"^1.0.0"}`)},
		edit0:    withoutIntegrity,
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.1.0","b":"^1.0.0","c":"^1.0.0"}`)},
		moves:    []ecosystem.LockMove{pin("a", "1.1.0"), pin("c", "1.0.0")},
	},
	{
		// c's a@1.0.0 joins the old entry: yarn writes it from whichever
		// pattern it resolved first.
		name:     "new-pattern-joins-an-entry-without-integrity",
		registry: []fakePkg{fpkg("a", rel("1.0.0", 0)), fpkg("c", rel("1.0.0", 0).with("a", "1.0.0"))},
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0"}`)},
		edit0:    withoutIntegrity,
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","c":"^1.0.0"}`)},
		moves:    []ecosystem.LockMove{pin("c", "1.0.0")},
		why:      "yarn's order decides how yarn.lock writes a@1.0.0",
	},
	{
		// An alias has an entry of its own beside its package's at the
		// same version.
		name:     "alias-beside-its-package",
		registry: []fakePkg{fpkg("real", rel("1.0.0", 0), rel("1.1.0", 1)), fpkg("a", rel("1.0.0", 0), rel("1.1.0", 1).with("real-cjs", "npm:real@^1.0.0"))},
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","real":"^1.0.0","real-old":"npm:real@^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.1.0","real":"^1.1.0","real-old":"npm:real@^1.0.0"}`)},
		moves:    []ecosystem.LockMove{pin("a", "1.1.0"), pin("real", "1.1.0")},
	},
	{
		// yarn 1 reads each workspaces pattern on its own, so "!dir"
		// excludes nothing, and skips a workspace with no version.
		name:     "workspaces-negated-and-unversioned",
		registry: []fakePkg{fpkg("a", rel("1.0.0", 0), rel("1.1.0", 1)), fpkg("b", rel("1.0.0", 0)), fpkg("c", rel("1.0.0", 0))},
		files: map[string]string{
			"package.json":     `{"name":"root","version":"1.0.0","private":true,"workspaces":["p/*","!p/y"]}` + "\n",
			"p/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"a":"^1.0.0"}}` + "\n",
			"p/y/package.json": `{"name":"y","version":"1.0.0","dependencies":{"b":"^1.0.0"}}` + "\n",
			"p/z/package.json": `{"name":"z","dependencies":{"c":"^1.0.0"}}` + "\n",
		},
		after: map[string]string{"p/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"a":"^1.1.0"}}` + "\n"},
		moves: []ecosystem.LockMove{pin("a", "1.1.0")},
	},
}

// yarn1ResolutionScenarios: yarn 1's resolutions, which give the
// dependencies they match the resolution's own entry.
var yarn1ResolutionScenarios = []lockScenario{
	{
		name: "resolutions-name-moves",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0")),
			fpkg("c", rel("1.0.0", 0).with("b", "~1.0.0")),
			fpkg("b", rel("1.0.0", 0), rel("1.0.5", 0), rel("1.5.0", 0).with("d", "^1.0.0")),
			fpkg("d", rel("1.0.0", 0)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","c":"^1.0.0"},"resolutions":{"b":"1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","c":"^1.0.0"},"resolutions":{"b":"1.5.0"}`)},
		moves: []ecosystem.LockMove{pin("b", "1.5.0")},
	},
	{
		// The root's own dependency is not one a resolution changes.
		name: "resolutions-leave-the-roots-own",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "~1.0.0")),
			fpkg("b", rel("1.0.0", 0), rel("1.0.5", 0), rel("1.5.0", 0)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","b":"^1.0.0"},"resolutions":{"b":"1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","b":"^1.0.0"},"resolutions":{"b":"1.0.5"}`)},
		moves: []ecosystem.LockMove{pin("b", "1.0.5")},
		held:  []string{"b stays at 1.5.0: yarn.lock locks b@^1.0.0"},
	},
	{
		// **/b leaves the root's own b as the plain name does.
		name: "resolutions-glob-leave-the-roots-own",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "~1.0.0")),
			fpkg("b", rel("1.0.0", 0), rel("1.0.5", 0), rel("1.5.0", 0)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","b":"^1.0.0"},"resolutions":{"**/b":"1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","b":"^1.0.0"},"resolutions":{"**/b":"1.0.5"}`)},
		moves: []ecosystem.LockMove{pin("b", "1.0.5")},
		held:  []string{"b stays at 1.5.0: yarn.lock locks b@^1.0.0"},
	},
	{
		name: "resolutions-glob-and-parent",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0", "e", "^1.0.0")),
			fpkg("c", rel("1.0.0", 0).with("b", "~1.0.0", "e", "^1.0.0")),
			fpkg("b", rel("1.0.0", 0), rel("1.0.2", 0), rel("1.2.0", 0), rel("1.5.0", 0)),
			fpkg("e", rel("1.0.0", 0), rel("1.1.0", 0)),
			fpkg("@x/p", rel("1.0.0", 0).with("@x/q", "^1.0.0")),
			fpkg("@x/q", rel("1.0.0", 0), rel("1.3.0", 0)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","c":"^1.0.0","@x/p":"^1.0.0"},"resolutions":{"a/b":"1.0.0","**/e":"1.0.0","@x/p/@x/q":"1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","c":"^1.0.0","@x/p":"^1.0.0"},"resolutions":{"a/b":"1.2.0","**/e":"^1.0.0","@x/p/@x/q":"1.3.0"}`)},
		moves: []ecosystem.LockMove{pin("b", "1.2.0")},
	},
	{
		// **/a/b matches a's b wherever a is, and a workspace's.
		name: "resolutions-under-any-parent",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0")),
			fpkg("c", rel("1.0.0", 0).with("a", "^1.0.0", "b", "~1.0.0")),
			fpkg("b", rel("1.0.0", 0), rel("1.0.2", 0), rel("1.2.0", 0), rel("1.5.0", 0)),
		},
		files: map[string]string{
			"package.json":            `{"name":"root","version":"1.0.0","private":true,"workspaces":["packages/*"],"devDependencies":{"c":"^1.0.0","a":"^1.0.0"},"resolutions":{"**/a/b":"1.0.0","**/x/b":"1.0.2"}}` + "\n",
			"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"b":"^1.0.0"}}` + "\n",
		},
		after: map[string]string{
			"package.json": `{"name":"root","version":"1.0.0","private":true,"workspaces":["packages/*"],"devDependencies":{"c":"^1.0.0","a":"^1.0.0"},"resolutions":{"**/a/b":"1.2.0","**/x/b":"1.0.2"}}` + "\n",
		},
		moves: []ecosystem.LockMove{pin("b", "1.2.0")},
		why:   "yarn's order decides b@^1.0.0 under resolutions",
	},
	{
		name: "resolutions-under-any-parent-apart",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0")),
			fpkg("c", rel("1.0.0", 0).with("a", "^1.0.0", "b", "~1.0.0")),
			fpkg("b", rel("1.0.0", 0), rel("1.0.2", 0), rel("1.2.0", 0), rel("1.5.0", 0)),
		},
		files: map[string]string{
			"package.json":            `{"name":"root","version":"1.0.0","private":true,"workspaces":["packages/*"],"devDependencies":{"c":"^1.0.0","a":"^1.0.0"},"resolutions":{"**/a/b":"1.0.0","**/x/b":"1.0.2"}}` + "\n",
			"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"b":"1.x"}}` + "\n",
		},
		after: map[string]string{
			"package.json": `{"name":"root","version":"1.0.0","private":true,"workspaces":["packages/*"],"devDependencies":{"c":"^1.0.0","a":"^1.0.0"},"resolutions":{"**/a/b":"1.2.0","**/x/b":"1.0.2"}}` + "\n",
		},
		moves: []ecosystem.LockMove{pin("b", "1.2.0")},
	},
	{
		name: "resolutions-unused-and-removed",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0")),
			fpkg("b", rel("1.0.0", 0), rel("1.5.0", 0)),
			fpkg("z", rel("1.0.0", 0), rel("2.0.0", 0)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0"},"resolutions":{"b":"1.0.0","z":"2.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0"},"resolutions":{"z":"1.0.0"}`)},
	},
	{
		name: "resolutions-workspace-dependency",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0), rel("1.1.0", 0), rel("2.0.0", 0)),
			fpkg("b", rel("1.0.0", 0).with("a", "^1.0.0")),
		},
		files: map[string]string{
			"package.json":            `{"name":"root","version":"1.0.0","private":true,"workspaces":["packages/*"],"devDependencies":{"b":"^1.0.0"},"resolutions":{"a":"1.0.0"}}` + "\n",
			"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"a":"^1.0.0"}}` + "\n",
		},
		after: map[string]string{
			"package.json": `{"name":"root","version":"1.0.0","private":true,"workspaces":["packages/*"],"devDependencies":{"b":"^1.0.0"},"resolutions":{"a":"1.1.0"}}` + "\n",
		},
		moves: []ecosystem.LockMove{pin("a", "1.1.0")},
	},
	{
		// a's b@^1.0.0 takes the resolution, the root's resolves itself:
		// the one yarn writes last wins.
		name: "resolutions-pattern-also-the-roots",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0")),
			fpkg("b", rel("1.0.0", 0), rel("1.0.5", 0), rel("1.5.0", 0)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","b":"^1.0.0"},"resolutions":{"b":"1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","b":"^1.0.0"},"resolutions":{"b":"1.0.5"}`)},
		moves: []ecosystem.LockMove{pin("b", "1.0.5")},
		why:   "yarn's order decides b@^1.0.0 under resolutions",
	},
	{
		// c's a reads its dependencies before or after the root's a.
		name: "resolutions-parent-also-below",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0")),
			fpkg("c", rel("1.0.0", 0).with("a", "^1.0.0")),
			fpkg("b", rel("1.0.0", 0), rel("1.2.0", 0), rel("1.5.0", 0)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"c":"^1.0.0","a":"^1.0.0"},"resolutions":{"a/b":"1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"c":"^1.0.0","a":"^1.0.0"},"resolutions":{"a/b":"1.2.0"}`)},
		moves: []ecosystem.LockMove{pin("b", "1.2.0")},
		why:   "yarn's order decides what resolutions a/b match",
	},
	{
		// A workspace root's dependencies, dev ones too, are requested
		// again below the workspaces' package, where resolutions match
		// them.
		name: "resolutions-workspace-roots-dependency",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0), rel("1.1.0", 0), rel("2.0.0", 0)),
		},
		files: map[string]string{
			"package.json":            `{"name":"root","version":"1.0.0","private":true,"workspaces":["packages/*"],"devDependencies":{"a":"^1.0.0"},"resolutions":{"a":"1.0.0"}}` + "\n",
			"packages/x/package.json": `{"name":"x","version":"1.0.0"}` + "\n",
		},
		after: map[string]string{
			"package.json": `{"name":"root","version":"1.0.0","private":true,"workspaces":["packages/*"],"devDependencies":{"a":"^1.0.0"},"resolutions":{"a":"1.1.0"}}` + "\n",
		},
		moves: []ecosystem.LockMove{pin("a", "1.1.0")},
		why:   "yarn's order decides a@^1.0.0 under resolutions",
	},
}

var integrityLine = regexp.MustCompile(`(?m)^  integrity .*\n`)

func withoutIntegrity(lock string) string { return integrityLine.ReplaceAllString(lock, "") }

// berryScenarios are yarn 2+'s own: yarn up -R, the tool's update of a
// package wherever it is, and the fields only its lockfile has.
var berryScenarios = []lockScenario{
	{
		name: "up-transitive",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0")),
			fpkg("c", rel("1.0.0", 0).with("b", "~1.0.0")),
			fpkg("b", rel("1.0.0", 0), rel("1.0.5", 1), rel("1.2.0", 1).with("d", "^1.0.0")),
			fpkg("d", rel("1.0.0", 0)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","c":"^1.0.0"}`)},
		up:    []string{"b"},
		moves: []ecosystem.LockMove{refresh("b", "1.2.0")},
	},
	{
		name: "up-direct",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0), rel("1.3.0", 1).with("e", "^2.0.0")),
			fpkg("e", rel("2.0.0", 0), rel("2.1.0", 0)),
			fpkg("f", rel("1.0.0", 0).with("a", "1.0.0")),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","f":"^1.0.0"}`)},
		up:    []string{"a"},
		moves: []ecosystem.LockMove{refresh("a", "1.3.0")},
	},
	{
		name: "peers-and-dependencies-meta",
		registry: []fakePkg{
			fpkg("host", rel("1.0.0", 0), rel("1.4.0", 0), rel("2.0.0", 0)),
			fpkg("plugin", fakeRelease{v: "1.0.0", peer: map[string]string{"host": "^1.0.0", "extra": "*"}, peerOptional: []string{"extra"}, deps: map[string]string{"util": "^1.0.0"}}),
			fpkg("util", rel("1.0.0", 0).optional("fsx", "^1.0.0")),
			fpkg("fsx", fakeRelease{v: "1.2.0", os: []string{"darwin"}, cpu: []string{"arm64", "x64"}}),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"host":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"host":"^1.0.0","plugin":"^1.0.0"}`)},
		moves: []ecosystem.LockMove{pin("plugin", "1.0.0")},
	},
	{
		// A patch of the project's own and dependenciesMeta stay as they
		// are while other packages move.
		name: "own-patch-and-workspace-meta",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0), rel("1.1.0", 1)),
			fpkg("b", rel("1.0.0", 0).with("d", "^1.0.0")),
			fpkg("c", rel("1.0.0", 0)), fpkg("d", rel("1.0.0", 0)), fpkg("e", rel("1.0.0", 0)),
		},
		files: map[string]string{
			"package.json":          pkgJSON(`"dependencies":{"a":"^1.0.0","b":"patch:b@npm%3A1.0.0#~/.yarn/patches/b.patch"},"optionalDependencies":{"c":"^1.0.0"},"dependenciesMeta":{"c":{"unplugged":true},"a":{"built":false},"zz":{"built":true,"unplugged":false}}`),
			".yarn/patches/b.patch": berryPatchOfB,
		},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.1.0","b":"patch:b@npm%3A1.0.0#~/.yarn/patches/b.patch","e":"^1.0.0"},"optionalDependencies":{"c":"^1.0.0"},"dependenciesMeta":{"c":{"unplugged":true},"a":{"built":false},"zz":{"built":true,"unplugged":false}}`)},
		moves: []ecosystem.LockMove{pin("a", "1.1.0"), pin("e", "1.0.0")},
	}, {
		// yarn's own fsevents patch, reached only through an optional
		// dependency, has no checksum, but the package it patches has.
		name: "optional-builtin-patch-keeps-its-source",
		registry: []fakePkg{
			fpkg("v", rel("1.0.0", 0).optional("fsevents", "~2.3.3")),
			fpkg("fsevents", fakeRelease{v: "2.3.3", os: []string{"darwin"}}),
			fpkg("x", rel("1.0.0", 1)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"v":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"v":"^1.0.0","x":"^1.0.0"}`)},
		moves: []ecosystem.LockMove{pin("x", "1.0.0")},
	},
}

// berryWorkspaceBins: a workspace's bin is in its entry.
var berryWorkspaceBins = []lockScenario{
	{
		name:     "workspace-bins",
		registry: []fakePkg{fpkg("a", rel("1.0.0", 0), rel("1.1.0", 1))},
		files: map[string]string{
			"package.json":       `{"name":"@me/app","version":"1.0.0","private":true,"bin":"./cli.js","workspaces":["tools"],"dependencies":{"a":"^1.0.0"}}` + "\n",
			"tools/package.json": `{"name":"tools","version":"1.0.0","bin":{"zeta":"z.js","alpha":"./bin/a.js"},"dependencies":{"a":"^1.0.0"}}` + "\n",
		},
		after: map[string]string{"package.json": `{"name":"@me/app","version":"1.0.0","private":true,"bin":"./cli.js","workspaces":["tools"],"dependencies":{"a":"^1.1.0"}}` + "\n"},
		moves: []ecosystem.LockMove{pin("a", "1.1.0")},
		// tools keeps its locked a.
		held: []string{"a stays at 1.0.0: yarn.lock locks a@npm:^1.0.0"},
	},
}

// berryCompressed are projects whose yarn compresses its cache (cacheKey
// 10): guget writes them while no new package needs a checksum.
var berryCompressed = []lockScenario{
	{
		name:     "compressed-cache-without-new-packages",
		registry: []fakePkg{fpkg("a", rel("1.0.0", 0)), fpkg("b", rel("1.0.0", 0).with("a", "^1.0.0"))},
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","b":"^1.0.0"}`), ".yarnrc.yml": "compressionLevel: mixed\n"},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1","a2":"npm:a@^1.0.0"}`)},
	},
	{
		name:     "compressed-cache-with-a-new-package",
		registry: []fakePkg{fpkg("a", rel("1.0.0", 0)), fpkg("c", rel("1.0.0", 0))},
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0"}`), ".yarnrc.yml": "compressionLevel: mixed\n"},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","c":"^1.0.0"}`)},
		moves:    []ecosystem.LockMove{pin("c", "1.0.0")},
		why:      "yarn.lock cacheKey 10; guget makes checksums for 10c0",
	},
}

// berryOverrideScenarios: yarn locks the descriptor a resolution gives, in
// place of the one it replaces.
var berryOverrideScenarios = []lockScenario{
	{
		name: "resolutions-everywhere-and-under-a-parent",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0")),
			fpkg("b", rel("1.0.0", 0), rel("1.5.0", 0)),
			fpkg("c", rel("1.0.0", 0).with("d", "^1.0.0"), rel("1.1.0", 1).with("d", "^1.0.0")),
			fpkg("d", rel("1.0.0", 0), rel("1.2.0", 0)),
			fpkg("e", rel("1.0.0", 0)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","c":"^1.0.0"},"resolutions":{"b":"1.0.0","c/d":"1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","c":"^1.1.0","e":"^1.0.0"},"resolutions":{"b":"1.0.0","c/d":"1.0.0"}`)},
		moves: []ecosystem.LockMove{pin("c", "1.1.0"), pin("e", "1.0.0")},
	},
	{
		name: "resolutions-for-one-descriptor",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0", "d", "^1.0.0")),
			fpkg("c", rel("1.0.0", 0).with("b", "~1.0.0", "d", "1.x")),
			fpkg("b", rel("1.0.0", 0), rel("1.0.5", 0), rel("1.5.0", 0)),
			fpkg("d", rel("1.0.0", 0), rel("1.2.0", 0)),
			fpkg("e", rel("1.0.0", 0).with("b", "^1.0.0")),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","c":"^1.0.0"},"resolutions":{"b@npm:^1.0.0":"1.0.0","d@^1.0.0":"npm:1.0.0","d@1.x":"1.2.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","c":"^1.0.0","e":"^1.0.0"},"resolutions":{"b@npm:^1.0.0":"1.0.0","d@^1.0.0":"npm:1.0.0","d@1.x":"1.2.0"}`)},
		moves: []ecosystem.LockMove{pin("e", "1.0.0")},
	},
	{
		name: "resolutions-on-a-direct-dependency-change",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0", "s", "^1.0.0")),
			fpkg("b", rel("1.0.0", 0), rel("1.5.0", 0), rel("2.0.0", 0)),
			fpkg("@x/p", rel("1.0.0", 0).with("@x/q", "^1.0.0", "b", "^1.0.0")),
			fpkg("@x/q", rel("1.0.0", 0), rel("1.3.0", 0)),
			fpkg("s", rel("1.0.0", 0), rel("1.1.0", 0)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","b":"^1.0.0","@x/p":"^1.0.0"},"resolutions":{"b":"1.0.0","@x/p/@x/q":"1.0.0","s":"npm:1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","b":"^1.0.0","@x/p":"^1.0.0"},"resolutions":{"b":"^1.5.0","@x/p/@x/q":"1.0.0"}`)},
	},
}

const berryPatchOfB = `diff --git a/index.js b/index.js
index 5f9ab69..c1d2e3f 100644
--- a/index.js
+++ b/index.js
@@ -1 +1 @@
-module.exports = "b@1.0.0";
+module.exports = "patched";
`

var berryProbes = []lockScenario{
	{
		name: "conditions-and-a-builtin-extension",
		registry: []fakePkg{
			fpkg("@tailwindcss/forms", rel("0.3.0", 0)),
			fpkg("tailwindcss", rel("2.0.2", 0)),
			fpkg("n1", fakeRelease{v: "1.0.0", os: []string{"!win32"}, cpu: []string{"x64"}, extra: map[string]any{"libc": []string{"glibc"}}}),
			fpkg("n2", fakeRelease{v: "1.0.0", os: []string{"!win32", "!darwin"}, extra: map[string]any{"libc": []string{"musl", "glibc"}}}),
			fpkg("n3", fakeRelease{v: "1.0.0", cpu: []string{"arm", "!arm64"}}),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"@tailwindcss/forms":"0.3.0","n1":"1","n2":"1","n3":"1"}`)},
	},
}

// berryVersions are the yarn 2+ releases the berry sets are recorded
// with, by set.
var berryVersions = map[string]string{"berry": "4.19.0", "berry-4.14": "4.14.1", "berry-4.9": "4.9.4"}

// withPackageManager adds packageManager yarn@version to each scenario's
// root package.json.
func withPackageManager(scs []lockScenario, version string) []lockScenario {
	var out []lockScenario
	for _, sc := range scs {
		add := func(files map[string]string) map[string]string {
			c := maps.Clone(files)
			if pj, ok := c["package.json"]; ok && pj != "" {
				c["package.json"] = "{" + `"packageManager":"yarn@` + version + `",` + strings.TrimPrefix(pj, "{")
			}
			return c
		}
		sc.files, sc.after = add(sc.files), add(sc.after)
		out = append(out, sc)
	}
	return out
}

// withLockfile sets each scenario's lockfile.
func withLockfile(scs []lockScenario, name string) []lockScenario {
	var out []lockScenario
	for _, sc := range scs {
		sc.lockfile = name
		out = append(out, sc)
	}
	return out
}

// denoProbes find out how deno resolves.
var denoProbes = []lockScenario{
	{
		name:     "probe-new-version-satisfies-a-locked-req",
		registry: []fakePkg{fpkg("s", rel("1.1.0", 0), rel("1.2.0", 1)), fpkg("q", rel("1.0.0", 1).with("s", "^1.2.0"))},
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"s":"^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"s":"^1.0.0","q":"^1.0.0"}`)},
	},
	{
		name:     "probe-unrelated-add",
		registry: []fakePkg{fpkg("s", rel("1.1.0", 0), rel("1.2.0", 1)), fpkg("q", rel("1.0.0", 1))},
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"s":"^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"s":"^1.0.0","q":"^1.0.0"}`)},
	},
	{
		name:     "probe-new-req-existing-version",
		registry: []fakePkg{fpkg("s", rel("1.1.0", 0), rel("1.2.0", 1)), fpkg("q", rel("1.0.0", 1).with("s", "^1.0.0"))},
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"s":"^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"s":"^1.0.0","q":"^1.0.0"}`)},
	},
	{
		name: "probe-transitive-locked-kept",
		registry: []fakePkg{fpkg("s", rel("1.1.0", 0), rel("1.2.0", 1)), fpkg("p", rel("1.0.0", 0).with("s", "^1.0.0")),
			fpkg("q", rel("1.0.0", 1).with("s", "^1.2.0"))},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"p":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"p":"^1.0.0","q":"^1.0.0"}`)},
	},
	{
		name: "probe-two-versions-stay",
		registry: []fakePkg{fpkg("s", rel("1.1.0", 0), rel("1.2.0", 1), rel("2.0.0", 1)), fpkg("p", rel("1.0.0", 0).with("s", "~1.1.0")),
			fpkg("q", rel("1.0.0", 1).with("s", "^1.0.0"))},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"p":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"p":"^1.0.0","q":"^1.0.0"}`)},
	},
	{
		name:     "probe-order-of-names-and-versions",
		registry: []fakePkg{fpkg("a", rel("1.9.0", 0), rel("1.10.0", 0)), fpkg("a-b", rel("1.0.0", 0).with("a", "~1.9.0")), fpkg("a.c", rel("1.0.0", 0))},
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a.c":"1"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a.c":"1","a":"^1.10.0","a-b":"1"}`)},
	},
	{
		name: "probe-latest-and-deprecated",
		registry: []fakePkg{
			{name: "x", releases: []fakeRelease{rel("1.0.0", 0), rel("1.2.0", 0), {v: "1.3.0", deprecated: "broken"}, rel("1.4.0-beta.1", 0)}, latest: map[int]string{0: "1.2.0"}},
			fpkg("y", rel("1.0.0", 0), rel("1.1.0", 0), fakeRelease{v: "1.2.0", deprecated: "oops"}),
			{name: "w", releases: []fakeRelease{rel("1.0.0", 0), rel("1.5.0", 0)}, latest: map[int]string{0: "1.0.0"}},
			fpkg("old", fakeRelease{v: "0.1.0", noIntegrity: true}),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"old":"*"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"x":"^1.0.0","y":"^1.0.0","old":"*","w":"^1.0.0"}`)},
	},
	{
		name: "probe-ranges-2",
		registry: []fakePkg{fpkg("z", rel("0.0.3", 0), rel("0.1.0", 0), rel("0.2.0", 0), rel("0.2.3", 0), rel("0.2.5", 0), rel("1.0.0-beta.1", 0), rel("1.0.0", 0), rel("1.2.3", 0), rel("1.2.4", 0), rel("1.3.0", 0)),
			fpkg("f", fakeRelease{v: "1.0.0", os: []string{"darwin", "linux"}, cpu: []string{"x64"}, deprecated: "old", bin: map[string]string{"f": "f.js"}, scripts: map[string]string{"postinstall": "node x"}, deps: map[string]string{"z": "^0.2.0", "y": "1.0.0"}, opt: map[string]string{"x": "1.0.0"}}),
			fpkg("y", rel("1.0.0", 0)), fpkg("x", fakeRelease{v: "1.0.0", extra: map[string]any{"libc": []string{"glibc"}}}),
			fpkg("o", fakeRelease{v: "1.0.0", scripts: map[string]string{"install": "node x"}, license: "ISC"}),
			fpkg("pp", fakeRelease{v: "1.0.0", peer: map[string]string{"y": "^1.0.0", "x": "*"}, peerOptional: []string{"x"}}),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"z":"^1.0.0"}`)},
		after: map[string]string{"package.json": `{"name":"app","version":"1.0.0","dependencies":{"z":"^0.2.3","f":"1","o":"1","pp":"1"},"devDependencies":{"z1":"npm:z@^0.2.0","z2":"npm:z@^0.0.3","z3":"npm:z@~1.0.0","z4":"npm:z@~1.2.3","z5":"npm:z@>=1.0.0 <2","z6":"npm:z@1.2","z7":"npm:z@^1.0.0-beta.1","z8":"npm:z@~0.1.0","z9":"npm:z@<1.2.4","z10":"npm:z@>=1.2.0 <1.3.0","z11":"npm:z@1.2.x","z12":"npm:z@~1.2","z13":"npm:z@^1.2","z14":"npm:z@0.x","z15":"npm:z@^0.2","z16":"npm:z@<=1.2.3"}}` + "\n"},
	},
	{
		name: "ranges-deno-writes",
		registry: []fakePkg{fpkg("z", rel("0.0.3", 0), rel("0.1.0", 0), rel("0.2.0", 0), rel("0.2.3", 0), rel("0.2.5", 0), rel("1.0.0-beta.1", 0), rel("1.0.0", 0), rel("1.2.3", 0), rel("1.2.4", 0), rel("1.3.0", 0), rel("2.0.0", 0)),
			fpkg("f", fakeRelease{v: "1.0.0", os: []string{"darwin", "linux"}, cpu: []string{"x64"}, deprecated: "old", bin: map[string]string{"f": "f.js"}, scripts: map[string]string{"postinstall": "node x"}, deps: map[string]string{"z": "^0.2.0", "y": "1.0.0"}, opt: map[string]string{"x": "1.0.0"}}),
			fpkg("y", rel("1.0.0", 0)), fpkg("x", fakeRelease{v: "1.0.0", extra: map[string]any{"libc": []string{"glibc"}}}),
			fpkg("o", fakeRelease{v: "1.0.0", scripts: map[string]string{"install": "node x"}, license: "ISC"}),
			fpkg("q", fakeRelease{v: "1.0.0", scripts: map[string]string{"preinstall": "x", "test": "y"}, bin: map[string]string{}}),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"z":"^1.0.0"}`)},
		after: map[string]string{"package.json": `{"name":"app","version":"1.0.0","dependencies":{"z":"^0.2.3","f":"1","o":"1","q":"1"},"devDependencies":{"z1":"npm:z@^0.2.0","z2":"npm:z@^0.0.3","z3":"npm:z@~1.0.0","z4":"npm:z@~1.2.3","z6":"npm:z@1.2","z7":"npm:z@^1.0.0-beta.1","z8":"npm:z@~0.1.0","z9":"npm:z@<1.2.4","z11":"npm:z@1.2.x","z12":"npm:z@~1.2","z13":"npm:z@^1.2","z14":"npm:z@0.x","z15":"npm:z@^0.2","z16":"npm:z@<=1.2.3","z17":"npm:z@*","z18":"npm:z@latest","z19":"npm:z@~1","z20":"npm:z@^0.0.0 || ^1.1.0","z21":"npm:z@=1.2.3","z22":"npm:z@v1.2.3","z23":"npm:z@>1.1.0","z24":"npm:z@1.2.0 - 1.2.3","z25":"npm:z@1.x.x","z26":"npm:z@2"}}` + "\n"},
	},
	{
		// Every new range is allowed by a version the lockfile holds, so
		// deno adds none and its order does not matter.
		name: "ranges-over-locked-versions",
		registry: []fakePkg{fpkg("z", rel("0.0.3", 0), rel("0.1.0", 0), rel("0.2.0", 0), rel("0.2.3", 0), rel("0.2.5", 0), rel("1.0.0-beta.1", 0), rel("1.0.0", 0), rel("1.2.3", 0), rel("1.2.4", 0), rel("1.3.0", 0), rel("2.0.0", 0)),
			fpkg("f", fakeRelease{v: "1.0.0", os: []string{"darwin", "linux"}, cpu: []string{"x64"}, deprecated: "old", bin: map[string]string{"f": "f.js"}, scripts: map[string]string{"postinstall": "node x"}, deps: map[string]string{"z": "^0.2.0", "y": "1.0.0"}, opt: map[string]string{"x": "1.0.0"}}),
			fpkg("y", rel("1.0.0", 0)), fpkg("x", fakeRelease{v: "1.0.0", extra: map[string]any{"libc": []string{"glibc"}}}),
			fpkg("o", fakeRelease{v: "1.0.0", scripts: map[string]string{"install": "node x"}, license: "ISC"}),
			fpkg("q", fakeRelease{v: "1.0.0", scripts: map[string]string{"preinstall": "x", "test": "y"}, bin: map[string]string{}}),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"z":"^1.0.0","a0":"npm:z@0.0.3","a1":"npm:z@0.1.0","a2":"npm:z@0.2.5","a3":"npm:z@1.0.0","a4":"npm:z@1.2.3","a5":"npm:z@2.0.0"}`)},
		after: map[string]string{"package.json": `{"name":"app","version":"1.0.0","dependencies":{"z":"^0.2.3","a0":"npm:z@0.0.3","a1":"npm:z@0.1.0","a2":"npm:z@0.2.5","a3":"npm:z@1.0.0","a4":"npm:z@1.2.3","a5":"npm:z@2.0.0","f":"1","o":"1","q":"1"},"devDependencies":{"z1":"npm:z@^0.2.0","z2":"npm:z@^0.0.3","z3":"npm:z@~1.0.0","z4":"npm:z@~1.2.3","z6":"npm:z@1.2","z7":"npm:z@^1.0.0-beta.1","z8":"npm:z@~0.1.0","z9":"npm:z@<1.2.4","z11":"npm:z@1.2.x","z12":"npm:z@~1.2","z13":"npm:z@^1.2","z14":"npm:z@0.x","z15":"npm:z@^0.2","z16":"npm:z@<=1.2.3","z17":"npm:z@*","z19":"npm:z@~1","z20":"npm:z@^0.0.0 || ^1.1.0","z21":"npm:z@=1.2.3","z22":"npm:z@v1.2.3","z23":"npm:z@>1.1.0","z24":"npm:z@1.2.0 - 1.2.3","z25":"npm:z@1.x.x","z26":"npm:z@2"}}` + "\n"},
	},
	{
		// A locked package's alias dependency (@typescript/typescript6
		// has "@typescript/old": "npm:typescript@^6") is written as
		// alias@npm:name@version.
		name: "locked-alias-dependency",
		registry: []fakePkg{fpkg("t", rel("1.0.0", 0), rel("2.0.0", 0)), fpkg("w", rel("1.0.0", 0).with("old", "npm:t@^1")),
			fpkg("k", rel("1.0.0", 0))},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"w":"^1.0.0","t":"^2.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"w":"^1.0.0","t":"^2.0.0","k":"^1.0.0"}`)},
		moves: []ecosystem.LockMove{pin("k", "1.0.0")},
	},
	{
		// A newer version the alias's range allows joins the graph.
		name:     "locked-alias-dependency-moves",
		registry: []fakePkg{fpkg("t", rel("1.0.0", 0), rel("1.1.0", 1), rel("2.0.0", 0)), fpkg("w", rel("1.0.0", 0).with("old", "npm:t@^1"))},
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"w":"^1.0.0","t":"^2.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"w":"^1.0.0","t":"^2.0.0","t1":"npm:t@~1.1.0"}`)},
		moves:    []ecosystem.LockMove{pin("t1", "1.1.0")},
	},
	{
		// e 2 needs the x the lockfile had for e 1, with what x needs:
		// express 5 brings back the proxy-addr of express 4.
		name: "locked-package-returns",
		registry: []fakePkg{fpkg("e", rel("1.0.0", 0).with("x", "~1.0.0"), rel("2.0.0", 1).with("x", "^1.0.0")),
			fpkg("x", rel("1.0.0", 0).with("y", "1.0.0")), fpkg("y", rel("1.0.0", 0), rel("1.1.0", 1))},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"e":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"e":"^2.0.0"}`)},
		moves: []ecosystem.LockMove{pin("e", "2.0.0")},
	},
	{
		// As above, where y has a newer version x allows: deno takes it.
		name: "locked-package-returns-with-a-range",
		registry: []fakePkg{fpkg("e", rel("1.0.0", 0).with("x", "~1.0.0"), rel("2.0.0", 1).with("x", "^1.0.0")),
			fpkg("x", rel("1.0.0", 0).with("y", "^1.0.0")), fpkg("y", rel("1.0.0", 0), rel("1.1.0", 1))},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"e":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"e":"^2.0.0"}`)},
		moves: []ecosystem.LockMove{pin("e", "2.0.0")},
	},
	{
		// As above, where x has a peer.
		name: "locked-package-returns-with-peers",
		registry: []fakePkg{fpkg("e", rel("1.0.0", 0).with("x", "~1.0.0", "y", "^1.0.0"), rel("2.0.0", 1).with("x", "^1.0.0", "y", "^1.0.0")),
			fpkg("x", fakeRelease{v: "1.0.0", peer: map[string]string{"y": "^1.0.0"}}), fpkg("y", rel("1.0.0", 0), rel("1.1.0", 1))},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"e":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"e":"^2.0.0"}`)},
		moves: []ecosystem.LockMove{pin("e", "2.0.0")},
	},
	{
		name:     "probe-ranges",
		registry: []fakePkg{fpkg("s", rel("1.1.0", 0), rel("1.2.0", 0), rel("2.0.0", 0))},
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"s":"^1.0.0"}`)},
		after:    map[string]string{"package.json": `{"name":"app","version":"1.0.0","dependencies":{"s":"~1.1.0"},"devDependencies":{"s1":"npm:s@>=1.0.0 <2","s2":"npm:s@1.x","s3":"npm:s@^1.1","s4":"npm:s@1.2.0","s5":"npm:s@*","s6":"npm:s@latest","s7":"npm:s@~1","s8":"npm:s@^0.0.0 || ^1.1.0","s9":"npm:s@=1.2.0","s10":"npm:s@v1.2.0","s11":"npm:s@>1.1.0","s12":"npm:s@1.1.0 - 1.2.0"}}` + "\n"},
	},
}

// denoScenarios are the shared ones deno can start from (it writes no
// lockfile for a project without dependencies), its probes, and what the
// deno writer leaves to deno.
func denoScenarios() []lockScenario {
	var out []lockScenario
	for _, sc := range yarnScenarios {
		switch sc.name {
		case "latest-tag-and-deprecated":
			continue
		case "workspaces":
			sc.why = "deno.lock has workspace members"
		case "optional-listed-twice-and-alias":
			// real@2 needs glob 7.0.0 and watch glob ^7.0.0: deno takes
			// 7.0.0 for both, having come to real first.
			sc.why = "deno's order decides which glob it takes"
		case "add-takes-the-newest-over-a-locked-version":
			// deno keeps b 1.0.0, which a needs, for the new ^1.0.0.
			sc.held = []string{"b stays at 1.0.0: deno keeps one version where it can"}
		}
		out = append(out, sc)
	}
	for _, sc := range slices.Concat(pickedScenarios, denoProbes, denoJsrScenarios, denoNameScenarios, denoRefreshScenarios, denoRemoveProbes, denoPeerProbes) {
		switch sc.name {
		case "probe-ranges":
			sc.why = `guget does not know how deno writes ">=1.0.0 <2"`
		case "probe-ranges-2":
			sc.why = `guget does not know how deno writes ">=1.0.0 <2"`
		case "ranges-deno-writes":
			// New z ranges overlap, so the order deno meets them in
			// picks the versions; ranges-over-locked-versions covers the
			// same forms.
			sc.why = "deno's order decides which z it takes"
		case "peers-optional-joins":
			// x joins as op's optional peer: op@1.0.0 becomes op@1.0.0_x@1.0.0.
			sc.why = "deno resolves the peers of x again"
		case "locked-package-returns-with-peers":
			sc.why = "x@1.0.0 has peer dependencies"
		case "peers-target-moves":
			// r moves, and with it every id that names it.
			sc.why = "deno resolves the peers of r again"
		case "jsr-npm-dependency-named-once-again":
			// Dropping s@1.1 unlocks s 1.1.0, which @x/n's npm:s@1 had
			// too: deno resolves it again, to 1.2.0.
			sc.why = "deno resolves npm:s@1 again, which package.json does not name"
		}
		out = append(out, sc)
	}
	return out
}

// lockScenarioSets are the scenarios by tool.
var lockScenarioSets = map[string][]lockScenario{
	"yarn1":      slices.Concat(yarnScenarios, pickedScenarios, pickedWorkspaces, yarn1Scenarios, yarn1ResolutionScenarios),
	"berry":      withPackageManager(slices.Concat(yarnScenarios, pickedScenarios, pickedWorkspaces, berryScenarios, berryProbes, berryCompressed, berryOverrideScenarios, berryWorkspaceBins), berryVersions["berry"]),
	"berry-4.14": withPackageManager(slices.Concat(yarnScenarios, pickedScenarios, pickedWorkspaces, berryScenarios, berryCompressed, berryOverrideScenarios, berryWorkspaceBins), berryVersions["berry-4.14"]),
	"berry-4.9":  withPackageManager(slices.Concat(yarnScenarios, pickedScenarios, pickedWorkspaces, berryScenarios, berryCompressed, berryOverrideScenarios, berryWorkspaceBins), berryVersions["berry-4.9"]),
	"deno":       withLockfile(denoScenarios(), "deno.lock"),
	"deno-2.2":   withLockfile(deno22Scenarios(), "deno.lock"),
	"deno-v4":    withLockfile(denoV4Probes, "deno.lock"),
}

func TestLockScenariosMatchTheTools(t *testing.T) {
	for tool, scs := range lockScenarioSets {
		for _, sc := range scs {
			t.Run(tool+"/"+sc.name, func(t *testing.T) {
				golden := filepath.Join("testdata", "locks", tool, sc.name)
				got, held, ok, why, err := replayLockScenario(t, golden, sc, nil)
				if sc.why != "" {
					if ok || err != nil || why != sc.why {
						t.Errorf("ok %v, why %q, err %v; want why %q", ok, why, err, sc.why)
					}
					return
				}
				wantErr, _ := os.ReadFile(filepath.Join(golden, "error.txt"))
				if len(wantErr) > 0 {
					if err == nil && ok {
						t.Fatalf("%s failed, the writer did not:\n%s", tool, wantErr)
					}
					return
				}
				if err != nil || !ok {
					t.Fatalf("ok %v, why %q, err %v", ok, why, err)
				}
				lock1, _ := os.ReadFile(filepath.Join(golden, "lock1"))
				want := string(lock1)
				if sc.exact != "" {
					// yarn sorts its entries by their ranges too: the exact
					// version's may stand elsewhere than ^version's.
					want, got = sortedEntries(rangedPick(sc.exact, want)), sortedEntries(got)
				}
				if got != want {
					t.Errorf("differs from %s:\n%s", tool, lockDiff(want, got))
				}
				if !slices.Equal(held, sc.held) {
					t.Errorf("held %v, want %v", held, sc.held)
				}
			})
		}
	}
}

// sortedEntries is a lockfile's blocks between blank lines, sorted.
func sortedEntries(lock string) string {
	blocks := strings.Split(regexp.MustCompile("\n{2,}").ReplaceAllString(strings.TrimSpace(lock), "\n\n"), "\n\n")
	slices.Sort(blocks)
	return strings.Join(blocks, "\n\n") + "\n"
}

// lockDiff is a short line diff of want and got.
func lockDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	var b strings.Builder
	i, j, shown := 0, 0, 0
	for (i < len(w) || j < len(g)) && shown < 60 {
		if i < len(w) && j < len(g) && w[i] == g[j] {
			i, j = i+1, j+1
			continue
		}
		found := false
		for d := 1; d < 60 && !found; d++ {
			for di := 0; di <= d; di++ {
				dj := d - di
				if i+di < len(w) && j+dj < len(g) && w[i+di] == g[j+dj] {
					for k := 0; k < di; k++ {
						b.WriteString("- " + w[i+k] + "\n")
						shown++
					}
					for k := 0; k < dj; k++ {
						b.WriteString("+ " + g[j+k] + "\n")
						shown++
					}
					i, j, found = i+di, j+dj, true
					break
				}
			}
		}
		if !found {
			for ; i < len(w); i++ {
				b.WriteString("- " + w[i] + "\n")
			}
			for ; j < len(g); j++ {
				b.WriteString("+ " + g[j] + "\n")
			}
		}
	}
	return b.String()
}

// An unchanged project leaves its lockfile as the tool wrote it.
func TestLockScenariosRoundTrip(t *testing.T) {
	for tool, scs := range lockScenarioSets {
		for _, sc := range scs {
			t.Run(tool+"/"+sc.name, func(t *testing.T) {
				if _, own := sc.files[sc.lockName()]; own {
					t.Skip("the scenario's own lockfile is not the tool's")
				}
				golden := filepath.Join("testdata", "locks", tool, sc.name)
				if sc.why != "" {
					t.Skip("left to the tool")
				}
				stage0 := sc
				stage0.after, stage0.moves = nil, nil
				lock0, _ := os.ReadFile(filepath.Join(golden, "lock0"))
				got, _, ok, why, err := replayLockScenario(t, golden, stage0, map[string]string{"stage": "0"})
				if err != nil || !ok {
					t.Fatalf("ok %v, why %q, err %v", ok, why, err)
				}
				if got != string(lock0) {
					t.Errorf("round trip differs:\n%s", lockDiff(string(lock0), got))
				}
			})
		}
	}
}
