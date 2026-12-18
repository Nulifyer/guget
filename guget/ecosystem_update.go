package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
)

// ecoUpdate is a planned version change of one package's declarations in an
// ecosystem other than NuGet. The TUI's u/a/U/A and v, and the CLI's
// update, plan it the same way: model.ChooseUpdate picks each
// declaration's target from the rows, then makeChanges asks the adapter.
type ecoUpdate struct {
	edited   []ecoRef // the declarations the update moves
	versions []string // versions[i] is the version edited[i] moves to
	// changes are the manifest edits makeChanges planned; changeRefs[i] is
	// the declaration changes[i] writes, to changeVersions[i].
	changes        []edit.Change
	changeRefs     []ecoRef
	changeVersions []string
	// moves are the lockfile moves of the declarations that move inside
	// their declared spec: one per package and lockfile, waiting for the
	// project's restore (pendingMove). moved[i] is such a declaration,
	// moving to movedVersions[i].
	moves         []pendingMove
	moved         []ecoRef
	movedVersions []string
	// targets are the distinct versions written, in the order chosen, and
	// linked those of them projects linked by project references share
	// where their own would differ (model.UpdateChoice.Linked).
	targets, linked []string
	// skipped declarations are already at or past their target; loading
	// ones have no assessment yet; again ones cannot be written together
	// with another change of their file and need another run; readOnly ones cannot be edited.
	skipped, loading, again, readOnly int
	// pinned are exact pins a bulk TUI update left behind their target.
	pinned int
	// pins are every exact pin skipPins left where it is (the CLI lists
	// each as "skip (pinned)").
	pins []ecoRef
	// readOnlyReason is the adapter's reason for the first read-only one.
	readOnlyReason string
	// unchanged are the skipped declarations, with the version each is at.
	unchanged         []ecoRef
	unchangedVersions []string
	// capped say which declarations stay because a project referencing
	// theirs stays lower (model.UpdateChoice.Capped): "M.csproj stays at
	// 6.0.0: S6.csproj pins Npgsql to [6.0.0]".
	capped []string
	// behind warns that an update of one project leaves projects linked to
	// it lower (behindNote), or is empty.
	behind string
	// unread says what was not read to check what the update needs
	// (readFailureNote), or is empty.
	unread string
}

// behindNote is the warning for an update of the declarations in scope
// that moves edited[i] to versions[i] and leaves declarations among all,
// outside scope, in projects linked to theirs by project references,
// lower: "S6.csproj and S8.csproj are linked and stay at 1.0.0; U updates
// them too". The update goes ahead: moving one project is the user's
// choice. It logs each such declaration, and which ones restore may refuse
// as a downgrade. "" when there are none.
func behindNote(name string, all, scope, edited []ecoRef, versions []string) string {
	names, ats := leftBehind(name, all, scope, edited, versions)
	if len(names) == 0 {
		return ""
	}
	who := strings.Join(names, " and ")
	if len(names) > 2 {
		who = fmt.Sprintf("%s and %d more linked projects", names[0], len(names)-1)
	}
	verb := "are linked and stay"
	if len(names) == 1 {
		verb = "is linked and stays"
	}
	if len(slices.Compact(slices.Sorted(slices.Values(ats)))) == 1 {
		return fmt.Sprintf("%s %s at %s; U updates %s too", who, verb, ats[0], map[bool]string{true: "it", false: "them"}[len(names) == 1])
	}
	return fmt.Sprintf("%s %s lower; U updates %s too", who, verb, map[bool]string{true: "it", false: "them"}[len(names) == 1])
}

