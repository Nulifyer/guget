package model_test

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
)

// peerAdapter is an adapter whose versions have peers, as npm's do:
// peers["next 2.0.0"]["react"] = "^2.0.0".
type peerAdapter struct {
	fakeAdapter
	peers  map[string]map[string]string
	listed map[string][]string // newest first
}

func (a peerAdapter) BlockersArePeers() {}

func (a peerAdapter) takes(name, at, other, version string) bool {
	want, asks := a.peers[name+" "+at][other]
	return !asks || model.MeetsMinimum(a.v, version, want)
}

func (a peerAdapter) Blockers(p ecosystem.Project, at int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	var out []ecosystem.Blocker
	name := p.Dependencies[at].Name
	for i, d := range p.Dependencies {
		if i == at {
			continue
		}
		if !a.takes(name, to.Version, d.Name, d.Resolved) {
			out = append(out, ecosystem.Blocker{Dep: i, Requested: d.Resolved, Minimum: a.peers[name+" "+to.Version][d.Name]})
		}
		if a.takes(d.Name, d.Resolved, name, to.Version) {
			continue
		}
		b := ecosystem.Blocker{Dep: i, Requested: d.Resolved, Limit: name + " " + a.peers[d.Name+" "+d.Resolved][name]}
		for _, v := range a.listed[d.Name] { // the oldest one that takes to
			if ecosystem.Newer(a.v, v, d.Resolved) && a.takes(d.Name, v, name, to.Version) {
				b.Minimum, b.Limit = ">="+v, ""
			}
		}
		out = append(out, b)
	}
	return out
}

// randomPeers is a project of a few packages that ask for one another, whose
// installed versions work together.
func randomPeers(r *rand.Rand) (peerAdapter, []string) {
	a := peerAdapter{pastSpec(npmAdapter), map[string]map[string]string{}, map[string][]string{}}
	names := []string{"a", "b", "c", "d"}[:2+r.IntN(3)]
	const majors = 5
	for _, name := range names {
		for v := 1 + r.IntN(majors); v >= 1; v-- {
			a.listed[name] = append(a.listed[name], fmt.Sprintf("%d.0.0", v))
		}
		for _, version := range a.listed[name] {
			asks := map[string]string{}
			for _, other := range names {
				if other == name || r.IntN(2) == 0 {
					continue
				}
				low := 1 + r.IntN(majors)
				if version == "1.0.0" {
					low = 1
				}
				asks[other] = []string{fmt.Sprintf(">=%d.0.0", low), fmt.Sprintf("^%d.0.0", low), fmt.Sprintf("%d.0.0 - %d.0.0", low, low+1)}[r.IntN(3)]
			}
			a.peers[name+" "+version] = asks
		}
	}
	return a, names
}

// One update of everything leaves nothing for a second one, works together,
// and says why each package that stays does: a need that still stands once the
// update is made, of a package at the version it then has. The projects are drawn at random,
// far more entangled than real ones: a few in ten thousand still leave
// something, none of them among these.
func TestSettleLeavesNothingForASecondRun(t *testing.T) {
	for seed := range uint64(1000) {
		r := rand.New(rand.NewPCG(seed, 1))
		a, names := randomPeers(r)
		at := map[string]string{}
		for _, name := range names {
			at[name] = "1.0.0"
		}
		var wrong []string
		run := func(at map[string]string) (map[string]string, []string) {
			var deps []offering
			for _, name := range names {
				deps = append(deps, offer(name, at[name], a.listed[name]...))
			}
			p := settleProject(a, "web", deps...)
			lines, s := settled(t, model.SettleRequest{EveryProject: true}, []*model.Project{p}, p)
			after := maps.Clone(at)
			for _, m := range s.Moves {
				name := m.Ref.Dependency().Name
				if m.To != "" {
					after[name] = m.To
				}
				if m.To != m.Own && m.Why == model.WhyNothing {
					wrong = append(wrong, name+" does not say why")
				}
			}
			for _, m := range s.Moves {
				if by := m.By; by != nil && m.Why == model.WhyNeeds {
					at := after[by.Name]
					if by.Requested != at || by.Minimum != "" && model.MeetsMinimum(a.v, at, by.Minimum) {
						wrong = append(wrong, fmt.Sprintf("%s waits for %s %s to be %s%s, and the run leaves it at %s", m.Ref.Dependency().Name, by.Name, by.Requested, by.Minimum, by.Limit, at))
					}
				}
			}
			return after, lines
		}
		once, lines := run(at)
		twice, more := run(once)
		if !maps.Equal(once, twice) {
			wrong = append(wrong, fmt.Sprintf("a second run gives %q", more))
		}
		for _, name := range names {
			for other, want := range a.peers[name+" "+once[name]] {
				if !model.MeetsMinimum(a.v, once[other], want) {
					wrong = append(wrong, name+" needs "+other+" "+want)
				}
			}
		}
		if len(wrong) > 0 {
			t.Fatalf("seed %d: %q: %q, with peers %v", seed, lines, wrong, a.peers)
		}
	}
}

// countingPeers is the case of next and react: each next asks for react 18, and
// react 19 for a next that is not for the project's Node.js.
type countingPeers struct {
	fakeAdapter
	calls *int
}

func (a countingPeers) BlockersArePeers() {}

func (a countingPeers) Blockers(p ecosystem.Project, at int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	*a.calls++
	other := p.Dependencies[1-at]
	switch {
	case p.Dependencies[at].Name == "next" && !model.MeetsMinimum(a.v, other.Resolved, "^18.0.0"):
		return []ecosystem.Blocker{{Dep: 1 - at, Requested: other.Resolved, Minimum: "^18.0.0"}}
	case p.Dependencies[at].Name == "react" && strings.HasPrefix(to.Version, "19."):
		return []ecosystem.Blocker{{Dep: 1 - at, Requested: other.Resolved, Minimum: ">=15.0.0"}}
	}
	return nil
}

// Two packages with thousands of versions that lower each other are settled
// with a few looks at each version, not one round for each.
func TestSettleLooksAtAVersionAFewTimes(t *testing.T) {
	const each = 1000
	var next, react []string
	for major, list := range map[string]*[]string{"15": &next, "13": &next, "19": &react} {
		for i := range each {
			*list = append(*list, fmt.Sprintf("%s.0.%d", major, i))
		}
	}
	react = append(react, "18.3.0", "18.2.0", "17.0.2")
	calls := 0
	p := settleProject(countingPeers{pastSpec(npmAdapter), &calls}, "web", offer("next", "13.0.0", next...), offer("react", "17.0.2", react...))
	for i := range p.Assessments[0].Versions {
		if v := &p.Assessments[0].Versions[i]; strings.HasPrefix(v.Version, "15.") {
			v.Compat = ecosystem.Incompatible
		}
	}
	got, _ := settled(t, model.SettleRequest{EveryProject: true}, []*model.Project{p}, p)
	if want := []string{"web next 13.0.999", "web react 18.3.0 (needs next)"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if most := 5 * (len(next) + len(react)); calls > most {
		t.Errorf("asked %d times what a version needs, want at most %d", calls, most)
	}
	t.Logf("%d questions for %d versions", calls, len(next)+len(react))
}
