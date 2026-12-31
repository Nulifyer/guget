package main

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/remediation"
)

// fix operations, as the plan's change rows name them.
const (
	lockMoveOperation    = "fix: move in lockfile"
	bumpParentOperation  = "fix: update parent"
	overrideOperation    = "fix: override"
	transitiveNoteFormat = "%s %s in %s: %s"
)

// transitiveFix is the fix of one package that projects resolve but do not
// declare. update PACKAGE and u in T both read it with readTransitiveFix
// and plan it with plan, then write its writes and leave its moves to a
// restore.
type transitiveFix struct {
	name, workspace string
	// found are the projects that resolve the package, and unread says why
	// others' graphs could not be read.
	found  []*transitiveSet
	unread []string
	// warnings are what the CLI warns of, unread among them. The refusals
	// are not.
	warnings []string
	// fixes is every way to move the package, and chosen those applied.
	fixes  []fixRow
	chosen []remediation.Fix
	// files are the edits, each planned on top of the ones before it, and
	// locks the lockfiles guget writes after them, locked by path.
	files  filePlan
	locks  []edit.Change
	locked []string
	// moves wait for a restore, which makes them.
	moves []pendingMove
	// changes are the plan's rows for all of it.
	changes []transitiveChange
	touched []*ecoProject
	// refused are the installed versions no fix can be made for, and
	// skipped those that need none or could not be checked.
	refused, skipped []fixRefusal
	// lockNotes say what a lockfile kept, or why it was left to restore.
	lockNotes []string
	// rebuilt is ecoUpdate.rebuilt.
	rebuilt []lockNote
	// unwritten are the reasons a version the user named is not written
	// anywhere, one for each project whose registries do not have it, or that
	// has the version it would be raised to.
	unwritten []string
	// pick is what becomes of a version the user named.
	pick raisedPick
	// partial is set when a registry did not answer for some version, and
	// applied counts the edits planned.
	partial bool
	applied int
}

// transitiveChange is a row of the plan with what the CLI's has no field
// for.
type transitiveChange struct {
	nuget.PlanRow
	// from is the version Package is at, or "" when the change adds it.
	from  string
	major bool
	// waits is set for a move only a restore makes.
	waits bool
}

// fixRefusal is why one installed version of the package stays.
type fixRefusal struct {
	name, version, project, reason string
	// shared is the update to make instead, when the version a fix would
	// set is one several projects share.
	shared *ecosystem.SharedVersionError
}

// String is the refusal as the CLI warns of it.
func (r fixRefusal) String() string {
	if r.version == "" {
		return fmt.Sprintf("%s in %s: %s", r.name, r.project, r.reason)
	}
	return fmt.Sprintf(transitiveNoteFormat, r.name, r.version, r.project, r.reason)
}

// Why a version that needs no fix gets none.
const (
	noKnownVulnerability = "no known vulnerability"
	alreadyThere         = "already at that version"
)

// readTransitiveFix finds the package name in the resolved graphs of
// projects, or, when none has it, in their overrides: one that no version
// meets leaves the package out of the graph.
func readTransitiveFix(ctx context.Context, projects []*ecoProject, name, workspace string) *transitiveFix {
	f := &transitiveFix{name: name, workspace: workspace}
	named := func(id ecosystem.ID, other string) bool { return samePackage(id, other, name) }
	sets, errs := readTransitiveSets(ctx, projects, named)
	for i, set := range sets {
		switch {
		case errs[i] != nil:
			unread := fmt.Sprintf("%s: resolved packages unavailable: %v", ecoProjectName(projects[i]), errs[i])
			f.unread = append(f.unread, unread)
			f.warnings = append(f.warnings, notRestoredHint(unread, errs[i], projects[i]))
		case set != nil && len(set.project.project.Dependencies) > 0:
			f.found = append(f.found, set)
		}
		if set != nil {
			if warning := graphWarning(set.owner, set.graph); warning != "" {
				f.warnings = append(f.warnings, warning)
			}
		}
	}
	if len(f.found) == 0 {
		for _, p := range projects {
			if reader, ok := p.adapter.(ecosystem.OverrideReader); ok {
				if node, ok := reader.Overridden(p.project, name); ok {
					f.found = append(f.found, newTransitiveSet(p, ecosystem.Graph{Nodes: []ecosystem.GraphNode{node}}, named))
				}
			}
		}
	}
	f.warnings = append(f.warnings, setNotes(f.found)...)
	return f
}

