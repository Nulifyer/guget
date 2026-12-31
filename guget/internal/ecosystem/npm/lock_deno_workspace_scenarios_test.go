package npm

import "strings"

func memberJSON(name, version, rest string) string {
	return `{"name":"` + name + `","version":"` + version + `"` + strings.TrimSuffix(","+rest, ",") + "}\n"
}

var denoWorkspacePkgs = []fakePkg{
	fpkg("a", rel("1.0.0", 0), rel("1.1.0", 0), rel("1.2.0", 1), rel("2.0.0", 1)),
	fpkg("b", rel("1.0.0", 0).with("a", "^1.0.0"), rel("1.1.0", 1).with("a", "^1.1.0")),
	fpkg("c", rel("1.0.0", 0), rel("1.1.0", 1), rel("2.0.0", 0)),
	fpkg("p", rel("1.0.0", 0).peers("a", "*"), rel("1.1.0", 1).peers("a", "*")),
	fpkg("s", rel("1.1.0", 0), rel("1.2.0", 1)),
}

// denoWorkspaces are projects whose deno.json, or package.json, names
// members.
var denoWorkspaces = []lockScenario{
	{
		name: "workspace-without-a-root-package", registry: denoWorkspacePkgs,
		files: map[string]string{
			"deno.json":      `{"workspace":["./x","y/"]}` + "\n",
			"x/package.json": memberJSON("x", "1.0.0", `"dependencies":{"a":"~1.1.0","p":"^1.0.0"}`),
			"y/package.json": memberJSON("y", "1.0.0", `"dependencies":{"b":"^1.0.0"}`),
		},
		after: map[string]string{"x/package.json": memberJSON("x", "1.0.0", `"dependencies":{"a":"^2.0.0","p":"^1.0.0"}`)},
	},
	{
		name: "workspace-root-edit", registry: denoWorkspacePkgs, jsr: denoJsr,
		files: map[string]string{
			"deno.json":      `{"workspace":{"members":["x","y","z"]},"imports":{"@std/b":"jsr:@std/b@1.0.9"}}` + "\n",
			"package.json":   memberJSON("root", "1.0.0", `"dependencies":{"a":"~1.0.0","p":"1.0.0"}`),
			"x/package.json": memberJSON("x", "1.0.0", `"dependencies":{"b":"^1.0.0"}`),
			"y/deno.json":    `{"name":"@w/y","version":"1.0.0","exports":"./mod.ts","imports":{"s":"npm:s@^1.1.0","@std/a":"jsr:@std/a@1"}}` + "\n",
			"y/mod.ts":       "export {};\n",
			"z/deno.json":    `{}` + "\n",
		},
		after: map[string]string{"package.json": memberJSON("root", "1.0.0", `"dependencies":{"a":"^1.2.0","p":"^1.1.0"}`)},
	},
	{
		name: "workspace-globs", registry: denoWorkspacePkgs,
		files: map[string]string{
			"deno.json":                          `{"workspace":["packages/*","!packages/skip","libs/**"]}` + "\n",
			"packages/x/package.json":            memberJSON("x", "1.0.0", `"dependencies":{"a":"~1.1.0"}`),
			"packages/skip/package.json":         memberJSON("skip", "1.0.0", `"dependencies":{"c":"2.0.0"}`),
			"packages/w/deno.jsonc":              "{\n// a member\n\"imports\":{\"c\":\"npm:c@1\"}}\n",
			"packages/w/sub/package.json":        memberJSON("sub", "1.0.0", `"dependencies":{"c":"2.0.0"}`),
			"libs/one/package.json":              memberJSON("one", "1.0.0", `"dependencies":{"b":"^1.0.0"}`),
			"libs/deep/er/package.json":          memberJSON("deeper", "1.0.0", `"dependencies":{"s":"^1.0.0"}`),
			"libs/node_modules/no/package.json":  memberJSON("no", "1.0.0", `"dependencies":{"c":"2.0.0"}`),
			"libs/one/node_modules/n/index.json": "{}\n",
		},
		after: map[string]string{"libs/one/package.json": memberJSON("one", "1.0.0", `"dependencies":{"b":"^1.1.0"}`)},
	},
	{
		name: "workspace-hidden-folder", registry: denoWorkspacePkgs,
		files: map[string]string{
			"deno.json":                `{"workspace":["packages/*"]}` + "\n",
			"packages/x/package.json":  memberJSON("x", "1.0.0", `"dependencies":{"a":"~1.1.0"}`),
			"packages/.h/package.json": memberJSON("h", "1.0.0", `"dependencies":{"c":"2.0.0"}`),
		},
		after: map[string]string{"packages/x/package.json": memberJSON("x", "1.0.0", `"dependencies":{"a":"^1.2.0"}`)},
	},
	{
		// x needs y as workspace:, z at a range y's version meets, s at one
		// the member s does not meet, and a pre-release member.
		name: "workspace-links", registry: denoWorkspacePkgs,
		files: map[string]string{
			"package.json":            `{"name":"root","version":"1.0.0","private":true,"workspaces":["packages/*"]}` + "\n",
			"packages/x/package.json": memberJSON("x", "1.0.0", `"dependencies":{"y":"workspace:*","z":"^1.0.0","s":"^1.0.0","pre":"^1.0.0-a","a":"^1.0.0"}`),
			"packages/y/package.json": memberJSON("y", "1.0.0", `"dependencies":{"z":"workspace:^"}`),
			"packages/z/package.json": memberJSON("z", "1.3.0", ""),
			"packages/s/package.json": memberJSON("s", "3.0.0", `"dependencies":{"s":"^1.0.0"}`),
			"packages/q/package.json": memberJSON("pre", "1.0.0-b", ""),
		},
		after: map[string]string{"packages/x/package.json": memberJSON("x", "1.0.0", `"dependencies":{"y":"workspace:*","z":"^1.0.0","s":"^1.2.0","pre":"^1.0.0-a","a":"^1.2.0"}`)},
	},
	{
		name: "workspace-catalog", registry: denoWorkspacePkgs,
		files: map[string]string{
			"package.json":   `{"name":"root","version":"1.0.0","private":true,"workspaces":["x","y"],"catalog":{"a":"~1.1.0"},"catalogs":{"old":{"c":"^1.0.0"}}}` + "\n",
			"x/package.json": memberJSON("x", "1.0.0", `"dependencies":{"a":"catalog:","c":"catalog:old"}`),
			"y/package.json": memberJSON("y", "1.0.0", `"devDependencies":{"a":"catalog:default","p":"1.0.0"}`),
		},
		after: map[string]string{"package.json": `{"name":"root","version":"1.0.0","private":true,"workspaces":["x","y"],"catalog":{"a":"^2.0.0"},"catalogs":{"old":{"c":"^1.1.0"}}}` + "\n"},
	},
	{
		// Deno installs no optional or peer dependency of a project.
		name: "workspace-optional-and-peer", registry: denoWorkspacePkgs,
		files: map[string]string{
			"package.json":   `{"name":"root","version":"1.0.0","workspaces":["x"],"dependencies":{"a":"~1.1.0"},"optionalDependencies":{"c":"^1.0.0"},"peerDependencies":{"s":"*"}}` + "\n",
			"x/package.json": memberJSON("x", "1.0.0", `"dependencies":{"p":"1.0.0"},"peerDependencies":{"a":"*","c":"*"},"optionalDependencies":{"s":"^1.0.0"}`),
		},
		after: map[string]string{"x/package.json": memberJSON("x", "1.0.0", `"dependencies":{"p":"^1.1.0"},"peerDependencies":{"a":"*","c":"*"},"optionalDependencies":{"s":"^1.0.0"}`)},
	},
	{
		// The members go by path, x-y before x, and each by name.
		name: "workspace-order",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0), rel("1.1.0", 0), rel("1.2.0", 1), rel("1.3.0", 1)),
			fpkg("d", rel("1.0.0", 0).with("a", "1.0.0"), rel("1.1.0", 1).with("a", "1.2.0")),
			fpkg("e", rel("1.0.0", 0).with("a", "~1.1.0"), rel("1.1.0", 1).with("a", "^1.1.0")),
		},
		files: map[string]string{
			"deno.json":        `{"workspace":["x","x-y"]}` + "\n",
			"x/package.json":   memberJSON("x", "1.0.0", `"dependencies":{"e":"~1.0.0","a":"1.0.0"}`),
			"x-y/package.json": memberJSON("xy", "1.0.0", `"dependencies":{"d":"~1.0.0"}`),
		},
		after: map[string]string{
			"x/package.json":   memberJSON("x", "1.0.0", `"dependencies":{"e":"^1.1.0","a":"^1.0.0"}`),
			"x-y/package.json": memberJSON("xy", "1.0.0", `"dependencies":{"d":"^1.1.0"}`),
		},
	},
	{
		// y's a@^1.0.0 has the version x's a@1.1.0 had: x's edit unlocks it.
		name: "workspace-edit-unlocks-a-shared-version", registry: denoWorkspacePkgs,
		files: map[string]string{
			"deno.json":      `{"workspace":["x","y"]}` + "\n",
			"x/package.json": memberJSON("x", "1.0.0", `"dependencies":{"a":"1.1.0"}`),
			"y/package.json": memberJSON("y", "1.0.0", `"dependencies":{"a":"^1.0.0","p":"1.0.0"}`),
		},
		after: map[string]string{"x/package.json": memberJSON("x", "1.0.0", `"dependencies":{"a":"2.0.0"}`)},
	},
	{
		name: "workspace-last-package-removed", registry: denoWorkspacePkgs,
		files: map[string]string{
			"package.json":   `{"name":"root","version":"1.0.0","workspaces":["x","y"]}` + "\n",
			"x/package.json": memberJSON("x", "1.0.0", `"dependencies":{"a":"1.1.0"}`),
			"y/package.json": memberJSON("y", "1.0.0", `"dependencies":{"c":"^1.0.0"}`),
		},
		after: map[string]string{"x/package.json": memberJSON("x", "1.0.0", `"dependencies":{}`)},
	},
	{
		name: "workspace-first-package-of-a-member", registry: denoWorkspacePkgs,
		files: map[string]string{
			"package.json":   `{"name":"root","version":"1.0.0","workspaces":["x"]}` + "\n",
			"deno.json":      `{"workspace":["y"]}` + "\n",
			"x/package.json": memberJSON("x", "1.0.0", `"dependencies":{"a":"~1.1.0"}`),
			"y/package.json": memberJSON("y", "1.0.0", ""),
		},
		after: map[string]string{"y/package.json": memberJSON("y", "1.0.0", `"dependencies":{"p":"^1.0.0"}`)},
	},
	{
		// deno.json's s@^1.0.0 had the version of package.json's s@1.1.0:
		// deno resolves it again, before package.json's.
		name: "config-npm-import-unlocked", registry: denoWorkspacePkgs,
		files: map[string]string{
			"deno.json":    `{"imports":{"s":"npm:s@^1.0.0","s1":"npm:s@1.1","c/":"npm:/c@1/"}}` + "\n",
			"package.json": pkgJSON(`"dependencies":{"s":"1.1.0","a":"~1.1.0"}`),
		},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"~1.1.0"}`)},
	},
	{
		name: "config-jsx-import-source", registry: denoWorkspacePkgs,
		files: map[string]string{
			"deno.json":    `{"compilerOptions":{"jsx":"react-jsx","jsxImportSource":"npm:s@^1.0.0","types":["npm:c@1","./x.d.ts"]},"imports":{"c":"npm:c@2"}}` + "\n",
			"package.json": pkgJSON(`"dependencies":{"a":"~1.1.0"}`),
		},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.2.0"}`)},
	},
}
