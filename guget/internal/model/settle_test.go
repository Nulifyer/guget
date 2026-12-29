package model_test

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/updates"
)

// needingAdapter is an adapter whose versions need other packages:
// "plugin 2.0.0" needs[...] = "host >=2.0.0".
type needingAdapter struct {
	fakeAdapter
	needs map[string]string
}

func (a needingAdapter) Blockers(p ecosystem.Project, at int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	name, minimum, ok := strings.Cut(a.needs[p.Dependencies[at].Name+" "+to.Version], " ")
	if !ok {
		return nil
	}
	for i, d := range p.Dependencies {
		if d.Name == name && !model.MeetsMinimum(a.v, d.Resolved, minimum) {
			return []ecosystem.Blocker{{Dep: i, Requested: d.Resolved, Minimum: minimum}}
		}
	}
	return nil
}

func (a needingAdapter) BlockersArePeers() {}

// pastSpec is a whose updates rewrite the spec, as those of real adapters do.
func pastSpec(a fakeAdapter) fakeAdapter {
	a.info.UpdatePastSpec = true
	return a
}

// offering is d with the versions its registry has.
type offering struct {
	d        ecosystem.Dependency
	versions []string
	err      string
	// unanswered is what one source said while another answered.
	unanswered string
}

func offer(name, at string, versions ...string) offering {
	return offering{d: dep(name, at, at, npmjs), versions: versions}
}

func (o offering) with(change func(*ecosystem.Dependency)) offering {
	change(&o.d)
	return o
}

func (o offering) from(owner string, via ecosystem.Via, ref string) offering {
	return o.with(func(d *ecosystem.Dependency) { d.VersionOwner, d.Via, d.VersionRef = owner, via, ref })
}

func settleProject(a ecosystem.Adapter, name string, deps ...offering) *model.Project {
	p := &model.Project{Project: ecosystem.Project{Ecosystem: a.ID(), Name: name, Manifest: "/w/" + name + "/manifest"}, Adapter: a}
	for _, o := range deps {
		if o.d.VersionOwner == "" {
			o.d.VersionOwner = p.Manifest
		}
		p.Dependencies = append(p.Dependencies, o.d)
		assessed := ecosystem.Assessment{Err: o.err, Versions: versions(a.Versioning(), o.versions...)}
		if o.unanswered != "" {
			assessed.Unanswered = []ecosystem.SourceProblem{{Source: "https://corp.example/", Err: o.unanswered}}
		}
		p.Assessments = append(p.Assessments, assessed)
	}
	return p
}

// settled are the moves of scope's declarations, sorted: "one a 2.0.0", or
// "one a stays (pinned)".
func settled(t *testing.T, req model.SettleRequest, projects []*model.Project, scope ...*model.Project) ([]string, model.Settlement) {
	t.Helper()
	at := map[string]int{}
	for _, p := range scope {
		for i, d := range p.Dependencies {
			key := model.PackageKey(p.Ecosystem, d.Name)
			if _, seen := at[key]; !seen {
				at[key], req.Packages = len(req.Packages), append(req.Packages, nil)
			}
			req.Packages[at[key]] = append(req.Packages[at[key]], model.Ref{Project: p, Dep: i})
		}
	}
	s := model.Settle(&model.Workspace{Projects: projects}, req)
	out := moveLines(s)
	slices.Sort(out)
	return out, s
}

// moveLines are the moves of s as settled has them, in order.
func moveLines(s model.Settlement) []string {
	whys := map[model.Why]string{model.WhyNothing: "", model.WhyLoading: "loading", model.WhyUnanswered: "unanswered", model.WhyReadOnly: "read-only",
		model.WhyPinned: "pinned", model.WhyHeld: "held", model.WhyLinked: "linked"}
	var out []string
	for _, m := range s.Moves {
		line := m.Ref.Project.Name + " " + m.Ref.Dependency().Name + " "
		if m.To == "" {
			line += "stays"
		}
		line += m.To
		why := whys[m.Why]
		switch m.Why {
		case model.WhyEntry:
			why = "entry of " + m.With.Project.Name
		case model.WhyShared:
			why = "shared with " + m.Package
			if m.By != nil {
				why = "shared with " + m.By.Name
			}
		case model.WhyNeeds:
			why = "needs " + m.By.Name
		}
		if why != "" {
			line += " (" + why + ")"
		}
		out = append(out, line)
	}
	return out
}

