package pnpmlock

import (
	"strconv"
	"strings"
)

// Cycles of peers, and the workspace root's packages in a project that gives
// them other peers.
func init() {
	peers := func(names ...string) fakeVersion {
		v := fakeVersion{v: "1.0.0", peer: map[string]string{}}
		for _, n := range names {
			v.peer[n] = "*"
		}
		return v
	}
	twice := func(v fakeVersion) []fakeVersion {
		w := v
		w.v = "2.0.0"
		return []fakeVersion{v, w}
	}
	registry := []fakePackage{
		pkg("n", ver("1.0.0")),
		// a and b take each other, c takes one that takes it below.
		pkg("a", twice(peers("b"))...),
		pkg("b", twice(peers("a"))...),
		pkg("ta", peers("a")),
		pkg("tb", peers("b")),
		pkg("da", ver("1.0.0", "ta", "1.0.0")),
		// ab brings tb below itself, which takes ab's cycle.
		pkg("ab", fakeVersion{v: "1.0.0", deps: map[string]string{"tab": "1.0.0"}, peer: map[string]string{"ba": "*"}}),
		pkg("ba", peers("ab")),
		pkg("tab", peers("ab")),
		// p takes r, and x takes p.
		pkg("r", ver("1.0.0"), ver("2.0.0")),
		pkg("p", peers("r")),
		pkg("x", peers("p")),
		optPeer("xo", "1.0.0", "p", "*"),
		pkg("q", peers("p")),
		pkg("xq", peers("q")),
	}
	older := []string{"10.4.0", "11.18.0", "11.28.5", "12.15.0", "12.21.0"}
	add := func(sc scenario, refused ...string) {
		sc.registry = registry
		majorOf := func(release string) int {
			major, _, _ := strings.Cut(release, ".")
			m, _ := strconv.Atoi(major)
			return m
		}
		for _, r := range refused {
			if !strings.Contains(r, ".") {
				sc.refused = append(sc.refused, majorOf(r))
			}
		}
		scenarios = append(scenarios, sc)
		name := sc.name
		for _, release := range older {
			sc.name, sc.pnpm, sc.majors, sc.refused = name+"-"+release, release, []int{majorOf(release)}, nil
			for _, r := range refused {
				if r == release {
					sc.refused = sc.majors
				}
			}
			scenarios = append(scenarios, sc)
		}
	}
	one := func(name, before, after string, refused ...string) {
		add(scenario{name: "peercycle-" + name, files: map[string]string{"package.json": app(before)},
			after: map[string]string{"package.json": app(after)}}, refused...)
	}
	member := func(deps string) string {
		return `{"name":"m","version":"1.0.0","dependencies":{` + deps + `}}` + "\n"
	}
	ws := func(name, root, before, after string, refused ...string) {
		add(scenario{name: name,
			files: map[string]string{"package.json": app(root), "pnpm-workspace.yaml": "packages:\n  - packages/*\n", "packages/m/package.json": member(before)},
			after: map[string]string{"packages/m/package.json": member(after)}}, refused...)
	}
	one("new", `"n":"1.0.0"`, `"a":"1.0.0","b":"1.0.0","da":"1.0.0","n":"1.0.0"`)
	one("beside", `"a":"1.0.0","b":"1.0.0"`, `"a":"1.0.0","b":"1.0.0","da":"1.0.0","tb":"1.0.0"`)
	one("moves", `"a":"1.0.0","b":"1.0.0","da":"1.0.0"`, `"a":"2.0.0","b":"1.0.0","da":"1.0.0"`)
	one("below", `"n":"1.0.0"`, `"ab":"1.0.0","ba":"1.0.0","n":"1.0.0"`)
	one("installed", `"b":"1.0.0"`, `"b":"1.0.0","da":"1.0.0"`)
	// b takes another a in each project, which older pnpm releases do not
	// tell apart.
	ws("peercycle-ws-two", `"a":"1.0.0","b":"1.0.0","tb":"1.0.0"`, `"n":"1.0.0"`, `"a":"2.0.0","b":"1.0.0","tb":"1.0.0"`, "9", "10", "10.4.0", "11.18.0", "11.28.5", "12.15.0")
	ws("peercycle-ws-from-root", `"a":"1.0.0","b":"1.0.0"`, `"n":"1.0.0"`, `"da":"1.0.0","n":"1.0.0"`)

	ws("rootpeer-other", `"p":"1.0.0","r":"2.0.0"`, `"n":"1.0.0"`, `"r":"1.0.0","x":"1.0.0"`)
	ws("rootpeer-same", `"p":"1.0.0","r":"2.0.0"`, `"n":"1.0.0"`, `"r":"2.0.0","x":"1.0.0"`)
	ws("rootpeer-kept", `"p":"1.0.0","r":"2.0.0"`, `"r":"1.0.0","x":"1.0.0"`, `"n":"1.0.0","r":"1.0.0","x":"1.0.0"`)
	ws("rootpeer-moves", `"p":"1.0.0","r":"2.0.0"`, `"r":"2.0.0","x":"1.0.0"`, `"r":"1.0.0","x":"1.0.0"`)
	ws("rootpeer-optional", `"p":"1.0.0","r":"2.0.0"`, `"n":"1.0.0"`, `"r":"1.0.0","xo":"1.0.0"`)
	ws("rootpeer-two", `"p":"1.0.0","q":"1.0.0","r":"2.0.0"`, `"n":"1.0.0"`, `"r":"1.0.0","xq":"1.0.0"`)
	// Older pnpm releases take the highest version they know, not the root's.
	ws("rootpeer-drops", `"r":"1.0.0"`, `"p":"1.0.0","r":"2.0.0"`, `"p":"1.0.0"`, "9", "10.4.0", "11.18.0", "11.28.5", "12.15.0")
}
