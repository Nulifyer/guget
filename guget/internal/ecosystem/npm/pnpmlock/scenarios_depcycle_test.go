package pnpmlock

// Two packages that depend on each other, below one that moves: pnpm 11
// has a version weigh more on each level.
func init() {
	for release, major := range map[string]int{"": 0, "10.4.0": 10, "11.18.0": 11, "11.28.5": 11, "12.15.0": 12, "12.21.0": 12} {
		sc := scenario{
			name: "depcycle-moves",
			registry: []fakePackage{
				pkg("ca", ver("1.0.0", "cb", "^1.0.0"), ver("2.0.0", "cb", "^1.0.0", "e", "^1.0.0")),
				pkg("cb", ver("1.0.0", "ca", ">=1.0.0", "e", "^1.0.0"), ver("1.1.0", "ca", ">=1.0.0", "e", "^1.0.0")),
				pkg("e", ver("1.0.0"), ver("1.1.0")),
			},
			files: map[string]string{"package.json": app(`"ca":"1.0.0","e":"1.0.0"`)},
			after: map[string]string{"package.json": app(`"ca":"2.0.0","e":"1.1.0"`)},
		}
		if release != "" {
			sc.name, sc.pnpm, sc.majors = sc.name+"-"+release, release, []int{major}
		}
		scenarios = append(scenarios, sc)
	}
}