// leftBehind are the projects behindNote names and the version each stays
// at, and logs them.
func leftBehind(name string, all, scope, edited []ecoRef, versions []string) (names, ats []string) {
	mall, owners := modelRefs(all)
	index := make(map[ecoRef]int, len(all))
	for i, r := range all {
		index[r] = i
	}
	inScope := make(map[model.Ref]bool, len(scope))
	for _, r := range scope {
		if j, ok := index[r]; ok {
			inScope[mall[j]] = true
		}
	}
	var medited []model.Ref
	var mversions []string
	for i, r := range edited {
		if j, ok := index[r]; ok && i < len(versions) {
			medited = append(medited, mall[j])
			mversions = append(mversions, versions[i])
		}
	}
	// A project that takes the version from an entry the update writes
	// moves with it.
	written := map[string]bool{}
	for _, r := range medited {
		written[r.Dependency().VersionOwner] = true
	}
	for _, b := range model.LeftBehind(mall, medited, mversions) {
		if owner := b.Ref.Dependency().VersionOwner; owner != "" && written[owner] {
			continue
		}
		if inScope[b.Ref] {
			continue // the update's own caps say why it stays
		}
		project := ecoProjectName(owners[b.Ref.Project])
		names = append(names, project)
		ats = append(ats, b.At)
		if b.References {
			logging.Warn("%s builds against a project updated alone and stays at %s %s; restore may refuse it as a downgrade until it moves too", project, name, b.At)
		} else {
			logging.Warn("%s is linked to a project updated alone and stays at %s %s", project, name, b.At)
		}
	}
	return names, ats
}

// planEcoUpdate plans moving each declaration in refs to the version pick
// returns for its row: empty leaves it alone, and loading reports that its
// assessment has not arrived. Each declaration moves to its own target, so
// one project's target is never written into another.
func planEcoUpdate(ctx context.Context, refs []ecoRef, pick model.UpdatePick) (ecoUpdate, error) {
	up := chooseEcoUpdate(refs, model.UpdateOptions{}, pick)
	err := up.makeChanges(ctx)
	return up, err
}

// chooseEcoUpdate is the first half of planEcoUpdate: model.ChooseUpdate
// picks each declaration's target from the rows alone, reading no file, so
// the TUI can run it on the event loop. opts.SkipPins leaves exact pins
// where they are, keeps holds, and counts those it left behind their
// target.
func chooseEcoUpdate(refs []ecoRef, opts model.UpdateOptions, pick model.UpdatePick) ecoUpdate {
	mrefs, owners := modelRefs(refs)
	c := model.ChooseUpdate(mrefs, opts, pick)
	return ecoUpdate{
		edited:            ecoRefsOf(c.Edited, owners),
		versions:          c.Versions,
		targets:           c.Targets,
		linked:            c.Linked,
		skipped:           c.Skipped,
		loading:           c.Loading,
		again:             c.Again,
		readOnly:          c.ReadOnly,
		pinned:            c.Pinned,
		pins:              ecoRefsOf(c.Pins, owners),
		readOnlyReason:    c.ReadOnlyReason,
		unchanged:         ecoRefsOf(c.Unchanged, owners),
		unchangedVersions: c.UnchangedVersions,
		capped:            capNotes(c.Capped, owners),
	}
}

// capNotes word caps for the status and the log.
func capNotes(caps []model.Cap, owners map[*model.Project]*ecoProject) []string {
	var notes []string
	for _, cap := range caps {
		stays, by := owners[cap.Ref.Project], owners[cap.By.Project]
		if stays == nil || by == nil {
			continue
		}
		at := newEcoPackageRow(stays, cap.Ref.Dep).eco.At()
		d := cap.By.Dependency()
		why := stayReason(ecoProjectName(by), d.Name, d.EffectiveSpec, newEcoPackageRow(by, cap.By.Dep).eco.At(), d.Pinned || d.Held, !d.Edit.Supported)
		note := stayNote(ecoProjectName(stays), at, why)
		if cap.To != "" {
			note = stopNote(ecoProjectName(stays), cap.To, why)
		}
		if !slices.Contains(notes, note) {
			notes = append(notes, note)
		}
	}
	return notes
}

// stayNote is "M.csproj stays at 6.0.0: S6.csproj pins Npgsql to
// [6.0.0]": project stays at version because of why.
func stayNote(project, at, why string) string {
	return project + " stays at " + at + ": " + why
}

// stopNote is "M.csproj stops at 1.5.0: S6.csproj pins Db to [1.5.0]":
// project moves to version, no further, because of why.
func stopNote(project, version, why string) string {
	return project + " stops at " + version + ": " + why
}

