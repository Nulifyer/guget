package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/logging"
)

// list prints a .NET package once for each target framework, with the version
// restore gave that one (packageRows). Its assessment is that of the
// declaration the framework reads, from the rows every ecosystem has
// (ecoListRows, settleListed). nugetPlaces says which one that is.
type nugetPlaces struct {
	// of is the declaration of each row, by its index, with a nil project for
	// a row that has none to assess.
	of []ecoRef
	// undeclared have the packages of rows no file declares, each as its
	// project's own: transitive ones, and what the SDK or a restore adds.
	undeclared []*ecoProject
}

// placeNuGetRows finds the declarations of rows in projects.
func placeNuGetRows(rows []cliPackageRow, projects []*ecoProject, policy UpdateTarget) *nugetPlaces {
	places := &nugetPlaces{of: make([]ecoRef, len(rows))}
	owners, undeclared := map[string]*ecoProject{}, map[string]*ecoProject{}
	for _, p := range projects {
		if !p.project.Imported {
			owners[p.project.Manifest] = p
		}
	}
	for i, row := range rows {
		p := owners[row.ProjectPath]
		if p == nil || row.Download {
			continue
		}
		if row.Direct {
			if at := declarationFor(p, row); at >= 0 {
				places.of[i] = ecoRef{p, at}
				continue
			}
		}
		own := undeclared[row.ProjectPath]
		if own == nil {
			project := p.project
			project.Dependencies = nil
			own = &ecoProject{adapter: p.adapter, project: project, updateTarget: policy}
			undeclared[row.ProjectPath] = own
			places.undeclared = append(places.undeclared, own)
		}
		version := cmp.Or(deref(row.ResolvedVersion), nugetversion.Versioning{}.Floor(deref(row.RequestedExpression)))
		at := slices.IndexFunc(own.project.Dependencies, func(dep ecosystem.Dependency) bool {
			return strings.EqualFold(dep.Name, row.Package) && dep.Resolved == version
		})
		if at < 0 {
			at = len(own.project.Dependencies)
			own.project.Dependencies = append(own.project.Dependencies, ecosystem.Dependency{
				Name: row.Package, Role: ecosystem.RoleTransitive, Resolved: version, VersionOwner: row.ProjectPath, Remote: true,
				Edit: ecosystem.EditSupport{Reason: deref(row.EditReason)},
			})
		}
		places.of[i] = ecoRef{own, at}
	}
	return places
}

// declarationFor is p's declaration of row's package that row's framework
// reads, or -1.
func declarationFor(p *ecoProject, row cliPackageRow) int {
	adapter, ok := p.adapter.(*nuget.Adapter)
	return slices.IndexFunc(p.project.Dependencies, func(dep ecosystem.Dependency) bool {
		if !ok || !strings.EqualFold(dep.Name, row.Package) || nuget.InPackagesConfig(dep) != (row.Kind != nil) {
			return false
		}
		if nuget.InPackagesConfig(dep) {
			return true
		}
		if dep.Role != "" {
			return false
		}
		if dep.Condition == "" {
			return true
		}
		reads, _ := adapter.Frameworks(p.project, dep)
		return row.TargetFramework == nil || containsFold(reads, *row.TargetFramework)
	})
}

// assessed are rows with the assessment of their declarations in listed.
func (places *nugetPlaces) assessed(rows []cliPackageRow, listed []ecoListed) []ecoListed {
	at := map[ecoRef]int{}
	listed = slices.Concat(listed, ecoListRows(places.undeclared, "", true))
	for i, l := range listed {
		at[l.declared] = i
	}
	out := make([]ecoListed, len(rows))
	for i, row := range rows {
		out[i] = ecoListed{row: row}
		if j, ok := at[places.of[i]]; ok { // a PackageDownload has none
			out[i] = nugetAssessed(row, listed[j])
		}
	}
	return out
}

