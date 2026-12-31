package pnpmlock

import "slices"

// peersRegistry has packages that take peers: pp takes b; w and w2 reach
// pp, so their snapshots carry pp's peer; op takes b and sc as optional
// peers, and om names sc in peerDependenciesMeta alone; pa and pz take
// each other; pr takes r, which no project depends on.
var peersRegistry = append(slices.Clone(baseRegistry),
	pkg("pp", fakeVersion{v: "1.0.0", peer: map[string]string{"b": "^1.0.0"}},
		fakeVersion{v: "1.1.0", peer: map[string]string{"b": "^1.1.0"}, stage: 1}),
	pkg("w", ver("1.0.0", "pp", "^1.0.0")),
	pkg("w2", ver("1.0.0", "w", "^1.0.0", "d", "^1.0.0")),
	pkg("op", fakeVersion{v: "1.0.0", deps: map[string]string{"d": "^1.0.0"},
		peer: map[string]string{"b": "^1.0.0", "sc": "^1.0.0"}, peerOptional: []string{"b", "sc"}}),
	pkg("om", fakeVersion{v: "1.0.0", peerOptional: []string{"sc"}}),
	pkg("sc", ver("1.0.0")),
	pkg("pa", fakeVersion{v: "1.0.0", peer: map[string]string{"pz": "^1.0.0"}}),
	pkg("pz", fakeVersion{v: "1.0.0", peer: map[string]string{"pa": "^1.0.0"}}),
	pkg("pr", fakeVersion{v: "1.0.0", peer: map[string]string{"r": "^1.0.0"}}),
	pkg("r", ver("1.0.0"), ver("1.1.0").at(1)),
	pkg("lp", fakeVersion{v: "1.0.0", peer: map[string]string{"x": "^1.0.0"}}),
	pkg("lw", ver("1.0.0", "lp", "^1.0.0")),
	pkg("cfgp", fakeVersion{v: "1.0.0", deps: map[string]string{"d": "^1.0.0"}, peer: map[string]string{"selfplug": "*"}}),
)