func TestSettle(t *testing.T) {
	pinned := func(d *ecosystem.Dependency) { d.Pinned = true }
	held := func(d *ecosystem.Dependency) { d.Held, d.Spec, d.EffectiveSpec = true, "~"+d.Resolved, "~"+d.Resolved }
	bounded := func(d *ecosystem.Dependency) {
		d.Held, d.Spec, d.EffectiveSpec = true, "[1.0.0,2.0.0)", "[1.0.0,2.0.0)"
	}
	readOnly := func(d *ecosystem.Dependency) { d.Edit = ecosystem.EditSupport{Reason: "a script sets it"} }
	npmAdapter, cargoAdapter := pastSpec(npmAdapter), pastSpec(cargoAdapter)
	const catalog, property, root = "/w/catalog", "/w/pom.xml", "/w/root/manifest"
	peers := needingAdapter{npmAdapter, map[string]string{"plugin 1.5.0": "host >=1.0.0", "plugin 2.0.0": "host >=2.0.0"}}
	failing := offer("a", "1.0.0")
	failing.err = "connection refused"
	member := func(name string, versions ...string) *model.Project {
		return settleProject(cargoAdapter, name, offer("a", "1.0.0", versions...).from(root, ecosystem.ViaWorkspace, "a"))
	}
	workspace := settleProject(cargoAdapter, "root", offer("a", "1.0.0", "3.0.0", "2.0.0", "1.0.0").with(func(d *ecosystem.Dependency) {
		d.Role, d.VersionOwner = ecosystem.RoleManaged, root
	}))
	for _, tc := range []struct {
		name     string
		projects []*model.Project
		// scope is how many of projects, from the first, are in scope; 0 all.
		scope   int
		pins    bool
		policy  updates.Policy
		want    []string
		outside []string
	}{
		{name: "each project its own", projects: []*model.Project{
			settleProject(npmAdapter, "one", offer("a", "1.0.0", "3.0.0", "2.0.0", "1.0.0")), settleProject(npmAdapter, "two", offer("a", "1.0.0", "3.0.0~x", "2.0.0", "1.0.0"))},
			want: []string{"one a 3.0.0", "two a 2.0.0"}},
		{name: "no version in common", projects: []*model.Project{
			settleProject(npmAdapter, "one", offer("a", "1.0.0", "2.0.0", "1.0.0")), settleProject(npmAdapter, "two", offer("a", "4.0.0", "5.0.0", "4.0.0"))},
			want: []string{"one a 2.0.0", "two a 5.0.0"}},
		{name: "pin, hold, read-only", projects: []*model.Project{settleProject(npmAdapter, "one",
			offer("a", "1.0.0", "2.0.0", "1.0.0").with(pinned), offer("b", "1.0.0", "2.0.0", "1.0.0").with(held), offer("c", "1.0.0", "2.0.0", "1.0.5", "1.0.0").with(held),
			offer("d", "1.0.0", "2.0.0", "1.0.0").with(readOnly), offer("e", "1.0.0", "1.0.0"))},
			want: []string{"one a stays (pinned)", "one b stays (held)", "one c 1.0.5", "one d stays (read-only)", "one e stays"}},
		{name: "pins too", pins: true, projects: []*model.Project{settleProject(npmAdapter, "one",
			offer("a", "1.0.0", "2.0.0", "1.0.0").with(pinned), offer("b", "1.0.0", "2.0.0", "1.0.0").with(held), offer("c", "1.0.0", "2.0.0", "1.0.5", "1.0.0").with(held))},
			want: []string{"one a 2.0.0", "one b 2.0.0", "one c 2.0.0"}},
		{name: "pins too, a hold with no form past it", pins: true, projects: []*model.Project{
			settleProject(nugetAdapter, "one", offer("a", "1.0.0", "2.0.0", "1.0.5", "1.0.0").with(bounded), offer("b", "1.0.0", "2.0.0", "1.0.0").with(bounded)),
			settleProject(nugetAdapter, "two", offer("a", "1.0.0", "2.0.0", "1.0.5", "1.0.0"), offer("b", "1.0.0", "2.0.0", "1.0.0"))},
			want: []string{"one a 1.0.5", "one b stays (held)", "two a 2.0.0", "two b 2.0.0"}},
		{name: "read-only in one project", projects: []*model.Project{
			settleProject(npmAdapter, "one", offer("a", "1.0.0", "2.0.0", "1.0.0").with(readOnly)), settleProject(npmAdapter, "two", offer("a", "1.0.0", "2.0.0", "1.0.0"))},
			want: []string{"one a stays (read-only)", "two a 2.0.0"}},
		{name: "no answer in one project", projects: []*model.Project{
			settleProject(npmAdapter, "one", offer("a", "1.0.0", "2.0.0", "1.0.0"), offer("b", "1.0.0", "2.0.0", "1.0.0")), settleProject(npmAdapter, "two", failing)},
			want: []string{"one a stays (unanswered)", "one b 2.0.0", "two a stays (unanswered)"}},
		{name: "entry shared with a project out of scope", scope: 1, projects: []*model.Project{
			settleProject(npmAdapter, "one", offer("a", "1.0.0", "3.0.0", "2.0.0", "1.0.0").from(catalog, ecosystem.ViaCatalog, "a")),
			settleProject(npmAdapter, "two", offer("a", "1.0.0", "3.0.0~x", "2.0.0", "1.0.0").from(catalog, ecosystem.ViaCatalog, "a"))},
			want: []string{"one a 2.0.0 (entry of two)"}},
		{name: "entry with nothing newer for a project out of scope", scope: 1, projects: []*model.Project{
			settleProject(npmAdapter, "one", offer("a", "1.0.0", "3.0.0", "1.0.0").from(catalog, ecosystem.ViaCatalog, "a")),
			settleProject(npmAdapter, "two", offer("a", "1.0.0", "3.0.0~x", "1.0.0").from(catalog, ecosystem.ViaCatalog, "a"))},
			want: []string{"one a stays (entry of two)"}},
		{name: "entry that needs a package beside it out of scope", scope: 1, projects: []*model.Project{
			settleProject(peers, "one", offer("plugin", "1.0.0", "2.0.0", "1.5.0", "1.0.0").from(catalog, ecosystem.ViaCatalog, "plugin")),
			settleProject(peers, "two", offer("plugin", "1.0.0", "2.0.0", "1.5.0", "1.0.0").from(catalog, ecosystem.ViaCatalog, "plugin"), offer("host", "1.0.0", "2.0.0", "1.0.0"))},
			want: []string{"one plugin 1.5.0 (entry of two)"}},
		{name: "the same under stable", scope: 1, policy: updates.Stable, projects: []*model.Project{
			settleProject(peers, "one", offer("plugin", "1.0.0", "2.0.0", "1.5.0", "1.0.0").from(catalog, ecosystem.ViaCatalog, "plugin")),
			settleProject(peers, "two", offer("plugin", "1.0.0", "2.0.0", "1.5.0", "1.0.0").from(catalog, ecosystem.ViaCatalog, "plugin"), offer("host", "1.0.0", "2.0.0", "1.0.0"))},
			want: []string{"one plugin stays (needs host)"}},
		{name: "needs a package that moves", projects: []*model.Project{
			settleProject(peers, "one", offer("plugin", "1.0.0", "2.0.0", "1.0.0"), offer("host", "1.0.0", "2.0.0", "1.0.0")),
			settleProject(peers, "two", offer("plugin", "1.0.0", "2.0.0", "1.0.0"), offer("host", "1.0.0", "2.0.0", "1.0.0").with(pinned))},
			want: []string{"one host 2.0.0", "one plugin 2.0.0", "two host stays (pinned)", "two plugin stays (needs host)"}},
		{name: "definition of two packages", projects: []*model.Project{settleProject(npmAdapter, "one",
			offer("a", "1.0.0", "1.2.0", "1.1.0", "1.0.0").from(property, ecosystem.ViaProperty, "v"), offer("b", "1.0.0", "1.3.0", "1.1.0", "1.0.0").from(property, ecosystem.ViaProperty, "v"))},
			want: []string{"one a 1.1.0 (shared with b)", "one b 1.1.0 (shared with a)"}},
		{name: "definition with nothing newer in common", projects: []*model.Project{settleProject(npmAdapter, "one",
			offer("a", "1.0.0", "1.2.0", "1.0.0").from(property, ecosystem.ViaProperty, "v"), offer("b", "1.0.0", "1.3.0", "1.0.0").from(property, ecosystem.ViaProperty, "v"))},
			want: []string{"one a stays (shared with b)", "one b stays (shared with a)"}},
		{name: "definition a package out of scope takes too", scope: 1, projects: []*model.Project{
			settleProject(peers, "one", offer("a", "1.0.0", "2.0.0", "1.0.0").from(property, ecosystem.ViaProperty, "v")),
			settleProject(peers, "two", offer("plugin", "1.0.0", "2.0.0", "1.0.0").from(property, ecosystem.ViaProperty, "v"), offer("host", "1.0.0", "2.0.0", "1.0.0"))},
			want: []string{"one a stays (needs plugin)"}, outside: []string{"plugin needs host"}},
		{name: "Cargo workspace dependency", projects: []*model.Project{workspace, member("one", "3.0.0", "2.0.0", "1.0.0"), member("two", "3.0.0~x", "2.0.0", "1.0.0")},
			want: []string{"one a 2.0.0 (entry of two)", "root a 2.0.0 (entry of two)", "two a 2.0.0"}},
		{name: "Cargo workspace dependency, one crate", scope: 1, projects: []*model.Project{member("one", "3.0.0", "2.0.0", "1.0.0"), member("two", "3.0.0~x", "2.0.0", "1.0.0"), workspace},
			want: []string{"one a 2.0.0 (entry of two)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := tc.projects
			if tc.scope > 0 {
				scope = tc.projects[:tc.scope]
			}
			for _, p := range tc.projects {
				p.Policy = tc.policy
			}
			reversed := func(in []*model.Project) []*model.Project {
				out := slices.Clone(in)
				slices.Reverse(out)
				return out
			}
			for _, order := range [][2][]*model.Project{{tc.projects, scope}, {reversed(tc.projects), reversed(scope)}} {
				got, s := settled(t, model.SettleRequest{IncludePinned: tc.pins}, order[0], order[1]...)
				if !slices.Equal(got, tc.want) {
					t.Errorf("from %s: got %q, want %q", order[0][0].Name, got, tc.want)
				}
				var outside []string
				for _, m := range s.Outside {
					outside = append(outside, m.Ref.Dependency().Name+" needs "+m.By.Name)
				}
				if !slices.Equal(outside, tc.outside) {
					t.Errorf("outside: %q, want %q", outside, tc.outside)
				}
			}
		})
	}
}

