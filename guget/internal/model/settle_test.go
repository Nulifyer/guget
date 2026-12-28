package model_test

import (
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
		p.Assessments = append(p.Assessments, ecosystem.Assessment{Err: o.err, Versions: versions(a.Versioning(), o.versions...)})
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
	slices.Sort(out)
	return out, s
}

func TestSettle(t *testing.T) {
	pinned := func(d *ecosystem.Dependency) { d.Pinned = true }
	held := func(d *ecosystem.Dependency) { d.Held, d.Spec, d.EffectiveSpec = true, "~"+d.Resolved, "~"+d.Resolved }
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

// A package beside a shared entry that could not be read may limit it.
func TestSettleLeavesAnEntryBesideAnUnreadPackage(t *testing.T) {
	const catalog = "/w/catalog"
	peers := needingAdapter{pastSpec(npmAdapter), nil}
	entry := offer("a", "1.0.0", "2.0.0", "1.0.0").from(catalog, ecosystem.ViaCatalog, "a")
	gone := offer("gone", "1.0.0")
	gone.err = "404 Not Found"
	one := settleProject(peers, "one", entry)
	got, s := settled(t, model.SettleRequest{}, []*model.Project{one, settleProject(peers, "two", entry, gone)}, one)
	if !slices.Equal(got, []string{"one a stays (unanswered)"}) || !strings.Contains(s.Moves[0].Unread, "404 Not Found (gone, beside it in two)") {
		t.Errorf("got %q, %q", got, s.Moves[0].Unread)
	}
}
