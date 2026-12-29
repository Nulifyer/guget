package main

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
)

// bulkSettlement is model.Settle's answer for the loaded projects: what
// Ctrl+U, and update without PACKAGE outside NuGet, do to each package.
type bulkSettlement struct {
	model.Settlement
	workspace *model.Workspace
	owners    map[*model.Project]*ecoProject
	projects  []*ecoProject
	// packages are Moves by package, in the order settleEcoPackages got them.
	packages [][]model.SettledMove
}

// settleEcoPackages settles an update of packages, each the declarations in
// scope of one package, in the workspace of projects.
func settleEcoPackages(projects []*ecoProject, packages [][]ecoRef, includePinned, everyProject bool) bulkSettlement {
	return settleEco(projects, packages, model.SettleRequest{IncludePinned: includePinned, EveryProject: everyProject})
}

// settleEco is settleEcoPackages for any request; packages are its Packages.
func settleEco(projects []*ecoProject, packages [][]ecoRef, req model.SettleRequest) bulkSettlement {
	s := bulkSettlement{projects: projects, owners: map[*model.Project]*ecoProject{}, packages: make([][]model.SettledMove, len(packages))}
	ws := &model.Workspace{}
	models := map[*ecoProject]*model.Project{}
	for _, p := range projects {
		mp := p.modelProject()
		ws.Projects = append(ws.Projects, mp)
		models[p], s.owners[mp] = mp, p
	}
	s.workspace = ws
	req.Packages = make([][]model.Ref, len(packages))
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

// settleEcoPackage settles an update of one package, whose declarations in
// scope are refs, in the workspace of projects: u, U, v, and update PACKAGE.
// What it moves, asks about, and says of what stays all come from there.
func settleEcoPackage(projects []*ecoProject, refs []ecoRef, req model.SettleRequest) ecoUpdate {
	return settleEco(projects, [][]ecoRef{refs}, req).single(projects, refs, req)
}

// single is the settlement of req, of one package, as its update.
func (s bulkSettlement) single(projects []*ecoProject, refs []ecoRef, req model.SettleRequest) ecoUpdate {
	up := s.update(s.Moves)
	up.scope = ecoProjectsIn(refs)
	up.stop, up.waiting = s.Stop, s.Waiting
	up.linked = slices.DeleteFunc(slices.Clone(s.Linked), func(v string) bool { return !slices.Contains(up.targets, v) })
	for _, move := range s.Moves {
		if move.NeedsYes() && !move.Along {
			up.asks = append(up.asks, s.ref(move))
		}
		note := ""
		switch {
		case move.Along || move.Why == model.WhyNeeds && move.To == "":
			continue // said once, as stop
		case move.Why != model.WhyUnanswered:
			note = s.stopText(move, "stays")
		case move.Unread != "":
			up.unanswered = cmp.Or(up.unanswered, move.Unread)
		default:
			if a := move.Ref.Assessment(); a != nil && a.Err != "" {
				up.unanswered = cmp.Or(up.unanswered, strings.TrimPrefix(a.Err, move.Ref.Dependency().Name+": ")+" ("+s.project(move.Ref)+")")
			}
		}
		switch {
		case note == "":
		case move.To != "":
			if !slices.Contains(up.stops, note) {
				up.stops = append(up.stops, note)
				if move.Why == model.WhyEntry || move.Why == model.WhyNeeds {
					up.limited = append(up.limited, note)
				}
			}
		default:
			if up.kept++; !slices.Contains(up.stays, note) {
				up.stays = append(up.stays, note)
			}
		}
	}
	for _, move := range s.Also {
		ref := s.ref(move)
		if req.Needs == model.AddNeeded && !move.SameEntry {
			up.asks = append(up.asks, ref)
		}
		if move.Role == model.RoleNeeded {
			up.edited, up.versions, up.with = append(up.edited, ref), append(up.versions, move.To), append(up.with, ref)
			continue
		}
		up.along, up.alongVersions = append(up.along, ref), append(up.alongVersions, move.To)
		if note := move.Ref.Dependency().Name + " has no " + move.To; move.Lacks && !slices.Contains(up.lacks, note) {
			up.lacks = append(up.lacks, note)
		}
	}
	for _, need := range s.Passed {
		up.passed = append(up.passed, passedNote(projects, need.Blocker))
	}
	if req.Needs == model.IgnoreNeeds && len(withLinked(up.scope, projects)) == len(up.scope) {
		return up // a picked version is only read for linked projects
	}
	for _, read := range s.Reads {
		up.reads = append(up.reads, s.ref(model.SettledMove{Ref: read.Ref}))
		up.readVersions = append(up.readVersions, read.To)
	}
	return up
}

// settledRow is what u, and update PACKAGE, write for a row: to[i] into its
// i-th declaration, empty where it stays, and what must move with it
// (model.BlockersOf).
type settledRow struct {
	to    []string
	needs []model.Blocker
	// why and compat are, for each declaration, what keeps it below its own
	// target and how its project takes to.
	why    []model.Why
	compat []ecosystem.Compatibility
	// unanswered is what a source said that failed; nothing is written then.
	unanswered string
}

// settleRow is what u writes for the row of refs, among projects, as req asks
// for it; pastHold is set when it goes past the row's hold, which the detail
// panel says can take an edit by hand. The TUI's rows and those of list and
// show come from here. It reports false when an answer is still missing.
func settleRow(projects []*ecoProject, refs []ecoRef, req model.SettleRequest, pastHold bool) (settledRow, bool) {
	s := settleEco(projects, [][]ecoRef{refs}, req)
	up := s.single(projects, refs, req)
	row := settledRow{to: make([]string, len(refs)), why: make([]model.Why, len(refs)), compat: make([]ecosystem.Compatibility, len(refs)), unanswered: up.unanswered}
	if up.waiting != "" || up.loading > 0 || len(s.Moves) != len(refs) {
		return row, false
	}
	for i, move := range s.Moves {
		row.why[i] = move.Why
	}
	if up.unanswered != "" || !pastHold && up.holdRefusal(func(path string) string { return path }) != "" {
		return row, true
	}
	for i, move := range s.Moves {
		row.to[i], row.compat[i] = move.To, move.Compat()
	}
	if len(up.with) > 0 {
		own := model.NewRow(s.of(s.Moves), "")
		if shown, changed := own.Settled(row.to, nil); changed {
			row.needs = model.BlockersOf(s.workspace, &shown, req.EveryProject)
		}
	}
	return row, true
}

// singleRequest asks for an update of one package: what u, U and v, and
// update PACKAGE with and without --version, are given.
type singleRequest struct {
	// refs are the declarations in scope, and row the row the update starts
	// from: the one the key was pressed on, or refs as one row.
	refs []ecoRef
	row  model.Row
	// version is the version picked, or "" for the update target.
	version string
	// everyProject is set for an update of all projects.
	everyProject bool
}

// singleUpdate is what an update of one package does, and what stands in its
// way.
type singleUpdate struct {
	ecoUpdate
	// refusal is why it cannot be made whatever the user answers, or "".
	refusal string
	// failed are the sources that did not answer for what it moves, whose
	// versions its choice lacks: the user has to agree to it, as to asks. A
	// version picked was not chosen from them.
	failed []ecosystem.SourceProblem
}

// updateOne decides an update of one package for the TUI and the CLI, which
// differ only in how they ask and what they print. rel shows a path.
func updateOne(projects []*ecoProject, req singleRequest, rel func(string) string) singleUpdate {
	if req.version == "" {
		one := singleUpdate{ecoUpdate: settleEcoPackage(projects, req.refs, keyRequest(req.everyProject, goesPastHold(req.row)))}
		one.refusal, one.failed = one.holdRefusal(rel), unansweredOf(one.edited)
		return one
	}
	one := singleUpdate{ecoUpdate: settleEcoPackage(projects, req.refs, model.SettleRequest{Pick: exactPick(req.version),
		Options: model.UpdateOptions{Exact: true, Downgrade: true}, Needs: model.IgnoreNeeds, EveryProject: req.everyProject})}
	one.refusal = cmp.Or(unwritable(req), one.holdRefusal(rel))
	return one
}

// goesPastHold reports whether u on row goes past a hold: nothing newer is
// inside it, and u offers what it would take without the hold.
func goesPastHold(row model.Row) bool { return row.Update == "" && row.PastHold != "" }

// ecoKeyPick is the version u writes into one declaration's row; with
// pastHold, u takes the version past the row's hold where nothing newer is
// inside it.
func ecoKeyPick(pastHold bool) model.UpdatePick {
	return func(r model.Row) (string, bool) {
		if r.State == model.Loading {
			return "", true
		}
		target := r.UpdateTo()
		if target == "" && pastHold {
			target = r.PastHold
		}
		return target, false
	}
}

// keyRequest is the request of u and U, which ask before they move a pin.
func keyRequest(everyProject, pastHold bool) model.SettleRequest {
	return model.SettleRequest{Pick: ecoKeyPick(pastHold), Needs: model.AddNeeded, EveryProject: everyProject}
}

// unwritable is why the version picked cannot be written into one of the
// declarations, or "". A hold is left to holdRefusal.
func unwritable(req singleRequest) string {
	for _, ref := range req.refs {
		dep, v := ref.project.project.Dependencies[ref.index], ref.project.adapter.Versioning()
		if !dep.Edit.Supported || dep.Held {
			continue
		}
		if _, version := v.Compare(req.version, req.version); !version && validAddVersion(ref.project, req.version) {
			continue // a range, written as given
		}
		if _, ok := v.Rewrite(dep.EffectiveSpec, req.version); !ok {
			return fmt.Sprintf("%s names no version Guget can rewrite; edit %s in %s", dep.EffectiveSpec, dep.Name, filepath.Base(dep.VersionOwner))
		}
	}
	return ""
}

// rowOf is refs as one row.
func rowOf(refs []ecoRef) model.Row {
	models := map[*ecoProject]*model.Project{}
	of := make([]model.Ref, len(refs))
	for i, ref := range refs {
		if models[ref.project] == nil {
			models[ref.project] = ref.project.modelProject()
		}
		of[i] = model.Ref{Project: models[ref.project], Dep: ref.index}
	}
	return model.NewRow(of, "")
}

// passedNote says what a project linked to the ones updated has against the
// update, which leaves it alone: "Auto 1.0.0 in L.csproj needs >=2.0.0".
func passedNote(projects []*ecoProject, need model.Blocker) string {
	if need.Minimum == "" || need.Ceiling != "" {
		return conflictIn(projects, need)
	}
	return need.Name + " " + need.Requested + " in " + projectAmong(projects, need.Project) + " needs " + need.Minimum
}

// readOnlyNotes say what stays because Guget cannot edit it, once for each
// reason: "2 outdated read-only declaration(s) of A, B left unchanged: ...".
func (s bulkSettlement) readOnlyNotes() []string {
	type group struct {
		reason string
		count  int
		names  []string
	}
	var groups []*group
	for _, move := range s.Moves {
		if move.Why != model.WhyReadOnly || move.Own == "" {
			continue
		}
		d := move.Ref.Dependency()
		reason := cmp.Or(strings.TrimSuffix(d.Edit.Reason, "."), "Guget cannot edit their version")
		at := slices.IndexFunc(groups, func(g *group) bool { return g.reason == reason })
		if at < 0 {
			groups, at = append(groups, &group{reason: reason}), len(groups)
		}
		if groups[at].count++; !slices.Contains(groups[at].names, d.Name) {
			groups[at].names = append(groups[at].names, d.Name)
		}
	}
	notes := make([]string, len(groups))
	for i, g := range groups {
		notes[i] = fmt.Sprintf("%d outdated read-only declaration(s) of %s left unchanged: %s", g.count, namesText(g.names), g.reason)
	}
	return notes
}

// passedNotes are the passedNotes of an update of many packages, each after
// the package's name.
func (s bulkSettlement) passedNotes() []string {
	var notes []string
	for _, need := range s.Passed {
		name := s.packages[need.Of][0].Ref.Dependency().Name
		if note := name + ": " + passedNote(s.projects, need.Blocker); !slices.Contains(notes, note) {
			notes = append(notes, note)
		}
	}
	return notes
}

// exactPick is what v and update --version write: version.
func exactPick(version string) model.UpdatePick {
	return func(r model.Row) (string, bool) { return versionUnlessAt(r, version), false }
}

// ref is move's declaration.
func (s bulkSettlement) ref(move model.SettledMove) ecoRef {
	return ecoRef{s.owners[move.Ref.Project], move.Ref.Dep}
}

// of are the declarations of moves.
func (s bulkSettlement) of(moves []model.SettledMove) []model.Ref {
	refs := make([]model.Ref, len(moves))
	for i, move := range moves {
		refs[i] = move.Ref
	}
	return refs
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
	case move.By != nil && move.To != "":
		return "stops at " + move.To + " in " + in + ", not " + move.Own + ": " + conflictIn(s.projects, *move.By)
	case move.By != nil:
		return stays + " in " + in + ": " + conflictIn(s.projects, *move.By)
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

// versionSharers reports which declarations have a say in the version an
// update of refs writes: those that take theirs from an entry or a definition
// one of refs does.
func versionSharers(refs []ecoRef) func(ecosystem.ID, ecosystem.Dependency) bool {
	used := map[string]bool{}
	entry := func(id ecosystem.ID, dep ecosystem.Dependency) string {
		return dep.VersionOwner + "\x00" + model.PackageKey(id, dep.Name)
	}
	for _, ref := range refs {
		id, dep := ref.project.project.Ecosystem, ref.project.project.Dependencies[ref.index]
		if dep.VersionOwner != "" {
			used[entry(id, dep)] = true
		}
		if key := model.VersionDefinition(id, dep); key != "" {
			used[key] = true
		}
	}
	return func(id ecosystem.ID, dep ecosystem.Dependency) bool {
		return dep.Role != ecosystem.RoleIndirect && (used[model.VersionDefinition(id, dep)] || dep.VersionOwner != "" && used[entry(id, dep)])
	}
}

// entryUsers are the projects outside covered with a declaration that takes
// its version from where one of covered does, a definition or an entry of the
// same package, and which of their dependencies decide that version: those,
// and all that an adapter weighs versions with (ecosystem.UpdateBlockers).
func entryUsers(projects, covered []*ecoProject) (users []*ecoProject, keep func(ecosystem.ID, ecosystem.Dependency) bool) {
	shares := versionSharers(declarationsOf(covered, func(_ ecosystem.ID, dep ecosystem.Dependency) bool {
		return dep.VersionOwner != "" && dep.Role != ecosystem.RoleIndirect
	}))
	weighs := map[ecosystem.ID]bool{}
	for _, p := range declaring(projects, shares) {
		if !slices.Contains(covered, p) {
			users = append(users, p)
			_, weighs[p.project.Ecosystem] = p.adapter.(ecosystem.UpdateBlockers)
		}
	}
	return users, func(id ecosystem.ID, dep ecosystem.Dependency) bool {
		return shares(id, dep) || weighs[id] && dep.Role != ecosystem.RoleIndirect
	}
}

// namesText is "A, B, C and 4 more": the first three of names, and how many
// are left.
func namesText(names []string) string {
	if len(names) <= 3 {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:3], ", "), len(names)-3)
}
