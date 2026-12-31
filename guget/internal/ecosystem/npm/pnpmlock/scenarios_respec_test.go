package pnpmlock

func init() {
	// The range of a changes, so pnpm picks it again, with its dependencies.
	respec := []fakePackage{
		pkg("a", ver("1.0.0", "c", ">=1.0.0"), ver("1.1.0", "c", ">=1.0.0")),
		pkg("q", ver("1.0.0", "a", "^1.1.0", "c", "^1.1.0")),
		pkg("r", ver("1.0.0", "c", "^1.1.0")),
		pkg("c", ver("1.0.0"), ver("1.1.0")),
	}
	scenarios = append(scenarios,
		scenario{
			name:     "respec-locked-higher",
			registry: respec,
			files:    map[string]string{"package.json": app(`"a":"1.0.0","c":"1.0.0","q":"1.0.0"`)},
			after:    map[string]string{"package.json": app(`"a":"^1.0.0","c":"1.0.0","q":"1.0.0"`)},
			// pnpm 12 keeps a@1.0.0 after some edits.
			refused: []int{12},
		},
		scenario{
			name:     "respec-locked-child",
			registry: respec,
			files:    map[string]string{"package.json": app(`"a":"1.0.0","c":"1.0.0","r":"1.0.0"`)},
			after:    map[string]string{"package.json": app(`"a":"~1.0.0","r":"1.0.0"`)},
		},
	)
}
