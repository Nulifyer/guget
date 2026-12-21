package pnpmlock

import "slices"

// Scenarios on what pnpm takes from the registry again when it writes the
// lockfile anew (libc, deprecations), and on packages only a peer reaches.

// natRegistry is baseRegistry with nat, which has a native build for each
// libc as an optional dependency, and rl, a plain dependency with a libc.
func natRegistry(stage int, late bool) []fakePackage {
	native := func(name, libc string) fakePackage {
		v := fakeVersion{v: "1.0.0", os: []string{"linux"}, cpu: []string{"x64"}, stage: stage}
		if late {
			v.lateLibc = []string{libc}
		} else {
			v.libc = []string{libc}
		}
		return pkg(name, v)
	}
	return append(slices.Clone(baseRegistry),
		pkg("nat", fakeVersion{v: "1.0.0", opt: map[string]string{"nat-gnu": "1.0.0", "nat-musl": "1.0.0"}, stage: stage}),
		native("nat-gnu", "glibc"),
		native("nat-musl", "musl"),
		pkg("rl", fakeVersion{v: "1.0.0", libc: []string{"musl"}, stage: stage}))
}

// peerRegistry has pm only as pc's peer, whose q the lockfile keeps at the
// latest tag of stage 0, below the q r takes.
var peerRegistry = append(slices.Clone(baseRegistry),
	pkg("pc", fakeVersion{v: "1.0.0", peer: map[string]string{"pm": "^1.0.0"}}),
	pkg("pm", ver("1.0.0", "q", "^1.0.0")),
	pkg("r", ver("1.0.0", "q", "^1.1.0")),
	fakePackage{name: "q", versions: []fakeVersion{ver("1.0.0"), ver("1.1.0")}, latest: map[int]string{0: "1.0.0", 1: "1.1.0"}})

func init() {
	scenarios = append(scenarios,
		scenario{
			name:     "libc-new-optional",
			registry: natRegistry(1, false),
			files:    map[string]string{"package.json": app(`"a":"^1.0.0"`)},
			after:    map[string]string{"package.json": app(`"a":"^1.0.0","nat":"^1.0.0","rl":"^1.0.0"`)},
		},
		scenario{
			// pnpm 10 before 10.28.2 reads only abbreviated documents.
			name:     "libc-new-optional-pnpm-10.20",
			registry: natRegistry(1, false),
			files:    map[string]string{"package.json": app(`"a":"^1.0.0"`)},
			after:    map[string]string{"package.json": app(`"a":"^1.0.0","nat":"^1.0.0","rl":"^1.0.0"`)},
			majors:   []int{10},
			pnpm:     "10.20.0",
		},
		scenario{
			// The lockfile was written without libc; pnpm adds it.
			name:     "libc-late-pin",
			registry: natRegistry(0, true),
			files:    map[string]string{"package.json": app(`"a":"^1.0.0","nat":"^1.0.0"`)},
			command:  []string{"add", "a@1.2.0"},
			pins:     map[string]string{"a": "1.2.0"},
		},
		scenario{
			name:     "libc-late-add-locked",
			registry: natRegistry(0, true),
			files:    map[string]string{"package.json": app(`"a":"^1.0.0","nat":"^1.0.0"`)},
			after:    map[string]string{"package.json": app(`"a":"^1.0.0","b":"^1.1.0","nat":"^1.0.0"`)},
			// pnpm 11 does not always read libc again here.
			refused: []int{11},
		},
		scenario{
			name:     "late-deprecation-add-locked",
			registry: lateRegistry,
			files:    map[string]string{"package.json": app(`"a":"^1.0.0","zp":"^1.0.0"`)},
			after:    map[string]string{"package.json": app(`"a":"^1.0.0","zp":"^1.0.0","zt":"^1.0.0"`)},
			// pnpm 11 does not always read deprecations again here.
			// pnpm 12 reuses zt through zp and resolves it afresh as a
			// project's own.
			refused: []int{11, 12},
		},
		scenario{
			name:     "peer-reached-again",
			registry: peerRegistry,
			files:    map[string]string{"package.json": app(`"pc":"^1.0.0","r":"^1.0.0"`)},
			after:    map[string]string{"package.json": app(`"c":"^1.0.0","pc":"^1.0.0","r":"^1.0.0"`)},
			// pnpm resolves pm again, and its q moves to 1.1.0.
			refused: []int{9, 10, 11, 12},
		},
	)
}
