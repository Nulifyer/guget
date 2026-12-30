package pnpmlock

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// strictRegistry has packages whose peers a newer q does not fit: pq takes
// q 1, oq takes it as an optional peer, cq reaches pq.
var strictRegistry = []fakePackage{
	pkg("q", ver("1.0.0"), ver("2.0.0")),
	pkg("pq", fakeVersion{v: "1.0.0", peer: map[string]string{"q": "^1.0.0"}}),
	pkg("oq", fakeVersion{v: "1.0.0", peer: map[string]string{"q": "^1.0.0"}, peerOptional: []string{"q"}}),
	pkg("cq", ver("1.0.0", "pq", "^1.0.0")),
	pkg("x", ver("1.0.0"), ver("1.1.0")),
}

const strictYAML = "strictPeerDependencies: true\npackages:\n  - .\n  - packages/*\n"

// strictPeers is a scenario in which strictPeerDependencies is on.
func strictPeers(name, before, after string) scenario {
	return scenario{
		name:     "strict-" + name,
		registry: strictRegistry,
		majors:   []int{10, 11, 12},
		files:    map[string]string{"package.json": app(before), "pnpm-workspace.yaml": strictYAML},
		after:    map[string]string{"package.json": app(after)},
	}
}

func (sc scenario) with(change func(*scenario)) scenario {
	sc.files, sc.after = maps.Clone(sc.files), maps.Clone(sc.after)
	change(&sc)
	return sc
}

func init() {
	// add picks a version with pnpm add, over the manifest guget edited: a
	// pnpm that fails leaves none to read.
	add := func(name, version string) func(*scenario) {
		return func(sc *scenario) {
			sc.command = []string{"add", "-w", name + "@" + version}
			sc.picked = map[string]map[string]string{".": {name: version}}
		}
	}
	scenarios = append(scenarios,
		strictPeers("direct", `"pq":"^1.0.0","q":"^1.0.0"`, `"pq":"^1.0.0","q":"^2.0.0"`),
		strictPeers("direct-add", `"pq":"^1.0.0","q":"^1.0.0"`, `"pq":"^1.0.0","q":"^2.0.0"`).with(add("q", "2.0.0")),
		strictPeers("direct-add-single", `"pq":"^1.0.0","q":"^1.0.0"`, `"pq":"^1.0.0","q":"^2.0.0"`).with(add("q", "2.0.0")).with(func(sc *scenario) {
			sc.files["pnpm-workspace.yaml"] = "packages:\n  - .\nstrictPeerDependencies: true\n"
		}),
		strictPeers("deep", `"cq":"^1.0.0","q":"^1.0.0"`, `"cq":"^1.0.0","q":"^2.0.0"`),
		strictPeers("optional", `"oq":"^1.0.0","q":"^1.0.0"`, `"oq":"^1.0.0","q":"^2.0.0"`),
		strictPeers("met", `"pq":"^1.0.0","q":"^1.0.0","x":"1.0.0"`, `"pq":"^1.0.0","q":"^1.0.0","x":"1.1.0"`),
		// The lockfile had the mismatch before the setting.
		strictPeers("before", `"pq":"^1.0.0","q":"^2.0.0","x":"1.0.0"`, `"pq":"^1.0.0","q":"^2.0.0","x":"1.1.0"`).with(func(sc *scenario) {
			delete(sc.files, "pnpm-workspace.yaml")
			sc.after["pnpm-workspace.yaml"] = strictYAML
		}),
		// Only pnpm 10 reads it from .npmrc.
		strictPeers("npmrc", `"pq":"^1.0.0","q":"^1.0.0"`, `"pq":"^1.0.0","q":"^2.0.0"`).with(func(sc *scenario) {
			delete(sc.files, "pnpm-workspace.yaml")
			sc.files[".npmrc"] = "strict-peer-dependencies=true\n"
		}),
		// Another project has the mismatch.
		strictPeers("other-project", `"x":"1.0.0"`, `"x":"1.1.0"`).with(func(sc *scenario) {
			sc.files["pnpm-workspace.yaml"] = "packages:\n  - .\n  - packages/*\n"
			sc.after["pnpm-workspace.yaml"] = strictYAML
			sc.files["packages/y/package.json"] = `{"name":"y","version":"1.0.0","dependencies":{"pq":"^1.0.0","q":"^2.0.0"}}` + "\n"
		}),
		strictPeers("other-project-add", `"x":"1.0.0"`, `"x":"1.1.0"`).with(add("x", "1.1.0")).with(func(sc *scenario) {
			sc.files["pnpm-workspace.yaml"] = "packages:\n  - .\n  - packages/*\n"
			sc.after["pnpm-workspace.yaml"] = strictYAML
			sc.files["packages/y/package.json"] = `{"name":"y","version":"1.0.0","dependencies":{"pq":"^1.0.0","q":"^2.0.0"}}` + "\n"
			// pnpm 10 fetches the tarball here, which the fake registry lacks.
			sc.majors = []int{11, 12}
		}),
		// The peer is a workspace project, by its own version.
		strictPeers("link", `"q":"workspace:*","x":"1.0.0"`, `"pq":"^1.0.0","q":"workspace:*","x":"1.0.0"`).with(func(sc *scenario) {
			sc.files["packages/q/package.json"] = `{"name":"q","version":"2.0.0"}` + "\n"
		}),
		strictPeers("link-met", `"q":"workspace:*","x":"1.0.0"`, `"pq":"^1.0.0","q":"workspace:*","x":"1.0.0"`).with(func(sc *scenario) {
			sc.files["packages/q/package.json"] = `{"name":"q","version":"1.2.0"}` + "\n"
		}),
	)
}

// The refusal names the package and the peer.
func TestStrictPeersReason(t *testing.T) {
	sc := scenarios[slices.IndexFunc(scenarios, func(sc scenario) bool { return sc.name == "strict-direct" })]
	lock, err := os.ReadFile(filepath.Join("testdata", "scenarios", sc.name, "lock0.11.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	reg := newFakeRegistry("http://registry.test/", sc.registry...)
	_, err = Build(context.Background(), reg, input(t, lock, stage1Files(t, sc, 11), nil, 11, sc.pnpmVersion(11)))
	if err == nil || !strings.HasSuffix(err.Error(), "strictPeerDependencies is set, and pq@1.0.0 takes the peer q ^1.0.0, which is at 2.0.0") {
		t.Errorf("got %v", err)
	}
}
