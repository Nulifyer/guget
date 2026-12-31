package model_test

import (
	"cmp"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/updates"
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

// boundAdapter is an adapter whose versions need others from some version up and
// allow them only below another, as NuGet's do. Like NuGet's it knows what is
// installed from the files it read, whatever an update does.
type boundAdapter struct {
	fakeAdapter
	peers map[string]map[string]string // ">=2.0.0", "<4.0.0" or ">=2.0.0 <4.0.0"
	files map[string]string            // the version of each manifest and name
}

func bounds(want string) (from, below string) {
	for _, bound := range strings.Fields(want) {
		if version, ok := strings.CutPrefix(bound, "<"); ok {
			below = version
		} else {
			from = bound
		}
	}
	return from, below
}

func (a boundAdapter) UpperBounded(p ecosystem.Project, at int, to ecosystem.PublishedVersion) []string {
	var out []string
	for other, want := range a.peers[p.Dependencies[at].Name+" "+to.Version] {
		if _, below := bounds(want); below != "" {
			out = append(out, other)
		}
	}
	return out
}

func (a boundAdapter) Limits(p ecosystem.Project, at int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	var out []ecosystem.Blocker
	name := p.Dependencies[at].Name
	for i, d := range p.Dependencies {
		version := a.files[p.Manifest+" "+d.Name]
		if p.Moved != nil {
			version = cmp.Or(p.Moved.To(p.Manifest, d.Name), version)
		}
		if _, below := bounds(a.peers[d.Name+" "+version][name]); i != at && below != "" && !ecosystem.Newer(a.v, below, to.Version) {
			out = append(out, ecosystem.Blocker{Dep: i, Requested: version, Limit: name + " <" + below})
		}
	}
	return out
}

func (a boundAdapter) Blockers(p ecosystem.Project, at int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	var out []ecosystem.Blocker
	for i, d := range p.Dependencies {
		version := a.files[p.Manifest+" "+d.Name]
		if from, _ := bounds(a.peers[p.Dependencies[at].Name+" "+to.Version][d.Name]); from != "" && !model.MeetsMinimum(a.v, version, from) {
			out = append(out, ecosystem.Blocker{Dep: i, Requested: version, Minimum: from})
		}
	}
	return append(out, a.Limits(p, at, to)...)
}

// peerShape is how entangled the workspaces of a draw are.
type peerShape struct {
	name string
	// Each has fewest to most packages, with up to majors versions, and a
	// version asks for each other package in all but skip of of cases.
	fewest, most, majors int
	skip, of             int
	// shared is set for a few projects that take some versions from one
	// catalog, in place of one project.
	shared bool
	// linked is set for shared ones of which some reference others or take
	// any stable version.
	linked bool
	// property is set for shared ones of which some give the first two
	// packages one version.
	property bool
	// limits is set for versions with needs and upper limits (boundAdapter) in
	// place of peers.
	limits bool
	// seeds are how many are drawn, a tenth under the race detector, and found
	// those that once left something for a second run, put a project past one
	// that references it or gave a false reason, or went on without end (440).
	seeds uint64
	found []uint64
}

var peerShapes = []peerShape{
	{name: "small", fewest: 2, most: 4, majors: 5, skip: 1, of: 2, seeds: 2000,
		found: []uint64{5502, 6021, 6242, 11577, 14358, 15303, 16062, 19633}},
	{name: "dense", fewest: 3, most: 4, majors: 5, skip: 1, of: 4, seeds: 1000,
		found: []uint64{378, 5216, 6625, 7204, 7560, 11185, 11863, 17507, 19309}},
	{name: "large", fewest: 5, most: 7, majors: 8, skip: 2, of: 3, seeds: 500,
		found: []uint64{1645, 2203, 4639, 7516, 8620, 9299, 9405, 9563, 9683, 11161, 12473, 13307, 16378, 16732}},
	{name: "large and dense", fewest: 4, most: 7, majors: 7, skip: 2, of: 5, seeds: 500,
		found: []uint64{6505, 13786, 22231}},
	{name: "shared", fewest: 2, most: 4, majors: 5, skip: 1, of: 2, shared: true, seeds: 1000,
		found: []uint64{1262, 2043, 2942, 3236, 3962, 4160, 4574, 5502, 5608, 6242, 7083, 7132, 21376, 54936, 56727}},
	{name: "linked", fewest: 2, most: 4, majors: 5, skip: 1, of: 2, shared: true, linked: true, seeds: 1000,
		found: []uint64{255, 414, 790, 1810, 2754, 3746, 5578, 5684, 6523, 6534, 6748, 7965, 16932, 33233, 48468, 100076, 1036381}},
	{name: "property", fewest: 2, most: 4, majors: 5, skip: 1, of: 2, shared: true, property: true, seeds: 1000,
		found: []uint64{1404, 1669, 2099, 2143, 2959, 1501725}},
	{name: "linked property", fewest: 2, most: 4, majors: 5, skip: 1, of: 2, shared: true, linked: true, property: true, seeds: 1000,
		found: []uint64{1918, 5688, 13221, 13504, 14998, 15648, 16660, 26179, 28350, 29252, 36717, 1024025}},
	{name: "limits", fewest: 2, most: 5, majors: 5, skip: 1, of: 2, limits: true, seeds: 1000,
		found: []uint64{1390, 1425, 1550, 1840, 1938}},
	{name: "limits shared", fewest: 2, most: 4, majors: 5, skip: 1, of: 2, shared: true, limits: true, seeds: 1000,
		found: []uint64{1524, 1892, 1027895, 1028969}},
	{name: "limits linked", fewest: 2, most: 4, majors: 5, skip: 1, of: 2, shared: true, linked: true, limits: true, seeds: 1000,
		found: []uint64{440, 101863, 101899, 102371, 102692, 104740, 107658, 109097, 222647, 1017872, 1018648}},
}

// randomPeers are a few packages that ask for one another, whose oldest
// versions work together.
func randomPeers(r *rand.Rand, shape peerShape) (peerAdapter, []string) {
	a := peerAdapter{pastSpec(npmAdapter), map[string]map[string]string{}, map[string][]string{}}
	names := []string{"a", "b", "c", "d", "e", "f", "g"}[:shape.fewest+r.IntN(shape.most-shape.fewest+1)]
	for _, name := range names {
		for v := 1 + r.IntN(shape.majors); v >= 1; v-- {
			a.listed[name] = append(a.listed[name], fmt.Sprintf("%d.0.0", v))
		}
		for _, version := range a.listed[name] {
			asks := map[string]string{}
			for _, other := range names {
				if other == name || r.IntN(shape.of) < shape.skip {
					continue
				}
				low := 1 + r.IntN(shape.majors)
				if version == "1.0.0" {
					low = 1
				}
				if shape.limits {
					high := low + 1 + r.IntN(shape.majors)
					asks[other] = []string{fmt.Sprintf(">=%d.0.0", low), fmt.Sprintf("<%d.0.0", high), fmt.Sprintf(">=%d.0.0 <%d.0.0", low, high)}[r.IntN(3)]
					continue
				}
				asks[other] = []string{fmt.Sprintf(">=%d.0.0", low), fmt.Sprintf("^%d.0.0", low), fmt.Sprintf("%d.0.0 - %d.0.0", low, low+1)}[r.IntN(3)]
			}
			a.peers[name+" "+version] = asks
		}
	}
	return a, names
}

// peerProject is a project of a draw: the packages it declares, and those of
// them whose version is the catalog's.
type peerProject struct {
	name       string
	names      []string
	catalog    map[string]bool
	property   bool // of a and b
	references []string
	policy     updates.Policy
}

// entry is what gives name its version in p.
func (p peerProject) entry(name string) string {
	if p.property && (name == "a" || name == "b") {
		return "property"
	}
	if p.catalog[name] {
		return "catalog " + name
	}
	return p.name + " " + name
}

func randomProjects(r *rand.Rand, shape peerShape, names []string) []peerProject {
	if !shape.shared {
		return []peerProject{{name: "web", names: names}}
	}
	var out []peerProject
	for i := range 2 + r.IntN(2) {
		p := peerProject{name: fmt.Sprint("p", i), catalog: map[string]bool{}}
		for _, name := range names {
			if r.IntN(5) > 0 {
				p.names = append(p.names, name)
				p.catalog[name] = r.IntN(2) == 0
			}
		}
		p.property = shape.property && r.IntN(2) == 0
		if shape.linked {
			for _, before := range out {
				if r.IntN(2) == 0 {
					p.references = append(p.references, "/w/"+before.name+"/manifest")
				}
			}
			if r.IntN(6) == 0 {
				p.policy = updates.Stable
			}
		}
		out = append(out, p)
	}
	return out
}

// One update of everything leaves nothing for a second one, works together,
// takes nothing down, leaves no project newer than one that references it, and
// says why each package that stays does: a need that still stands once the
// update is made, of a package at the version it then has. The projects are drawn at random, far more entangled than real ones.
// In the found ones, packages that need each other were left out because of a
// version of another one that it did not take in the end.
func TestSettleLeavesNothingForASecondRun(t *testing.T) {
	for _, shape := range peerShapes {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			for _, seed := range shape.found {
				settleTwice(t, shape, seed)
			}
			seeds := shape.seeds
			if underRace {
				seeds /= 10
			}
			for seed := range seeds {
				settleTwice(t, shape, seed)
			}
		})
	}
}

