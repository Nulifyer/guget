package main

import (
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
)

// bulkSettlement is model.Settle's answer for the loaded projects: what
// Ctrl+U, and update without PACKAGE outside NuGet, do to each package.
type bulkSettlement struct {
	model.Settlement
	owners map[*model.Project]*ecoProject
	// packages are Moves by package, in the order settleEcoPackages got them.
	packages [][]model.SettledMove
}

// settleEcoPackages settles an update of packages, each the declarations in
// scope of one package, in the workspace of projects.
func settleEcoPackages(projects []*ecoProject, packages [][]ecoRef, includePinned, everyProject bool) bulkSettlement {
	s := bulkSettlement{owners: map[*model.Project]*ecoProject{}, packages: make([][]model.SettledMove, len(packages))}
	ws := &model.Workspace{}
	models := map[*ecoProject]*model.Project{}
	for _, p := range projects {
		mp := p.modelProject()
		ws.Projects = append(ws.Projects, mp)
		models[p], s.owners[mp] = mp, p
	}
	req := model.SettleRequest{Packages: make([][]model.Ref, len(packages)), IncludePinned: includePinned, EveryProject: everyProject}
	for i, refs := range packages {
		for _, ref := range refs {
			if mp := models[ref.project]; mp != nil {
				req.Packages[i] = append(req.Packages[i], model.Ref{Project: mp, Dep: ref.index})
			}
		}
	}
	s.Settlement = model.Settle(ws, req)
	for _, move := range s.Moves {
		s.packages[move.Of] = append(s.packages[move.Of], move)
	}
	return s
}

// ref is move's declaration.
func (s bulkSettlement) ref(move model.SettledMove) ecoRef {
	return ecoRef{s.owners[move.Ref.Project], move.Ref.Dep}
}

// project is the name of ref's project.
func (s bulkSettlement) project(ref model.Ref) string { return ecoProjectName(s.owners[ref.Project]) }

// update is what moves, those of one package, write.
func (s bulkSettlement) update(moves []model.SettledMove) ecoUpdate {
	var up ecoUpdate
	var caps []model.Cap
	for _, move := range moves {
		ref, dep := s.ref(move), move.Ref.Dependency()
		if move.Cap != nil {
			caps = append(caps, *move.Cap)
		}
		switch {
		case move.Along:
		case move.To != "":
			up.edited, up.versions = append(up.edited, ref), append(up.versions, move.To)
			if !slices.Contains(up.targets, move.To) {
				up.targets = append(up.targets, move.To)
			}
		case move.Why == model.WhyReadOnly:
			up.readOnly++
			if up.readOnlyReason == "" {
				up.readOnlyReason = dep.Edit.Reason
			}
		case move.Why == model.WhyPinned, move.Why == model.WhyHeld:
			up.pins = append(up.pins, ref)
		case move.Why == model.WhyLoading:
			up.loading++
		default:
			up.skipped++
			up.unchanged = append(up.unchanged, ref)
			up.unchangedVersions = append(up.unchangedVersions, newEcoPackageRow(ref.project, ref.index).eco.At())
		}
	}
	up.capped = capNotes(caps, s.owners)
	return up
}

// stopText says what keeps move below the version its project could take
// alone, after the package's name: "stops at 1.1.0 in pom.xml, not 1.3.0: it
// shares its version with b"; "" when nothing does, or when a count says it
// (a pin, a hold, a read-only declaration) or a cap note does. stays is the
// verb for one that does not move.
func (s bulkSettlement) stopText(move model.SettledMove, stays string) string {
	in := s.project(move.Ref)
	switch {
	case move.By != nil:
		return stays + " in " + in + ": " + blockerConflict(*move.By)
	case move.Why == model.WhyShared:
		return stopsAt(move.To, in, move.Own, move.Package)
	case move.Why != model.WhyEntry:
		return ""
	case move.To == "":
		return stays + " in " + in + ", not " + move.Own + ": it shares its version with " + s.project(move.With)
	}
	return stopsAt(move.To, in, move.Own, s.project(move.With))
}

// writes reports whether an update edits one of moves.
func writes(moves []model.SettledMove) bool {
	return slices.ContainsFunc(moves, func(m model.SettledMove) bool { return m.To != "" })
}

// anyStays reports whether one of moves has a version to move to and stays
// for one of reasons.
func anyStays(moves []model.SettledMove, reasons ...model.Why) bool {
	return slices.ContainsFunc(moves, func(m model.SettledMove) bool {
		return m.To == "" && m.Own != "" && slices.Contains(reasons, m.Why)
	})
}

// entryUsers are the projects outside covered with a declaration that takes
// its version from where one of covered does, a definition or an entry of the
// same package, and which of their dependencies decide that version: those,
// and all that an adapter weighs versions with (ecosystem.UpdateBlockers).
func entryUsers(projects, covered []*ecoProject) (users []*ecoProject, keep func(ecosystem.ID, ecosystem.Dependency) bool) {
	used := map[string]bool{}
	entry := func(id ecosystem.ID, dep ecosystem.Dependency) string {
		return dep.VersionOwner + "\x00" + model.PackageKey(id, dep.Name)
	}
	for _, p := range covered {
		for _, dep := range p.project.Dependencies {
			if dep.VersionOwner == "" || dep.Role == ecosystem.RoleIndirect {
				continue
			}
			used[entry(p.project.Ecosystem, dep)] = true
			if key := model.VersionDefinition(p.project.Ecosystem, dep); key != "" {
				used[key] = true
			}
		}
	}
	shares := func(id ecosystem.ID, dep ecosystem.Dependency) bool {
		return dep.Role != ecosystem.RoleIndirect && (used[model.VersionDefinition(id, dep)] || dep.VersionOwner != "" && used[entry(id, dep)])
	}
	weighs := map[ecosystem.ID]bool{}
	for _, p := range projects {
		if !slices.Contains(covered, p) && slices.ContainsFunc(p.project.Dependencies, func(dep ecosystem.Dependency) bool { return shares(p.project.Ecosystem, dep) }) {
			users = append(users, p)
			_, weighs[p.project.Ecosystem] = p.adapter.(ecosystem.UpdateBlockers)
		}
	}
	return users, func(id ecosystem.ID, dep ecosystem.Dependency) bool {
		return shares(id, dep) || weighs[id] && dep.Role != ecosystem.RoleIndirect
	}
}
