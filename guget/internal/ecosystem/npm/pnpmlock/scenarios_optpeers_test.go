package pnpmlock

// optionalRegistry has packages that take ox as an optional peer (op, oq,
// om, and rp from 2.0.0 on, which required it before) and packages that depend
// on it (dx, dz, dw). oy is an optional peer with a dependency, oz one with
// a peer of its own.
var optionalRegistry = []fakePackage{
	pkg("ox", ver("1.0.0"), ver("1.1.0"), ver("1.2.0"), ver("1.3.0").at(1), ver("2.0.0")),
	pkg("oy", ver("1.0.0", "n", "^1.0.0"), ver("2.0.0", "n", "^2.0.0")),
	pkg("oz", fakeVersion{v: "1.0.0", peer: map[string]string{"n": "^1.0.0"}}),
	pkg("n", ver("1.0.0"), ver("1.1.0"), ver("2.0.0")),
	optPeer("op", "1.0.0", "ox", "^1.0.0", "1.5.0", "ox", "^1.0.0 || ^2.0.0", "2.0.0", "ox", "^2.0.0"),
	optPeer("oq", "1.0.0", "ox", "~1.1.0"),
	optPeer("opy", "1.0.0", "oy", "^1.0.0", "2.0.0", "oy", "^1.0.0 || ^2.0.0"),
	optPeer("opz", "1.0.0", "oz", "^1.0.0"),
	pkg("rp", fakeVersion{v: "1.0.0", peer: map[string]string{"ox": "^1.0.0"}},
		fakeVersion{v: "2.0.0", peer: map[string]string{"ox": "^1.0.0 || ^2.0.0"}, peerOptional: []string{"ox"}},
		fakeVersion{v: "3.0.0", peer: map[string]string{"ox": "^2.0.0"}, peerOptional: []string{"ox"}}),
	// om names ox in peerDependenciesMeta alone.
	pkg("om", fakeVersion{v: "1.0.0", peerOptional: []string{"ox"}}, fakeVersion{v: "2.0.0", peerOptional: []string{"ox"}}),
	pkg("wop", ver("1.0.0", "op", "^1.0.0")),
	pkg("dx", ver("1.0.0", "ox", "~1.2.0"), ver("2.0.0", "ox", "^2.0.0")),
	pkg("dz", ver("1.0.0", "ox", "1.0.0"), ver("1.1.0", "ox", "1.1.0")),
	pkg("dw", ver("1.0.0", "ox", "^1.3.0").at(1)),
	pkg("dy", ver("1.0.0", "oy", "^1.0.0"), ver("2.0.0", "oy", "^2.0.0")),
	pkg("doz", ver("1.0.0", "oz", "^1.0.0")),
	// bo and bl have op and an ox for it.
	pkg("bo", ver("1.0.0", "op", "1.0.0", "ox", "2.0.0")),
	pkg("bl", ver("1.0.0", "op", "1.0.0", "ox", "1.1.0")),
	pkg("host", ver("1.0.0", "ox", "~1.1.0")),
	// two asks for ox, optional from 2.0.0 on, and then for n too.
	pkg("two", fakeVersion{v: "1.0.0", peer: map[string]string{"ox": "^1.0.0"}},
		fakeVersion{v: "2.0.0", peer: map[string]string{"ox": "^1.0.0", "n": "^2.0.0"}, peerOptional: []string{"ox"}}),
	pkg("rq", fakeVersion{v: "1.0.0", peer: map[string]string{"host": "^1.0.0"}}),
}

// optPeer is a package with one optional peer in each version.
func optPeer(name string, versions ...string) fakePackage {
	var out []fakeVersion
	for i := 0; i < len(versions); i += 3 {
		out = append(out, fakeVersion{v: versions[i], peer: map[string]string{versions[i+1]: versions[i+2]}, peerOptional: []string{versions[i+1]}})
	}
	return pkg(name, out...)
}

