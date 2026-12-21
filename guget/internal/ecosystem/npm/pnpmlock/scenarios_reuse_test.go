package pnpmlock

import "slices"

// Scenarios on what pnpm keeps of the lockfile: a package's recorded
// metadata under a parent that moves, and a locked dependency of a
// dependency that a project now names at another version.

func init() {
	under := append(slices.Clone(lateRegistry),
		pkg("u", ver("1.0.0", "z", "^1.0.0"), ver("1.1.0", "z", "^1.0.0").at(1)))
	natUnder := append(natRegistry(0, true),
		pkg("un", ver("1.0.0", "nat", "^1.0.0"), ver("1.1.0", "nat", "^1.0.0").at(1)))
	deep := append(slices.Clone(lateRegistry),
		pkg("u", ver("1.0.0", "zz", "^1.0.0", "b", "^1.0.0"), ver("1.1.0", "zz", "^1.0.0", "b", "^1.0.0").at(1)),
		pkg("zz", ver("1.0.0", "z", "^1.0.0", "d", "^1.0.0"), ver("1.1.0", "z", "^1.0.0").at(1)))
	scenarios = append(scenarios,
		scenario{
			// The project pins pnpm, which pnpm 12 records in a document of
			// its own.
			name:     "pnpm-document",
			registry: baseRegistry,
			files: map[string]string{"package.json": `{"name":"app","version":"1.0.0","packageManager":"pnpm@` + pnpmPlaceholder +
				`","dependencies":{"a":"^1.0.0"}}` + "\n"},
			command: []string{"add", "c@1.1.0"},
			pins:    map[string]string{"c": "1.1.0"},
		},
		scenario{
			// Below the moved u: zz and b have newer versions, z a late
			// deprecation, d a newer version a level down.
			name:     "late-deprecation-deep-under-moved",
			registry: deep,
			files:    map[string]string{"package.json": app(`"u":"^1.0.0"`)},
			command:  []string{"add", "u@1.1.0"},
			pins:     map[string]string{"u": "1.1.0"},
		},
		scenario{
			name:     "late-deprecation-under-moved",
			registry: under,
			files:    map[string]string{"package.json": app(`"u":"^1.0.0"`)},
			command:  []string{"add", "u@1.1.0"},
			pins:     map[string]string{"u": "1.1.0"},
		},
		scenario{
			name:     "libc-late-under-moved",
			registry: natUnder,
			files:    map[string]string{"package.json": app(`"un":"^1.0.0"`)},
			command:  []string{"add", "un@1.1.0"},
			pins:     map[string]string{"un": "1.1.0"},
		},
		scenario{
			name:     "add-direct-above-locked",
			registry: baseRegistry,
			files:    map[string]string{"package.json": app(`"e":"^1.0.0"`)},
			command:  []string{"add", "b@1.2.0"},
			pins:     map[string]string{"b": "1.2.0"},
		},
		scenario{
			name:     "add-direct-below-locked",
			registry: baseRegistry,
			files:    map[string]string{"package.json": app(`"e":"^1.0.0"`)},
			command:  []string{"add", "b@1.0.0"},
			pins:     map[string]string{"b": "1.0.0"},
			// pnpm 12 keeps the locked b above the project's.
			refused: []int{12},
		},
		scenario{
			name:     "pin-direct-below-locked",
			registry: baseRegistry,
			files:    map[string]string{"package.json": app(`"b":"^1.0.0","e":"^1.0.0"`)},
			command:  []string{"add", "b@1.0.0"},
			pins:     map[string]string{"b": "1.0.0"},
			// pnpm 12 keeps the locked b above the project's.
			refused: []int{12},
		},
		scenario{
			name: "add-direct-below-locked-wide",
			registry: append(slices.Clone(baseRegistry),
				pkg("w", ver("1.0.0", "b", ">=1.0.0"))),
			files:   map[string]string{"package.json": app(`"w":"^1.0.0"`)},
			command: []string{"add", "b@1.0.0"},
			pins:    map[string]string{"b": "1.0.0"},
			// pnpm 12 keeps the locked b above the project's.
			refused: []int{12},
		},
	)
}