// notFound is why there is nothing to fix when no project resolves the
// package.
func (f *transitiveFix) notFound() string {
	return f.name + " is not declared by any project in the selected scope, nor in their resolved graphs"
}

// plan plans the fix for each installed version found (remediation.FixPlan),
// past its known vulnerabilities, or to exactly version: one that is
// written in no project is planned nowhere (unwritten). The first fix the
// package manager can make is applied; fixes lists them all. It asks the
// projects' registries and writes nothing. When ctx ends, the plan is not
// complete.
func (f *transitiveFix) plan(ctx context.Context, version string) {
	f.fixes = []fixRow{}
	if version == "" {
		var projects []*ecoProject
		for _, set := range f.found {
			projects = append(projects, set.project)
		}
		assessCLIEcoProjects(ctx, projects, nil)
		f.planFixes(ctx, "", nil)
		return
	}
	var refs []ecoRef
	for _, set := range f.found {
		for dep, d := range set.project.project.Dependencies {
			if !set.at(d, version) {
				refs = append(refs, ecoRef{set.project, dep})
			}
		}
	}
	picked := readPicked(ctx, refs, version)
	if f.unwritten = picked.unpublished; len(f.unwritten) > 0 {
		return
	}
	var owners []*ecoProject
	for _, set := range f.found {
		owners = append(owners, set.owner)
	}
	f.pick = raisePick(ctx, f.name, version, owners, owners)
	if n := len(f.pick.refused); n > 0 && n == len(f.pick.versions) {
		for _, p := range owners {
			if why := f.pick.refused[p]; why != nil && !slices.Contains(f.unwritten, why.Error()) {
				f.unwritten = append(f.unwritten, why.Error())
			}
		}
		return
	}
	f.partial = picked.partial
	f.warnings = slices.Clip(slices.Concat(f.warnings, picked.warnings, f.pick.warnings))
	// A lockfile that cannot hold the version is only known once it is
	// written: the plan is then made again without its move.
	unfit := map[string]string{}
	for start := *f; f.planFixes(ctx, version, unfit); {
		*f = start
	}
}

// at reports whether d is at version already, and no override asks for
// another one the lockfile does not have yet.
func (s *transitiveSet) at(d ecosystem.Dependency, version string) bool {
	v := s.owner.adapter.Versioning()
	if c, ok := v.Compare(d.Resolved, version); !ok || c != 0 {
		return false
	}
	if reader, ok := s.owner.adapter.(ecosystem.OverrideReader); ok {
		if node, ok := reader.Overridden(s.owner.project, d.Name); ok {
			if c, plain := v.Compare(node.Version, version); plain {
				return c == 0
			}
			allows, ok := v.Matches(node.Version, version)
			return ok && allows
		}
	}
	return true
}