// stayReason is why a project referencing another keeps it where it is:
// its own declaration of name, written spec, at version at, is pinned
// (an exact pin or a hold), read-only, or simply stays.
func stayReason(project, name, spec, at string, pinned, readOnly bool) string {
	switch {
	case pinned:
		return project + " pins " + name + " to " + spec
	case readOnly:
		return project + "'s " + name + " is read-only at " + at
	}
	return project + " stays at " + at
}

// without is up less the declarations edited[j] for each j in drop, before
// makeChanges plans it: those stay where they are.
func (up ecoUpdate) without(drop map[int]*model.Blocker) ecoUpdate {
	edited, versions, linked := up.edited, up.versions, up.linked
	up.edited, up.versions, up.targets, up.linked = nil, nil, nil, nil
	for j, ref := range edited {
		if _, dropped := drop[j]; dropped {
			continue
		}
		up.edited = append(up.edited, ref)
		up.versions = append(up.versions, versions[j])
		if !slices.Contains(up.targets, versions[j]) {
			up.targets = append(up.targets, versions[j])
			if slices.Contains(linked, versions[j]) {
				up.linked = append(up.linked, versions[j])
			}
		}
	}
	return up
}

// modelRefs are refs as the row model reads them, with one model project
// for each of the TUI's, and the map back.
func modelRefs(refs []ecoRef) ([]model.Ref, map[*model.Project]*ecoProject) {
	byProject := make(map[*ecoProject]*model.Project)
	owners := make(map[*model.Project]*ecoProject)
	out := make([]model.Ref, len(refs))
	for i, ref := range refs {
		mp, ok := byProject[ref.project]
		if !ok {
			mp = ref.project.modelProject()
			byProject[ref.project], owners[mp] = mp, ref.project
		}
		out[i] = model.Ref{Project: mp, Dep: ref.index}
	}
	return out, owners
}

// ecoRefsOf maps model references back to the TUI's projects.
func ecoRefsOf(refs []model.Ref, owners map[*model.Project]*ecoProject) []ecoRef {
	if len(refs) == 0 {
		return nil
	}
	out := make([]ecoRef, len(refs))
	for i, ref := range refs {
		out[i] = ecoRef{owners[ref.Project], ref.Dep}
	}
	return out
}

// makeChanges is the second half of planEcoUpdate: the adapters plan each
// chosen version, as a manifest edit or, inside the declared spec, as the
// package manager's own lockfile move. They read the files, and some ask a
// registry (LibMan for a version's file list, npm and Python for the
// version their tool would pick), so the TUI runs it off the event loop.
// It runs no command.
func (up *ecoUpdate) makeChanges(ctx context.Context) error {
	up.changes, up.changeRefs, up.changeVersions = nil, nil, nil
	up.moves, up.moved, up.movedVersions = nil, nil, nil
	moveAt := make(map[string]int)
	// Declarations of one project written in one file go together, when
	// the adapter writes them in one change (ecosystem.JointUpdater).
	joint := map[int][]int{}
	jointAt := map[string]int{}
	for i, ref := range up.edited {
		if _, ok := ref.project.adapter.(ecosystem.JointUpdater); !ok {
			continue
		}
		key := ref.project.project.Manifest + "\x00" + ref.project.project.Dependencies[ref.index].VersionOwner
		if first, seen := jointAt[key]; seen {
			joint[first] = append(joint[first], i)
			joint[i] = nil
			continue
		}
		jointAt[key] = i
		joint[i] = []int{i}
	}
	for i, ref := range up.edited {
		var update ecosystem.Update
		var err error
		switch members, ok := joint[i]; {
		case ok && len(members) == 0:
			continue // written with the first of its file
		case len(members) > 1:
			deps, versions := make([]int, len(members)), make([]string, len(members))
			for k, j := range members {
				deps[k], versions[k] = up.edited[j].index, up.versions[j]
			}
			update, err = ref.project.adapter.(ecosystem.JointUpdater).UpdateVersions(ctx, ref.project.project, deps, versions)
		default:
			update, err = ref.project.adapter.UpdateVersion(ctx, ref.project.project, ref.index, up.versions[i])
		}
		if err != nil {
			return err
		}
		for _, change := range update.Changes {
			up.changes = append(up.changes, change)
			up.changeRefs = append(up.changeRefs, ref)
			up.changeVersions = append(up.changeVersions, up.versions[i])
		}
		if len(update.Commands) == 0 || len(update.Commands[0].Argv) == 0 {
			continue
		}
		up.moved = append(up.moved, ref)
		up.movedVersions = append(up.movedVersions, up.versions[i])
		key := ecosystem.CommandsKey(update.Commands)
		if at, seen := moveAt[key]; seen {
			if manifest := ref.project.project.Manifest; !slices.Contains(up.moves[at].manifests, manifest) {
				up.moves[at].manifests = append(up.moves[at].manifests, manifest)
			}
			continue
		}
		moveAt[key] = len(up.moves)
		lockfile := ref.project.project.Lockfile
		if lockfile == "" {
			lockfile = ref.project.project.Manifest
		}
		up.moves = append(up.moves, pendingMove{eco: ref.project.project.Ecosystem, name: ref.project.project.Dependencies[ref.index].Name,
			version: up.versions[i], lockfile: lockfile, manifests: []string{ref.project.project.Manifest}, commands: update.Commands})
	}
	up.leaveConflicts(func(ref ecoRef) []ecoRef {
		refs := []ecoRef{ref}
		for _, j := range joint[slices.Index(up.edited, ref)] {
			refs = append(refs, up.edited[j])
		}
		return refs
	})
	return nil
}