// The declarations of one entry are written once, and a package that has not
// loaded, or that is settled beside one that has, stays.
func TestSettleWritesAnEntryOnceAndWaitsForTheRest(t *testing.T) {
	const catalog = "/w/catalog"
	npmAdapter := pastSpec(npmAdapter)
	entry := func() offering {
		return offer("a", "1.0.0", "2.0.0", "1.0.0").from(catalog, ecosystem.ViaCatalog, "a")
	}
	one, two := settleProject(npmAdapter, "one", entry()), settleProject(npmAdapter, "two", entry())
	projects := []*model.Project{one, two}
	_, s := settled(t, model.SettleRequest{}, projects, projects...)
	var along []string
	for _, m := range s.Moves {
		along = append(along, fmt.Sprint(m.To, " ", m.Along))
	}
	if want := []string{"2.0.0 false", "2.0.0 true"}; !slices.Equal(along, want) {
		t.Errorf("got %q, want %q", along, want)
	}
	if len(s.Reads) != 1 || s.Reads[0].To != "2.0.0" {
		t.Errorf("reads: %+v", s.Reads)
	}
	two.Assessments = nil
	if got, _ := settled(t, model.SettleRequest{}, projects, one); !slices.Equal(got, []string{"one a stays (loading)"}) {
		t.Errorf("with a user of the entry still loading: %q", got)
	}
}

