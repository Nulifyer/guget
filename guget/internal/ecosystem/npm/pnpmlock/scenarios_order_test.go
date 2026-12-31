package pnpmlock

func init() {
	scenarios = append(scenarios,
		scenario{
			// pnpm resolves zv's zj again after m names a new one. Which
			// names have moved by then differs from the root to m, and zh
			// is reached from both.
			name: "workspace-order-per-project",
			registry: []fakePackage{
				pkg("zh", fakeVersion{v: "1.0.0", deps: map[string]string{"zj": "^1.0.0 || ^2.0.0", "zq": "^1.0.0 || ^2.0.0"}, peer: map[string]string{"ze": "*"}, peerOptional: []string{"ze"}},
					ver("1.1.0", "zj", "^2.0.0", "zo", "*", "zv", "1.0.0")),
				pkg("zo", ver("2.0.0", "zj", "1.0.0", "zl", ">=1.0.0", "zv", "*")),
				pkg("zv", fakeVersion{v: "1.0.0", deps: map[string]string{"zj": "^1.0.0", "zl": "^1.0.0 || ^2.0.0"}, peer: map[string]string{"ze": "^1.0.0"}, peerOptional: []string{"ze"}},
					ver("1.1.0", "ze", "*", "zl", "^1.0.0")),
				pkg("zc", ver("1.0.0")),
				pkg("zj", ver("1.0.0", "ze", ">=1.0.0"),
					fakeVersion{v: "1.2.0", deps: map[string]string{"ze": ">=1.0.0"}, peer: map[string]string{"zl": "~1.1.0"}},
					fakeVersion{v: "2.0.0", deps: map[string]string{"zl": "^1.0.0"}, peer: map[string]string{"ze": "*"}, peerOptional: []string{"ze"}}),
				pkg("zq", ver("1.0.0", "ze", "*", "zl", "1.0.0"), ver("1.1.0", "ze", "^2.0.0")),
				pkg("ze", ver("1.1.0", "zl", "*"), ver("2.0.0")),
				pkg("zl", ver("1.0.0"), ver("1.1.0")),
			},
			files: map[string]string{
				"package.json":            app(`"ze":"~1.1.0","zh":"^1.0.0","zq":"1.0.0","zv":"1.0.0"`),
				"pnpm-workspace.yaml":     "packages:\n  - packages/*\n",
				"packages/m/package.json": `{"name":"m","version":"1.0.0","dependencies":{"zv":"~1.1.0"}}` + "\n",
			},
			after: map[string]string{
				"package.json":            app(`"ze":"~1.1.0","zh":"^1.0.0","zq":"~1.1.0","zv":"1.0.0"`),
				"packages/m/package.json": `{"name":"m","version":"1.0.0","dependencies":{"zc":"1.0.0","ze":"2.0.0","zh":"1.0.0","zj":"1.0.0","zv":"~1.1.0"}}` + "\n",
			},
			refused: []int{9, 10, 11, 12},
		},
		scenario{
			// pnpm 12 moves the project's a to 1.1.0 for q's peer.
			name: "peer-raises-dependency",
			registry: []fakePackage{
				pkg("a", ver("1.0.0"), ver("1.1.0").at(1)),
				pkg("q", fakeVersion{v: "1.0.0", peer: map[string]string{"a": "~1.1.0"}}),
			},
			files:   map[string]string{"package.json": app(`"a":"^1.0.0"`)},
			after:   map[string]string{"package.json": app(`"a":"^1.0.0","q":"1.0.0"`)},
			refused: []int{12},
		},
		scenario{
			// package.json asks for the same without it, and pnpm 11 and 12
			// resolve it again.
			name: "override-same-as-spec-removed",
			registry: []fakePackage{
				pkg("a", ver("1.0.0"), ver("1.1.0"), ver("1.2.0").at(1)),
				pkg("p", ver("1.0.0", "a", "^1.0.0")),
			},
			files: map[string]string{
				"package.json":        app(`"a":"^1.0.0","p":"1.0.0"`),
				"pnpm-workspace.yaml": "packages: []\noverrides:\n  a: ^1.0.0\n",
			},
			after:   map[string]string{"pnpm-workspace.yaml": "packages: []\n"},
			majors:  []int{10, 11, 12},
			refused: []int{11, 12},
		},
		scenario{
			// The root's catalog entry moves t down, and pnpm 11 prefers
			// what it says for k's t too.
			name: "catalog-moves-down-elsewhere",
			registry: []fakePackage{
				pkg("t", ver("1.0.0"), ver("1.1.0")),
				pkg("k", ver("1.0.0", "t", "^1.0.0")),
				pkg("f", ver("1.0.0", "t", "~1.1.0")),
				pkg("n", ver("1.0.0")),
			},
			files: map[string]string{
				"package.json":            app(`"f":"1.0.0","t":"catalog:"`),
				"pnpm-workspace.yaml":     "packages:\n  - packages/*\ncatalog:\n  t: ~1.1.0\n",
				"packages/m/package.json": `{"name":"m","version":"1.0.0","dependencies":{"n":"1.0.0"}}` + "\n",
			},
			after: map[string]string{
				"pnpm-workspace.yaml":     "packages:\n  - packages/*\ncatalog:\n  t: 1.0.0\n",
				"packages/m/package.json": `{"name":"m","version":"1.0.0","dependencies":{"k":"1.0.0","n":"1.0.0"}}` + "\n",
			},
			majors: []int{10, 11, 12},
		},
		scenario{
			// v has z for j, so pnpm 11 and 12 take that z for m, and not
			// the root's. It does not fit e, which goes without.
			name: "optional-peer-root-version-withheld",
			registry: []fakePackage{
				pkg("z", ver("1.0.0")),
				pkg("j", fakeVersion{v: "1.0.0", peer: map[string]string{"z": "^1.0.0"}}),
				pkg("v", ver("1.0.0", "j", "1.0.0", "z", "1.0.0")),
				pkg("e", fakeVersion{v: "1.0.0", peer: map[string]string{"z": "~1.1.0"}, peerOptional: []string{"z"}}),
			},
			files: map[string]string{
				"package.json":            app(`"z":"1.0.0"`),
				"pnpm-workspace.yaml":     "packages:\n  - packages/*\n",
				"packages/m/package.json": `{"name":"m","version":"1.0.0","dependencies":{"v":"1.0.0"}}` + "\n",
			},
			after: map[string]string{
				"packages/m/package.json": `{"name":"m","version":"1.0.0","dependencies":{"e":"1.0.0","v":"1.0.0"}}` + "\n",
			},
			refused: []int{11, 12},
		},
	)
}
