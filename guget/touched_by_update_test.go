package main

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// touchedByComparing is what touchedByUpdate answers, by its definition: each
// edit compared with every declaration.
func touchedByComparing(edited []ecoRef, projects []*ecoProject, mark func(*ecoProject, int)) []*ecoProject {
	var touched []*ecoProject
	for _, ref := range edited {
		dep := ref.project.project.Dependencies[ref.index]
		for _, p := range projects {
			if slices.Contains(dep.PinsFor, p.project.Manifest) && !slices.Contains(touched, p) {
				touched = append(touched, p)
			}
			for i, other := range p.project.Dependencies {
				sameEntry := !p.project.Imported && dep.VersionRef != "" && other.Via == dep.Via && other.VersionRef == dep.VersionRef && other.VersionOwner == dep.VersionOwner
				if sameEntry || readsFileEntry(ref, p, other) || (p == ref.project && i == ref.index) {
					if mark != nil {
						mark(p, i)
					}
					if !slices.Contains(touched, p) {
						touched = append(touched, p)
					}
				}
			}
		}
	}
	return touched
}

// touchedByUpdate looks up what an edit moves; it finds the same projects, in
// the same order, and marks the same declarations as comparing each edit with
// every declaration.
func TestTouchedByUpdateFindsWhatComparingFinds(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	owners := []string{"/w/Directory.Packages.props", "/w/Shared.props", ""}
	vias := []ecosystem.Via{"", ecosystem.ViaCentral, ecosystem.ViaProperty, ecosystem.ViaImport}
	some := 0
	for range 3000 {
		var projects []*ecoProject
		var refs []ecoRef
		for i := range 2 + r.IntN(5) {
			p := &ecoProject{project: ecosystem.Project{Ecosystem: ecosystem.NuGet, Manifest: fmt.Sprintf("/w/p%d.csproj", i)}}
			if r.IntN(4) == 0 {
				p.project.Manifest, p.project.Imported = owners[r.IntN(2)], true
			}
			for range r.IntN(5) {
				name := string(rune('A' + r.IntN(3)))
				dep := ecosystem.Dependency{Name: name, Via: vias[r.IntN(len(vias))], VersionOwner: owners[r.IntN(len(owners))]}
				if dep.VersionOwner == "" || p.project.Imported && r.IntN(3) > 0 {
					dep.VersionOwner = p.project.Manifest
				}
				if r.IntN(3) > 0 {
					dep.VersionRef = []string{name, "V", name + " #1"}[r.IntN(3)]
				}
				if p.project.Imported && r.IntN(3) == 0 {
					dep.PinsFor = []string{"/w/p1.csproj", "/w/p0.csproj"}[r.IntN(2):]
				}
				p.project.Dependencies = append(p.project.Dependencies, dep)
				refs = append(refs, ecoRef{p, len(p.project.Dependencies) - 1})
			}
			projects = append(projects, p)
		}
		if len(refs) == 0 {
			continue
		}
		var edited []ecoRef
		for range 1 + r.IntN(4) {
			edited = append(edited, refs[r.IntN(len(refs))])
		}
		if r.IntN(5) == 0 {
			projects = projects[1:] // an edit of a project not asked about
		}
		marks := func(find func([]ecoRef, []*ecoProject, func(*ecoProject, int)) []*ecoProject) ([]*ecoProject, map[ecoRef]bool) {
			marked := map[ecoRef]bool{}
			return find(edited, projects, func(p *ecoProject, i int) { marked[ecoRef{p, i}] = true }), marked
		}
		want, wantMarks := marks(touchedByComparing)
		got, gotMarks := marks(touchedByUpdate)
		if !slices.Equal(got, want) || fmt.Sprint(gotMarks) != fmt.Sprint(wantMarks) {
			t.Fatalf("edits %v: touched %v, marked %v; comparing finds %v and %v", edited, got, gotMarks, want, wantMarks)
		}
		if len(want) > 1 {
			some++
		}
	}
	if some < 500 {
		t.Errorf("only %d of the workspaces have an edit that reaches another project", some)
	}
}