func settleTwice(t *testing.T, shape peerShape, seed uint64) {
	t.Helper()
	r := rand.New(rand.NewPCG(seed, 1))
	a, names := randomPeers(r, shape)
	drawn := randomProjects(r, shape, names)
	at := map[string]string{} // by entry
	for _, p := range drawn {
		for _, name := range p.names {
			at[p.entry(name)] = "1.0.0"
		}
	}
	var wrong []string
	run := func(at map[string]string) (map[string]string, []string) {
		var projects []*model.Project
		of := map[*model.Project]peerProject{}
		var adapter ecosystem.Adapter = a
		files := map[string]string{}
		if shape.limits {
			adapter = boundAdapter{a.fakeAdapter, a.peers, files}
		}
		for _, p := range drawn {
			var deps []offering
			for _, name := range p.names {
				files["/w/"+p.name+"/manifest "+name] = at[p.entry(name)]
				o := offer(name, at[p.entry(name)], a.listed[name]...)
				if p.entry(name) == "property" {
					o = o.from("/w/property", ecosystem.ViaProperty, "v")
				} else if p.catalog[name] {
					o = o.from("/w/catalog", ecosystem.ViaCatalog, name)
				}
				deps = append(deps, o)
			}
			project := settleProject(adapter, p.name, deps...)
			project.References, project.Policy = p.references, p.policy
			projects, of[project] = append(projects, project), p
		}
		lines, s := settled(t, model.SettleRequest{EveryProject: true}, projects, projects...)
		after := maps.Clone(at)
		for _, m := range s.Moves {
			entry := of[m.Ref.Project].entry(m.Ref.Dependency().Name)
			if m.To != "" {
				if ecosystem.Newer(a.v, at[entry], m.To) {
					wrong = append(wrong, entry+" goes down to "+m.To)
				}
				after[entry] = m.To
			}
		}
		for _, m := range s.Moves {
			own, name := of[m.Ref.Project], m.Ref.Dependency().Name
			// Projects linked by references can share a version instead.
			shares := slices.Contains(s.Linked, m.To) && slices.ContainsFunc(drawn, func(p peerProject) bool {
				return slices.Contains(p.names, name) && after[p.entry(name)] == m.To &&
					(slices.Contains(p.references, "/w/"+own.name+"/manifest") || slices.Contains(own.references, "/w/"+p.name+"/manifest"))
			})
			if m.To != m.Own && m.Why == model.WhyNothing && !shares {
				wrong = append(wrong, own.name+" "+name+" does not say WHY")
			}
			if entry := own.entry(name); m.To != after[entry] && (m.To != "" || after[entry] != at[entry]) {
				wrong = append(wrong, fmt.Sprintf("DEFINITION %s of %s moves to %s, and %s is said to move to %q", entry, m.Ref.Project.Name, after[entry], m.Ref.Dependency().Name, m.To))
			}
		}
		// Restore refuses a project newer than one that references it.
		for _, p := range drawn {
			for _, to := range drawn {
				for _, name := range p.names {
					if slices.Contains(p.references, "/w/"+to.name+"/manifest") && slices.Contains(to.names, name) && ecosystem.Newer(a.v, after[to.entry(name)], after[p.entry(name)]) {
						wrong = append(wrong, fmt.Sprintf("REFERENCE %s %s ends at %s, and %s, which references it, at %s", to.name, name, after[to.entry(name)], p.name, after[p.entry(name)]))
					}
				}
			}
		}
		entryIn := func(manifest, name string) string {
			at := slices.IndexFunc(drawn, func(p peerProject) bool { return manifest == "/w/"+p.name+"/manifest" })
			return drawn[at].entry(name)
		}
		// References reports whether manifest's project references project.
		references := func(manifest, project string) bool {
			from := drawn[slices.IndexFunc(drawn, func(p peerProject) bool { return manifest == "/w/"+p.name+"/manifest" })]
			return slices.Contains(from.references, "/w/"+project+"/manifest")
		}
		excludes := func(name, version, other, at string) bool {
			want := a.peers[name+" "+version][other]
			return want != "" && !model.MeetsMinimum(a.v, at, want)
		}
		// keeps reports whether by keeps name from version, or every version
		// of a package that must move for it, in turn, as one it needs or as
		// one that does not allow it: waiting are the packages on the way
		// there, none of which by is.
		var keeps func(own peerProject, by model.Blocker, name, version string, waiting ...string) bool
		keeps = func(own peerProject, by model.Blocker, name, version string, waiting ...string) bool {
			if excludes(by.Name, by.Requested, name, version) {
				return !slices.Contains(waiting, by.Name)
			}
			waiting = append(slices.Clip(waiting), name)
			return slices.ContainsFunc(names, func(o string) bool {
				at := after[own.entry(o)]
				if !slices.Contains(own.names, o) || slices.Contains(waiting, o) {
					return false
				}
				return slices.ContainsFunc([]func(string) bool{
					func(v string) bool { return excludes(name, version, o, v) },
					func(v string) bool { return excludes(o, v, name, version) },
				}, func(apart func(string) bool) bool {
					meet := slices.DeleteFunc(slices.Clone(a.listed[o]), func(v string) bool {
						return apart(v) || !ecosystem.Newer(a.v, v, at) || a.v.Prerelease(v) && !a.v.Prerelease(at)
					})
					return apart(at) && len(meet) > 0 && !slices.ContainsFunc(meet, func(v string) bool { return !keeps(own, by, o, v, waiting...) })
				})
			})
		}
		projectAt := func(manifest string) peerProject {
			return drawn[slices.IndexFunc(drawn, func(p peerProject) bool { return manifest == "/w/"+p.name+"/manifest" })]
		}
		for _, m := range s.Moves {
			name, own := m.Ref.Dependency().Name, of[m.Ref.Project]
			for _, by := range m.Limits {
				if at := after[own.entry(by.Name)]; by.Requested != at || !excludes(by.Name, at, name, m.Over) {
					wrong = append(wrong, fmt.Sprintf("LIMITS %s is said to be below %s for %s %s: %s, and the run leaves it at %s", name, m.Over, by.Name, by.Requested, by.Limit, at))
				}
			}
			if by := m.By; by != nil && by.Limit != "" && !(by.Asks != "" && excludes(name, by.Asks, by.Name, by.Requested) && excludes(name, by.Asks, by.Name, after[entryIn(by.Project, by.Name)]) || by.Asks == "" && slices.ContainsFunc(names, func(o string) bool {
				return (o == name || own.entry(o) == own.entry(name)) && keeps(projectAt(by.Project), *by, o, m.Own)
			})) {
				wrong = append(wrong, fmt.Sprintf("LIMIT %s is kept below %s by %s %s, which allows it: %s", name, m.Own, by.Name, by.Requested, by.Limit))
			}
			switch at := after[own.entry(name)]; {
			case m.Why == model.WhyEntry && (m.Own == "" || of[m.With.Project].entry(name) != own.entry(name)),
				m.Why == model.WhyLinked && !ecosystem.Newer(a.v, m.Own, after[of[m.Cap.By.Project].entry(name)]),
				m.Why == model.WhyShared && (m.By == nil && own.entry(m.Package) != own.entry(name) || m.By != nil && own.entry(m.By.Name) != own.entry(name)):
				wrong = append(wrong, fmt.Sprintf("REASON %s %s ends at %s and not %s because of one that does not keep it there (%v)", own.name, name, at, m.Own, m.Why))
			}
			by := m.By
			if by == nil || m.Why != model.WhyNeeds {
				continue
			}
			at := after[entryIn(by.Project, by.Name)]
			if by.Requested != at && by.Asks == "" && !by.Shares || by.Stays && !references(by.Project, own.name) || by.Minimum != "" && model.MeetsMinimum(a.v, at, by.Minimum) {
				wrong = append(wrong, "REASON "+m.Ref.Project.Name+" "+fmt.Sprintf("%s waits for %s %s to be %s%s, and the run leaves it at %s", m.Ref.Dependency().Name, by.Name, by.Requested, by.Minimum, by.Limit, at))
			}
		}
		return after, lines
	}
	once, lines := run(at)
	twice, more := run(once)
	if !maps.Equal(once, twice) {
		wrong = append(wrong, fmt.Sprintf("a second run gives %q", more))
	}
	for _, p := range drawn {
		for _, name := range p.names {
			for other, want := range a.peers[name+" "+once[p.entry(name)]] {
				if slices.Contains(p.names, other) && !model.MeetsMinimum(a.v, once[p.entry(other)], want) {
					wrong = append(wrong, p.name+": "+name+" needs "+other+" "+want)
				}
			}
		}
	}
	if len(wrong) > 0 {
		t.Errorf("seed %d: %q: %q, with peers %v in %+v", seed, lines, wrong, a.peers, drawn)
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
