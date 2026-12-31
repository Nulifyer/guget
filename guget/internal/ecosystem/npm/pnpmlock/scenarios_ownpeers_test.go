package pnpmlock

import "strconv"

// Packages that list a name as a peer and as a dependency.
func init() {
	both := func(name string, optional bool) fakePackage {
		one, two := ver("1.0.0", "ox", "^1.0.0"), ver("2.0.0", "ox", "^1.0.0 || ^2.0.0")
		one.peer, two.peer = map[string]string{"ox": "^1.0.0"}, map[string]string{"ox": "^1.0.0 || ^2.0.0"}
		if optional {
			one.peerOptional, two.peerOptional = []string{"ox"}, []string{"ox"}
		}
		return pkg(name, one, two)
	}
	registry := []fakePackage{
		pkg("ox", ver("1.0.0"), ver("1.1.0"), ver("2.0.0")),
		both("bo", true),
		both("br", false),
		// ab has bo below it and brings ox beside it, ax is above both.
		pkg("ab", ver("1.0.0", "bo", "^1.0.0", "ox", "1.0.0")),
		pkg("ax", ver("1.0.0", "wb", "1.0.0", "ox", "1.0.0")),
		pkg("wb", ver("1.0.0", "bo", "^1.0.0")),
		pkg("n", ver("1.0.0")),
	}
	add := func(name, before, after string, refused ...int) scenario {
		sc := scenario{name: "ownpeer-" + name, registry: registry, files: map[string]string{"package.json": app(before)},
			after: map[string]string{"package.json": app(after)}, refused: refused}
		scenarios = append(scenarios, sc)
		return sc
	}
	add("required", `"n":"1.0.0"`, `"br":"1.0.0","n":"1.0.0"`)
	optional := add("optional", `"n":"1.0.0"`, `"bo":"1.0.0","n":"1.0.0"`)
	add("in-the-project", `"n":"1.0.0"`, `"bo":"1.0.0","n":"1.0.0","ox":"1.0.0"`)
	add("beside", `"n":"1.0.0"`, `"ab":"1.0.0","n":"1.0.0"`)
	add("above", `"n":"1.0.0"`, `"ax":"1.0.0","n":"1.0.0"`)
	add("moves", `"bo":"1.0.0"`, `"bo":"2.0.0"`)
	add("peer-added", `"bo":"1.0.0"`, `"bo":"1.0.0","ox":"1.0.0"`)
	add("peer-gone", `"bo":"1.0.0","ox":"1.0.0"`, `"bo":"1.0.0"`, 11, 12)
	add("two-paths", `"n":"1.0.0"`, `"ax":"1.0.0","n":"1.0.0","wb":"1.0.0"`, 9, 10, 11, 12)
	for release, refused := range map[string][]int{"11.27.1": nil, "11.28.1": {11}, "11.28.7": nil, "12.15.0": nil} {
		sc := optional
		major, _ := strconv.Atoi(release[:2])
		sc.name, sc.pnpm, sc.majors, sc.refused = sc.name+"-"+release, release, []int{major}, refused
		scenarios = append(scenarios, sc)
	}
}
