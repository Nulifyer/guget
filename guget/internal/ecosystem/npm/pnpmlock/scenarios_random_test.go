package pnpmlock

import (
	"fmt"
	"math/rand"
	"sort"
	"strings"
)

// randomScenarios are seeded random graphs: packages with a few versions
// each, some published at stage 1, depending on later packages with mixed
// ranges; the change pins one direct dependency or adds one.
func randomScenarios() []scenario {
	// Seeds where a name pnpm resolved afresh in one branch is met in
	// another, so the outcome depends on which fetch returns first. pnpm 11
	// keeps the locked version in both.
	racy := map[int]bool{4: true}
	// Seeds where a new package needs one the lockfile has, whose own
	// dependency pnpm 12 resolves again.
	again := map[int]bool{20: true}
	// Seeds where a project now names a version below the one locked
	// under another package, which pnpm 12 may keep.
	keepsHigher := map[int]bool{29: true, 34: true, 37: true}
	var out []scenario
	ranges := []string{"^1.0.0", "^1.1.0", "~1.0.0", "~1.1.0", "1.0.0", ">=1.0.0", "*", "^2.0.0", "1.x || 2.x"}
	for seed := 1; seed <= 48; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		n := 7 + r.Intn(4)
		names := make([]string, n)
		for i := range names {
			names[i] = fmt.Sprintf("p%d", i)
		}
		var reg []fakePackage
		for i, name := range names {
			var versions []fakeVersion
			for _, v := range []string{"1.0.0", "1.1.0", "1.2.0", "2.0.0", "2.1.0"} {
				fv := fakeVersion{v: v}
				if v == "1.2.0" || v == "2.1.0" {
					fv.stage = 1
				}
				for j := i + 1; j < n; j++ {
					if r.Intn(4) == 0 {
						if fv.deps == nil {
							fv.deps = map[string]string{}
						}
						fv.deps[names[j]] = ranges[r.Intn(len(ranges))]
					}
				}
				versions = append(versions, fv)
			}
			reg = append(reg, pkg(name, versions...))
		}
		var direct []string
		for _, name := range names[:n/2] {
			if r.Intn(3) != 0 {
				direct = append(direct, name)
			}
		}
		if len(direct) == 0 {
			direct = []string{names[0]}
		}
		deps := func(extra map[string]string) string {
			m := map[string]string{}
			for _, d := range direct {
				m[d] = "^1.0.0"
			}
			for k, v := range extra {
				if v == "" {
					delete(m, k)
				} else {
					m[k] = v
				}
			}
			keys := make([]string, 0, len(m))
			for k := range m {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var parts []string
			for _, k := range keys {
				parts = append(parts, fmt.Sprintf("%q:%q", k, m[k]))
			}
			return strings.Join(parts, ",")
		}
		sc := scenario{
			name:     fmt.Sprintf("random-%02d", seed),
			registry: reg,
			files:    map[string]string{"package.json": app(deps(nil))},
		}
		switch r.Intn(3) {
		case 0: // pin a direct dependency inside its range
			d := direct[r.Intn(len(direct))]
			sc.command = []string{"add", d + "@1.2.0"}
			sc.pins = map[string]string{d: "1.2.0"}
		case 1: // past its range
			d := direct[r.Intn(len(direct))]
			sc.after = map[string]string{"package.json": app(deps(map[string]string{d: "^2.1.0"}))}
			sc.pins = map[string]string{d: "2.1.0"}
		default: // add a package already in the graph or not
			d := names[n/2+r.Intn(n-n/2)]
			sc.command = []string{"add", d + "@1.2.0"}
			sc.pins = map[string]string{d: "1.2.0"}
		}
		if racy[seed] {
			sc.refused = []int{9, 10, 12}
		}
		if keepsHigher[seed] || again[seed] {
			sc.refused = []int{12}
		}
		out = append(out, sc)
	}
	return out
}
