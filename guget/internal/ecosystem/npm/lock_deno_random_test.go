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

// denoRandomRange is a range some version of p at stage allows.
func denoRandomRange(r *rand.Rand, p fakePkg, stage int) string {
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
	rng := func(p fakePkg, stage int) string { return denoRandomRange(r, p, stage) }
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

// denoRandomWorkspace is a workspace over the packages of the project of
// seed, and an edit of one or more of its folders.
func denoRandomWorkspace(seed uint64) lockScenario {
	pkgs := denoRandomScenario(seed).registry
	r := rand.New(rand.NewPCG(seed, 31))
	chance := func(p float64) bool { return r.Float64() < p }
	folders := []string{"", "w/b", "w/a", "w/a-b", "w/c"}[:2+r.IntN(4)]
	rootless := chance(0.2)
	type member struct {
		name, version string
		deps, dev     map[string]string
	}
	members := make([]member, len(folders))
	pick := func(stage int) (string, string) {
		p := pkgs[r.IntN(len(pkgs))]
		return p.name, denoRandomRange(r, p, stage)
	}
	for i := range members {
		m := &members[i]
		m.name, m.version, m.deps, m.dev = fmt.Sprintf("m%d", i), "1.0.0", map[string]string{}, map[string]string{}
		if i > 0 && chance(0.15) {
			// A member with the name of a published package.
			m.name, m.version = pkgs[r.IntN(len(pkgs))].name, []string{"1.1.0", "2.0.0", "3.0.0-rc.1", "0.1.0"}[r.IntN(4)]
			if slices.ContainsFunc(members[:i], func(o member) bool { return o.name == m.name }) {
				m.name = fmt.Sprintf("m%d", i)
			}
		}
		for range r.IntN(4) {
			n, rng := pick(0)
			if chance(0.3) {
				m.dev[n] = rng
			} else {
				m.deps[n] = rng
			}
		}
		if i > 1 && chance(0.2) && strings.HasPrefix(members[1].name, "m") {
			m.deps[members[1].name] = []string{"workspace:*", "^1.0.0"}[r.IntN(2)]
		}
	}
	files := func() map[string]string {
		out := map[string]string{}
		for i, folder := range folders {
			if i == 0 && rootless {
				continue
			}
			doc := map[string]any{"name": members[i].name, "version": members[i].version, "dependencies": members[i].deps, "devDependencies": members[i].dev}
			if i == 0 && seed%2 == 0 {
				doc["workspaces"] = []string{"w/*"}
			}
			data, _ := json.Marshal(doc)
			out[filepath.ToSlash(filepath.Join(folder, "package.json"))] = string(data) + "\n"
		}
		return out
	}
	before := files()
	if rootless || seed%2 == 1 {
		config := map[string]any{"workspace": []string{"w/*"}}
		if chance(0.5) {
			config["workspace"] = map[string]any{"members": folders[1:]}
		}
		before["deno.json"] = denoRandomConfig(r, config, pkgs)
	}
	for _, folder := range folders[1:] {
		if chance(0.25) {
			before[folder+"/deno.json"] = denoRandomConfig(r, map[string]any{}, pkgs)
		}
	}
	for i := range members {
		if i == 0 && rootless || i != int(seed)%len(members) && !chance(0.3) {
			continue
		}
		deps := members[i].deps
		for _, k := range slices.Sorted(maps.Keys(deps)) {
			at := slices.IndexFunc(pkgs, func(p fakePkg) bool { return p.name == k })
			switch {
			case at < 0:
			case chance(0.15):
				delete(deps, k)
			case chance(0.7):
				deps[k] = denoRandomRange(r, pkgs[at], 1)
			}
		}
		if chance(0.4) {
			n, rng := pick(1)
			deps[n] = rng
		}
	}
	after := files()
	maps.DeleteFunc(after, func(name, text string) bool { return before[name] == text })
	return lockScenario{name: fmt.Sprintf("workspace-%04d", seed), registry: pkgs, files: before, after: after, lockfile: "deno.lock"}
}

func denoRandomConfig(r *rand.Rand, config map[string]any, pkgs []fakePkg) string {
	imports := map[string]string{}
	for i := range r.IntN(3) {
		p := pkgs[r.IntN(len(pkgs))]
		rng := denoRandomRange(r, p, 0)
		if strings.ContainsAny(rng, " >") {
			rng = "1"
		}
		imports[fmt.Sprintf("i%d", i)] = "npm:" + p.name + "@" + rng
	}
	config["imports"] = imports
	data, _ := json.Marshal(config)
	return string(data) + "\n"
}

// denoRandomKept is how many of each kind of random scenario have their lockfiles
// in testdata.
const denoRandomKept = 60

// TestDenoRandomScenarios writes deno.lock for random projects as deno
// does, or leaves it to deno.
func TestDenoRandomScenarios(t *testing.T) {
	left := 0
	var scs []lockScenario
	for seed := range uint64(denoRandomKept) {
		scs = append(scs, denoRandomScenario(seed), denoRandomWorkspace(seed))
	}
	for _, sc := range scs {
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
	if left > len(scs)/10 {
		t.Errorf("%d of %d left to deno", left, len(scs))
	}
}