// nugetAssessed is row with the assessment of l. The version in use is the
// one restore gave row's framework, so what is said of that version, and of
// the newest ones, comes from the versions l's assessment has.
func nugetAssessed(row cliPackageRow, l ecoListed) ecoListed {
	of := l.row
	l.row = row
	p, dep, a := l.declared.project, l.declared.project.project.Dependencies[l.declared.index], ecosystem.Assessment{}
	if l.declared.index < len(p.assessments) {
		a = p.assessments[l.declared.index]
	}
	if of.MetadataError != nil {
		problem := a.Err
		if of.metadataPartial {
			var failed []string
			for _, u := range a.Unanswered {
				failed = append(failed, nugetUnanswered(u))
			}
			problem = strings.Join(failed, "; ")
		} else {
			problem = nugetProblem(problem)
		}
		l.row.MetadataError, l.row.metadataPartial = stringPtr(logging.RedactCredentials(problem)), of.metadataPartial
	}
	adapter, ok := p.adapter.(*nuget.Adapter)
	if !ok || l.model == nil {
		return l
	}
	if _, suits := adapter.Frameworks(p.project, dep); len(suits) > 0 {
		l.row.Platform = stringPtr(strings.Join(suits, ", "))
	}
	l.row.UpdateTarget, l.row.UpdateTargetCompatibility, l.row.UpdateTargetLimit = of.UpdateTarget, of.UpdateTargetCompatibility, of.UpdateTargetLimit
	if of.UpdateTarget != nil && of.UpdateTargetCompatibility == nil {
		l.row.UpdateTargetCompatibility = stringPtr("unknown")
	}
	for _, v := range a.Versions { // newest first
		if v.Unlisted {
			continue
		}
		if l.row.LatestVersion == nil {
			l.row.LatestVersion = stringPtr(v.Version)
		}
		if !v.Prerelease {
			l.row.LatestStable = stringPtr(v.Version)
			break
		}
	}
	at := nugetInUse(row, dep, a)
	facts, _ := adapter.VersionFacts(p.project, row.Package, at)
	inUse := *l.model
	inUse.Advisories, inUse.Deprecated = facts.Advisories, ""
	for _, v := range a.Versions {
		if order, ok := (nugetversion.Versioning{}).Compare(v.Version, at); ok && order == 0 {
			inUse.Deprecated = v.Deprecated
		}
	}
	if update := deref(l.row.UpdateTarget); update != "" && (nugetversion.Versioning{}).Floor(dep.Spec) == "" && !ecosystem.Newer(nugetversion.Versioning{}, update, at) {
		// A computed version can differ per framework, and the target is that
		// of the lowest one: this framework is there already.
		inUse.Update = ""
		l.row.UpdateTarget, l.row.UpdateTargetCompatibility, l.row.UpdateTargetLimit = nil, nil, nil
	}
	l.model = &inUse
	l.row.setAdvisories(&inUse, nugetProblem(a.AdvisoryErr))
	deprecated := inUse.Deprecated != ""
	l.row.Deprecated = &deprecated
	for _, reason := range facts.DeprecationReasons {
		if !containsFold(l.row.DeprecationReasons, reason) {
			l.row.DeprecationReasons = append(l.row.DeprecationReasons, reason)
		}
	}
	l.row.AlternatePackage = stringPtr(facts.AlternatePackage)
	return l
}

// nugetInUse is the version row is at: the one restore gave it, or else the
// lowest its declaration asks for, or what restore would give a float.
func nugetInUse(row cliPackageRow, dep ecosystem.Dependency, a ecosystem.Assessment) string {
	return cmp.Or(deref(row.ResolvedVersion), a.Resolved, dep.Resolved, nugetversion.Versioning{}.Floor(dep.Spec))
}

// nugetUnanswered is nugetProblem of a source that failed beside others.
func nugetUnanswered(u ecosystem.SourceProblem) string {
	return nugetProblem("source " + u.Source + " failed: " + u.Err)
}

// nugetProblem is a source's failure in the TUI's words: "source company did
// not answer". Another error stays as it is.
func nugetProblem(problem string) string {
	var out []string
	for _, part := range strings.Split(problem, "; source ") {
		if len(out) > 0 {
			part = "source " + part
		}
		if name, _, ok := sourceNamed(part); ok {
			if worded := sourceProblem("", part); strings.Contains(worded, name) {
				part = "source " + worded
			}
		}
		out = append(out, part)
	}
	return strings.Join(out, "; ")
}

// nugetNotes are the warnings of listed, rows of .NET projects: the versions
// in use no source lists while every listed one is older, as a mistyped 9.9.9
// is, and the audit sources without vulnerability data, which restore warns of
// too (NU1905).
func nugetNotes(listed []ecoListed) []string {
	var notes []string
	add := func(note string) {
		if !slices.Contains(notes, note) {
			notes = append(notes, note)
		}
	}
	for _, l := range listed {
		if l.model == nil {
			continue
		}
		p, i := l.declared.project, l.declared.index
		at := nugetInUse(l.row, p.project.Dependencies[i], p.assessments[i])
		versions := p.assessments[i].Versions
		if len(versions) > 0 && at != "" && !slices.ContainsFunc(versions, func(v ecosystem.PublishedVersion) bool {
			return !ecosystem.Newer(nugetversion.Versioning{}, at, v.Version)
		}) {
			add(fmt.Sprintf("%s %s is not listed by any source", l.row.Package, at))
		}
	}
	for _, l := range listed {
		if l.declared.project == nil {
			continue
		}
		if adapter, ok := l.declared.project.adapter.(*nuget.Adapter); ok {
			for _, name := range adapter.AuditSourcesWithoutData() {
				add(fmt.Sprintf("audit source %s provides no vulnerability data", name))
			}
			break
		}
	}
	return notes
}

// everySourceFailed reports whether the sources failed for every package of
// listed, rows of .NET projects, the case list exits 3 for. noSource is set
// for a workspace without a source Guget can ask.
func everySourceFailed(listed []ecoListed, noSource bool) bool {
	asked := false
	for _, l := range listed {
		if l.declared.project == nil {
			continue
		}
		asked = true
		if a := l.declared.project.assessments[l.declared.index]; a.Err == "" || a.SourceName == "" && !noSource {
			return false
		}
	}
	return asked
}
