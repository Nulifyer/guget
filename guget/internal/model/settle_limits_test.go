package model_test

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
)

// limitAdapter is an adapter whose versions allow other packages only below a
// version, as NuGet's dependency groups do: below["auto 2.0.0"]["sub"] = "3.0.0".
type limitAdapter struct {
	fakeAdapter
	below map[string]map[string]string
}

func (a limitAdapter) UpperBounded(p ecosystem.Project, at int, to ecosystem.PublishedVersion) []string {
	return slices.Collect(maps.Keys(a.below[p.Dependencies[at].Name+" "+to.Version]))
}

func (a limitAdapter) Limits(p ecosystem.Project, at int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	var out []ecosystem.Blocker
	name := p.Dependencies[at].Name
	for i, d := range p.Dependencies {
		version := d.Resolved
		if p.Moved != nil {
			if moved := p.Moved.To(p.Manifest, d.Name); moved != "" {
				version = moved
			}
		}
		if below := a.below[d.Name+" "+version][name]; i != at && below != "" && !ecosystem.Newer(a.v, below, to.Version) {
			out = append(out, ecosystem.Blocker{Dep: i, Requested: version, Limit: name + " < " + below})
		}
	}
	return out
}

func (a limitAdapter) Blockers(p ecosystem.Project, at int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	return a.Limits(p, at, to)
}

// One update of everything leaves packages that limit one another at versions
// that work together, and nothing for a second one. Where two limit each other,
// which every third case here allows, some still leave something.
func TestSettleLeavesVersionsWithinTheirLimits(t *testing.T) {
	for seed := range uint64(3000) {
		r := rand.New(rand.NewPCG(seed, 2))
		a := limitAdapter{pastSpec(npmAdapter), map[string]map[string]string{}}
		mutual := seed%3 == 0
		names := []string{"a", "b", "c", "d"}[:2+r.IntN(3)]
		listed, at := map[string][]string{}, map[string]string{}
		for _, name := range names {
			at[name] = "1.0.0"
			for v := 1 + r.IntN(5); v >= 1; v-- {
				version := fmt.Sprintf("%d.0.0", v)
				listed[name] = append(listed[name], version)
				a.below[name+" "+version] = map[string]string{}
				for _, other := range names {
					if (other > name || mutual && other != name) && r.IntN(3) == 0 {
						a.below[name+" "+version][other] = fmt.Sprintf("%d.0.0", 2+r.IntN(5))
					}
				}
			}
		}
		// Some are installed newer, where that works.
		works := func(at map[string]string) bool {
			for _, name := range names {
				for other, below := range a.below[name+" "+at[name]] {
					if !ecosystem.Newer(a.v, below, at[other]) {
						return false
					}
				}
			}
			return true
		}
		for _, name := range names {
			next := maps.Clone(at)
			if next[name] = listed[name][r.IntN(len(listed[name]))]; works(next) {
				at = next
			}
		}
		run := func(at map[string]string) map[string]string {
			var deps []offering
			for _, name := range names {
				deps = append(deps, offer(name, at[name], listed[name]...))
			}
			p := settleProject(a, "web", deps...)
			_, s := settled(t, model.SettleRequest{EveryProject: true}, []*model.Project{p}, p)
			after := maps.Clone(at)
			for _, m := range s.Moves {
				if m.To != "" {
					after[m.Ref.Dependency().Name] = m.To
				}
			}
			return after
		}
		once := run(at)
		if !works(once) {
			t.Errorf("seed %d: %v goes to %v, with %v", seed, at, once, a.below)
		}
		if twice := run(once); !mutual && !maps.Equal(once, twice) {
			t.Errorf("seed %d: %v, then %v, then %v, with %v", seed, at, once, twice, a.below)
		}
	}
}
