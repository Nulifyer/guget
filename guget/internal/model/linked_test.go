package model_test

import (
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/updates"
)

// linkedChoice is what u writes into each project of a workspace whose
// projects declare Db at 1.0.0 and see versions, a "~x" suffix marking one
// that project cannot use; refs[i] references the projects refs[i] lists.
func linkedChoice(t *testing.T, projects map[string][]string, refs map[string][]string) (map[string]string, []string) {
	t.Helper()
	v := nugetversion.Versioning{}
	var mrefs []model.Ref
	for _, name := range []string{"Lib", "Api", "Web", "Tool"} {
		list, ok := projects[name]
		if !ok {
			continue
		}
		d := dep("Db", "1.0.0", "1.0.0", "")
		d.VersionOwner = "/w/" + name + "/manifest"
		p := project(nugetAdapter, name, d)
		for _, other := range refs[name] {
			p.References = append(p.References, "/w/"+other+"/manifest")
		}
		p.Assessments = []ecosystem.Assessment{{Versions: versions(v, list...)}}
		mrefs = append(mrefs, model.Ref{Project: p, Dep: 0})
	}
	c := model.ChooseUpdate(mrefs, model.UpdateOptions{SkipPins: true, Policy: updates.CompatibleStable}, func(r model.Row) (string, bool) { return r.UpdateTo(), false })
	got := map[string]string{}
	for i, ref := range c.Edited {
		got[ref.Project.Name] = c.Versions[i]
	}
	return got, c.Linked
}

// Projects linked by project references share the newest version all of
// them can use; a project with no link keeps its own.
func TestChooseUpdateGivesLinkedProjectsOneVersion(t *testing.T) {
	projects := map[string][]string{
		"Lib":  {"1.0.0", "2.0.0", "3.0.0~x", "4.0.0~x"},
		"Api":  {"1.0.0", "2.0.0", "3.0.0", "4.0.0~x"},
		"Web":  {"1.0.0", "2.0.0", "3.0.0", "4.0.0"},
		"Tool": {"1.0.0", "2.0.0", "3.0.0", "4.0.0"},
	}
	got, linked := linkedChoice(t, projects, map[string][]string{"Api": {"Lib"}, "Web": {"Api", "Lib"}})
	if got["Lib"] != "2.0.0" || got["Api"] != "2.0.0" || got["Web"] != "2.0.0" || got["Tool"] != "4.0.0" {
		t.Fatalf("targets %v", got)
	}
	if len(linked) != 1 || linked[0] != "2.0.0" {
		t.Fatalf("linked %v", linked)
	}
	// Without links each gets its own.
	got, linked = linkedChoice(t, projects, nil)
	if got["Lib"] != "2.0.0" || got["Api"] != "3.0.0" || got["Web"] != "4.0.0" || len(linked) != 0 {
		t.Fatalf("unlinked targets %v linked %v", got, linked)
	}
}

// With no version every linked project can use, each gets its own, except
// that a referenced project that would end newer than one referencing it
// stays where it is.
func TestChooseUpdateNeverLeavesAReferencedProjectNewer(t *testing.T) {
	// Api cannot use 3.0.0, the one version both list.
	projects := map[string][]string{
		"Lib": {"3.0.0", "5.0.0"},
		"Api": {"1.0.0", "2.0.0", "3.0.0~x"},
	}
	got, linked := linkedChoice(t, projects, map[string][]string{"Api": {"Lib"}})
	if got["Api"] != "2.0.0" || got["Lib"] != "" || len(linked) != 0 {
		t.Fatalf("targets %v linked %v", got, linked)
	}
}

