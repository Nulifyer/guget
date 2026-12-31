package pnpmlock

import "slices"

// lockedRegistry has s in three versions: a brings q, whose s is the
// highest its range allows, and r asks for s ^1.0.0, as l does.
var lockedRegistry = []fakePackage{
	pkg("a", ver("1.0.0", "q", "^1.0.0")),
	pkg("q", ver("1.0.0", "s", ">=1.0.0")),
	pkg("l", ver("1.0.0", "s", "^1.0.0")),
	pkg("r", ver("1.0.0", "s", "~1.0.0")),
	pkg("s", ver("1.0.0"), ver("1.1.0"), ver("2.0.0")),
}

func init() {
	ws := "packages:\n  - .\n"
	cat := func(spec string) string { return ws + "catalog:\n  s: " + spec + "\n" }
	member := func(deps string) string {
		return `{"name":"m","version":"1.0.0","dependencies":{` + deps + `}}` + "\n"
	}
	add := func(sc scenario) {
		sc.registry = slices.Clone(lockedRegistry)
		if sc.majors == nil {
			sc.majors = []int{10, 11, 12}
		}
		scenarios = append(scenarios, sc)
	}
	// Since 11.29 pnpm takes a version the lockfile holds without
	// resolving, so q keeps s@2.0.0 where pnpm 10 moves it to 1.1.0.
	add(scenario{
		name:  "inplace-add",
		files: map[string]string{"package.json": app(`"a":"^1.0.0","l":"^1.0.0"`)},
		after: map[string]string{"package.json": app(`"a":"^1.0.0","l":"^1.0.0","s":"^1.0.0"`)},
	})
	add(scenario{
		name:  "inplace-change",
		files: map[string]string{"package.json": app(`"a":"^1.0.0","l":"^1.0.0","s":"^2.0.0"`)},
		after: map[string]string{"package.json": app(`"a":"^1.0.0","l":"^1.0.0","s":"^1.0.0"`)},
	})
	add(scenario{
		name:  "inplace-remove",
		files: map[string]string{"package.json": app(`"a":"^1.0.0","s":"^1.0.0"`)},
		after: map[string]string{"package.json": app(`"a":"^1.0.0"`)},
	})
	add(scenario{
		name: "inplace-project-added",
		files: map[string]string{
			"package.json":            app(`"a":"^1.0.0","l":"^1.0.0"`),
			"packages/m/package.json": member(""),
			"pnpm-workspace.yaml":     "packages:\n  - packages/*\n",
		},
		after: map[string]string{"packages/m/package.json": member(`"s":"^1.0.0"`)},
	})
	add(scenario{
		name: "inplace-catalog-range",
		files: map[string]string{
			"package.json":        app(`"l":"^1.0.0","s":"catalog:"`),
			"pnpm-workspace.yaml": cat("~1.0.0"),
		},
		after: map[string]string{"pnpm-workspace.yaml": cat("^1.0.0")},
	})
	// The lockfile holds the version picked and a higher one. pnpm 10 has
	// l keep s@1.1.0 after pnpm add, and take 1.0.0 after pnpm install.
	add(scenario{
		name:    "inplace-pick-below-locked",
		files:   map[string]string{"package.json": app(`"l":"^1.0.0","r":"^1.0.0"`)},
		command: []string{"add", "s@1.0.0"},
		pins:    map[string]string{"s": "1.0.0"},
		majors:  []int{11, 12},
	})
	add(scenario{
		name:    "inplace-pick-in-range",
		files:   map[string]string{"package.json": app(`"l":"^1.0.0","r":"^1.0.0","s":"^1.0.0"`)},
		command: []string{"add", "s@1.0.0"},
		pins:    map[string]string{"s": "1.0.0"},
	})
	// g's w stays where it is, though the project moves to the other one.
	scenarios = append(scenarios, scenario{
		name: "inplace-change-and-remove",
		registry: []fakePackage{
			pkg("g", ver("1.1.0", "w", ">=1.0.0")),
			pkg("i", ver("1.1.0", "w", "^2.0.0")),
			pkg("w", ver("1.0.0"), ver("2.0.0")),
		},
		files: map[string]string{"package.json": app(`"g":"^1.0.0","i":"^1.0.0","w":"1.0.0"`)},
		after: map[string]string{"package.json": app(`"g":"^1.0.0","w":"2.0.0"`)},
	})
}