func init() {
	scenarios = append(scenarios,
		scenario{
			name:     "peer-nested-new",
			registry: peersRegistry,
			files:    map[string]string{"package.json": app(`"b":"^1.0.0"`)},
			after:    map[string]string{"package.json": app(`"b":"^1.0.0","w2":"^1.0.0"`)},
		},
		scenario{
			name:     "peer-nested-update",
			registry: peersRegistry,
			files:    map[string]string{"package.json": app(`"b":"^1.0.0","w2":"^1.0.0"`)},
			command:  []string{"add", "b@1.2.0"},
			pins:     map[string]string{"b": "1.2.0"},
		},
		scenario{
			name:     "peer-moves-with-parent",
			registry: peersRegistry,
			files:    map[string]string{"package.json": app(`"b":"^1.1.0","pp":"^1.0.0"`)},
			command:  []string{"add", "pp@1.1.0"},
			pins:     map[string]string{"pp": "1.1.0"},
		},
		scenario{
			name:     "peer-optional-new",
			registry: peersRegistry,
			files:    map[string]string{"package.json": app(`"b":"^1.0.0"`)},
			after:    map[string]string{"package.json": app(`"b":"^1.0.0","om":"^1.0.0","op":"^1.0.0"`)},
		},
		scenario{
			name:     "peer-optional-present",
			registry: peersRegistry,
			files:    map[string]string{"package.json": app(`"b":"^1.0.0","sc":"^1.0.0"`)},
			after:    map[string]string{"package.json": app(`"b":"^1.0.0","om":"^1.0.0","op":"^1.0.0","sc":"^1.0.0"`)},
		},
		scenario{
			name:     "peer-missing-kept",
			registry: peersRegistry,
			files:    map[string]string{"package.json": app(`"pr":"^1.0.0"`)},
			after:    map[string]string{"package.json": app(`"c":"^1.0.0","pr":"^1.0.0"`)},
		},
		scenario{
			name:     "peer-missing-new",
			registry: peersRegistry,
			files:    map[string]string{"package.json": app(`"b":"^1.0.0"`)},
			after:    map[string]string{"package.json": app(`"b":"^1.0.0","pr":"^1.0.0"`)},
		},
		scenario{
			name:     "peer-cycle-new",
			registry: peersRegistry,
			files:    map[string]string{"package.json": app(`"b":"^1.0.0"`)},
			after:    map[string]string{"package.json": app(`"b":"^1.0.0","pa":"^1.0.0","pz":"^1.0.0"`)},
		},
		scenario{
			name:     "peer-from-workspace-root",
			registry: peersRegistry,
			files: map[string]string{
				"package.json":            `{"name":"root","private":true,"dependencies":{"b":"^1.0.0"}}` + "\n",
				"pnpm-workspace.yaml":     "packages:\n  - packages/*\n",
				"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"e":"^1.0.0"}}` + "\n",
			},
			after: map[string]string{"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"e":"^1.0.0","w":"^1.0.0"}}` + "\n"},
		},
		scenario{
			name:     "peer-remove-provider",
			registry: peersRegistry,
			files:    map[string]string{"package.json": app(`"a":"^1.0.0","b":"^1.0.0","w":"^1.0.0"`)},
			after:    map[string]string{"package.json": app(`"a":"^1.0.0","w":"^1.0.0"`)},
		},
		scenario{
			// A workspace project is another package's peer.
			name:     "peer-workspace-link",
			registry: peersRegistry,
			files: map[string]string{
				"package.json":            `{"name":"root","private":true,"dependencies":{"lp":"^1.0.0","x":"workspace:*"}}` + "\n",
				"pnpm-workspace.yaml":     "packages:\n  - packages/*\n",
				"packages/x/package.json": `{"name":"x","version":"1.0.0"}` + "\n",
			},
			after: map[string]string{"package.json": `{"name":"root","private":true,"dependencies":{"lp":"^1.0.0","lw":"^1.0.0","x":"workspace:*"}}` + "\n"},
		},
		scenario{
			// An ESLint plugin's repository: the plugin is its own config's
			// peer.
			name:     "peer-self-link",
			registry: peersRegistry,
			files: map[string]string{
				"package.json":        `{"name":"selfplug","version":"1.0.0","devDependencies":{"cfgp":"^1.0.0","selfplug":"workspace:*"}}` + "\n",
				"pnpm-workspace.yaml": "packages:\n  - .\n",
			},
			after: map[string]string{"package.json": `{"name":"selfplug","version":"1.0.0","devDependencies":{"c":"^1.0.0","cfgp":"^1.0.0","selfplug":"workspace:*"}}` + "\n"},
			// pnpm 12 writes the link to the project itself otherwise.
			refused: []int{12},
		},
		scenario{
			// Lockfile settings at pnpm's defaults change nothing.
			name:     "settings-at-defaults-npmrc",
			registry: peersRegistry,
			files: map[string]string{
				"package.json": app(`"b":"^1.0.0","w":"^1.0.0"`),
				".npmrc": "auto-install-peers=true\nresolution-mode=highest\ndedupe-peer-dependents=true\n" +
					"resolve-peers-from-workspace-root=true\ndedupe-direct-deps=false\nlink-workspace-packages=true\n",
			},
			after: map[string]string{"package.json": app(`"b":"^1.0.0","c":"^1.0.0","w":"^1.0.0"`)},
		},
		scenario{
			name:     "settings-at-defaults-workspace",
			registry: peersRegistry,
			files: map[string]string{
				"package.json": `{"name":"root","private":true,"dependencies":{"b":"^1.0.0"}}` + "\n",
				"pnpm-workspace.yaml": "packages:\n  - packages/*\nautoInstallPeers: true\ndedupePeerDependents: true\n" +
					"resolvePeersFromWorkspaceRoot: true\nlinkWorkspacePackages: true\npreferWorkspacePackages: true\n" +
					"ignoreWorkspaceRootCheck: true\nignoreWorkspaceCycles: true\nverifyDepsBeforeRun: false\n",
				"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"w":"^1.0.0"}}` + "\n",
				"packages/y/package.json": `{"name":"y","version":"1.0.0","dependencies":{"x":"workspace:*"}}` + "\n",
			},
			after: map[string]string{"packages/x/package.json": `{"name":"x","version":"1.0.0","dependencies":{"c":"^1.0.0","w":"^1.0.0"}}` + "\n"},
		},
	)
}

func init() {
	// x's peer is an exact version, and v brings a higher one, which pnpm
	// takes before 10.30.2.
	exact := scenario{
		name: "peer-missing-exact",
		registry: []fakePackage{
			pkg("v", ver("1.1.0", "g", "^1.0.0")),
			pkg("x", fakeVersion{v: "1.1.0", peer: map[string]string{"g": "1.0.0"}}),
			pkg("g", ver("1.0.0"), ver("1.2.0")),
		},
		files: map[string]string{"package.json": app("")},
		after: map[string]string{"package.json": app(`"v":"~1.1.0","x":"~1.1.0"`)},
	}
	older := exact
	older.name, older.majors, older.pnpm = "peer-missing-exact-10.30.1", []int{10}, "10.30.1"
	scenarios = append(scenarios, exact, older,
		scenario{
			// c names x as an optional peer in a narrower range than a's:
			// pnpm before 12 looks for a version both allow.
			name: "peer-missing-optional-narrows",
			registry: []fakePackage{
				pkg("a", fakeVersion{v: "1.1.0", deps: map[string]string{"c": "~1.1.0"}, peer: map[string]string{"x": ">=1.0.0"}}),
				pkg("c", fakeVersion{v: "1.1.0", peer: map[string]string{"x": "~1.1.0"}, peerOptional: []string{"x"}}),
				pkg("x", ver("1.1.0"), ver("2.0.0")),
			},
			files: map[string]string{"package.json": app("")},
			after: map[string]string{"package.json": app(`"a":"~1.1.0"`)},
		},
	)
}

func init() {
	member := func(deps string) string {
		return `{"name":"m","version":"1.0.0","dependencies":{` + deps + `}}` + "\n"
	}
	scenarios = append(scenarios,
		scenario{
			// pnpm picks op's optional peer after it installed rq's peer
			// host, which brings an ox.
			name: "peer-optional-from-hoisted",
			registry: []fakePackage{
				pkg("host", ver("1.0.0", "ox", "~1.1.0")),
				pkg("n", ver("1.0.0")),
				pkg("op", fakeVersion{v: "1.0.0", peer: map[string]string{"ox": "^1.0.0"}, peerOptional: []string{"ox"}}),
				pkg("ox", ver("1.0.0"), ver("1.1.0"), ver("1.2.0")),
				pkg("rq", fakeVersion{v: "1.0.0", peer: map[string]string{"host": "^1.0.0"}}),
			},
			files:   map[string]string{"package.json": app(`"n":"1.0.0"`)},
			after:   map[string]string{"package.json": app(`"n":"1.0.0","op":"1.0.0","rq":"1.0.0"`)},
			refused: []int{9, 10, 11, 12},
		},
		scenario{
			// The project takes the root's z for w's optional peer, or the one
			// a brings.
			name: "peer-optional-root-or-below",
			registry: []fakePackage{
				pkg("a", ver("1.0.0", "z", "1.0.0")),
				pkg("w", fakeVersion{v: "1.0.0", peer: map[string]string{"z": "1.0.0"}, peerOptional: []string{"z"}}),
				pkg("z", ver("1.0.0"), ver("1.1.0")),
			},
			files: map[string]string{
				"package.json":            app(""),
				"packages/m/package.json": member(""),
				"pnpm-workspace.yaml":     "packages:\n  - packages/*\n",
			},
			after: map[string]string{
				"package.json":            app(`"z":"~1.1.0"`),
				"packages/m/package.json": member(`"a":"^1.0.0","w":"^1.0.0"`),
			},
			refused: []int{9, 10, 11, 12},
		},
		scenario{
			// i has pnpm install d, before pnpm 12 one that w, which u
			// brings, allows too. w takes pnpm 12's outside its range.
			name: "peer-optional-out-of-range",
			registry: []fakePackage{
				pkg("d", ver("1.1.0"), ver("2.0.0")),
				pkg("i", fakeVersion{v: "1.1.0", peer: map[string]string{"d": "*"}}),
				pkg("u", ver("2.0.0", "w", "^1.0.0")),
				pkg("w", fakeVersion{v: "1.2.0", peer: map[string]string{"d": "~1.1.0"}, peerOptional: []string{"d"}}),
			},
			files: map[string]string{"package.json": app("")},
			after: map[string]string{"package.json": app(`"i":"~1.1.0","u":"2.0.0"`)},
		},
	)
}