// An entry stays when a source failed for one of its users, or for a package
// one of them has beside it, whether or not the update covers that project.
// The package's other declarations move.
func TestSettleLeavesAnEntryWithAnUnreadUser(t *testing.T) {
	const catalog = "/w/catalog"
	peers := needingAdapter{pastSpec(npmAdapter), nil}
	entry := offer("a", "1.0.0", "2.0.0", "1.0.0").from(catalog, ecosystem.ViaCatalog, "a")
	fails := func(o offering, err string) offering { o.versions, o.err = nil, err; return o }
	partly := entry
	partly.unanswered = "timed out"
	for _, tc := range []struct {
		name       string
		two        []offering
		want, said string
	}{
		{"no failure", []offering{entry}, "one a 2.0.0", ""},
		{"the package", []offering{fails(entry, "a: refused")}, "one a stays (unanswered)", "refused (a in two)"},
		{"one source of the package", []offering{partly}, "one a stays (unanswered)", "timed out (a in two)"},
		{"a package beside it", []offering{entry, fails(offer("gone", "1.0.0"), "gone: 404 Not Found")}, "one a stays (unanswered)", "404 Not Found (gone, beside it in two)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			one, two, own := settleProject(peers, "one", entry), settleProject(peers, "two", tc.two...), settleProject(peers, "own", offer("a", "1.0.0", "2.0.0", "1.0.0"))
			projects := []*model.Project{one, two, own}
			got, s := settled(t, model.SettleRequest{}, projects, one, own)
			if want := []string{tc.want, "own a 2.0.0"}; !slices.Equal(got, want) || s.Moves[0].Unread != tc.said {
				t.Errorf("out of scope: got %q, %q; want %q, %q", got, s.Moves[0].Unread, want, tc.said)
			}
			got, _ = settled(t, model.SettleRequest{}, projects, projects...)
			if !slices.Contains(got, tc.want) {
				t.Errorf("in scope: got %q, want %q", got, tc.want)
			}
		})
	}
}

