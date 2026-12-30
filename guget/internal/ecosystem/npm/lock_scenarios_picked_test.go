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

// compatPkgs are packages yarn 4 knows to declare too little, each without
// what yarn adds: got takes @types/keyv, terser has its own acorn, notistack
// takes csstype from yarn 4.6 on, react-color and debug take peers.
var compatPkgs = []fakePkg{
	fpkg("got", rel("10.0.0", 0), rel("11.0.0", 0)),
	fpkg("@types/keyv", rel("3.1.1", 0), rel("3.1.4", 0)),
	fpkg("@types/responselike", rel("1.0.0", 0)),
	fpkg("terser", rel("5.10.0", 0).with("acorn", "~8.0.0")),
	fpkg("acorn", rel("8.0.1", 0), rel("8.5.0", 0)),
	fpkg("notistack", rel("3.0.1", 0)),
	fpkg("csstype", rel("3.0.10", 0)),
	fpkg("react-color", rel("2.19.0", 0)),
	fpkg("react", rel("17.0.0", 0)),
	fpkg("debug", rel("4.1.0", 0), rel("4.4.0", 0)),
	fpkg("@angular/build", rel("20.0.0", 0)),
	fpkg("x", rel("1.0.0", 0), rel("1.1.0", 0)),
}

// compatScenarios add, keep and drop such packages.
var compatScenarios = []lockScenario{
	{
		name:     "compat-added",
		registry: compatPkgs,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"x":"1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"@angular/build":"20.0.0","debug":"4.1.0","got":"10.0.0","notistack":"3.0.1","react":"17.0.0","react-color":"2.19.0","terser":"5.10.0","x":"1.0.0"}`)},
		moves:    []ecosystem.LockMove{pin("got", "10.0.0")},
	},
	{
		name:     "compat-kept",
		registry: compatPkgs,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"got":"10.0.0","react-color":"2.19.0","x":"1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"got":"10.0.0","react-color":"2.19.0","x":"1.1.0"}`)},
		moves:    []ecosystem.LockMove{pin("x", "1.1.0")},
	},
	{
		name:     "compat-left",
		registry: compatPkgs,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"got":"10.0.0","x":"1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"got":"11.0.0","x":"1.0.0"}`)},
		moves:    []ecosystem.LockMove{pin("got", "11.0.0")},
	},
	{
		name:     "compat-project",
		registry: compatPkgs,
		files:    map[string]string{"package.json": `{"name":"got","version":"10.0.0","dependencies":{"x":"1.0.0"}}`},
		after:    map[string]string{"package.json": `{"name":"got","version":"10.0.0","dependencies":{"x":"1.1.0"}}`},
		moves:    []ecosystem.LockMove{pin("x", "1.1.0")},
	},
}