// leaveConflicts leaves out, and counts in again, the declarations with a
// planned change that cannot be written together with an earlier one of its
// file. with are the declarations planned together with ref, itself
// included.
func (up *ecoUpdate) leaveConflicts(with func(ref ecoRef) []ecoRef) {
	_, conflicts := edit.Merge(up.changes)
	if len(conflicts) == 0 {
		return
	}
	out := map[ecoRef]bool{}
	for _, i := range conflicts {
		for _, ref := range with(up.changeRefs[i]) {
			out[ref] = true
		}
	}
	up.again += len(out)
	all := *up
	up.edited, up.versions = nil, nil
	up.changes, up.changeRefs, up.changeVersions = nil, nil, nil
	for i, ref := range all.edited {
		if !out[ref] {
			up.edited, up.versions = append(up.edited, ref), append(up.versions, all.versions[i])
		}
	}
	for i, ref := range all.changeRefs {
		if !out[ref] {
			up.changes, up.changeRefs = append(up.changes, all.changes[i]), append(up.changeRefs, ref)
			up.changeVersions = append(up.changeVersions, all.changeVersions[i])
		}
	}
}

// writes are the planned changes as one transaction takes them: one for
// each file, with every edit of it.
func (up *ecoUpdate) writes() []edit.Change {
	merged, _ := edit.Merge(up.changes)
	return merged
}