// An update of one package moves what its version needs and what shares it
// along, or nothing when that cannot be.
func TestSettleOnePackage(t *testing.T) {
	const catalog, property, root = "/w/catalog", "/w/pom.xml", "/w/root/manifest"
	npmAdapter, cargoAdapter := pastSpec(npmAdapter), pastSpec(cargoAdapter)
	peers := needingAdapter{npmAdapter, map[string]string{"plugin 1.5.0": "host >=1.0.0", "plugin 2.0.0": "host >=2.0.0"}}
	held := func(d *ecosystem.Dependency) { d.Held, d.Spec, d.EffectiveSpec = true, "~"+d.Resolved, "~"+d.Resolved }
	shared := func(name string, versions ...string) offering {
		return offer(name, "1.0.0", versions...).from(property, ecosystem.ViaProperty, "v")
	}
	entry := func(name string, versions ...string) offering {
		return offer(name, "1.0.0", versions...).from(catalog, ecosystem.ViaCatalog, name)
	}
	failing := shared("b")
	failing.err = "connection refused"
	needsA := needingAdapter{npmAdapter, map[string]string{"plugin 2.0.0": "a >=2.0.0"}}
	unread := entry("a")
	unread.err = "connection refused"
	newest := func(r model.Row) (string, bool) { return r.UpdateTo(), r.State == model.Loading }
	write := func(version string) model.UpdatePick {
		return func(model.Row) (string, bool) { return version, false }
	}
	for _, tc := range []struct {
		name string
		// The first declaration of the first project is asked for, or with
		// all that package in every project.
		projects []*model.Project
		all      bool
		version  string // picked with v
		moves    []string
		also     []string // "needed two host 2.0.0", with "!" for one to say yes to
		stop     string
		passed   string
	}{
		{name: "what it needs", projects: []*model.Project{settleProject(peers, "one", offer("plugin", "1.0.0", "2.0.0", "1.0.0"), offer("host", "1.0.0", "2.0.0", "1.0.0").with(held))},
			moves: []string{"one plugin 2.0.0"}, also: []string{"needed one host 2.0.0!"}},
		{name: "what it needs has no such version", projects: []*model.Project{settleProject(peers, "one", offer("plugin", "1.0.0", "2.0.0", "1.0.0"), offer("host", "1.0.0", "1.0.0"))},
			moves: []string{"one plugin stays (needs host)"}, stop: "host"},
		{name: "a version picked needs nothing", version: "2.0.0", projects: []*model.Project{settleProject(peers, "one", offer("plugin", "1.0.0", "2.0.0", "1.0.0"), offer("host", "1.0.0", "2.0.0", "1.0.0"))},
			moves: []string{"one plugin 2.0.0"}},
		{name: "a definition", projects: []*model.Project{settleProject(npmAdapter, "one", shared("a", "1.2.0", "1.1.0", "1.0.0"), shared("b", "1.3.0", "1.1.0", "1.0.0"))},
			moves: []string{"one a 1.1.0 (shared with b)"}, also: []string{"sharer one b 1.1.0"}},
		{name: "a definition of another project", projects: []*model.Project{settleProject(npmAdapter, "one", shared("a", "1.2.0", "1.1.0", "1.0.0")), settleProject(npmAdapter, "two", shared("b", "1.3.0", "1.1.0", "1.0.0"))},
			moves: []string{"one a 1.1.0 (shared with b)"}, also: []string{"sharer two b 1.1.0"}},
		{name: "a definition with nothing newer in common", projects: []*model.Project{settleProject(npmAdapter, "one", shared("a", "1.2.0", "1.0.0"), shared("b", "1.3.0", "1.0.0"))},
			moves: []string{"one a stays (shared with b)"}},
		{name: "a definition one user of which has no answer", projects: []*model.Project{settleProject(npmAdapter, "one", shared("a", "1.2.0", "1.0.0"), failing)},
			moves: []string{"one a stays (unanswered)"}},
		{name: "an entry one user of which has no answer", projects: []*model.Project{settleProject(npmAdapter, "one", entry("a", "2.0.0", "1.0.0")), settleProject(npmAdapter, "two", unread)},
			moves: []string{"one a stays (unanswered)"}},
		{name: "a needed entry one user of which has no answer", projects: []*model.Project{
			settleProject(needsA, "one", offer("plugin", "1.0.0", "2.0.0", "1.0.0"), entry("a", "2.0.0", "1.0.0")), settleProject(needsA, "two", unread)},
			moves: []string{"one plugin stays (needs a)"}, stop: "a"},
		{name: "a version picked that a user of the definition lacks", version: "1.2.0", projects: []*model.Project{settleProject(npmAdapter, "one", shared("a", "1.2.0", "1.1.0", "1.0.0"), shared("b", "1.3.0", "1.1.0", "1.0.0"))},
			moves: []string{"one a 1.2.0"}, also: []string{"sharer one b 1.2.0 (lacks it)"}},
		{name: "an entry", projects: []*model.Project{settleProject(npmAdapter, "one", entry("a", "3.0.0", "2.0.0", "1.0.0")), settleProject(npmAdapter, "two", entry("a", "3.0.0~x", "2.0.0", "1.0.0"))},
			moves: []string{"one a 2.0.0 (entry of two)"}, also: []string{"sharer two a 2.0.0"}},
		{name: "an entry in all projects", all: true, projects: []*model.Project{settleProject(npmAdapter, "one", entry("a", "3.0.0", "2.0.0", "1.0.0")), settleProject(npmAdapter, "two", entry("a", "3.0.0~x", "2.0.0", "1.0.0"))},
			moves: []string{"one a 2.0.0 (entry of two)", "two a 2.0.0"}},
		{name: "an entry with a need in the project left out", projects: []*model.Project{
			settleProject(peers, "one", entry("plugin", "2.0.0", "1.5.0", "1.0.0")), settleProject(peers, "two", entry("plugin", "2.0.0", "1.5.0", "1.0.0"), offer("host", "1.0.0", "2.0.0", "1.0.0"))},
			moves: []string{"one plugin 1.5.0 (entry of two)"}, also: []string{"sharer two plugin 1.5.0"}},
		{name: "the same in all projects", all: true, projects: []*model.Project{
			settleProject(peers, "one", entry("plugin", "2.0.0", "1.5.0", "1.0.0")), settleProject(peers, "two", entry("plugin", "2.0.0", "1.5.0", "1.0.0"), offer("host", "1.0.0", "2.0.0", "1.0.0"))},
			moves: []string{"one plugin 2.0.0", "two plugin 2.0.0"}, also: []string{"needed two host 2.0.0"}},
		{name: "a needed package that shares a definition", projects: []*model.Project{
			settleProject(peers, "one", offer("plugin", "1.0.0", "2.0.0", "1.0.0"), shared("host", "2.1.0", "2.0.0", "1.0.0"), shared("b", "2.0.0", "1.0.0"))},
			moves: []string{"one plugin 2.0.0"}, also: []string{"needed one host 2.0.0", "sharer one b 2.0.0"}},
		{name: "the workspace's own entry", projects: []*model.Project{
			settleProject(cargoAdapter, "root", offer("a", "1.0.0", "2.0.0", "1.0.0").with(func(d *ecosystem.Dependency) { d.Role, d.VersionOwner = ecosystem.RoleManaged, root })),
			settleProject(cargoAdapter, "one", offer("a", "1.0.0", "2.0.0", "1.0.0").from(root, ecosystem.ViaWorkspace, "a"))},
			moves: []string{"root a 2.0.0"}, also: []string{"sharer one a 2.0.0"}},
		{name: "a linked project", projects: []*model.Project{settleProject(linkedNeeds{npmAdapter}, "one", offer("a", "1.0.0", "2.0.0", "1.0.0")), settleProject(linkedNeeds{npmAdapter}, "two", offer("host", "1.0.0", "2.0.0", "1.0.0"))},
			moves: []string{"one a 2.0.0"}, passed: "host"},
		{name: "a project that restores with it", projects: []*model.Project{settleProject(restoresWith{linkedNeeds{npmAdapter}}, "one", offer("a", "1.0.0", "2.0.0", "1.0.0")), settleProject(restoresWith{linkedNeeds{npmAdapter}}, "two", offer("host", "1.0.0", "2.0.0", "1.0.0"))},
			moves: []string{"one a 2.0.0"}, passed: "host"},
		{name: "a project that restores with it, all projects", all: true, projects: []*model.Project{settleProject(restoresWith{linkedNeeds{npmAdapter}}, "one", offer("a", "1.0.0", "2.0.0", "1.0.0")), settleProject(restoresWith{linkedNeeds{npmAdapter}}, "two", offer("host", "1.0.0", "2.0.0", "1.0.0"))},
			moves: []string{"one a 2.0.0"}, also: []string{"needed two host 2.0.0"}},
		{name: "a linked project, all projects", all: true, projects: []*model.Project{settleProject(linkedNeeds{npmAdapter}, "one", offer("a", "1.0.0", "2.0.0", "1.0.0")), settleProject(linkedNeeds{npmAdapter}, "two", offer("host", "1.0.0", "2.0.0", "1.0.0"))},
			moves: []string{"one a 2.0.0"}, also: []string{"needed two host 2.0.0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := model.SettleRequest{Pick: newest, Needs: model.AddNeeded, EveryProject: tc.all, Packages: [][]model.Ref{{{Project: tc.projects[0]}}}}
			if tc.all {
				for _, p := range tc.projects[1:] {
					if p.Dependencies[0].Name == tc.projects[0].Dependencies[0].Name {
						req.Packages[0] = append(req.Packages[0], model.Ref{Project: p})
					}
				}
			}
			if tc.version != "" {
				req.Pick, req.Needs = write(tc.version), model.IgnoreNeeds
			}
			s := model.Settle(&model.Workspace{Projects: tc.projects}, req)
			if got := moveLines(s); !slices.Equal(got, tc.moves) {
				t.Errorf("moves %q, want %q", got, tc.moves)
			}
			var also []string
			for _, m := range s.Also {
				line := map[model.Role]string{model.RoleNeeded: "needed ", model.RoleSharer: "sharer "}[m.Role] + m.Ref.Project.Name + " " + m.Ref.Dependency().Name + " " + m.To
				if m.NeedsYes() {
					line += "!"
				}
				if m.Lacks {
					line += " (lacks it)"
				}
				also = append(also, line)
			}
			if !slices.Equal(also, tc.also) {
				t.Errorf("also %q, want %q", also, tc.also)
			}
			stop, passed := "", ""
			if s.Stop != nil {
				stop = s.Stop.Name
			}
			for _, b := range s.Passed {
				passed += b.Name
			}
			if stop != tc.stop || passed != tc.passed {
				t.Errorf("stop %q, passed %q; want %q, %q", stop, passed, tc.stop, tc.passed)
			}
		})
	}
}