// planFixes is plan without its checks. unfit are the lockfiles that cannot
// hold version, and why; when it finds another, it adds it and returns true,
// and the plan has to be made again.
func (f *transitiveFix) planFixes(ctx context.Context, version string, unfit map[string]string) (again bool) {
	moved := map[string]bool{}
	// apply adds the chosen fixes of one package in one project, which
	// planned makes together. The error is why they are refused, and leaves
	// the plan as it was.
	apply := func(set *transitiveSet, steps []*remediation.Step, planned func(pending []edit.Change) ([]edit.Change, error)) error {
		own, err := f.files.plan(planned)
		if err != nil {
			return err
		}
		f.applied++
		for _, s := range steps {
			f.chosen = append(f.chosen, s.Fix)
		}
		for _, c := range own {
			if c.ReadOnly || !c.Create && !c.Delete && bytes.Equal(c.Before, c.After) {
				continue // a guard, or what an earlier fix already writes
			}
			for _, s := range steps {
				f.changes = append(f.changes, changeRow(s, c.Path))
				for _, row := range raisedRows(set.owner.adapter, c, s.Package) {
					f.changes = append(f.changes, transitiveChange{PlanRow: row, from: declaredAt(set.owner, row.Package)})
				}
			}
		}
		if len(own) > 0 && !slices.Contains(f.touched, set.owner) {
			f.touched = append(f.touched, set.owner)
		}
		return nil
	}
	// addMove waits for the restore to make the chosen fix's lockfile move.
	addMove := func(set *transitiveSet, chosen *remediation.Step) {
		if len(chosen.Commands) == 0 {
			return
		}
		key := ecosystem.CommandsKey(chosen.Commands)
		if moved[key] {
			return
		}
		moved[key] = true
		f.moves = append(f.moves, pendingMove{eco: set.owner.project.Ecosystem, name: chosen.Package, version: chosen.To,
			lockfile: set.owner.project.Lockfile, manifests: []string{set.owner.project.Manifest}, commands: chosen.Commands,
			transitive: chosen.Kind == ecosystem.FixLockMove || !chosen.Direct})
		row := changeRow(chosen, set.owner.project.Lockfile)
		row.waits = true
		f.changes = append(f.changes, row)
	}
	// fixLocks are the lockfiles guget writes itself after the fixes'
	// edits, and locked those it wrote.
	type fixLock struct {
		writer   ecosystem.LockWriter
		lockfile string
		sets     []*transitiveSet
		steps    []*remediation.Step
	}
	var fixLocks []*fixLock
	lockAt := map[string]*fixLock{}
	kinds := map[string][]ecosystem.FixKind{} // of the chosen fixes, by lockfile
	for _, set := range f.found {
		name := ecoProjectName(set.owner)
		version := cmp.Or(f.pick.versions[set.owner], version)
		// byFramework are the chosen fixes that each apply to some of the
		// project's target frameworks: one edit writes them all.
		var byFramework []*remediation.Step
		for dep, d := range set.project.project.Dependencies {
			// skip leaves d as it is; the CLI's warning ends in more.
			skip := func(reason, more string) {
				r := fixRefusal{name: d.Name, version: d.Resolved, project: name, reason: reason}
				f.skipped = append(f.skipped, r)
				f.warnings = append(f.warnings, r.String()+more)
			}
			if version == "" {
				a := set.project.assessments[dep]
				if len(set.vulnerabilities(dep)) == 0 {
					switch {
					case a.Err != "":
						f.partial = true
						skip("no registry answered: "+a.Err, "")
					case a.AdvisoryErr != "":
						f.partial = f.partial || !ecosystem.Deliberate(a.AdvisoryErr)
						skip("vulnerabilities not checked: "+a.AdvisoryErr, "")
					default:
						skip(noKnownVulnerability, "; pass --version to move it anyway")
					}
					continue
				}
			}
			if why := f.pick.refused[set.owner]; why != nil {
				f.refused = append(f.refused, fixRefusal{name: d.Name, version: d.Resolved, project: name, reason: why.Error()})
				continue
			}
			if version != "" && set.at(d, version) {
				skip(alreadyThere, "")
				continue
			}
			steps, notes := set.fixPlan(ctx, f.files.pending, dep, version)
			lockfile := set.owner.project.Lockfile
			for i := range steps {
				if s := &steps[i]; s.Kind == ecosystem.FixLockMove && s.Refused == "" && unfit[lockfile] != "" {
					*s = remediation.Step{Fix: s.Fix, Refused: unfit[lockfile]}
					s.ToolPicks = false
				}
			}
			if version == "" {
				for _, note := range notes {
					f.warnings = append(f.warnings, fmt.Sprintf(transitiveNoteFormat, d.Name, d.Resolved, name, note))
				}
			}
			chosen, ignored := remediation.Usable(steps), ""
			if version != "" && (chosen == nil || chosen.Kind == ecosystem.FixOverride) {
				var unchecked []string
				if ignored, unchecked = ignoredOverride(ctx, set.owner, d.Name, version); ignored != "" {
					chosen = nil
				} else if chosen != nil {
					f.warnings = append(f.warnings, slices.Compact(unchecked)...)
				}
			}
			for i := range steps {
				s := &steps[i]
				row := fixRow{
					Ecosystem: string(set.owner.project.Ecosystem), Project: name, ProjectPath: set.owner.project.Manifest,
					Package: d.Name, Version: d.Resolved, Kind: string(s.Kind), Moves: s.Package, From: s.From, To: s.To,
					Major: s.Major, Description: remediation.Describe(s.Fix), Chosen: s == chosen,
					Refused: stringPtr(logging.RedactCredentials(s.Refused)), Note: stringPtr(s.Note),
				}
				f.fixes = append(f.fixes, row)
			}
			if chosen == nil {
				r := fixRefusal{name: d.Name, version: d.Resolved, project: name, reason: "no fix can be made"}
				if version != "" {
					if why := cmp.Or(ignored, whyNotExact(steps, notes)); why != "" {
						r.reason = why
					}
					for _, s := range steps {
						r.shared = cmp.Or(r.shared, s.Shared)
					}
				} else if len(steps) == 0 && len(notes) > 0 {
					r.reason = notes[0]
				} else if len(steps) > 0 {
					r.reason, r.shared = steps[0].Refused, steps[0].Shared
				}
				f.refused = append(f.refused, r)
				continue
			}
			if chosen.Warning != "" {
				f.warnings = append(f.warnings, fmt.Sprintf("%s %s: %s", chosen.Package, chosen.To, chosen.Warning))
			}
			kinds[lockfile] = append(kinds[lockfile], chosen.Kind)
			if len(chosen.Frameworks) > 0 {
				byFramework = append(byFramework, chosen)
				continue
			}
			// fixPlan planned it on top of f.files.pending.
			if err := apply(set, []*remediation.Step{chosen}, func([]edit.Change) ([]edit.Change, error) { return chosen.Changes, nil }); err != nil {
				f.refused = append(f.refused, fixRefusal{name: d.Name, version: d.Resolved, project: name, reason: err.Error()})
				continue
			}
			if writer, ok := set.owner.adapter.(ecosystem.LockWriter); ok && lockfile != "" && writer.WritesLock(lockfile) {
				// The lockfile is written once all the fixes are chosen.
				plan := lockAt[lockfile]
				if plan == nil {
					plan = &fixLock{writer: writer, lockfile: lockfile}
					lockAt[lockfile] = plan
					fixLocks = append(fixLocks, plan)
				}
				plan.sets = append(plan.sets, set)
				plan.steps = append(plan.steps, chosen)
				continue
			}
			addMove(set, chosen)
		}
		if len(byFramework) == 0 {
			continue
		}
		if err := apply(set, byFramework, func(pending []edit.Change) ([]edit.Change, error) {
			return set.overrideFrameworks(ctx, pending, byFramework)
		}); err != nil {
			f.refused = append(f.refused, fixRefusal{name: byFramework[0].Package, project: name, reason: err.Error()})
		}
	}
	if version != "" {
		for lockfile, chosen := range kinds {
			// An override sets every copy of the package, so the lockfile
			// moves none beside it.
			if slices.Contains(chosen, ecosystem.FixLockMove) && slices.Contains(chosen, ecosystem.FixOverride) {
				unfit[lockfile] = "another copy needs an override, which sets every one"
				again = true
			}
		}
		if again {
			return true
		}
	}
	for _, plan := range fixLocks {
		var lockMoves []ecosystem.LockMove
		for _, step := range plan.steps {
			lockMoves = append(lockMoves, step.Lock...)
		}
		change, held, rebuilt, left, err := writeLockfile(ctx, plan.writer, plan.lockfile, f.files.pending, lockMoves, func(settled ecosystem.Settled) error {
			own, err := f.files.settle(settled.Change)
			for _, change := range own {
				for _, row := range raisedRows(plan.sets[0].owner.adapter, change, plan.steps[0].Package) {
					f.changes = append(f.changes, transitiveChange{PlanRow: row, from: declaredAt(plan.sets[0].owner, row.Package)})
				}
			}
			return err
		})
		if err != nil {
			return false // the context ended
		}
		if version != "" && slices.ContainsFunc(plan.steps, func(s *remediation.Step) bool { return s.Kind == ecosystem.FixLockMove }) {
			waits := left != "" && !slices.ContainsFunc(plan.steps, func(s *remediation.Step) bool { return len(s.Commands) == 0 })
			if !waits && (left != "" || len(held) > 0 || change.Path == "") {
				why := filepath.Base(plan.lockfile) + " cannot hold it"
				if left != "" {
					why = strings.Replace(left, " is left to restore", "", 1)
				} else if len(held) > 0 {
					why = held[0]
				}
				unfit[plan.lockfile] = why
				return true
			}
		}
		if left != "" {
			notes := lockNotesAt(f.workspace, []string{left}, []string{plan.lockfile})
			f.warnings, f.lockNotes = append(f.warnings, notes...), append(f.lockNotes, notes...)
			for i, step := range plan.steps {
				addMove(plan.sets[i], step)
			}
			continue
		}
		f.warnings, f.lockNotes = append(f.warnings, held...), append(f.lockNotes, held...)
		f.locked = append(f.locked, plan.lockfile)
		if rebuilt != "" {
			f.rebuilt = append(f.rebuilt, lockNote{lockfile: plan.lockfile, text: rebuilt, rebuilt: true})
		}
		if change.Path != "" {
			f.locks = append(f.locks, change)
		}
		for i, step := range plan.steps {
			if !slices.Contains(f.touched, plan.sets[i].owner) {
				f.touched = append(f.touched, plan.sets[i].owner)
			}
			if change.Path != "" {
				row := changeRow(step, plan.lockfile)
				if len(step.Lock) == 0 {
					// The lockfile follows the override in the manifest.
					row.Operation = lockfileMoveOperation
				}
				if !slices.ContainsFunc(f.changes, func(c transitiveChange) bool { return c.PlanRow == row.PlanRow }) {
					f.changes = append(f.changes, row)
				}
			}
		}
	}
	return false
}

