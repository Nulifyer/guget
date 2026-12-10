package model_test

import (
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
	c := model.ChooseUpdate(mrefs, model.UpdateOptions{SkipPins: true, Policy: updates.CompatibleStable}, func(r model.Row) (string, bool) { return r.UpdateTo(false), false })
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