// linkedNeeds is an adapter whose project two builds against one, and needs
// host at the version one's a has.
type linkedNeeds struct{ fakeAdapter }

func (a linkedNeeds) Blockers(p ecosystem.Project, at int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	if p.Dependencies[at].Name != "a" {
		return nil
	}
	return []ecosystem.Blocker{{Name: "host", Project: "/w/two/manifest", Requested: "1.0.0", Minimum: ">=" + to.Version}}
}

// restoresWith is linkedNeeds told by ecosystem.LinkedBlockers.
type restoresWith struct{ linkedNeeds }

func (a restoresWith) Blockers(ecosystem.Project, int, ecosystem.PublishedVersion) []ecosystem.Blocker {
	return nil
}

func (a restoresWith) LinkedBlockers(p ecosystem.Project, at int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	return a.linkedNeeds.Blockers(p, at, to)
}

// An update of some projects says what the others need for it and moves all the
// same; one of every project holds the move back. What a version picked needs is
// its caller's to say (ecoUpdate.unmet).
func TestSettlePassesWhatALinkedProjectNeeds(t *testing.T) {
	adapter := restoresWith{linkedNeeds{pastSpec(nugetAdapter)}}
	one := settleProject(adapter, "one", offer("b", "1.0.0", "2.0.0", "1.0.0"), offer("a", "1.0.0", "2.0.0", "1.0.0"))
	two := settleProject(adapter, "two", offer("host", "1.0.0", "1.0.0"))
	projects := []*model.Project{one, two}
	picked := func(model.Row) (string, bool) { return "2.0.0", false }
	for _, tc := range []struct {
		name         string
		req          model.SettleRequest
		move, passed string
	}{
		{"one project", model.SettleRequest{}, "one a 2.0.0", "1 host >=2.0.0"},
		{"one project, a version picked", model.SettleRequest{Pick: picked, Needs: model.IgnoreNeeds}, "one a 2.0.0", ""},
		{"every project", model.SettleRequest{EveryProject: true}, "one a stays (needs host)", ""},
		{"every project, a version picked", model.SettleRequest{Pick: picked, Needs: model.IgnoreNeeds, EveryProject: true}, "one a 2.0.0", ""},
	} {
		got, s := settled(t, tc.req, projects, one)
		var passed []string
		for _, p := range s.Passed {
			passed = append(passed, fmt.Sprint(p.Of, " ", p.Name, " ", p.Minimum))
		}
		if !slices.Contains(got, tc.move) || strings.Join(passed, ", ") != tc.passed {
			t.Errorf("%s: moves %q, passed %q; want %q, %q", tc.name, got, passed, tc.move, tc.passed)
		}
	}
}