func init() {
	add := func(name, before, after string) {
		scenarios = append(scenarios, scenario{name: "optpeer-" + name, registry: optionalRegistry,
			files: map[string]string{"package.json": app(before)}, after: map[string]string{"package.json": app(after)}})
	}
	add("required-before", `"rp":"1.0.0"`, `"rp":"2.0.0"`)
	add("required-before-out", `"rp":"1.0.0"`, `"rp":"3.0.0"`)
	add("required-before-provided", `"dx":"1.0.0","rp":"1.0.0"`, `"dx":"2.0.0","rp":"2.0.0"`)
	add("provider-leaves-range", `"dx":"1.0.0","op":"1.0.0"`, `"dx":"2.0.0","op":"1.0.0"`)
	add("both-move", `"dx":"1.0.0","op":"1.0.0"`, `"dx":"2.0.0","op":"1.5.0"`)
	add("range-moves-out", `"dx":"1.0.0","op":"1.0.0"`, `"dx":"1.0.0","op":"2.0.0"`)
	add("provider-new", `"op":"1.0.0"`, `"dx":"1.0.0","op":"1.0.0"`)
	add("provider-new-out", `"op":"1.0.0"`, `"dx":"2.0.0","op":"1.0.0"`)
	add("provider-gone", `"dx":"1.0.0","op":"1.0.0"`, `"op":"1.0.0"`)
	add("taker-new", `"dx":"1.0.0"`, `"dx":"1.0.0","op":"1.0.0"`)
	add("taker-new-out", `"dx":"2.0.0"`, `"dx":"2.0.0","op":"1.0.0"`)
	add("taker-new-nested", `"dx":"1.0.0"`, `"dx":"1.0.0","wop":"1.0.0"`)
	add("two-ranges", `"dx":"1.0.0","op":"1.0.0"`, `"dx":"1.0.0","op":"1.0.0","oq":"1.0.0"`)
	add("two-ranges-fit", `"dz":"1.1.0","op":"1.0.0"`, `"dz":"1.1.0","op":"1.0.0","oq":"1.0.0"`)
	add("two-versions", `"dx":"1.0.0","op":"1.0.0"`, `"dx":"1.0.0","dz":"1.0.0","op":"1.0.0"`)
	add("two-versions-low-first", `"dz":"1.0.0","op":"1.0.0"`, `"dx":"1.0.0","dz":"1.0.0","op":"1.0.0"`)
	add("newer-resolved", `"dx":"1.0.0","op":"1.0.0"`, `"dw":"1.0.0","dx":"1.0.0","op":"1.0.0"`)
	add("newer-resolved-instead", `"dx":"1.0.0","op":"1.0.0"`, `"dw":"1.0.0","op":"1.0.0"`)
	add("from-hoisted", `"n":"1.0.0"`, `"n":"1.0.0","op":"1.0.0","rq":"1.0.0"`)
	add("from-hoisted-kept", `"n":"1.0.0","rq":"1.0.0"`, `"n":"1.0.0","op":"1.0.0","rq":"1.0.0"`)
	add("with-dependency", `"dy":"1.0.0"`, `"dy":"1.0.0","opy":"1.0.0"`)
	add("with-dependency-moves", `"dy":"1.0.0","opy":"1.0.0"`, `"dy":"2.0.0","opy":"2.0.0"`)
	add("with-dependency-gone", `"dy":"1.0.0","opy":"1.0.0"`, `"opy":"2.0.0"`)
	add("with-peer", `"doz":"1.0.0","n":"1.0.0"`, `"doz":"1.0.0","n":"1.0.0","opz":"1.0.0"`)
	add("becomes-direct", `"dx":"1.0.0","op":"1.0.0"`, `"dx":"1.0.0","op":"1.0.0","ox":"1.1.0"`)
	add("was-direct", `"op":"1.0.0","ox":"1.1.0"`, `"op":"1.0.0"`)
	add("was-direct-provided", `"dx":"1.0.0","op":"1.0.0","ox":"1.1.0"`, `"dx":"1.0.0","op":"1.0.0"`)
	add("two-takers", `"dx":"1.0.0","op":"1.0.0","rp":"1.0.0"`, `"dx":"2.0.0","op":"1.5.0","rp":"2.0.0"`)

	add("meta-taker-new", `"dx":"1.0.0"`, `"dx":"1.0.0","om":"1.0.0"`)
	add("meta-provider-gone", `"dx":"1.0.0","om":"1.0.0"`, `"om":"2.0.0"`)
	add("meta-provider-moves", `"dx":"1.0.0","om":"1.0.0"`, `"dx":"2.0.0","om":"1.0.0"`)
	add("meta-was-direct", `"om":"1.0.0","ox":"1.1.0"`, `"om":"1.0.0"`)
	add("meta-and-range", `"dx":"1.0.0","om":"1.0.0"`, `"dx":"1.0.0","om":"1.0.0","op":"1.0.0"`)

	add("one-required-one-kept", `"two":"1.0.0"`, `"two":"2.0.0"`)
	add("from-below", `"bl":"1.0.0"`, `"bl":"1.0.0","op":"2.0.0"`)
	add("from-below-or-range", `"bl":"1.0.0","dx":"2.0.0"`, `"bl":"1.0.0","dx":"2.0.0","op":"1.5.0"`)

	ws := func(name, rootBefore, rootAfter, mBefore, mAfter string) {
		member := func(deps string) string {
			return `{"name":"m","version":"1.0.0","dependencies":{` + deps + `}}` + "\n"
		}
		scenarios = append(scenarios, scenario{name: "optpeer-ws-" + name, registry: optionalRegistry,
			files: map[string]string{"package.json": app(rootBefore), "pnpm-workspace.yaml": "packages:\n  - packages/*\n", "packages/m/package.json": member(mBefore)},
			after: map[string]string{"package.json": app(rootAfter), "packages/m/package.json": member(mAfter)}})
	}
	ws("provider-elsewhere", `"dx":"1.0.0"`, `"dx":"1.0.0"`, `"n":"1.0.0"`, `"n":"1.0.0","op":"1.0.0"`)
	ws("provider-moves-elsewhere", `"dx":"1.0.0"`, `"dx":"2.0.0"`, `"op":"1.0.0"`, `"op":"1.5.0"`)
	ws("spec-elsewhere", `"op":"1.0.0"`, `"op":"1.0.0"`, `"n":"1.0.0"`, `"n":"1.0.0","ox":"1.1.0"`)
	ws("both-take", `"dx":"1.0.0","op":"1.0.0"`, `"dx":"2.0.0","op":"1.5.0"`, `"op":"1.0.0"`, `"op":"1.5.0"`)
	// The root's op has m's ox only while bo's op, which is the same, does.
	ws("same-elsewhere-gone", `"op":"1.0.0"`, `"op":"1.0.0"`, `"bo":"1.0.0"`, `"dx":"2.0.0"`)
	ws("required-before", `"rp":"1.0.0"`, `"rp":"2.0.0"`, `"rp":"1.0.0"`, `"rp":"2.0.0"`)

	refused := map[string][]int{
		// The lockfile has another version for a taker that stays.
		"optpeer-two-ranges": {9, 10, 11, 12},
		// Two versions fit.
		"optpeer-two-versions":           {11, 12},
		"optpeer-two-versions-low-first": {9, 10, 11, 12},
		"optpeer-newer-resolved":         {9, 10, 11, 12},
		// Another version may fit better.
		"optpeer-from-below":          {11, 12},
		"optpeer-from-below-or-range": {11, 12},
		"optpeer-ws-both-take":        {9, 10, 11, 12},
	}
	for i := range scenarios {
		if m, ok := refused[scenarios[i].name]; ok {
			scenarios[i].refused = m
		}
		if scenarios[i].name == "optpeer-ws-same-elsewhere-gone" {
			// Later ones do not make the two the same.
			scenarios[i].majors = []int{9, 10}
		}
	}
}
