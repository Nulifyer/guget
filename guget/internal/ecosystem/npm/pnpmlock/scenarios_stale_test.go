package pnpmlock

// staleRegistry has packages whose newer versions ask for another peer:
// pq takes h, which no project depends on; kit reaches plug, which takes h.
var staleRegistry = []fakePackage{
	pkg("h", ver("1.0.0", "d", "^1.0.0"), ver("2.0.0", "d", "^1.0.0", "e", "^1.0.0").at(1)),
	pkg("d", ver("1.0.0"), ver("1.1.0").at(1)),
	pkg("e", ver("1.0.0")),
	pkg("pq", fakeVersion{v: "1.0.0", peer: map[string]string{"h": "^1.0.0"}},
		fakeVersion{v: "1.1.0", peer: map[string]string{"h": "^1.0.0 || ^2.0.0"}, stage: 1},
		fakeVersion{v: "2.0.0", peer: map[string]string{"h": "^2.0.0"}, stage: 1}),
	pkg("ps", fakeVersion{v: "1.0.0", peer: map[string]string{"h": ">=1.0.0"}}),
	pkg("kit", ver("1.0.0", "plug", "^1.0.0")),
	pkg("plug", fakeVersion{v: "1.0.0", peer: map[string]string{"h": "^1.0.0"}}),
}

// staleWorkspace is a workspace of the members given, name to dependencies.
func staleWorkspace(members map[string]string) map[string]string {
	files := map[string]string{
		"package.json":        `{"name":"root","private":true}` + "\n",
		"pnpm-workspace.yaml": "packages:\n  - packages/*\n",
	}
	for name, deps := range members {
		files["packages/"+name+"/package.json"] = staleMember(name, deps)
	}
	return files
}

func staleMember(name, deps string) string {
	return `{"name":"` + name + `","version":"1.0.0","dependencies":{` + deps + `}}` + "\n"
}

// What pnpm does with entries of the lockfile that an edit conflicts with.
func init() {
	scenarios = append(scenarios,
		scenario{
			// The h the lockfile has is out of the range pq now asks for.
			name:     "stale-missing-peer-moves",
			registry: staleRegistry,
			files:    map[string]string{"package.json": app(`"pq":"^1.0.0"`)},
			command:  []string{"add", "pq@2.0.0"},
			pins:     map[string]string{"pq": "2.0.0"},
		},
		scenario{
			name:     "stale-missing-peer-still-fits",
			registry: staleRegistry,
			files:    map[string]string{"package.json": app(`"pq":"^1.0.0"`)},
			command:  []string{"add", "pq@1.1.0"},
			pins:     map[string]string{"pq": "1.1.0"},
		},
		scenario{
			// Two ranges ask for an h nothing holds.
			name:     "stale-missing-peer-two-ranges",
			registry: staleRegistry,
			files:    map[string]string{"package.json": app(`"d":"^1.0.0"`)},
			after:    map[string]string{"package.json": app(`"d":"^1.0.0","pq":"^2.0.0","ps":"^1.0.0"`)},
		},
		scenario{
			// packages/y keeps the h that packages/x's pq had.
			name:     "stale-peer-moves-in-one-project",
			registry: staleRegistry,
			files:    staleWorkspace(map[string]string{"x": `"h":"^1.0.0","pq":"^1.0.0"`, "y": `"h":"^1.0.0","pq":"^1.0.0"`}),
			after:    map[string]string{"packages/x/package.json": staleMember("x", `"h":"^2.0.0","pq":"^1.0.0"`)},
		},
		scenario{
			name:     "stale-peer-and-parent-move-in-one-project",
			registry: staleRegistry,
			files:    staleWorkspace(map[string]string{"x": `"h":"^1.0.0","pq":"^1.0.0"`, "y": `"h":"^1.0.0","pq":"^1.0.0"`}),
			after:    map[string]string{"packages/x/package.json": staleMember("x", `"h":"^2.0.0","pq":"^2.0.0"`)},
		},
		scenario{
			name:     "stale-nested-peer-moves-in-one-project",
			registry: staleRegistry,
			files:    staleWorkspace(map[string]string{"x": `"h":"^1.0.0","kit":"^1.0.0"`, "y": `"h":"^1.0.0","kit":"^1.0.0"`}),
			after:    map[string]string{"packages/x/package.json": staleMember("x", `"h":"^2.0.0","kit":"^1.0.0"`)},
		},
		scenario{
			name:     "stale-project-added",
			registry: staleRegistry,
			files:    staleWorkspace(map[string]string{"x": `"d":"~1.0.0"`}),
			after: map[string]string{
				"packages/x/package.json": staleMember("x", `"d":"~1.1.0"`),
				"packages/y/package.json": staleMember("y", `"e":"^1.0.0","h":"^1.0.0"`),
			},
		},
		scenario{
			// As stale-project-added, in a project the lockfile has.
			name:     "stale-project-adds-what-another-moves",
			registry: staleRegistry,
			files:    staleWorkspace(map[string]string{"x": `"d":"~1.0.0"`, "y": `"e":"^1.0.0"`}),
			after: map[string]string{
				"packages/x/package.json": staleMember("x", `"d":"~1.1.0"`),
				"packages/y/package.json": staleMember("y", `"e":"^1.0.0","h":"^1.0.0"`),
			},
		},
		scenario{
			name:     "stale-project-added-alone",
			registry: staleRegistry,
			files:    staleWorkspace(map[string]string{"x": `"d":"~1.0.0"`}),
			after: map[string]string{
				"packages/y/package.json": staleMember("y", `"e":"^1.0.0","h":"^1.0.0"`),
			},
		},
		scenario{
			// new brings t 1.0.0 beside m, which allows the t 2.0.0 that
			// keep has locked too.
			name: "stale-locked-above-what-a-new-package-brings",
			registry: []fakePackage{
				pkg("keep", ver("1.0.0", "t", "^2.0.0")),
				pkg("new", ver("1.0.0", "m", "^1.0.0", "t", "1.0.0")),
				pkg("m", ver("1.0.0", "t", ">=1.0.0")),
				pkg("t", ver("1.0.0"), ver("2.0.0")),
			},
			files: map[string]string{"package.json": app(`"keep":"^1.0.0"`)},
			after: map[string]string{"package.json": app(`"keep":"^1.0.0","new":"^1.0.0"`)},
		},
		scenario{
			// b moves out of its range: what it needs is resolved as for a
			// new package, so t follows the project's own.
			name: "stale-dependency-of-what-moves",
			registry: []fakePackage{
				pkg("b", ver("1.0.0", "t", "^2.0.0"), ver("2.0.0", "t", ">=1.0.0").at(1)),
				pkg("t", ver("1.0.0"), ver("2.0.0")),
			},
			files: map[string]string{"package.json": app(`"b":"^1.0.0","t":"^1.0.0"`)},
			after: map[string]string{"package.json": app(`"b":"^2.0.0","t":"^1.0.0"`)},
		},
		scenario{
			name:     "stale-project-gone",
			registry: staleRegistry,
			files:    staleWorkspace(map[string]string{"x": `"d":"~1.0.0"`, "y": `"e":"^1.0.0","h":"^1.0.0"`}),
			after: map[string]string{
				"packages/x/package.json": staleMember("x", `"d":"~1.1.0"`),
				"packages/y/package.json": "",
			},
		},
	)
}