// whyNotExact is why none of steps gives the version the user named: what
// rules it out, and what the ecosystem lacks to force it.
func whyNotExact(steps []remediation.Step, notes []string) string {
	reasons := slices.Clone(notes)
	for i, s := range steps {
		if s.Refused != "" && (!s.Unsupported || i == len(steps)-1) {
			reasons = append(reasons, s.Refused)
		}
	}
	return strings.Join(reasons, "; ")
}

// writes are the planned changes as one transaction takes them.
func (f *transitiveFix) writes() []edit.Change {
	return append(slices.Clone(f.files.pending), f.locks...)
}

// changeRow is the plan's row for step in the file at path.
func changeRow(step *remediation.Step, path string) transitiveChange {
	return transitiveChange{PlanRow: nuget.PlanRow{Operation: fixOperation(step.Fix), Package: step.Package, Version: step.To, Path: path}, from: step.From, major: step.Major}
}

// declaredAt is the version p's declaration of name is at, or "".
func declaredAt(p *ecoProject, name string) string {
	for _, dep := range p.project.Dependencies {
		if samePackage(p.project.Ecosystem, dep.Name, name) {
			return cmp.Or(dep.Resolved, dep.EffectiveSpec)
		}
	}
	return ""
}

// fixOperation names a chosen fix in the plan's change rows.
func fixOperation(f remediation.Fix) string {
	switch f.Kind {
	case ecosystem.FixLockMove:
		return lockMoveOperation
	case ecosystem.FixBumpParent:
		return bumpParentOperation
	}
	return overrideOperation
}