// Api takes its version from a central entry with Tool, which cannot use
// 2.0.0, so the entry stays, and so does Lib, which Api references.
func TestChooseUpdateKeepsAReferencedProjectAtASharedEntry(t *testing.T) {
	v := nugetversion.Versioning{}
	var refs []model.Ref
	for _, name := range []string{"Lib", "Api", "Tool"} {
		d := dep("Db", "1.0.0", "1.0.0", "")
		d.VersionOwner = "/w/Directory.Packages.props"
		list := versions(v, "1.0.0", "2.0.0")
		if name == "Lib" {
			d.VersionOwner = "/w/Lib/manifest"
		} else if name == "Tool" {
			list = versions(v, "1.0.0", "2.0.0~x")
		}
		p := project(nugetAdapter, name, d)
		if name == "Api" {
			p.References = []string{"/w/Lib/manifest"}
		}
		p.Assessments = []ecosystem.Assessment{{Versions: list}}
		refs = append(refs, model.Ref{Project: p, Dep: 0})
	}
	c := model.ChooseUpdate(refs, model.UpdateOptions{SkipPins: true, Policy: updates.CompatibleStable}, func(r model.Row) (string, bool) { return r.UpdateTo(), false })
	if len(c.Edited) != 0 {
		t.Fatalf("%s moves to %s, want none", c.Edited[0].Project.Name, c.Versions[0])
	}
	if len(c.Capped) != 1 || c.Capped[0].Ref != refs[0] || c.Capped[0].By != refs[1] {
		t.Fatalf("capped %v, want Lib by Api", c.Capped)
	}
}

// The version linked projects share is the newest all of them can use,
// whether or not it moves anyone: once they are there, or one of them is,
// the others do not move past it to their own.
func TestChooseUpdateKeepsLinkedProjectsAtTheirCommonVersion(t *testing.T) {
	// 1.0.0, where both are, is the newest version both list that Lib can
	// use; Api alone would take 3.0.0.
	projects := map[string][]string{
		"Lib": {"1.0.0", "2.0.0", "3.0.0~x"},
		"Api": {"1.0.0", "3.0.0"},
	}
	got, linked := linkedChoice(t, projects, map[string][]string{"Api": {"Lib"}})
	if len(got) != 0 || len(linked) != 0 {
		t.Fatalf("targets %v linked %v, want none", got, linked)
	}
}

// A hold taken past itself on purpose (u past it, after its question)
// joins its linked projects and takes their version, as a pin does: Api
// holds Db at 1.*, with nothing newer inside, and references Lib, which
// Web references too, so Api takes 2.0.0, the newest version all three
// can use, not its own 3.0.0. A bulk update leaves the hold where it is
// and keeps Lib below it.
func TestAHoldMovedOnPurposeJoinsItsLinkedProjects(t *testing.T) {
	v := nugetversion.Versioning{}
	lists := map[string][]string{
		"Lib": {"1.0.0", "2.0.0", "3.0.0~x"},
		"Api": {"1.0.0", "2.0.0", "3.0.0"},
		"Web": {"1.0.0", "2.0.0", "3.0.0"},
	}
	links := map[string][]string{"Api": {"Lib"}, "Web": {"Lib"}}
	var refs []model.Ref
	for _, name := range []string{"Lib", "Api", "Web"} {
		d := dep("Db", "1.0.0", "1.0.0", "")
		if name == "Api" {
			d = dep("Db", "1.*", "1.0.0", "")
			d.Held = true
		}
		d.VersionOwner = "/w/" + name + "/manifest"
		p := project(nugetAdapter, name, d)
		for _, other := range links[name] {
			p.References = append(p.References, "/w/"+other+"/manifest")
		}
		p.Assessments = []ecosystem.Assessment{{Versions: versions(v, lists[name]...)}}
		refs = append(refs, model.Ref{Project: p, Dep: 0})
	}
	pastHold := func(r model.Row) (string, bool) {
		if target := r.UpdateTo(); target != "" {
			return target, false
		}
		return r.PastHold, false
	}
	choose := func(skipPins bool) map[string]string {
		c := model.ChooseUpdate(refs, model.UpdateOptions{SkipPins: skipPins, Policy: updates.CompatibleStable}, pastHold)
		got := map[string]string{}
		for i, ref := range c.Edited {
			got[ref.Project.Name] = c.Versions[i]
		}
		return got
	}
	if got := choose(false); got["Api"] != "2.0.0" || got["Lib"] != "2.0.0" || got["Web"] != "2.0.0" {
		t.Fatalf("past the hold: targets %v", got)
	}
	if got := choose(true); got["Api"] != "" || got["Lib"] != "" || got["Web"] != "2.0.0" {
		t.Fatalf("bulk: targets %v", got)
	}
}

