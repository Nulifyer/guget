package npm

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// denoRandomScenario is a project and an edit made up from seed: packages
// that depend on each other, in circles too, with peers, optional peers,
// aliases and ranges that overlap.
func denoRandomScenario(seed uint64) lockScenario {
	r := rand.New(rand.NewPCG(seed, 29))
	chance := func(p float64) bool { return r.Float64() < p }
	count := 4 + r.IntN(12)
	names := make([]string, count)
	for i := range names {
		names[i] = string(rune('a'+i)) + "p"
		if chance(0.15) {
			names[i] = "@s/" + names[i]
		}
	}
	all := []string{"1.0.0", "1.1.0", "1.2.0", "1.2.1", "2.0.0", "2.1.0-rc.1", "2.1.0", "3.0.0"}
	pkgs := make([]fakePkg, count)
	for i, n := range names {
		pkgs[i].name = n
		vs := slices.Clone(all)
		r.Shuffle(len(vs), func(i, j int) { vs[i], vs[j] = vs[j], vs[i] })
		vs = vs[:1+r.IntN(4)]
		if !slices.ContainsFunc(vs, func(v string) bool { return !strings.Contains(v, "-") }) {
			vs = append(vs, "1.0.0")
		}
		slices.SortFunc(vs, compareVersions)
		for j, v := range vs {
			stage := 0
			if j > 0 && chance(0.4) {
				stage = 1
			}
			pkgs[i].releases = append(pkgs[i].releases, rel(v, stage))
		}
		stable := slices.IndexFunc(pkgs[i].releases, func(f fakeRelease) bool { return !strings.Contains(f.v, "-") })
		pkgs[i].releases[stable].stage = 0
	}
	// rng is a range some version of p at stage allows.
	rng := func(p fakePkg, stage int) string {
		var vs []string
		for _, f := range p.releases {
			if f.stage <= stage && !strings.Contains(f.v, "-") {
				vs = append(vs, f.v)
			}
		}
		v := vs[r.IntN(len(vs))]
		switch r.IntN(10) {
		case 0:
			return v
		case 1:
			return "~" + v
		case 2:
			return ">=" + v
		case 3:
			return "*"
		case 4:
			return v + " || " + vs[r.IntN(len(vs))]
		}
		return "^" + v
	}
	for i := range pkgs {
		for j := range pkgs[i].releases {
			f := &pkgs[i].releases[j]
			f.deps, f.opt, f.peer = map[string]string{}, map[string]string{}, map[string]string{}
			for range r.IntN(4) {
				o := r.IntN(count)
				if o == i {
					continue
				}
				n := names[o]
				switch {
				case chance(0.35):
					f.peer[n] = rng(pkgs[o], f.stage)
					if chance(0.15) {
						f.peer[n] = []string{"^9.0.0 || ^1.0.0", "^2.0.0", "<2"}[r.IntN(3)]
					}
					if chance(0.4) {
						f.peerOptional = append(f.peerOptional, n)
					}
					if chance(0.1) {
						f.deps[n] = rng(pkgs[o], f.stage)
					}
				case chance(0.1):
					f.opt[n] = rng(pkgs[o], f.stage)
				case chance(0.05):
					f.deps["alias"+n[len(n)-2:]] = "npm:" + n + "@" + rng(pkgs[o], f.stage)
				default:
					f.deps[n] = rng(pkgs[o], f.stage)
				}
			}
			slices.Sort(f.peerOptional)
			f.peerOptional = slices.Compact(f.peerOptional)
		}
	}
	deps := map[string]string{}
	for range 2 + r.IntN(5) {
		o := r.IntN(count)
		deps[names[o]] = rng(pkgs[o], 0)
	}
	file := func(deps map[string]string) map[string]string {
		data, _ := json.Marshal(deps)
		return map[string]string{"package.json": pkgJSON(`"dependencies":` + string(data))}
	}
	next := maps.Clone(deps)
	keys := slices.Sorted(maps.Keys(deps))
	switch r.IntN(6) {
	case 0: // bulk
		for _, k := range keys {
			next[k] = rng(pkgs[slices.Index(names, k)], 1)
		}
	case 1: // add
		o := r.IntN(count)
		next[names[o]] = rng(pkgs[o], 1)
	case 2: // remove
		delete(next, keys[r.IntN(len(keys))])
	case 3: // to the lowest version
		k := keys[r.IntN(len(keys))]
		next[k] = pkgs[slices.Index(names, k)].releases[0].v
	default:
		k := keys[r.IntN(len(keys))]
		p := pkgs[slices.Index(names, k)]
		next[k] = "^" + p.releases[len(p.releases)-1].v
	}
	return lockScenario{name: fmt.Sprintf("random-%04d", seed), registry: pkgs, files: file(deps), after: file(next), lockfile: "deno.lock"}
}

// denoRandomKept is how many of the random scenarios have their lockfiles
// in testdata.
const denoRandomKept = 60

// TestDenoRandomScenarios writes deno.lock for random projects as deno
// does, or leaves it to deno.
func TestDenoRandomScenarios(t *testing.T) {
	left := 0
	for seed := range uint64(denoRandomKept) {
		sc := denoRandomScenario(seed)
		golden := filepath.Join("testdata", "locks", "deno-random", sc.name)
		want, err := os.ReadFile(filepath.Join(golden, "lock1"))
		if err != nil {
			continue // deno itself failed
		}
		got, _, ok, why, err := replayLockScenario(t, golden, sc, nil)
		switch {
		case err != nil:
			t.Errorf("%s: %v", sc.name, err)
		case !ok:
			left++
			t.Logf("%s left: %s", sc.name, why)
		case got != string(want):
			t.Errorf("%s differs from deno:\n%s", sc.name, lockDiff(string(want), got))
		}
	}
	if left > denoRandomKept/10 {
		t.Errorf("%d of %d left to deno", left, denoRandomKept)
	}
}