// A package moves to the newest version for which its project, or every user of
// its entry, has what it needs, and never past a hold to get there.
func TestSettleLowersToWhatEveryUserCanTake(t *testing.T) {
	const catalog, property = "/w/catalog", "/w/props"
	pinned := func(d *ecosystem.Dependency) { d.Pinned = true }
	held := func(d *ecosystem.Dependency) { d.Held, d.Spec, d.EffectiveSpec = true, "~"+d.Resolved, "~"+d.Resolved }
	entry := func(name string, versions ...string) offering {
		return offer(name, "1.0.0", versions...).from(catalog, ecosystem.ViaCatalog, name)
	}
	shared := func(name string, versions ...string) offering {
		return offer(name, "1.0.0", versions...).from(property, ecosystem.ViaProperty, "v")
	}
	all := []string{"2.0.0", "1.9.0", "1.5.0", "1.0.0"}
	host := offer("host", "1.0.0", "2.0.0", "1.0.0").with(pinned)
	for _, tc := range []struct {
		name   string
		needs  map[string]string
		one    []offering
		two    []offering
		policy updates.Policy
		want   []string // of Ctrl+U
		single []string // of u on the first package of one, in all projects
	}{
		{name: "a package beside it is pinned", needs: map[string]string{"a 2.0.0": "host >=2.0.0", "a 1.9.0": "host >=1.9.0"},
			one: []offering{entry("a", all...)}, two: []offering{entry("a", all...), offer("host", "1.0.0", "1.0.0").with(pinned)},
			want:   []string{"one a 1.5.0 (needs host)", "two a 1.5.0 (needs host)", "two host stays (pinned)"},
			single: []string{"one a 1.5.0 (needs host)", "two a 1.5.0 (needs host)"}},
		{name: "a package beside it that u takes along", needs: map[string]string{"a 2.0.0": "host >=2.0.0", "a 1.9.0": "host >=1.9.0"},
			one: []offering{entry("a", all...)}, two: []offering{entry("a", all...), host},
			want:   []string{"one a 1.5.0 (needs host)", "two a 1.5.0 (needs host)", "two host stays (pinned)"},
			single: []string{"one a 2.0.0", "two a 2.0.0"}},
		{name: "no older version fits", needs: map[string]string{"a 2.0.0": "host >=3.0.0", "a 1.9.0": "host >=3.0.0", "a 1.5.0": "host >=3.0.0"},
			one: []offering{entry("a", all...)}, two: []offering{entry("a", all...), host},
			want:   []string{"one a stays (needs host)", "two a stays (needs host)", "two host stays (pinned)"},
			single: []string{"one a stays (needs host)", "two a stays (needs host)"}},
		{name: "one entry waits for another", needs: map[string]string{"a 2.0.0": "b >=2.0.0", "a 1.9.0": "b >=1.9.0", "a 1.5.0": "b >=1.5.0", "b 2.0.0": "host >=3.0.0", "b 1.9.0": "host >=3.0.0"},
			one: []offering{entry("a", all...), entry("b", all...)}, two: []offering{entry("a", all...), entry("b", all...), host},
			want:   []string{"one a 1.5.0 (needs b)", "one b 1.5.0 (needs host)", "two a 1.5.0 (needs b)", "two b 1.5.0 (needs host)", "two host stays (pinned)"},
			single: []string{"one a 1.5.0 (needs host)", "two a 1.5.0 (needs host)"}},
		{name: "a property of two packages", needs: map[string]string{"b 2.0.0": "host >=3.0.0"},
			one: []offering{shared("a", all...)}, two: []offering{shared("b", all...), host},
			want:   []string{"one a 1.9.0 (shared with b)", "two b 1.9.0 (needs host)", "two host stays (pinned)"},
			single: []string{"one a 1.9.0 (shared with b)"}},
		{name: "one project uses it", needs: map[string]string{"a 2.0.0": "host >=3.0.0"},
			one: []offering{entry("a", all...), host}, two: []offering{offer("c", "1.0.0", "1.0.0")},
			want:   []string{"one a 1.9.0 (needs host)", "one host stays (pinned)", "two c stays"},
			single: []string{"one a 1.9.0 (needs host)"}},
		{name: "inside a hold", needs: map[string]string{"a 1.0.5": "host >=3.0.0", "a 2.0.0": "host >=3.0.0"},
			one: []offering{offer("a", "1.0.0", "2.0.0", "1.5.0", "1.0.5", "1.0.3", "1.0.0").with(held), host}, two: []offering{offer("c", "1.0.0", "1.0.0")},
			want:   []string{"one a 1.0.3 (needs host)", "one host stays (pinned)", "two c stays"},
			single: []string{"one a 1.0.3 (needs host)"}},
		{name: "inside a hold where nothing fits", needs: map[string]string{"a 1.0.5": "host >=3.0.0", "a 2.0.0": "host >=3.0.0"},
			one: []offering{offer("a", "1.0.0", "2.0.0", "1.5.0", "1.0.5", "1.0.0").with(held), host}, two: []offering{offer("c", "1.0.0", "1.0.0")},
			want:   []string{"one a stays (needs host)", "one host stays (pinned)", "two c stays"},
			single: []string{"one a stays (needs host)"}},
		{name: "under stable", needs: map[string]string{"a 2.0.0": "host >=3.0.0"}, policy: updates.Stable,
			one: []offering{entry("a", all...)}, two: []offering{entry("a", all...), host},
			want:   []string{"one a stays (needs host)", "two a stays (needs host)", "two host stays (pinned)"},
			single: []string{"one a stays (needs host)", "two a stays (needs host)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := needingAdapter{pastSpec(npmAdapter), tc.needs}
			one, two := settleProject(a, "one", tc.one...), settleProject(a, "two", tc.two...)
			one.Policy, two.Policy = tc.policy, tc.policy
			for _, projects := range [][]*model.Project{{one, two}, {two, one}} {
				got, s := settled(t, model.SettleRequest{EveryProject: true}, projects, projects...)
				if !slices.Equal(got, tc.want) {
					t.Errorf("bulk from %s: got %q, want %q", projects[0].Name, got, tc.want)
				}
				for _, m := range s.Moves {
					if m.Ref.Project != one && m.Ref.Project != two {
						t.Errorf("%s is not of the workspace", m.Ref.Dependency().Name)
					}
					if d := m.Ref.Dependency(); (d.Name == "a" || d.Name == "b") && !d.Held && m.Own != "2.0.0" {
						t.Errorf("%s alone would move to %s", d.Name, m.Own)
					}
				}
				for _, r := range s.Reads {
					if r.Ref.Project != one && r.Ref.Project != two {
						t.Errorf("reads %s, not of the workspace", r.Ref.Dependency().Name)
					}
				}
			}
			// As update --file picks: past a hold when nothing newer is inside it.
			req := model.SettleRequest{Pick: func(r model.Row) (string, bool) { return cmp.Or(r.UpdateTo(), r.PastHold), false }, Needs: model.AddNeeded, EveryProject: true, Packages: [][]model.Ref{{{Project: one}}}}
			if two.Dependencies[0].Name == "a" {
				req.Packages[0] = append(req.Packages[0], model.Ref{Project: two})
			}
			if got := moveLines(model.Settle(&model.Workspace{Projects: []*model.Project{one, two}}, req)); !slices.Equal(got, tc.single) {
				t.Errorf("single: got %q, want %q", got, tc.single)
			}
		})
	}
}
