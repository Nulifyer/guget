package pnpmlock

import (
	"strconv"
	"strings"
)

// Missing peers pnpm picks again, and which of several versions it takes.
func init() {
	registry := []fakePackage{
		pkg("h", ver("1.0.0"), ver("1.1.0"), ver("2.0.0")),
		// t is taken by g, required, and by o and k, optional.
		pkg("t", ver("1.0.0", "c", "^1.0.0"), ver("2.0.0", "c", "^1.0.0")),
		pkg("c", ver("1.0.0")),
		pkg("g", fakeVersion{v: "1.0.0", peer: map[string]string{"t": "*"}}),
		optPeer("o", "1.0.0", "t", "^1.0.0 || ^2.0.0", "2.0.0", "t", "^2.0.0 || ^3.0.0"),
		optPeer("k", "1.0.0", "t", "^1.0.0 || ^2.0.0"),
		// a, which q asks for, brings a higher h than the one q got.
		pkg("a", ver("1.0.0", "h", "^2.0.0")),
		pkg("q", fakeVersion{v: "1.0.0", peer: map[string]string{"a": "*", "h": "*"}}),
		// Three versions of h that p takes.
		pkg("h1", ver("1.0.0", "h", "1.0.0")),
		pkg("h2", ver("1.0.0", "h", "2.0.0")),
		optPeer("p", "1.0.0", "h", "*", "1.1.0", "h", ">=1.0.0"),
		optPeer("r", "1.0.0", "h", ">=1.0.0"),
		pkg("n", ver("1.0.0")),
		// be gives its own e a lower h than the project's e gets.
		pkg("e", fakeVersion{v: "1.0.0", peer: map[string]string{"h": "*"}}),
		pkg("be", ver("1.0.0", "e", "1.0.0", "h", "1.0.0")),
	}
	add := func(name, before, after string, releases ...string) {
		sc := scenario{name: "pick-" + name, registry: registry, files: map[string]string{"package.json": app(before)},
			after: map[string]string{"package.json": app(after)}}
		if name == "root-only" {
			// The edit is in a member, and the root's k stays.
			member := func(deps string) string { return `{"name":"m","version":"1.0.0","dependencies":{` + deps + `}}` }
			sc.files = map[string]string{"package.json": app(`"k":"1.0.0"`), "pnpm-workspace.yaml": "packages:\n  - packages/*\n", "packages/m/package.json": member(before)}
			sc.after = map[string]string{"packages/m/package.json": member(after)}
		}
		if name == "below" {
			sc.refused = []int{9}
		}
		scenarios = append(scenarios, sc)
		for _, release := range releases {
			major, _, _ := strings.Cut(release, ".")
			m, _ := strconv.Atoi(major)
			sc.name, sc.pnpm, sc.majors, sc.refused = "pick-"+name+"-"+release, release, []int{m}, nil
			if name == "bound" && (release == "11.18.0" || release == "11.28.5") {
				// pnpm may keep what the lockfile has for p.
				sc.refused = sc.majors
			}
			if name == "below" && m < 11 {
				// pnpm may take the h below for the project.
				sc.refused = sc.majors
			}
			scenarios = append(scenarios, sc)
		}
	}
	older := []string{"11.18.0", "11.28.5", "11.28.7", "12.15.0", "12.21.0"}
	add("required-and-optional", `"g":"1.0.0","k":"1.0.0","o":"1.0.0"`, `"g":"1.0.0","o":"2.0.0"`, "11.28.7", "12.15.0")
	add("required-again", `"h1":"1.0.0","n":"1.0.0","q":"1.0.0"`, `"h1":"1.0.0","q":"1.0.0"`)
	add("below", `"e":"1.0.0","h2":"1.0.0"`, `"be":"1.0.0","e":"1.0.0","h2":"1.0.0"`, "10.0.0", "11.18.0")
	// The project's p has h 1.0.0, and h 2.0.0 comes with the edit.
	add("bound", `"h1":"1.0.0","p":"1.0.0"`, `"h1":"1.0.0","h2":"1.0.0","p":"1.0.0","r":"1.0.0"`, older...)
	// p's own range changes, and pnpm forgets what it had.
	add("bound-forgotten", `"h1":"1.0.0","p":"1.0.0"`, `"h1":"1.0.0","h2":"1.0.0","p":"1.1.0"`, older...)
	// p goes, and pnpm still knows what it had.
	add("bound-gone", `"h1":"1.0.0","p":"1.0.0"`, `"h1":"1.0.0","h2":"1.0.0","r":"1.0.0"`, older...)
	// The lockfile has one h, but not for a peer.
	add("unbound", `"h1":"1.0.0"`, `"h1":"1.0.0","h2":"1.0.0","p":"1.0.0"`, older...)
	add("lockfile-only", `"h1":"1.0.0","p":"1.0.0"`, `"p":"1.1.0"`, older...)
	// Only an optional peer of the root's is left to take t.
	add("root-only", `"g":"1.0.0","n":"1.0.0"`, `"n":"1.0.0"`, "10.4.0", "11.18.0", "11.28.7", "12.21.0", "12.25.0")
}
