package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/cargo"
	"github.com/nulifyer/guget/internal/ecosystem/maven"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/pypi"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/timing"
)

// ecoUpdate is a planned version change of one package's declarations in one
// ecosystem. The TUI's u, U, and v, and the CLI's
// update, plan it the same way: model.Settle picks each declaration's
// version from the rows (settleEcoPackage), then makeChanges asks the
// adapter.
type ecoUpdate struct {
	edited   []ecoRef // the declarations the update moves
	versions []string // versions[i] is the version edited[i] moves to
	// settled is how model.Settle settled each of them, but for those of with.
	settled map[ecoRef]model.SettledMove
	// sharers are the workspace's projects: a lockfile guget writes
	// moves with a file the update writes that its project takes the
	// version from too (a shared Directory.Packages.props). Nil writes
	// the edited projects' lockfiles only.
	sharers []*ecoProject
	// picked are the declarations the user picked a version for.
	picked []ecoRef
	// noRestore is set when no restore will make the moves guget leaves to
	// the package manager: the CLI without --restore. A picked version that
	// only such a move reaches is then refused, and moves have no rows.
	noRestore bool
	// with are the declarations of other packages among edited, which the
	// update needs moved too.
	with []ecoRef
	// The rest is what settleEcoPackage found for one package. along are the
	// declarations that move because edited writes the entry or definition
	// they take their version from, to alongVersions, and asks those, of
	// edited and along, that the user has to say yes to: pins, holds, and
	// other packages, not the package's other users. lacks name the
	// sharers that have no such version.
	along         []ecoRef
	alongVersions []string
	asks          []ecoRef
	lacks         []string
	// stop is the need nothing meets, and waiting a package needed that is
	// still loading: nothing moves. stays say why declarations stay that a
	// definition or an entry keeps, kept counts them and those capped says
	// stay, and stops say why others move less far than they could alone,
	// limited those of them that
	// another project's use of the entry keeps back. unanswered is what a
	// source said when one failed for the package. passed are what linked
	// projects, left alone, have against the update.
	stop                 *model.Blocker
	waiting              string
	stays, stops, passed []string
	limited              []string
	kept                 int
	// sourceless counts the stays that say whose sources lack a newer version
	// (bulkSettlement.sourceless).
	sourceless int
	unanswered string
	// scope are the projects of the declarations asked for.
	scope []*ecoProject
	// reads[i] moving to readVersions[i] is what may have to be read before
	// the update is settled (model.Settlement.Reads).
	reads        []ecoRef
	readVersions []string
	// changes are the manifest edits makeChanges planned, each as its own
	// step made it (filePlan.step), for what is said of them; writes are
	// the bytes to write. changeRefs[i] is the declaration changes[i]
	// writes, to changeVersions[i], which is "" for what a tool rewrites with
	// its lockfile (settle).
	changes        []edit.Change
	changeRefs     []ecoRef
	changeVersions []string
	// files is the plan makeChanges put the edits in.
	files *filePlan
	// moves are the lockfile moves of the declarations that move inside
	// their declared spec: one per package and lockfile, waiting for the
	// project's restore (pendingMove). moved[i] is such a declaration,
	// moving to movedVersions[i].
	moves         []pendingMove
	moved         []ecoRef
	movedVersions []string
	// locks are the lockfiles guget wrote itself (ecosystem.LockWriter),
	// one change each, and locked their paths; lockRefs[i] is a
	// declaration one of them moves, to lockVersions[i]. held say what
	// they could not move ("typescript stays at 5.4.5: ..."), and lockLeft
	// why a lockfile was left to its tool's restore.
	locks          []edit.Change
	locked         []string
	lockRefs       []ecoRef
	lockVersions   []string
	held, lockLeft []string
	// rebuilt are the lines of the locks whose old entries conflicted with
	// the update (ecosystem.NoteRebuilt).
	rebuilt []lockNote
	// lockLeftFiles are the lockfiles lockLeft speaks of, in order.
	lockLeftFiles []string
	// lockLeftDependents are the projects whose lockfiles only follow the
	// edit (planDependentLocks) and were left to restore: the update
	// touches them too, so their restore is named and run.
	lockLeftDependents []*ecoProject
	// deferLocks leaves the lockfiles to the caller, which writes them
	// for several updates at once (writeUpdateBatch): makeChanges keeps
	// what each moves in lockPlans and writes none.
	deferLocks bool
	lockPlans  []*lockPlan
	// targets are the distinct versions written, in the order chosen, and
	// linked those of them projects linked by project references share
	// where their own would differ (model.UpdateChoice.Linked).
	targets, linked []string
	// skipped declarations are already at or past their target; loading
	// ones have no assessment yet; readOnly ones cannot be edited.
	skipped, loading, readOnly int
	// pinned are exact pins a bulk TUI update left behind their target.
	pinned int
	// pins are every exact pin skipPins left where it is (the CLI lists
	// each as "skip (pinned)").
	pins []ecoRef
	// readOnlyReason is the adapter's reason for the first read-only one.
	readOnlyReason string
	// left are the projects makeChanges left out because their adapter does
	// not write the package there (ecosystem.ErrReadOnly).
	left []leftProject
	// undone say what the edits leave to the ecosystem's tools
	// (ecosystem.Update.Warnings).
	undone []string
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
// choice. It logs them, and that restore may refuse a
// downgrade. "" when there are none.
//
// moves is how to update them too: "U updates". With picked, versions are the
// one the user named, and the projects left higher are named too.
func behindNote(projects []*ecoProject, name, moves string, all, scope, edited []ecoRef, versions []string, picked bool) string {
	names, ats := leftBehind(projects, name, all, scope, edited, versions, picked)
	if len(names) == 0 {
		return ""
	}
	return behindText(names, ats, map[bool]string{true: "at other versions", false: "lower"}[picked], moves)
}

// behindText is behindNote's text for the projects leftBehind names. where is
// how they stay when they are not all at one version.
func behindText(names, ats []string, where, moves string) string {
	who := strings.Join(names, " and ")
	if len(names) > 2 {
		who = fmt.Sprintf("%s and %d more linked projects", names[0], len(names)-1)
	}
	verb := "are linked and stay"
	if len(names) == 1 {
		verb = "is linked and stays"
	}
	if len(slices.Compact(slices.Sorted(slices.Values(ats)))) == 1 {
		return fmt.Sprintf("%s %s at %s; %s %s too", who, verb, ats[0], moves, map[bool]string{true: "it", false: "them"}[len(names) == 1])
	}
	return fmt.Sprintf("%s %s %s; %s %s too", who, verb, where, moves, map[bool]string{true: "it", false: "them"}[len(names) == 1])
}

// leftBehind are the projects behindNote names and the version each stays
// at, and logs them in one line.
func leftBehind(projects []*ecoProject, name string, all, scope, edited []ecoRef, versions []string, picked bool) (names, ats []string) {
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
	refused := ""
	for _, b := range model.LeftBehind(mall, medited, mversions, picked) {
		if owner := b.Ref.Dependency().VersionOwner; owner != "" && written[owner] {
			continue
		}
		if inScope[b.Ref] {
			continue // the update's own caps say why it stays
		}
		project := projectNameAmong(projects, owners[b.Ref.Project])
		if i := slices.Index(names, project); i < 0 || ats[i] != b.At {
			names, ats = append(names, project), append(ats, b.At)
		}
		if (b.Referenced || b.References) && restoreRefusal(owners[b.Ref.Project]) == "" {
			refused = "; restore may refuse a downgrade until they have one version"
		}
	}
	if len(names) > 0 {
		at := strings.Join(slices.Compact(slices.Sorted(slices.Values(ats))), ", ")
		logging.Warn("%s: linked to a project updated alone and left at %s: %s%s", name, at, namesText(names), refused)
	}
	return names, ats
}

// capNotes word caps for the status and the log: one for each project, or with
// group one for the projects a cap keeps alike, "M.csproj and 2 other projects
// stay at 6.0.0: S6.csproj pins Npgsql to [6.0.0]".
func capNotes(projects []*ecoProject, caps []model.Cap, owners map[*model.Project]*ecoProject, group bool) []string {
	type note struct {
		does     string // "stays at 6.0.0: ..."
		projects []string
	}
	var notes []*note
	for _, cap := range caps {
		stays, by := owners[cap.Ref.Project], owners[cap.By.Project]
		if stays == nil || by == nil {
			continue
		}
		d := cap.By.Dependency()
		why := stayReason(projectNameAmong(projects, by), d.Name, d.EffectiveSpec, newEcoPackageRow(by, cap.By.Dep).eco.At(), d.Pinned || d.Held, !d.Edit.Supported)
		does := stayNote("", newEcoPackageRow(stays, cap.Ref.Dep).eco.At(), why)
		if cap.To != "" {
			does = stopNote("", cap.To, why)
		}
		name := projectNameAmong(projects, stays)
		at := slices.IndexFunc(notes, func(n *note) bool { return n.does == does && (group || n.projects[0] == name) })
		if at < 0 {
			notes, at = append(notes, &note{does: does}), len(notes)
		}
		if !slices.Contains(notes[at].projects, name) {
			notes[at].projects = append(notes[at].projects, name)
		}
	}
	out := make([]string, len(notes))
	for i, n := range notes {
		others := len(n.projects) - 1
		if others > 0 {
			// Several projects stay and stop.
			n.does = strings.Replace(strings.Replace(n.does, " stays ", " stay ", 1), " stops ", " stop ", 1)
		}
		out[i] = n.projects[0] + andOthers(others) + n.does
	}
	return out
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

// withNames are the packages the update moves along, each once.
func (up *ecoUpdate) withNames() []string {
	var names []string
	for _, ref := range slices.Concat(up.with, up.along) {
		if name := ref.project.project.Dependencies[ref.index].Name; !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// withNote is the status's word for them: "with @vitest/ui 5.1.2", or "".
// It names two at most.
func (up *ecoUpdate) withNote() string {
	var parts []string
	for i, ref := range up.edited {
		if !slices.Contains(up.with, ref) {
			continue
		}
		if part := ref.project.project.Dependencies[ref.index].Name + " " + up.versions[i]; !slices.Contains(parts, part) {
			parts = append(parts, part)
		}
	}
	switch {
	case len(parts) == 0:
		return ""
	case len(parts) > 2:
		return fmt.Sprintf("with %s (+%d more)", parts[0], len(parts)-1)
	}
	return "with " + strings.Join(parts, ", ")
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

// makeChanges plans the edits of a settled update: the adapters plan each
// chosen version, as a manifest edit or, inside the declared spec, as the
// package manager's own lockfile move. They read the files, and some ask a
// registry (LibMan for a version's file list, npm and Python for the
// version their tool would pick), so the TUI runs it off the event loop.
// It runs no command. Each edit is planned on top of those already in
// files; when one is refused, the update is, and files stays as it was. A
// project whose adapter does not write the package there
// (ecosystem.ErrReadOnly) is left out while the update has another, and so are
// the projects that must not pass it (heldBy).
func (up *ecoUpdate) makeChanges(ctx context.Context, files *filePlan) error {
	var first error
	for {
		err := up.heldBack(files)
		if err == nil {
			err = up.planChanges(ctx, files)
		}
		var refused *refusedRef
		if !errors.As(err, &refused) || !errors.Is(err, ecosystem.ErrReadOnly) {
			return err
		}
		if first == nil {
			first = err
		}
		drop := map[int]*model.Blocker{}
		var stay []ecoRef
		for i, ref := range up.edited {
			if ref.project == refused.ref.project {
				drop[i], stay = nil, append(stay, ref)
			}
		}
		files.stay(stay)
		if len(stay) == len(up.edited) {
			return first
		}
		*up = up.without(drop)
		up.left = append(up.left, leftProject{refused.ref, err.Error()})
	}
}

// heldBack is the refusal of the first declaration of up that stays because of
// one of files.stayed, or nil.
func (up *ecoUpdate) heldBack(files *filePlan) error {
	if len(files.stayed) == 0 {
		return nil
	}
	for i, ref := range up.edited {
		if slices.Contains(up.picked, ref) {
			continue // the user named the version
		}
		if reason := up.heldBy(ref, up.versions[i], files.stayed); reason != "" {
			return &refusedRef{ref, ecosystem.ReadOnly(reason)}
		}
	}
	return nil
}

// heldBy says which of stayed keeps ref from moving to to, or "": the same
// package in a project that references ref's, which would be left lower, or one
// that to needs newer. It speaks for each project that shares ref's version
// entry.
func (up *ecoUpdate) heldBy(ref ecoRef, to string, stayed []ecoRef) string {
	all := append([]ecoRef{ref}, stayed...)
	for _, p := range up.sharers {
		if p.adapter != ref.project.adapter || p == ref.project {
			continue
		}
		for i, d := range p.project.Dependencies {
			if model.SamePackage(p.project.Ecosystem, d.Name, ref.project.project.Dependencies[ref.index].Name) {
				all = append(all, ecoRef{project: p, index: i})
			}
		}
	}
	refs, _ := modelRefs(all)
	stays, v := refs[1:1+len(stayed)], ref.project.adapter.Versioning()
	for i, c := range refs {
		if i > 0 && (i <= len(stayed) || !model.SharesEntry(refs[0], c)) {
			continue
		}
		needs := model.NeedsOf(c, to)
		for _, s := range stays {
			if s.Project.Ecosystem != c.Project.Ecosystem {
				continue
			}
			name, at := s.Dependency().Name, model.CurrentVersion(s)
			if slices.Contains(s.Project.References, c.Project.Manifest) && model.SamePackage(c.Project.Ecosystem, name, c.Dependency().Name) && ecosystem.Newer(v, to, at) {
				return stayReason(projectAmong(up.sharers, s.Project.Manifest), name, "", at, false, false)
			}
			for _, need := range needs {
				if need.Project == s.Project.Manifest && model.SamePackage(c.Project.Ecosystem, name, need.Name) && !model.MeetsMinimum(v, at, need.Minimum) {
					return passedNote(up.sharers, need, 0)
				}
			}
		}
	}
	return ""
}

// leftProject is a project makeChanges left out, by its declaration that
// stays, and why.
type leftProject struct {
	ref    ecoRef
	reason string
}

// leftNotes say what the edits leave to the ecosystem's tools
// (ecosystem.Update.Warnings), and what stays in the projects left out: "A
// stays at 1.0.0 in App: no HintPath in App.csproj shows the packages folder".
func (up *ecoUpdate) leftNotes() []string {
	notes := slices.Clone(up.undone)
	for _, left := range up.left {
		dep, at := left.ref.project.project.Dependencies[left.ref.index], model.CurrentVersion(model.Ref{Project: left.ref.project.modelProject(), Dep: left.ref.index})
		notes = append(notes, fmt.Sprintf("%s stays at %s in %s: %s", dep.Name, at, ecoProjectName(left.ref.project), left.reason))
	}
	return notes
}

// staysNote says why up, refused whole, leaves name where it is: "A stays at
// 1.0.0: App.csproj has the Reference of A in a list".
func (up *ecoUpdate) staysNote(name, reason string) string {
	at := up.staysAt()
	if len(at) == 0 {
		return name + " not updated: " + reason
	}
	return name + " stays at " + strings.Join(at, ", ") + ": " + reason
}

// nameAt is name with where up, refused whole, leaves it: "A at 1.0.0".
func (up *ecoUpdate) nameAt(name string) string {
	at := up.staysAt()
	if len(at) == 0 {
		return name
	}
	return name + " at " + strings.Join(at, " and ")
}

// staysAt are the versions of up's declarations before it.
func (up *ecoUpdate) staysAt() (at []string) {
	for _, ref := range up.edited {
		if version := model.CurrentVersion(model.Ref{Project: ref.project.modelProject(), Dep: ref.index}); version != "" && !slices.Contains(at, version) {
			at = append(at, version)
		}
	}
	return at
}

// refusedRef is a refused step's error, with its declaration.
type refusedRef struct {
	ref ecoRef
	error
}

func (r *refusedRef) Unwrap() error { return r.error }

// planChanges is makeChanges with no project left out.
func (up *ecoUpdate) planChanges(ctx context.Context, files *filePlan) (err error) {
	ctx, sp := timing.Start(ctx, timing.Phase, "plan.changes", "")
	defer sp.End()
	up.changes, up.changeRefs, up.changeVersions, up.undone = nil, nil, nil, nil
	up.moves, up.moved, up.movedVersions = nil, nil, nil
	up.locks, up.locked, up.lockRefs, up.lockVersions, up.held, up.lockLeft, up.lockLeftFiles = nil, nil, nil, nil, nil, nil, nil
	up.lockPlans, up.lockLeftDependents, up.rebuilt = nil, nil, nil
	up.files = files
	files.add(up.edited, up.versions)
	defer func(before []edit.Change) {
		if err != nil {
			files.pending = before
		}
	}(files.pending)
	unchecked, err := up.outranked(ctx)
	if err != nil {
		return err
	}
	up.held = append(up.held, unchecked...)
	addMove := up.addMove
	// What the adapters that write their lockfiles move in each lockfile,
	// written once the manifest edits are known.
	var locks []*lockPlan
	lockAt := map[string]*lockPlan{}
	// Declarations of one project written in one file go together, when
	// the adapter writes them in one change (ecosystem.JointUpdater).
	joint := map[int][]int{}
	jointAt := map[string]int{}
	for i, ref := range up.edited {
		if _, ok := ref.project.adapter.(ecosystem.JointUpdater); !ok {
			continue
		}
		key := jointKey(ref)
		if first, seen := jointAt[key]; seen {
			joint[first] = append(joint[first], i)
			joint[i] = nil
			continue
		}
		jointAt[key] = i
		joint[i] = []int{i}
	}
	for i, ref := range up.edited {
		members, ok := joint[i]
		switch {
		case ok && len(members) == 0:
			continue // written with the first of its file
		case !ok:
			members = []int{i}
		}
		refs, versions := make([]ecoRef, len(members)), make([]string, len(members))
		for k, j := range members {
			refs[k], versions[k] = up.edited[j], up.versions[j]
		}
		picked := slices.Contains(up.picked, ref)
		update, relocked := up.relock(ref, up.versions[i])
		if !relocked {
			if update, err = files.step(ctx, refs, versions, picked); err != nil {
				return &refusedRef{ref, err}
			}
		}
		for _, warning := range update.Warnings {
			if !slices.Contains(up.undone, warning) {
				up.undone = append(up.undone, warning)
			}
		}
		for _, change := range update.Changes {
			up.changes = append(up.changes, change)
			up.changeRefs = append(up.changeRefs, ref)
			up.changeVersions = append(up.changeVersions, up.versions[i])
		}
		if picked {
			for j := range update.Lock {
				update.Lock[j].Picked = ref.project.project.Manifest
			}
		}
		hasCommands := len(update.Commands) > 0 && len(update.Commands[0].Argv) > 0
		// The picked version is in the lockfile or nowhere.
		only := relocked || picked && !slices.ContainsFunc(update.Changes, altersFile) && (!hasCommands || up.noRestore)
		if writer, ok := ref.project.adapter.(ecosystem.LockWriter); ok && len(update.Lock) > 0 && ref.project.project.Lockfile != "" && writer.WritesLock(ref.project.project.Lockfile) {
			lockfile := ref.project.project.Lockfile
			plan := lockAt[lockfile]
			if plan == nil {
				plan = &lockPlan{lockfile: lockfile, writer: writer}
				lockAt[lockfile] = plan
				locks = append(locks, plan)
			}
			entry := lockEntry{ref: ref, version: up.versions[i], moves: update.Lock, only: only}
			if hasCommands {
				entry.commands = update.Commands
			}
			plan.entries = append(plan.entries, entry)
			continue
		}
		if hasCommands {
			addMove(ref, up.versions[i], update.Commands)
		}
	}
	for i, ref := range up.edited {
		writer, ok := ref.project.adapter.(ecosystem.LockWriter)
		d := ref.project.project.Dependencies[ref.index]
		if !ok || d.VersionOwner == "" || d.VersionOwner == ref.project.project.Manifest {
			continue
		}
		for _, p := range up.sharers {
			if p == ref.project || p.adapter != ref.project.adapter || p.project.Lockfile == "" || !writer.WritesLock(p.project.Lockfile) {
				continue
			}
			at := slices.IndexFunc(p.project.Dependencies, func(o ecosystem.Dependency) bool {
				return strings.EqualFold(o.Name, d.Name) && o.VersionOwner == d.VersionOwner
			})
			if at < 0 || slices.Contains(up.edited, ecoRef{project: p, index: at}) {
				continue
			}
			lockfile := p.project.Lockfile
			plan := lockAt[lockfile]
			if plan == nil {
				plan = &lockPlan{lockfile: lockfile, writer: writer}
				lockAt[lockfile] = plan
				locks = append(locks, plan)
			}
			plan.entries = append(plan.entries, lockEntry{ref: ecoRef{project: p, index: at}, via: ref, version: up.versions[i]})
		}
	}
	// A pin moves the package in the lockfile of each project it is for.
	for i, ref := range up.edited {
		writer, ok := ref.project.adapter.(ecosystem.LockWriter)
		pinned := ref.project.project.Dependencies[ref.index].PinsFor
		if !ok || len(pinned) == 0 {
			continue
		}
		for _, p := range up.sharers {
			lockfile := p.project.Lockfile
			if p.adapter != ref.project.adapter || lockfile == "" || !writer.WritesLock(lockfile) || !slices.Contains(pinned, p.project.Manifest) {
				continue
			}
			plan := lockAt[lockfile]
			if plan == nil {
				plan = &lockPlan{lockfile: lockfile, writer: writer}
				lockAt[lockfile] = plan
				locks = append(locks, plan)
			}
			plan.entries = append(plan.entries, lockEntry{ref: ecoRef{project: p, index: -1}, via: ref, version: up.versions[i]})
		}
	}
	up.planDependentLocks(locks, lockAt, func(plan *lockPlan) { locks = append(locks, plan) })
	if up.deferLocks {
		up.lockPlans = locks
		return nil
	}
	return up.writeLocks(ctx, locks)
}

// relock is the update of ref to a version the user picked that its
// declaration admits as it is written ("^7.3.0" for 7.3.0, "5.4.x" for
// 5.4.2): only the lockfile moves. ok is false for any other version, where
// the adapter plans the update, and where guget does not write the lockfile.
func (up *ecoUpdate) relock(ref ecoRef, version string) (update ecosystem.Update, ok bool) {
	project := ref.project.project
	d := project.Dependencies[ref.index]
	if _, plans := ref.project.adapter.(ecosystem.KeptFloatPlanner); plans {
		return ecosystem.Update{}, false
	}
	if _, reads := ref.project.adapter.(lockReader); !reads || !slices.Contains(up.picked, ref) || !d.Edit.Supported || d.Pinned || d.Resolved == "" || d.Resolved == version {
		return ecosystem.Update{}, false
	}
	if writer, writes := ref.project.adapter.(ecosystem.LockWriter); !writes || project.Lockfile == "" || !writer.WritesLock(project.Lockfile) {
		return ecosystem.Update{}, false
	}
	if mover, moves := ref.project.adapter.(ecosystem.LockfileMover); moves && mover.MovesLockfileOnly(project, ref.index, version) {
		return ecosystem.Update{}, false
	}
	v, spec := ref.project.adapter.Versioning(), d.EffectiveSpec
	if match, known := v.Matches(spec, version); !known || !match {
		return ecosystem.Update{}, false
	}
	if d.Constraints != "" {
		spec = d.Spec // what a file outside the declaration adds is not rewritten
	}
	if edited, can := v.Rewrite(spec, version); can && edited != spec {
		return ecosystem.Update{}, false
	}
	return ecosystem.Update{Lock: []ecosystem.LockMove{{Name: d.Name, Version: version}}}, true
}

// altersFile reports whether change alters its file: an adapter also returns the
// edit of a declaration that allows the version as written ("2.0.+").
func altersFile(change edit.Change) bool {
	return !change.ReadOnly && (change.Create || change.Delete || !bytes.Equal(change.Before, change.After))
}

// keeps reports whether changes[i] writes nothing because ref's declaration
// already allows version as it is written.
func (up *ecoUpdate) keeps(i int, ref ecoRef, version string) bool {
	spec := ref.project.project.Dependencies[ref.index].EffectiveSpec
	edited, ok := ref.project.adapter.Versioning().Rewrite(spec, version)
	return !altersFile(up.changes[i]) && ok && edited == spec
}

// noteKept clears Edited on the rows of the projects whose files the update
// only reads (keeps).
func (up *ecoUpdate) noteKept(rows []lockfileBehindRow, projects []*ecoProject) {
	var kept, edited []ecoRef
	for i, ref := range up.changeRefs {
		if up.keeps(i, ref, up.changeVersions[i]) {
			kept = append(kept, ref)
		} else {
			edited = append(edited, ref)
		}
	}
	if len(kept) == 0 {
		return
	}
	written := touchedByUpdate(edited, projects, nil)
	for _, p := range touchedByUpdate(kept, projects, nil) {
		at := slices.IndexFunc(rows, func(row lockfileBehindRow) bool { return row.ProjectPath == p.project.Manifest })
		if at >= 0 && !slices.Contains(written, p) {
			rows[at].Edited = false
		}
	}
}

// jointKey is the same for the declarations one change writes together
// (ecosystem.JointUpdater).
func jointKey(ref ecoRef) string {
	dep := ref.project.project.Dependencies[ref.index]
	return ref.project.project.Manifest + "\x00" + dep.VersionOwner + "\x00" + strings.ToLower(dep.Name)
}

// writtenWith are the declarations the edit of ref to version writes, and the
// version of each: ref, or all those one change writes together.
func (up *ecoUpdate) writtenWith(ref ecoRef, version string) (refs []ecoRef, versions []string) {
	if _, ok := ref.project.adapter.(ecosystem.JointUpdater); ok && slices.Contains(up.edited, ref) {
		for i, other := range up.edited {
			if other.project == ref.project && jointKey(other) == jointKey(ref) {
				refs, versions = append(refs, other), append(versions, up.versions[i])
			}
		}
		return refs, versions
	}
	return []ecoRef{ref}, []string{version}
}

// planDependentLocks adds to locks the lockfile of each project that
// references, through a project reference (Project.References, NuGet's
// ProjectReference), a project the update edits or whose lockfile it
// writes, or whose lockfile resolves that project's packages too
// (Project.LockIncludes, Cargo's path dependencies): that project's
// restore takes the edit too, so its lockfile is written with the same
// changes. Its entry moves nothing (index -1) and
// lives as long as the edit it follows (via).
func (up *ecoUpdate) planDependentLocks(locks []*lockPlan, lockAt map[string]*lockPlan, add func(*lockPlan)) {
	type source struct {
		project *ecoProject
		via     ecoRef
	}
	var sources []source
	for _, ref := range up.edited {
		sources = append(sources, source{ref.project, ref})
	}
	for _, plan := range locks {
		for _, e := range plan.entries {
			via := e.ref
			if e.via.project != nil {
				via = e.via
			}
			sources = append(sources, source{e.ref.project, via})
		}
	}
	for _, s := range sources {
		writer, ok := s.project.adapter.(ecosystem.LockWriter)
		if !ok {
			continue
		}
		for _, p := range up.sharers {
			lockfile := p.project.Lockfile
			if p == s.project || p.adapter != s.project.adapter || lockfile == "" || !writer.WritesLock(lockfile) ||
				!resolvesWith(p, s.project.project.Manifest, true) {
				continue
			}
			plan := lockAt[lockfile]
			if plan == nil {
				plan = &lockPlan{lockfile: lockfile, writer: writer}
				lockAt[lockfile] = plan
				add(plan)
			}
			if !slices.ContainsFunc(plan.entries, func(e lockEntry) bool { return e.ref.project == p && e.ref.index < 0 && e.via == s.via }) {
				entry := lockEntry{ref: ecoRef{project: p, index: -1}, via: s.via, version: up.versions[slices.Index(up.edited, s.via)]}
				// Another output compiled from the edited manifest itself
				// (pip-compile --extra=dev) takes the version picked there.
				if lockfile == p.project.Manifest && slices.Contains(up.picked, s.via) {
					from := s.via.project.project
					entry.moves = []ecosystem.LockMove{{Name: from.Dependencies[s.via.index].Name, Version: entry.version, Picked: from.Manifest}}
				}
				plan.entries = append(plan.entries, entry)
			}
		}
	}
}

// resolvesWith reports whether p's lockfile resolves the project whose
// manifest is manifest too: p lists it in LockIncludes, or, with
// references, in References.
func resolvesWith(p *ecoProject, manifest string, references bool) bool {
	same := func(path string) bool { return samePath(path, manifest) }
	return slices.ContainsFunc(p.project.LockIncludes, same) || references && slices.ContainsFunc(p.project.References, same)
}

// addMove waits for the next restore to move ref to version with
// commands, the tool's move inside the declared spec: one pending move per
// command, naming every manifest it covers.
func (up *ecoUpdate) addMove(ref ecoRef, version string, commands []ecosystem.Command) {
	up.moved = append(up.moved, ref)
	up.movedVersions = append(up.movedVersions, version)
	key := ecosystem.CommandsKey(commands)
	for at := range up.moves {
		if ecosystem.CommandsKey(up.moves[at].commands) == key {
			if manifest := ref.project.project.Manifest; !slices.Contains(up.moves[at].manifests, manifest) {
				up.moves[at].manifests = append(up.moves[at].manifests, manifest)
			}
			return
		}
	}
	lockfile := ref.project.project.Lockfile
	if lockfile == "" {
		lockfile = ref.project.project.Manifest
	}
	up.moves = append(up.moves, pendingMove{eco: ref.project.project.Ecosystem, name: ref.project.project.Dependencies[ref.index].Name,
		version: version, lockfile: lockfile, manifests: []string{ref.project.project.Manifest}, commands: commands, edited: slices.Contains(up.changeRefs, ref)})
}

// lockPlan is what an update moves in one lockfile its adapter writes.
type lockPlan struct {
	lockfile string
	writer   ecosystem.LockWriter
	entries  []lockEntry
}

// lockEntry is one planned update's part of a lockPlan: ref moving to
// version, and what moves in the lockfile. commands are the tool's move
// inside the declared spec, made at the next restore instead if the
// adapter leaves the lockfile to its tool.
type lockEntry struct {
	ref      ecoRef
	version  string
	moves    []ecosystem.LockMove
	commands []ecosystem.Command
	// only is set for a picked version that the lockfile alone can hold: one
	// left to its tool would leave the update undone.
	only bool
	// via, when set, is the edited declaration whose file ref takes its
	// version from: ref moves with it.
	via ecoRef
}

// writeLocks writes each lockfile of locks after the manifest edits planned,
// with what the update moves in it. A lockfile its adapter leaves to the
// tool keeps the tool's moves for the next restore (addMove), and lockLeft
// says why (writeLockfile).
func (up *ecoUpdate) writeLocks(ctx context.Context, locks []*lockPlan) error {
	ctx, sp := timing.Start(ctx, timing.Phase, "lockfiles", "")
	defer sp.End()
	for _, plan := range locks {
		entries := plan.entries
		var moves []ecosystem.LockMove
		for _, e := range entries {
			moves = append(moves, e.moves...)
		}
		change, held, rebuilt, left, err := writeLockfile(ctx, plan.writer, plan.lockfile, up.writes(), moves, func(settled ecosystem.Settled) error {
			own, err := up.files.settle(settled.Change)
			up.addSettled(entries[0].ref, own)
			return err
		})
		if err != nil {
			return err
		}
		if left != "" {
			if at := slices.IndexFunc(entries, func(e lockEntry) bool { return e.only }); at >= 0 {
				d := entries[at].ref.project.project.Dependencies[entries[at].ref.index]
				if commands := entries[at].commands; len(commands) > 0 {
					left += "; --restore asks " + commands[0].Argv[0] + " to move it"
				}
				return fmt.Errorf("%s %q already allows %s, and %s", d.Name, d.EffectiveSpec, entries[at].version, left)
			}
			for _, e := range entries {
				left += e.keptByRestore()
			}
			up.lockLeft = append(up.lockLeft, left)
			up.lockLeftFiles = append(up.lockLeftFiles, plan.lockfile)
			for _, e := range entries {
				if len(e.commands) > 0 {
					up.addMove(e.ref, e.version, e.commands)
				}
				if e.ref.index < 0 && !slices.Contains(up.lockLeftDependents, e.ref.project) {
					up.lockLeftDependents = append(up.lockLeftDependents, e.ref.project)
				}
			}
			continue
		}
		up.locked = append(up.locked, plan.lockfile)
		if rebuilt != "" {
			up.rebuilt = append(up.rebuilt, lockNote{lockfile: plan.lockfile, text: rebuilt, rebuilt: true})
		}
		for _, h := range held {
			if !slices.Contains(up.held, h) {
				up.held = append(up.held, h)
			}
		}
		if change.Path != "" {
			up.locks = append(up.locks, change)
		}
		for _, e := range entries {
			if e.ref.index < 0 {
				continue // a dependent's lockfile: nothing of it moves
			}
			version, note := e.lockedAt(plan.lockfile, change)
			if note != "" && !slices.Contains(up.held, note) && !e.saidIn(held) {
				up.held = append(up.held, note)
			}
			if change.Path == "" || version == "" {
				continue // as it was: nothing moves in it
			}
			up.lockRefs = append(up.lockRefs, e.ref)
			up.lockVersions = append(up.lockVersions, version)
		}
	}
	return nil
}

// addSettled adds to up's changes own, which a tool rewrites with the lockfile
// that the edit of ref moves.
func (up *ecoUpdate) addSettled(ref ecoRef, own []edit.Change) {
	for _, change := range own {
		up.changes, up.changeRefs, up.changeVersions = append(up.changes, change), append(up.changeRefs, ref), append(up.changeVersions, "")
	}
}

// saidIn reports whether held, the notes of the adapter that wrote the
// lockfile, say already why e's package is not at the version asked for.
func (e lockEntry) saidIn(held []string) bool {
	name := e.ref.project.project.Dependencies[e.ref.index].Name
	return slices.ContainsFunc(held, func(h string) bool {
		return strings.HasPrefix(h, name+" stays at ") || strings.HasPrefix(h, name+" goes to ")
	})
}

// editedSpec is e's declaration as its edit leaves it.
func (e lockEntry) editedSpec() string {
	spec := e.ref.project.project.Dependencies[e.ref.index].EffectiveSpec
	if edited, ok := e.ref.project.adapter.Versioning().Rewrite(spec, e.version); ok {
		return edited
	}
	return spec
}

// keptByRestore says, of a version the user picked in a lockfile left to
// restore, that restore may keep the locked version, which the edited
// declaration admits: "; restore may keep idna 3.22, which >=3.7 admits".
func (e lockEntry) keptByRestore() string {
	if e.ref.index < 0 || len(e.commands) > 0 || !slices.ContainsFunc(e.moves, func(m ecosystem.LockMove) bool { return m.Picked != "" }) {
		return ""
	}
	d, spec := e.ref.project.project.Dependencies[e.ref.index], e.editedSpec()
	if match, ok := e.ref.project.adapter.Versioning().Matches(spec, d.Resolved); !ok || !match || d.Resolved == "" {
		return ""
	}
	return fmt.Sprintf("; restore may keep %s %s, which %s admits", d.Name, d.Resolved, spec)
}

// lockReader is an adapter that reads the version a lockfile it writes
// holds, so an update says what the lockfile ends with, not what was asked.
type lockReader interface {
	// LockedVersion is the version of project.Dependencies[index], declared
	// as spec, in data, the content of project's lockfile, or "" when the
	// adapter does not tell.
	LockedVersion(project ecosystem.Project, index int, spec string, data []byte) string
}

var (
	_ lockReader = (*cargo.Adapter)(nil)
	_ lockReader = (*maven.Adapter)(nil)
	_ lockReader = (*npm.Adapter)(nil)
	_ lockReader = (*pypi.Adapter)(nil)
)

// lockedAt is the version e's lockfile moves its package to in change, or
// "" when the package stays where it is. note says why that is not the
// version asked for: the tool keeps or takes another one the declared range
// admits. An adapter that is no lockReader is taken at its word.
func (e lockEntry) lockedAt(lockfile string, change edit.Change) (version, note string) {
	project := e.ref.project.project
	reader, ok := e.ref.project.adapter.(lockReader)
	if !ok {
		return e.version, ""
	}
	data := change.After
	if change.Path == "" {
		data, _ = os.ReadFile(lockfile)
	}
	d, versioning := project.Dependencies[e.ref.index], e.ref.project.adapter.Versioning()
	spec := d.EffectiveSpec
	if !slices.ContainsFunc(e.moves, func(m ecosystem.LockMove) bool { return m.Refresh }) {
		spec = e.editedSpec()
	}
	got := reader.LockedVersion(project, e.ref.index, spec, data)
	if c, ok := versioning.Compare(got, e.version); got == "" || got == e.version || ok && c == 0 {
		return e.version, ""
	}
	version, does := got, "goes to"
	if got == d.Resolved {
		version, does = "", "stays at"
	}
	note = fmt.Sprintf("%s %s %s in %s", d.Name, does, got, filepath.Base(lockfile))
	if match, ok := versioning.Matches(spec, got); ok && match {
		note += ": " + spec + " admits it"
	}
	return version, note
}

// writeLockfile is lockfile as writer writes it after changes, with moves
// made, and what moves it could not make. rebuilt, when not empty, is the
// line that names the old entries writer rebuilt (ecosystem.NoteRebuilt),
// which the log has already. left, when not empty, says why
// the lockfile is left to restore instead: the adapter does not write it, a
// registry did not answer, or the tool would refuse the tree too. settle takes
// the manifest the tool rewrites with a lockfile that is written
// (ecosystem.SettleManifest). Only an ended ctx, or settle's, is an error.
func writeLockfile(ctx context.Context, writer ecosystem.LockWriter, lockfile string, changes []edit.Change, moves []ecosystem.LockMove, settle func(ecosystem.Settled) error) (change edit.Change, held []string, rebuilt, left string, err error) {
	ctx, sp := timing.Start(ctx, timing.Lockfile, "write", lockfile)
	defer sp.End()
	var settled ecosystem.Settled
	change, held, ok, why, err := writer.WriteLock(ecosystem.WithSettled(ecosystem.WithRebuilt(ctx, &rebuilt), &settled), lockfile, changes, moves)
	if err != nil && ctx.Err() != nil {
		return edit.Change{}, nil, "", "", err
	}
	if err != nil {
		ok, why = false, err.Error()
	}
	if ok {
		if settled.Change.Path != "" {
			err = settle(settled)
		}
		return change, held, rebuilt, "", err
	}
	left = filepath.Base(lockfile) + " is left to restore"
	if why = strings.TrimPrefix(why, filepath.Base(lockfile)+": "); why != "" {
		left += ": " + why
	}
	logging.Info("%s", left)
	return edit.Change{}, nil, "", left, nil
}

// raisedRows are the plan rows of the declarations change raises besides
// name's (ecosystem.Raiser): an update version row each, raised by name, or
// an add or a remove one.
func raisedRows(adapter ecosystem.Adapter, change edit.Change, name string) []nuget.PlanRow {
	raiser, ok := adapter.(ecosystem.Raiser)
	if !ok || change.ReadOnly {
		return nil
	}
	var rows []nuget.PlanRow
	for _, r := range raiser.Raised(change, name) {
		op := "update version"
		if r.Added {
			op = "add reference"
		}
		if r.Dropped {
			op = removeOperation
		}
		rows = append(rows, nuget.PlanRow{Operation: op, Package: r.Name, Version: r.Version, Path: change.Path, RaisedBy: name})
	}
	return rows
}

// lastingRows are rows, those of one adapter's edits, less what the tool's own
// rewrite of a file undoes: a declaration one step adds or moves that the
// file ends without, or at another version. rewritten are those files' changes
// from disk to their end (filePlan.rewritten).
func lastingRows(adapter ecosystem.Adapter, rows []nuget.PlanRow, rewritten []edit.Change) []nuget.PlanRow {
	raiser, ok := adapter.(ecosystem.Raiser)
	if !ok {
		return rows
	}
	type declaration struct{ path, name string }
	files, ends := map[string]bool{}, map[declaration]ecosystem.Raise{}
	for _, whole := range rewritten {
		files[whole.Path] = true
		for _, r := range raiser.Raised(whole, "") {
			ends[declaration{whole.Path, r.Name}] = r
		}
	}
	return slices.DeleteFunc(rows, func(row nuget.PlanRow) bool {
		end, changed := ends[declaration{row.Path, row.Package}]
		if !files[row.Path] {
			return false
		}
		return !changed || end.Dropped != (row.Operation == removeOperation) || end.Version != row.Version && !end.Dropped
	})
}

// raisesNote is the status's word for what changes raise or add besides
// name's: "raises golang.org/x/net to v0.30.0; adds golang.org/x/image
// v0.45.0; drops golang.org/x/sys", or "".
func raisesNote(adapter ecosystem.Adapter, changes []edit.Change, name string) string {
	var raised, added, dropped []string
	for _, change := range changes {
		for _, row := range raisedRows(adapter, change, name) {
			if row.Operation == removeOperation {
				if !slices.Contains(dropped, row.Package) {
					dropped = append(dropped, row.Package)
				}
			} else if row.Operation == "add reference" {
				if part := row.Package + " " + row.Version; !slices.Contains(added, part) {
					added = append(added, part)
				}
			} else {
				raised = slices.DeleteFunc(raised, func(part string) bool { return strings.HasPrefix(part, row.Package+" to ") })
				raised = append(raised, row.Package+" to "+row.Version)
			}
		}
	}
	// What one step adds or raises and the rewrite of the file drops.
	added = slices.DeleteFunc(added, func(part string) bool {
		name, _, _ := strings.Cut(part, " ")
		at := slices.Index(dropped, name)
		if at >= 0 {
			dropped = slices.Delete(dropped, at, at+1)
		}
		return at >= 0
	})
	raised = slices.DeleteFunc(raised, func(part string) bool {
		name, _, _ := strings.Cut(part, " ")
		return slices.Contains(dropped, name)
	})
	// The status line names two at most; the plan lists every one.
	short := func(parts []string) string {
		if len(parts) <= 2 {
			return strings.Join(parts, ", ")
		}
		return fmt.Sprintf("%s (+%d more)", parts[0], len(parts)-1)
	}
	var notes []string
	if len(raised) > 0 {
		notes = append(notes, "raises "+short(raised))
	}
	if len(added) > 0 {
		notes = append(notes, "adds "+short(added))
	}
	if len(dropped) > 0 {
		notes = append(notes, "drops "+short(dropped))
	}
	return strings.Join(notes, "; ")
}

// lockNotesAt are notes, writeLockfile's notes about files, with each
// lockfile named by its path from workspace instead of its base: a CLI
// warning tells fuzz/Cargo.lock from Cargo.lock, and one .NET project's
// packages.lock.json from another's.
func lockNotesAt(workspace string, notes, files []string) []string {
	out := make([]string, len(notes))
	for i, note := range notes {
		out[i] = note
		if i < len(files) {
			if base := filepath.Base(files[i]); strings.HasPrefix(note, base+" ") || strings.HasPrefix(note, base+": ") {
				out[i] = relOrAbs(workspace, files[i]) + strings.TrimPrefix(note, base)
			}
		}
	}
	return out
}

// lockedIn reports whether guget wrote p's lockfile, one of locked: it is
// not behind.
func lockedIn(p *ecoProject, locked []string) bool {
	return p.project.Lockfile != "" && slices.Contains(locked, p.project.Lockfile)
}

// writes are the planned changes as one transaction takes them: one for
// each file, with every edit of it, and the lockfiles.
func (up *ecoUpdate) writes() []edit.Change {
	return append(slices.Clone(up.files.pending), up.locks...)
}

// touched are the projects whose lockfiles the update changes
// (touchedByUpdate) and the dependents whose lockfiles it left to
// restore.
func (up *ecoUpdate) touched(projects []*ecoProject, mark func(*ecoProject, int)) []*ecoProject {
	touched := touchedByUpdate(append(slices.Clone(up.changeRefs), up.lockRefs...), projects, mark)
	for _, p := range up.lockLeftDependents {
		if !slices.Contains(touched, p) {
			touched = append(touched, p)
		}
	}
	return touched
}

// touchedByUpdate returns the projects whose lockfiles an update changes:
// each edited declaration's project, every project a pin is for, and every
// project using a shared catalog entry or property an edit changed. An
// imported file has no lockfile, so it is one only when edited itself.
// mark, when not nil, receives each declaration the update changes.
func touchedByUpdate(edited []ecoRef, projects []*ecoProject, mark func(*ecoProject, int)) []*ecoProject {
	// The declarations that can move with an edit are looked up by where
	// their version is written: comparing each edit with every declaration
	// of the workspace takes seconds in a solution of 300 projects.
	type entry struct {
		via        ecosystem.Via
		ref, owner string
	}
	wanted, files, seen := map[entry][]ecoRef{}, map[string][]ecoRef{}, map[ecoRef]bool{}
	at := make(map[*ecoProject]int, len(projects))
	byManifest := map[string][]*ecoProject{}
	entryOf := func(dep ecosystem.Dependency) entry { return entry{dep.Via, dep.VersionRef, dep.VersionOwner} }
	refs := make([]ecoRef, 0, len(edited))
	for _, ref := range edited {
		if seen[ref] {
			continue // once for each file its edit reads
		}
		seen[ref] = true
		refs = append(refs, ref)
		dep := ref.project.project.Dependencies[ref.index]
		if dep.VersionRef != "" {
			wanted[entryOf(dep)] = nil
		}
		if ref.project.project.Imported {
			files[dep.VersionOwner] = nil
		}
	}
	for i, p := range projects {
		at[p] = i
		byManifest[p.project.Manifest] = append(byManifest[p.project.Manifest], p)
		if p.project.Imported || len(wanted)+len(files) == 0 {
			continue
		}
		for k, dep := range p.project.Dependencies {
			if users, ok := wanted[entryOf(dep)]; ok {
				wanted[entryOf(dep)] = append(users, ecoRef{p, k})
			}
			if users, ok := files[dep.VersionOwner]; ok {
				files[dep.VersionOwner] = append(users, ecoRef{p, k})
			}
		}
	}
	var touched []*ecoProject
	added := map[*ecoProject]bool{}
	for _, ref := range refs {
		dep := ref.project.project.Dependencies[ref.index]
		var moved []*ecoProject
		move := func(user ecoRef) {
			if mark != nil {
				mark(user.project, user.index)
			}
			moved = append(moved, user.project)
		}
		if _, ok := at[ref.project]; ok {
			move(ref)
		}
		if dep.VersionRef != "" {
			for _, user := range wanted[entryOf(dep)] {
				move(user)
			}
		}
		if ref.project.project.Imported {
			for _, user := range files[dep.VersionOwner] {
				if readsFileEntry(ref, user.project, user.project.project.Dependencies[user.index]) {
					move(user)
				}
			}
		}
		for _, manifest := range dep.PinsFor {
			moved = append(moved, byManifest[manifest]...)
		}
		slices.SortStableFunc(moved, func(a, b *ecoProject) int { return at[a] - at[b] })
		for _, p := range moved {
			if !added[p] {
				added[p] = true
				touched = append(touched, p)
			}
		}
	}
	return touched
}

// readsFileEntry reports whether other, a declaration of p, takes its version
// from ref, an entry an imported file writes itself. Such an entry has no Via,
// and a VersionRef only when the file has several for the package.
func readsFileEntry(ref ecoRef, p *ecoProject, other ecosystem.Dependency) bool {
	file, dep := ref.project.project, ref.project.project.Dependencies[ref.index]
	return file.Imported && dep.Via == "" && !p.project.Imported && p.project.Ecosystem == file.Ecosystem &&
		other.Via != ecosystem.ViaProperty && other.VersionOwner == dep.VersionOwner &&
		samePackage(file.Ecosystem, other.Name, dep.Name) && (dep.VersionRef == "" || other.VersionRef == dep.VersionRef)
}

// sharedDefinitions says which other packages the update moves by writing a
// definition their versions are taken from too: "TestVersion also sets B,
// C", or "" when there is none.
func (up *ecoUpdate) sharedDefinitions() string {
	var refs []string
	names := map[string][]string{}
	for _, ref := range up.along {
		dep := ref.project.project.Dependencies[ref.index]
		if model.VersionDefinition(ref.project.project.Ecosystem, dep) == "" || slices.ContainsFunc(up.edited, func(e ecoRef) bool {
			return samePackage(ref.project.project.Ecosystem, e.project.project.Dependencies[e.index].Name, dep.Name)
		}) {
			continue
		}
		if names[dep.VersionRef] == nil {
			refs = append(refs, dep.VersionRef)
		}
		if !slices.Contains(names[dep.VersionRef], dep.Name) {
			names[dep.VersionRef] = append(names[dep.VersionRef], dep.Name)
		}
	}
	var notes []string
	for _, ref := range refs {
		list := names[ref]
		slices.SortFunc(list, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
		if len(list) > 3 {
			list = append(list[:3], fmt.Sprintf("%d more", len(list)-3))
		}
		notes = append(notes, ref+" also sets "+strings.Join(list, ", "))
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
// what it writes, for a version picked with v: "net6.0 cannot use
// 11.0.1", or "" when every one can or guget cannot tell. A version that
// stopped building for one is named too, "11.0.1 has no net8.0 build",
// unless the project is on such a version already. An adapter that
// names platforms (NuGet's target frameworks) names them; otherwise the
// project's manifest stands for them.
func (up ecoUpdate) unusableNote() string {
	var who, versions, dropped []string
	written := slices.Concat(up.versions, up.alongVersions)
	for i, ref := range slices.Concat(up.edited, up.along) {
		p := ref.project
		if ref.index >= len(p.assessments) || i >= len(written) {
			continue
		}
		version := written[i]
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