// Projects that take the package from one shared entry move it to one
// version, the newest all of them can use, whichever is listed first and
// whether or not they are linked.
func TestChooseUpdateGivesASharedEntryOneVersion(t *testing.T) {
	v := nugetversion.Versioning{}
	member := func(name, owner string, list ...string) model.Ref {
		d := dep("Db", "1.0.0", "1.0.0", "")
		d.VersionOwner = owner
		p := project(nugetAdapter, name, d)
		p.Assessments = []ecosystem.Assessment{{Versions: versions(v, list...)}}
		return model.Ref{Project: p, Dep: 0}
	}
	old := member("Old", "/w/shared", "1.0.0", "2.0.0", "3.0.0~x")
	recent := member("New", "/w/shared", "1.0.0", "2.0.0", "3.0.0")
	alone := member("Alone", "/w/Alone/manifest", "1.0.0", "2.0.0", "3.0.0")
	pick := func(r model.Row) (string, bool) { return r.UpdateTo(), false }
	for _, refs := range [][]model.Ref{{old, recent, alone}, {recent, alone, old}} {
		c := model.ChooseUpdate(refs, model.UpdateOptions{SkipPins: true, Policy: updates.CompatibleStable}, pick)
		got := map[string]string{}
		for i, ref := range c.Edited {
			got[ref.Dependency().VersionOwner] = c.Versions[i]
		}
		if len(c.Edited) != 2 || got["/w/shared"] != "2.0.0" || got["/w/Alone/manifest"] != "3.0.0" || len(c.Linked) != 0 {
			t.Errorf("%s first: targets %v linked %v", refs[0].Project.Name, got, c.Linked)
		}
	}
	if row := model.NewRow([]model.Ref{recent, old}, updates.CompatibleStable); row.Update != "2.0.0" || row.RefUpdates != nil {
		t.Errorf("row offers %q %v", row.Update, row.RefUpdates)
	}
}

// A version the user named goes into linked projects as it is, also below what
// they are at, and what stays above it in a linked project is left behind too.
func TestPickedVersionOfLinkedProjects(t *testing.T) {
	app := settleProject(nugetAdapter, "app", offer("a", "2.0.0", "2.0.0", "1.5.0", "1.0.0"))
	lib := settleProject(nugetAdapter, "lib", offer("a", "1.0.0", "2.0.0", "1.5.0", "1.0.0"))
	app.References = []string{lib.Manifest}
	refs := []model.Ref{{Project: app}, {Project: lib}}
	c := model.ChooseUpdate(refs, model.UpdateOptions{Exact: true, Downgrade: true}, func(model.Row) (string, bool) { return "1.5.0", false })
	if !slices.Equal(c.Edited, refs) || !slices.Equal(c.Versions, []string{"1.5.0", "1.5.0"}) || len(c.Capped)+len(c.Linked) > 0 {
		t.Errorf("choice %+v", c)
	}
	if left := model.LeftBehind(refs, refs[1:], []string{"1.5.0"}, false); len(left) > 0 {
		t.Errorf("an update leaves %+v", left)
	}
	left := model.LeftBehind(refs, refs[1:], []string{"1.5.0"}, true)
	if len(left) != 1 || left[0].Ref != refs[0] || left[0].At != "2.0.0" || left[0].Referenced {
		t.Errorf("a pick leaves %+v", left)
	}
}