// touchedByUpdate returns the projects whose lockfiles an update changes:
// each edited declaration's project, and every project using a shared
// catalog entry or property an edit changed. mark, when not nil, receives
// each declaration the update changes.
func touchedByUpdate(edited []ecoRef, projects []*ecoProject, mark func(*ecoProject, int)) []*ecoProject {
	var touched []*ecoProject
	for _, ref := range edited {
		dep := ref.project.project.Dependencies[ref.index]
		for _, p := range projects {
			for i, other := range p.project.Dependencies {
				sameEntry := dep.VersionRef != "" && other.Via == dep.Via && other.VersionRef == dep.VersionRef && other.VersionOwner == dep.VersionOwner
				if sameEntry || (p == ref.project && i == ref.index) {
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

// sharedProperties says which other packages an update moves by editing a
// property their versions are taken from too: "TestVersion also sets B,
// C". Empty when no edited declaration takes its version from a property
// another package uses.
func (up *ecoUpdate) sharedProperties(projects []*ecoProject) string {
	var notes []string
	seen := make(map[string]bool)
	for _, ref := range up.edited {
		dep := ref.project.project.Dependencies[ref.index]
		if dep.Via != ecosystem.ViaProperty || dep.VersionRef == "" {
			continue
		}
		key := dep.VersionOwner + "\x00" + dep.VersionRef
		if seen[key] {
			continue
		}
		seen[key] = true
		var names []string
		for _, p := range projects {
			for _, other := range p.project.Dependencies {
				if other.Via == dep.Via && other.VersionRef == dep.VersionRef && other.VersionOwner == dep.VersionOwner &&
					!strings.EqualFold(other.Name, dep.Name) && !slices.Contains(names, other.Name) {
					names = append(names, other.Name)
				}
			}
		}
		if len(names) == 0 {
			continue
		}
		slices.SortFunc(names, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
		if len(names) > 3 {
			names = append(names[:3], fmt.Sprintf("%d more", len(names)-3))
		}
		notes = append(notes, fmt.Sprintf("%s also sets %s", dep.VersionRef, strings.Join(names, ", ")))
	}
	return strings.Join(notes, "; ")
}

// crossedHold is a held declaration (ecosystem.Dependency.Held) an update
// carries past its hold.
type crossedHold struct {
	ref ecoRef
	// spec is the hold rewritten to the update's version in its own form,
	// or empty when it has none to keep (an explicitly bounded range).
	spec string
}

// crossedHolds are the declarations the update carries past their hold.
func (up *ecoUpdate) crossedHolds() []crossedHold {
	var out []crossedHold
	for i, ref := range up.edited {
		dep := ref.project.project.Dependencies[ref.index]
		if crosses, spec := model.HoldCrossing(dep, ref.project.adapter.Versioning(), up.versions[i]); crosses {
			out = append(out, crossedHold{ref: ref, spec: spec})
		}
	}
	return out
}

// holdRefusal is why the update cannot go ahead: it would carry a
// declaration past a hold that has no form to keep, such as
// ">=3.0.0 <3.3.0", which only an edit by hand can widen. Empty when
// nothing stops it. rel shows a path as the front end does.
func (up *ecoUpdate) holdRefusal(rel func(string) string) string {
	for _, c := range up.crossedHolds() {
		if c.spec != "" {
			continue
		}
		dep := c.ref.project.project.Dependencies[c.ref.index]
		owner := dep.VersionOwner
		if owner == "" {
			owner = c.ref.project.project.Manifest
		}
		return fmt.Sprintf("%s is pinned at %q, a range Guget cannot rewrite; edit %s by hand to go past it", dep.Name, dep.EffectiveSpec, rel(owner))
	}
	return ""
}

// unusableNote says which platforms of the projects up writes cannot use
// what it writes, after a or a version picked with v: "net6.0 cannot use
// 11.0.1", or "" when every one can or guget cannot tell. A version that
// stopped building for one is named too, "11.0.1 has no net8.0 build",
// unless the project is on such a version already. An adapter that
// names platforms (NuGet's target frameworks) names them; otherwise the
// project's manifest stands for them.
func (up ecoUpdate) unusableNote() string {
	var who, versions, dropped []string
	for i, ref := range up.edited {
		p := ref.project
		if ref.index >= len(p.assessments) || i >= len(up.versions) {
			continue
		}
		version := up.versions[i]
		v := p.adapter.Versioning()
		for _, pv := range p.assessments[ref.index].Versions {
			if c, ok := v.Compare(pv.Version, version); ok && c == 0 && pv.Compat == ecosystem.Dropped && pv.Reason != "" {
				if len(newEcoPackageRow(p, ref.index).eco.InstalledDropped) == 0 {
					if note := version + " has " + pv.Reason; !slices.Contains(dropped, note) {
						dropped = append(dropped, note)
					}
				}
				break
			}
			if c, ok := v.Compare(pv.Version, version); !ok || c != 0 || pv.Compat != ecosystem.Incompatible || pv.WarnOnly {
				continue
			}
			names := []string{filepath.Base(p.project.Manifest)}
			if checker, ok := p.adapter.(ecosystem.UnusablePlatforms); ok {
				if platforms := checker.UnusableBy(p.project, pv); len(platforms) > 0 {
					names = platforms
				}
			}
			for _, name := range names {
				if !slices.Contains(who, name) {
					who = append(who, name)
				}
			}
			if !slices.Contains(versions, version) {
				versions = append(versions, version)
			}
			break
		}
	}
	if len(versions) == 1 {
		dropped = append([]string{joinAnd(who) + " cannot use " + versions[0]}, dropped...)
	} else if len(versions) > 1 {
		dropped = append([]string{joinAnd(who) + " cannot use the versions written"}, dropped...)
	}
	return strings.Join(dropped, "; ")
}
