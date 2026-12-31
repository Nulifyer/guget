package pnpmlock

func init() {
	// pnpm writes an override into the peer range it records, for a package
	// the lockfile has and for a new one.
	overridden := func(name, before, after, deps string) scenario {
		ws := func(spec string) string {
			if spec == "" {
				return "packages:\n  - .\n"
			}
			return "packages:\n  - .\noverrides:\n  p: " + spec + "\n"
		}
		var refused []int
		if before != after {
			refused = []int{11}
			if after == "" {
				refused = []int{11, 12}
			}
		}
		return scenario{
			name: name,
			registry: []fakePackage{
				pkg("a", fakeVersion{v: "1.0.0", peer: map[string]string{"p": "^1.0.0 || ^2.0.0"}, peerOptional: []string{"p"}}),
				pkg("b", ver("1.0.0")),
				pkg("p", ver("1.0.0"), ver("2.0.0")),
			},
			files:   map[string]string{"package.json": app(deps), "pnpm-workspace.yaml": ws(before)},
			after:   map[string]string{"package.json": app(`"a":"1.0.0"`), "pnpm-workspace.yaml": ws(after)},
			majors:  []int{10, 11, 12},
			refused: refused,
		}
	}
	scenarios = append(scenarios,
		overridden("override-peer-added", "", "1.0.0", `"a":"1.0.0"`),
		overridden("override-peer-changed", "2.0.0", "1.0.0", `"a":"1.0.0"`),
		overridden("override-peer-removed", "1.0.0", "", `"a":"1.0.0"`),
		overridden("override-peer-new-package", "1.0.0", "1.0.0", `"b":"1.0.0"`),
	)
}
