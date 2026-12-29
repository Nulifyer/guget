package pnpmlock

// pickedRegistry has a's older versions need older ones of b.
var pickedRegistry = []fakePackage{
	pkg("a", ver("1.0.0", "b", "~1.0.0"), ver("1.1.0", "b", "~1.1.0", "d", "^1.0.0"), ver("1.2.0", "b", "^1.1.0", "d", "^1.0.0"),
		ver("2.0.0", "c", "^1.0.0")),
	pkg("b", ver("1.0.0"), ver("1.1.0"), ver("1.2.0")),
	pkg("c", ver("1.0.0", "d", "^1.0.0")),
	pkg("d", ver("1.0.0"), ver("1.0.1")),
	pkg("e", ver("1.0.0", "a", "^1.0.0")),
}

func member(name, deps string) string {
	return `{"name":"` + name + `","version":"1.0.0","dependencies":{` + deps + `}}` + "\n"
}

// A version picked below the locked one, as pnpm add name@version sets it.
func init() {
	workspace := map[string]string{
		"package.json":            `{"name":"root","private":true}` + "\n",
		"pnpm-workspace.yaml":     "packages:\n  - packages/*\n",
		"packages/x/package.json": member("x", `"a":"^1.0.0"`),
		"packages/y/package.json": member("y", `"a":"^1.0.0"`),
	}
	scenarios = append(scenarios,
		scenario{
			name:     "picked-lower-in-range",
			registry: pickedRegistry,
			files:    map[string]string{"package.json": app(`"a":"^1.0.0"`)},
			command:  []string{"add", "a@1.1.0"},
			picked:   map[string]map[string]string{".": {"a": "1.1.0"}},
		},
		scenario{
			name:     "picked-lower-past-range",
			registry: pickedRegistry,
			files:    map[string]string{"package.json": app(`"a":"^2.0.0","d":"^1.0.0"`)},
			command:  []string{"add", "a@1.1.0"},
			picked:   map[string]map[string]string{".": {"a": "1.1.0"}},
		},
		scenario{
			name:     "picked-lower-moves-transitive",
			registry: pickedRegistry,
			files:    map[string]string{"package.json": app(`"a":"^1.2.0","d":"^1.0.0"`)},
			command:  []string{"add", "a@1.0.0"},
			picked:   map[string]map[string]string{".": {"a": "1.0.0"}},
		},
		scenario{
			name:     "picked-lower-needed-by-another",
			registry: pickedRegistry,
			files:    map[string]string{"package.json": app(`"a":"^1.0.0","e":"^1.0.0"`)},
			command:  []string{"add", "a@1.1.0"},
			picked:   map[string]map[string]string{".": {"a": "1.1.0"}},
			// pnpm 12 may keep the a that e has.
			refused: []int{12},
		},
		scenario{
			name:     "picked-lower-in-one-workspace",
			registry: pickedRegistry,
			files:    workspace,
			command:  []string{"--dir", "packages/x", "add", "a@1.1.0"},
			picked:   map[string]map[string]string{"packages/x": {"a": "1.1.0"}},
			// pnpm 9 and 10 fetch the packages here, --lockfile-only or not.
			majors: []int{11, 12},
		},
		scenario{
			name:     "picked-lower-in-one-workspace-install",
			registry: pickedRegistry,
			files:    workspace,
			after:    map[string]string{"packages/x/package.json": member("x", `"a":"1.1.0"`)},
			picked:   map[string]map[string]string{"packages/x": {"a": "1.1.0"}},
		},
		scenario{
			name:     "picked-lower-range-as-written",
			registry: pickedRegistry,
			files:    map[string]string{"package.json": app(`"a":"^1.0.0","d":"^1.0.0"`)},
			command:  []string{"add", "a@1.0.0"},
			picked:   map[string]map[string]string{".": {"a": "1.0.0"}},
		},
		scenario{
			// Picked in x, the catalog's version is y's too.
			name:     "picked-lower-in-a-catalog",
			registry: pickedRegistry,
			files: map[string]string{
				"package.json":            `{"name":"root","private":true}` + "\n",
				"pnpm-workspace.yaml":     "packages:\n  - packages/*\ncatalog:\n  a: ^1.0.0\n",
				"packages/x/package.json": member("x", `"a":"catalog:"`),
				"packages/y/package.json": member("y", `"a":"catalog:"`),
			},
			after:  map[string]string{"pnpm-workspace.yaml": "packages:\n  - packages/*\ncatalog:\n  a: 1.1.0\n"},
			picked: map[string]map[string]string{"packages/x": {"a": "1.1.0"}},
		},
	)
}
