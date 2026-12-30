package npm

import "github.com/nulifyer/guget/internal/ecosystem"

// picked is the move of a version the user picked for name in manifest, a
// path in the scenario's project.
func picked(manifest, name, version string) []ecosystem.LockMove {
	return []ecosystem.LockMove{{Name: name, Version: version, Picked: manifest}}
}

// pickedPkgs has a's older versions need older ones of b.
var pickedPkgs = []fakePkg{
	fpkg("a", rel("1.0.0", 0).with("b", "~1.0.0"), rel("1.1.0", 0).with("b", "~1.1.0", "d", "^1.0.0"), rel("1.2.0", 0).with("b", "^1.1.0", "d", "^1.0.0"),
		rel("2.0.0", 0).with("c", "^1.0.0")),
	fpkg("b", rel("1.0.0", 0), rel("1.1.0", 0), rel("1.2.0", 0)),
	fpkg("c", rel("1.0.0", 0).with("d", "^1.0.0")),
	fpkg("d", rel("1.0.0", 0), rel("1.0.1", 0)),
	fpkg("e", rel("1.0.0", 0).with("a", "^1.0.0")),
}

// pickedScenarios are versions the user picked, for yarn 1, yarn 2+ and
// deno: yarn add name@version, with the range guget writes.
var pickedScenarios = []lockScenario{
	{
		name:     "picked-lower-in-range",
		registry: pickedPkgs,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"1.1.0"}`)},
		exact:    "a@1.1.0",
		moves:    picked("package.json", "a", "1.1.0"),
	},
	{
		name:     "picked-lower-past-range",
		registry: pickedPkgs,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^2.0.0","d":"^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"1.1.0","d":"^1.0.0"}`)},
		exact:    "a@1.1.0",
		moves:    picked("package.json", "a", "1.1.0"),
	},
	{
		// guget leaves package.json as it is: ^1.0.0 is a's range already.
		name:     "picked-lower-range-as-written",
		registry: pickedPkgs,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","d":"^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"1.0.0","d":"^1.0.0"}`)},
		exact:    "a@1.0.0",
		moves:    picked("package.json", "a", "1.0.0"),
	},
	{
		name:     "picked-lower-needed-by-another",
		registry: pickedPkgs,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","e":"^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"1.1.0","e":"^1.0.0"}`)},
		exact:    "a@1.1.0",
		moves:    picked("package.json", "a", "1.1.0"),
	},
	{
		name:     "picked-higher-below-the-newest",
		registry: pickedPkgs,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"1.1.0"}`)},
		exact:    "a@1.1.0",
		moves:    picked("package.json", "a", "1.1.0"),
	},
}

// memberScenarios: an edit while the lockfile lacks a workspace, or lists
// one whose folder is gone.
var memberScenarios = []lockScenario{
	{
		name:     "workspace-member-added",
		registry: pickedPkgs,
		files: map[string]string{
			"package.json":            `{"name":"root","version":"1.0.0","private":true,"workspaces":["packages/*"]}` + "\n",
			"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"a":"~1.0.0"}}` + "\n",
		},
		after: map[string]string{
			"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"a":"^1.2.0"}}` + "\n",
			"packages/y/package.json": `{"name":"y","version":"1.0.0","dependencies":{"b":"^1.0.0","c":"^1.0.0"}}` + "\n",
		},
		moves: []ecosystem.LockMove{pin("a", "1.2.0")},
	},
	{
		name:     "workspace-member-gone",
		registry: pickedPkgs,
		files: map[string]string{
			"package.json":            `{"name":"root","version":"1.0.0","private":true,"workspaces":["packages/*"]}` + "\n",
			"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"a":"~1.0.0"}}` + "\n",
			"packages/y/package.json": `{"name":"y","version":"1.0.0","dependencies":{"b":"~1.1.0","c":"^1.0.0"}}` + "\n",
		},
		after: map[string]string{
			"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"a":"^1.2.0"}}` + "\n",
			"packages/y/package.json": "",
		},
		moves: []ecosystem.LockMove{pin("a", "1.2.0")},
	},
}

// pickedWorkspaces: the workspace the version is not picked for keeps its
// own.
var pickedWorkspaces = []lockScenario{
	{
		name:     "picked-lower-in-one-workspace",
		registry: pickedPkgs,
		files: map[string]string{
			"package.json":            `{"name":"root","version":"1.0.0","private":true,"workspaces":["packages/*"]}` + "\n",
			"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"a":"^1.0.0"}}` + "\n",
			"packages/y/package.json": `{"name":"y","version":"1.0.0","dependencies":{"a":"^1.0.0"}}` + "\n",
		},
		after: map[string]string{"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"a":"1.1.0"}}` + "\n"},
		exact: "a@1.1.0",
		moves: picked("packages/x/package.json", "a", "1.1.0"),
	},
}
