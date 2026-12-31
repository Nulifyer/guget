package pnpmlock

import "strconv"

// Rules that hold for some releases of a major only.
func init() {
	at := func(release string, sc scenario) {
		major, _ := strconv.Atoi(release[:2])
		sc.name, sc.pnpm, sc.majors = sc.name+"-"+release, release, []int{major}
		scenarios = append(scenarios, sc)
	}
	// n's u has a locked version, and the project adds a lower one: pnpm 11
	// keeps the locked one before 11.28.7.
	lower := scenario{
		name: "older-lower-direct",
		registry: []fakePackage{
			pkg("n", ver("1.0.0", "u", ">=1.0.0")),
			pkg("u", ver("1.0.0"), ver("2.0.0")),
		},
		files: map[string]string{"package.json": app(`"n":"^1.0.0"`)},
		after: map[string]string{"package.json": app(`"n":"^1.0.0","u":"1.0.0"`)},
	}
	// The project adds a higher one: pnpm 11 moves n's to it since 11.8.0.
	higher := lower
	higher.name = "older-higher-direct"
	higher.registry = []fakePackage{lower.registry[0], pkg("u", ver("1.0.0"), ver("2.0.0").at(1))}
	higher.after = map[string]string{"package.json": app(`"n":"^1.0.0","u":"2.0.0"`)}
	for _, release := range []string{"11.7.0", "11.10.0", "11.28.1", "11.28.7"} {
		at(release, lower)
		at(release, higher)
	}
	// x brought g@1.2.0 for q's peer, which asks for ~1.1.0: pnpm 11 keeps
	// the version outside the range before 11.12.0.
	missing := scenario{
		name: "older-missing-peer",
		registry: []fakePackage{
			pkg("q", fakeVersion{v: "1.0.0", peer: map[string]string{"g": "~1.1.0"}}),
			pkg("x", ver("1.0.0", "g", "^1.0.0")),
			pkg("g", ver("1.1.0"), ver("1.2.0")),
		},
		files: map[string]string{"package.json": app(`"x":"1.0.0"`)},
		after: map[string]string{"package.json": app(`"q":"1.0.0","x":"1.0.0"`)},
	}
	at("11.11.0", missing)
	at("11.12.0", missing)
	// i brings the k that o's optional peer takes. The edit drops i, and
	// every version it asks for is locked: older releases edit in place, so
	// g keeps w@1.0.0.
	inPlace := scenario{
		name: "older-inplace-peer",
		registry: []fakePackage{
			pkg("g", ver("1.0.0", "w", ">=1.0.0")),
			pkg("i", ver("1.0.0", "w", "^2.0.0")),
			pkg("o", fakeVersion{v: "1.0.0", peer: map[string]string{"k": "1.0.0"}, peerOptional: []string{"k"}}),
			pkg("w", ver("1.0.0"), ver("2.0.0", "k", "1.0.0")),
			pkg("k", ver("1.0.0")),
		},
		files:   map[string]string{"package.json": app(`"g":"1.0.0","i":"1.0.0","o":"1.0.0","w":"1.0.0"`)},
		after:   map[string]string{"package.json": app(`"g":"1.0.0","o":"1.0.0","w":"2.0.0"`)},
		refused: []int{11, 12},
	}
	at("11.28.13", inPlace)
	at("12.19.0", inPlace)

	scenarios = append(scenarios,
		// The member's f takes the t pnpm installed for the root's f, which
		// the edit drops. f 1.0.0 gives no range for t.
		scenario{
			name: "peer-optional-from-root-gone",
			registry: []fakePackage{
				pkg("f", fakeVersion{v: "1.0.0", peerOptional: []string{"t"}},
					fakeVersion{v: "2.0.0", peer: map[string]string{"t": "^1.0.0"}, peerOptional: []string{"t"}}),
				pkg("i", ver("1.0.0", "t", "^1.0.0")),
				pkg("t", ver("1.0.0")),
			},
			files: map[string]string{
				"package.json":            app(`"f":"2.0.0","i":"1.0.0"`),
				"packages/m/package.json": `{"name":"m","version":"1.0.0","dependencies":{"f":"1.0.0"}}` + "\n",
				"pnpm-workspace.yaml":     "packages:\n  - packages/*\n",
			},
			after:   map[string]string{"package.json": app(`"i":"1.0.0"`)},
			majors:  []int{10, 11, 12},
			refused: []int{10},
		},
	)
}
