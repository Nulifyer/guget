package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/parallel"
	"github.com/nulifyer/guget/internal/updates"
)

// The CLI and the TUI search, add, remove, list versions, and read
// dependency graphs of every ecosystem through each adapter's
// ecosystem.PackageManager. This file holds what both front ends share.

// packageManagerOf is adapter as a full package manager, or an error saying
// that this Guget cannot do what NuGet can for its ecosystem. Every adapter
// implements PackageManager; the error covers one that does not yet.
func packageManagerOf(adapter ecosystem.Adapter) (ecosystem.PackageManager, error) {
	if pm, ok := adapter.(ecosystem.PackageManager); ok {
		return pm, nil
	}
	name := adapter.Info().DisplayName
	if name == "" {
		name = string(adapter.ID())
	}
	return nil, fmt.Errorf("this Guget cannot search, add, or remove %s packages", name)
}

// ecoChangePlan is a planned add or remove: the file changes, one plan row per change, and the projects whose
// lockfiles the changes leave behind.
type ecoChangePlan struct {
	// files plans each target's edit on top of those before it.
	files filePlan
	// locks are the lockfile changes written with files' (writeLocks).
	locks   []edit.Change
	rows    []nuget.PlanRow
	touched []*ecoProject
	// refused counts targets the adapter refused, with the first reason.
	refused int
	refusal string
	// refusals are the refused targets, each with its own reason.
	refusals []ecoRefusal
	// locked are the lockfiles of touched guget wrote with the changes
	// (ecosystem.LockWriter), and lockLeft say why others were left to restore.
	locked, lockLeft []string
	// rebuilt is ecoUpdate.rebuilt.
	rebuilt []lockNote
	// lockLeftFiles are the lockfiles lockLeft speaks of, in order.
	lockLeftFiles []string
	// sharers are the workspace's projects, whose lockfiles may resolve a
	// touched project's packages too (Project.LockIncludes).
	sharers []*ecoProject
	// raised are addRequest.raised.
	raised map[*ecoProject]string
	// stays are the removed declarations that the tool keeps, by manifest.
	stays map[string][]ecosystem.Stay
	// warnings are what the edits leave to do by hand.
	warnings []string
}

// stayNotes say what a removal leaves and which package needs it:
// "example.com/b stays as indirect: example.com/a needs it".
func (c *ecoChangePlan) stayNotes() []string {
	var notes []string
	for _, p := range c.touched {
		for _, s := range c.stays[p.project.Manifest] {
			if note := keptNote(s); !slices.Contains(notes, note) {
				notes = append(notes, note)
			}
		}
	}
	return notes
}

func keptNote(s ecosystem.Stay) string {
	return s.Name + " stays as indirect: " + s.By + " needs it"
}

// warned is the changes of an edit that can end with warnings, which c keeps.
func (c *ecoChangePlan) warned(update ecosystem.Update, err error) ([]edit.Change, error) {
	if err == nil {
		for _, warning := range update.Warnings {
			if !slices.Contains(c.warnings, warning) {
				c.warnings = append(c.warnings, warning)
			}
		}
	}
	return update.Changes, err
}

// changes are what the plan writes: one change for each file, and the
// guards.
func (c *ecoChangePlan) changes() []edit.Change {
	return append(slices.Clone(c.files.pending), c.locks...)
}

// writeLocks adds to the plan the lockfiles of its projects that their
// adapters write, brought in line with the changes, with name moved to
// version when it is not empty (an add's version). The lockfile of a
// sharer that resolves a touched project's packages too
// (Project.LockIncludes, or References: NuGet's ProjectReference) is
// written as its restore resolves the changes,
// with nothing moved.
func (c *ecoChangePlan) writeLocks(ctx context.Context, name, version string) error {
	if len(c.files.pending) == 0 {
		return nil
	}
	targets := slices.Clone(c.touched)
	for _, p := range c.sharers {
		if !slices.Contains(targets, p) && slices.ContainsFunc(c.touched, func(t *ecoProject) bool {
			return t.adapter == p.adapter && resolvesWith(p, t.project.Manifest, true)
		}) {
			targets = append(targets, p)
		}
	}
	var seen []string
	for _, p := range targets {
		writer, ok := p.adapter.(ecosystem.LockWriter)
		lockfile := p.project.Lockfile
		if !ok || lockfile == "" || !writer.WritesLock(lockfile) || slices.Contains(seen, lockfile) {
			continue
		}
		seen = append(seen, lockfile)
		version := cmp.Or(c.raised[p], version)
		var moves []ecosystem.LockMove
		if version != "" && slices.Contains(c.touched, p) {
			moves = []ecosystem.LockMove{{Name: name, Version: version}}
		}
		change, _, rebuilt, left, err := writeLockfile(ctx, writer, lockfile, c.files.pending, moves, func(settled ecosystem.Settled) error {
			if len(settled.Stays) > 0 {
				if c.stays == nil {
					c.stays = map[string][]ecosystem.Stay{}
				}
				c.stays[p.project.Manifest] = settled.Stays
			}
			own, err := c.files.settle(settled.Change)
			for _, change := range own {
				for _, row := range raisedRows(p.adapter, change, name) {
					if row.Package != name && !slices.Contains(c.rows, row) {
						c.rows = append(c.rows, row)
					}
				}
			}
			return err
		})
		if err != nil {
			return err
		}
		if left != "" {
			c.lockLeft = append(c.lockLeft, left)
			c.lockLeftFiles = append(c.lockLeftFiles, lockfile)
			// A sharer left to restore is touched: its restore is named
			// and run.
			if !slices.Contains(c.touched, p) {
				c.touched = append(c.touched, p)
			}
			continue
		}
		c.locked = append(c.locked, lockfile)
		if rebuilt != "" {
			c.rebuilt = append(c.rebuilt, lockNote{lockfile: lockfile, text: rebuilt, rebuilt: true})
		}
		if change.Path != "" {
			c.locks = append(c.locks, change)
			c.rows = append(c.rows, nuget.PlanRow{Operation: lockfileMoveOperation, Package: name, Version: version, Path: lockfile})
		}
	}
	c.rows = lastingRows(targets[0].adapter, c.rows, c.files.rewritten())
	c.keepStays()
	return nil
}

// keepStays adds a row for each removed declaration that stays as an indirect
// one, and refuses the removal of one that was that before: its manifest ends
// as it was.
func (c *ecoChangePlan) keepStays() {
	for _, p := range slices.Clone(c.touched) {
		stays := c.stays[p.project.Manifest]
		if len(stays) == 0 {
			continue
		}
		same := func(change edit.Change) bool {
			return change.Path == p.project.Manifest && bytes.Equal(change.Before, change.After)
		}
		if slices.ContainsFunc(c.files.pending, same) && !slices.ContainsFunc(c.locks, func(l edit.Change) bool { return l.Path == p.project.Lockfile }) {
			c.files.pending = slices.DeleteFunc(c.files.pending, same)
			c.touched = slices.DeleteFunc(c.touched, func(t *ecoProject) bool { return t == p })
			c.locked = slices.DeleteFunc(c.locked, func(l string) bool { return l == p.project.Lockfile })
			reason := keptNote(stays[0])
			c.refuse(p, errors.New(reason), reason)
			continue
		}
		for _, s := range stays {
			c.rows = append(c.rows, nuget.PlanRow{Operation: keepOperation, Package: s.Name, Version: s.Version, Path: p.project.Manifest, NeededBy: s.By})
		}
	}
}

// addTo plans one target's edit with planned, on top of the targets before
// it, and adds a row for each file the edit itself changes. The error is why
// the target is refused, and leaves the plan as it was.
func (c *ecoChangePlan) addTo(p *ecoProject, planned func(pending []edit.Change) ([]edit.Change, error), operation, name, version string) error {
	own, err := c.files.plan(planned)
	if err != nil {
		return err
	}
	for _, change := range own {
		op, at := operation, version
		switch {
		case change.Of.Name != "":
		case change.ReadOnly, !change.Create && bytes.Equal(change.Before, change.After):
			continue // a guard, or what an earlier target already writes
		case operation == addOperation:
			op, at = addRow(p, own, change, version)
		}
		row := nuget.PlanRow{Operation: op, Package: name, Version: at, Path: change.Path}
		if change.Of.Name != "" {
			row = fileRow(change)
			if change.Delete && operation != addOperation {
				row.Version = version // "" for a removal, as in its other rows
			}
		}
		c.rows = append(c.rows, row)
		for _, row := range raisedRows(p.adapter, change, name) {
			if row.Package != name { // the row above has a removal of name
				c.rows = append(c.rows, row)
			}
		}
	}
	if !slices.Contains(c.touched, p) {
		c.touched = append(c.touched, p)
	}
	return nil
}

// fileRow is the row of change, to a file of a package (edit.Change.Of).
func fileRow(change edit.Change) nuget.PlanRow {
	op := map[string]string{"created": "create file", "deleted": "delete file", "changed": "change file"}[fileVerb(change)]
	return nuget.PlanRow{Operation: op, Package: change.Of.Name, Version: change.Of.Version, Path: change.Path, FileOf: change.Of.Project}
}

const (
	addOperation        = "add reference"
	removeOperation     = "remove reference"
	addCentralOperation = "add central version"
	keepOperation       = "keep as indirect"
)

// addRow is the operation and the version of the row for change, one of the
// files an add to p writes (own). A reference that takes its version from a
// file for several projects (Directory.Packages.props, a pnpm or Gradle
// catalog) has no version of its own, and what the add writes in that file is
// a central version.
func addRow(p *ecoProject, own []edit.Change, change edit.Change, version string) (string, string) {
	inManifest := func(c edit.Change) bool { return samePath(c.Path, ownManifest(p)) }
	writes := bytes.Count(change.After, []byte(version)) > bytes.Count(change.Before, []byte(version))
	if restoreRefusal(p) != "" {
		return addOperation, version // packages.config is the project's own
	}
	switch {
	case inManifest(change) && !writes:
		return addOperation, ""
	case !inManifest(change) && writes && slices.ContainsFunc(own, func(c edit.Change) bool { return !c.ReadOnly && inManifest(c) }):
		return addCentralOperation, version
	}
	return addOperation, version
}

// ecoRefusal is one target an add or remove leaves alone, and why.
type ecoRefusal struct {
	project *ecoProject
	err     error
}

// refuse counts p, refused for err, which the status line says as shown.
func (c *ecoChangePlan) refuse(p *ecoProject, err error, shown string) {
	c.refused++
	c.refusals = append(c.refusals, ecoRefusal{p, err})
	if c.refusal == "" {
		c.refusal = shown
	}
}

// addRequest is an add of a package to targets, in kinds[i] for targets[i],
// from source or, empty, the default. / and add both make it: read asks each
// target's registries, check leaves out the targets that cannot take the
// version, and plan plans the rest.
type addRequest struct {
	name, source string
	targets      []*ecoProject
	kinds        []string
	// infos are what each target's registries list, and unread the sources
	// that may have the package and cannot be asked.
	infos  []ecosystem.PackageInfo
	unread [][]string
	// left are the targets left out, and why.
	left []ecoRefusal
	// raised are the versions targets get in place of the one named (raise).
	raised map[*ecoProject]string
}

// leave leaves out the targets why gives a reason for.
func (a *addRequest) leave(why func(i int) error) {
	kept := addRequest{name: a.name, source: a.source, left: a.left, raised: a.raised}
	for i, p := range a.targets {
		if err := why(i); err != nil {
			kept.left = append(kept.left, ecoRefusal{p, err})
			continue
		}
		kept.targets, kept.kinds = append(kept.targets, p), append(kept.kinds, a.kinds[i])
		if len(a.infos) > 0 {
			kept.infos, kept.unread = append(kept.infos, a.infos[i]), append(kept.unread, a.unread[i])
		}
	}
	*a = kept
}

// place finds each target's section (addKind), leaves out a target without
// it, and returns a note for each section the add creates.
func (a *addRequest) place() map[*ecoProject]string {
	notes := map[*ecoProject]string{}
	a.kinds = slices.Clone(a.kinds)
	a.leave(func(i int) error {
		p := a.targets[i]
		if err := addRefusal(p); err != nil {
			return err
		}
		pm, err := packageManagerOf(p.adapter)
		if err != nil {
			return err
		}
		created := false
		if a.kinds[i], created, err = addKind(pm, p, a.kinds[i]); created {
			notes[p] = fmt.Sprintf("%s: new section %s", ecoProjectName(p), a.kinds[i])
		}
		return err
	})
	return notes
}

// read asks the registries of each target, once where several use the same,
// and leaves out a target whose registries do not have the package. Without
// version, each version is judged for the target. It warns of sources that
// failed, and fails when no registry has the package or one cannot answer.
func (a *addRequest) read(ctx context.Context, version string) (unanswered []string, err error) {
	missing := make([]error, len(a.targets))
	a.infos, a.unread = make([]ecosystem.PackageInfo, len(a.targets)), make([][]string, len(a.targets))
	fetched := map[string]int{}
	failed := func(err error) error {
		return fmt.Errorf("no registry supplied metadata for %s: %s", a.name, logging.RedactCredentials(err.Error()))
	}
	for i, p := range a.targets {
		pm, err := packageManagerOf(p.adapter)
		if err != nil {
			return nil, err
		}
		if checker, ok := p.adapter.(ecosystem.AddChecker); ok && version != "" {
			a.unread[i] = checker.UnreadSources(p.project, a.name)
		}
		key := registriesKey(p.project.Ecosystem, pm.Registries(p.project))
		if at, ok := fetched[key]; ok && version != "" {
			a.infos[i], missing[i] = a.infos[at], missing[at]
			continue
		}
		fetched[key] = i
		if version == "" {
			a.infos[i], err = packageJudged(ctx, p, a.source, a.name, a.kinds[i])
		} else {
			a.infos[i], err = packageFrom(ctx, p, a.source, a.name)
		}
		notFound := errors.Is(err, ecosystem.ErrPackageNotFound)
		if err != nil && !notFound && !(len(a.unread[i]) > 0 && errors.Is(err, ecosystem.ErrNoSource)) {
			return nil, failed(err)
		}
		missing[i] = err
		if warning := unansweredWarning(a.name, a.infos[i].Unanswered); warning != "" && !slices.Contains(unanswered, warning) {
			unanswered = append(unanswered, warning)
		}
	}
	for i := range missing {
		if len(a.unread[i]) > 0 {
			missing[i] = nil // check says what was not asked
		}
	}
	if !slices.Contains(missing, nil) {
		return nil, failed(missing[0])
	}
	a.leave(func(i int) error {
		if missing[i] == nil {
			return nil
		}
		return fmt.Errorf("%s is not published in the registries %s uses", strings.TrimSpace(a.name+" "+version), ecoProjectName(a.targets[i]))
	})
	return unanswered, nil
}

// check leaves out the targets that cannot get version from where they
// install, or whose file other projects read that cannot. It warns of what
// guget cannot look up, and fails when a source that may have it did not
// answer.
func (a *addRequest) check(ctx context.Context, version string) (warnings []string, err error) {
	a.leave(func(i int) error {
		p := a.targets[i]
		found := findVersion(p, a.infos[i], a.unread[i], a.source, a.name, version)
		switch {
		case found.unpublished != nil:
			return found.unpublished
		case found.unanswered != nil:
			err = cmp.Or(err, found.unanswered)
		case found.unread != "" && !slices.Contains(warnings, found.unread):
			warnings = append(warnings, found.unread)
		}
		if checker, ok := p.adapter.(ecosystem.AddChecker); ok {
			if problem := checker.AddProblem(ctx, p.project, a.name, version, a.kinds[i]); problem != "" {
				return errors.New(logging.RedactCredentials(problem))
			}
		}
		return nil
	})
	return warnings, err
}

// leaveUnfit leaves out the targets that no version fits because of what
// limits, read for all of them, says of each alone, when that leaves another.
func (a *addRequest) leaveUnfit(limits *addLimits, policy updates.Policy) bool {
	unfit := make([]error, len(a.targets))
	for i, p := range a.targets {
		own := addLimits{ctx: limits.ctx, name: a.name, targets: []*ecoProject{p}, kinds: a.kinds[i : i+1], projects: limits.projects, prereleases: limits.prereleases}
		if offer, passed, reason := own.choose(a.infos[i:i+1], policy); offer.Update == "" && reason != "" {
			unfit[i] = fmt.Errorf("no version of %s fits; %s: %s", a.name, passed, reason)
		}
	}
	if !slices.Contains(unfit, nil) || !slices.ContainsFunc(unfit, func(err error) bool { return err != nil }) {
		return false
	}
	a.leave(func(i int) error { return unfit[i] })
	limits.targets, limits.kinds, limits.reasons, limits.limited = a.targets, a.kinds, nil, false
	return true
}

// choose is the version policy picks for every target, as limits, read for
// them, has it (addLimits.choose). Where none fits them all, it leaves out the
// targets that none fits alone (leaveUnfit).
func (a *addRequest) choose(limits *addLimits, policy updates.Policy) (offer updates.Offer, passed, reason string) {
	offer, passed, reason = limits.choose(a.infos, policy)
	if offer.Update == "" && reason != "" && a.leaveUnfit(limits, policy) {
		offer, passed, reason = limits.choose(a.infos, policy)
	}
	return offer, passed, reason
}

// unmet warns of what version, which the user named or picked, needs that a
// restore of the targets would refuse, and of what could not be read to tell.
// It is written all the same.
func (a *addRequest) unmet(ctx context.Context, version string, projects []*ecoProject) (warnings []string) {
	named := make([]namedVersion, len(a.targets))
	for i, p := range a.targets {
		named[i] = namedVersion{project: p, name: a.name, version: version, kind: a.kinds[i], dep: -1}
	}
	return unmetBy(ctx, named, projects, nil)
}

// namedVersion is a version of name the user chose for project, in kind: for its
// dependency dep, or for a new one when dep is -1.
type namedVersion struct {
	project             *ecoProject
	name, version, kind string
	dep                 int
	// override and along are as in ecosystem.NamedVersion.
	override bool
	along    []int
}

// unmetBy is addRequest.unmet for named, versions to write in projects,
// without the needs that met says the same change meets.
func unmetBy(ctx context.Context, named []namedVersion, projects []*ecoProject, met func(p *ecoProject, b ecosystem.Blocker) bool) (warnings []string) {
	warn := func(text string) {
		if !slices.Contains(warnings, text) {
			warnings = append(warnings, text)
		}
	}
	late := ""
	for _, n := range named {
		p := n.project
		var blockers []ecosystem.Blocker
		var failures []ecosystem.ReadFailure
		switch adapter := p.adapter.(type) {
		case ecosystem.AddChecker:
			blockers, failures = adapter.AddUnmet(ctx, p.project, n.name, n.version, n.kind)
		case ecosystem.AddLimiter:
			blockers, failures = adapter.AddLimits(ctx, p.project, n.name, n.version, n.kind, true)
		case ecosystem.HighestTaker:
			needs, _, notes := higherNeeds(ctx, n, projects, met)
			for _, note := range notes {
				warn(note)
			}
			if len(needs) > 0 { // the highest decides
				blockers = append(blockers, needs[0].blocker)
			}
		}
		for _, b := range blockers {
			if b.Tolerated || met != nil && met(p, b) {
				continue
			}
			warn(fmt.Sprintf("%s %s: %s; %s", n.name, n.version, addConflict(projects, p, b), unmetEnd(b)))
		}
		for _, failure := range failures {
			warn(unreadNeedWarning(p.project.Ecosystem, failure.Name, failure.Err))
		}
		if ctx.Err() != nil {
			late = cmp.Or(late, n.name+" "+n.version)
		}
	}
	if late != "" {
		warn(fmt.Sprintf("could not check what %s needs: the sources took too long; restore may fail", late))
	}
	return warnings
}

// unmet is addRequest.unmet for a version picked for the package (v, update
// --version), in each project whose declarations it writes. What moves with
// it, by a property or an entry they share, counts at its new version.
func (up *ecoUpdate) unmet(ctx context.Context, projects []*ecoProject) []string {
	refs, versions := slices.Concat(up.edited, up.along), slices.Concat(up.versions, up.alongVersions)
	// The projects that use a shared file stand for it.
	inProject := slices.ContainsFunc(refs, func(ref ecoRef) bool { return !ref.project.project.Imported })
	var named []namedVersion
	for i, ref := range refs {
		dep := ref.project.project.Dependencies[ref.index]
		n := up.named(ref, versions[i])
		if !model.FromRegistry(dep) || ref.project.project.Imported && inProject || slices.ContainsFunc(named, func(o namedVersion) bool {
			return o.project == n.project && o.name == n.name && o.version == n.version && o.kind == n.kind
		}) {
			continue
		}
		named = append(named, n)
	}
	return slices.DeleteFunc(unmetBy(ctx, named, projects, up.meets), func(warning string) bool {
		return slices.Contains(up.held, warning) // outranked says it
	})
}

// meets reports whether the declaration b, of p or of b.Project, moves with the
// version picked, far enough for it.
func (up *ecoUpdate) meets(p *ecoProject, b ecosystem.Blocker) bool {
	refs, versions := slices.Concat(up.edited, up.along), slices.Concat(up.versions, up.alongVersions)
	manifest, name := b.Project, b.Name
	if b.Dep >= 0 {
		manifest, name = p.project.Manifest, p.project.Dependencies[b.Dep].Name
	}
	for i, ref := range refs {
		dep := ref.project.project.Dependencies[ref.index]
		if samePackage(ref.project.project.Ecosystem, dep.Name, name) && (samePath(ref.project.project.Manifest, manifest) || samePath(dep.VersionOwner, manifest)) &&
			// What it allows at its new version is checked as its own needs.
			(b.Minimum == "" || model.MeetsMinimum(ref.project.adapter.Versioning(), versions[i], b.Minimum)) {
			return true
		}
	}
	return false
}

// foundVersion is whether a project's registries have a version the user
// named. At most one field is set, and none when they list it.
type foundVersion struct {
	// unpublished is the refusal when they all answered and none lists it.
	unpublished error
	// unanswered says why it is not known: one that may have it failed.
	unanswered error
	// unread is the warning when it may be in a source guget does not ask.
	unread string
}

// findVersion looks for version of name in info, what the registries of p, or
// source when one is chosen, list. unread are the sources that may have the
// package and cannot be asked. add and update --version both ask it.
func findVersion(p *ecoProject, info ecosystem.PackageInfo, unread []string, source, name, version string) foundVersion {
	switch {
	case versionPublished(info, p, version):
		return foundVersion{}
	case len(info.Unanswered) > 0:
		return foundVersion{unanswered: uncheckedVersion(name, version, unansweredWarning(name, info.Unanswered))}
	case len(unread) > 0:
		return foundVersion{unread: fmt.Sprintf("%s %s was not found, and guget cannot look in %s; restore may fail", name, version, strings.Join(unread, ", "))}
	}
	where, newest := cmp.Or(source, "the registries "+ecoProjectName(p)+" uses"), ""
	if listed := listedVersions(info); len(listed) > 0 {
		newest = "; the newest is " + listed[0].Version
	}
	return foundVersion{unpublished: fmt.Errorf("%s %s is not published in %s%s", name, version, where, newest)}
}

func uncheckedVersion(name, version, why string) error {
	return fmt.Errorf("cannot check that %s %s is published: %s", name, version, why)
}

// versionIn is the version p gets when the user names version.
func (a *addRequest) versionIn(p *ecoProject, version string) string {
	return cmp.Or(a.raised[p], version)
}

// versionsIn are the versions the targets get when the user names version.
func (a *addRequest) versionsIn(version string) string {
	var versions []string
	for _, p := range a.targets {
		if v := a.versionIn(p, version); !slices.Contains(versions, v) {
			versions = append(versions, v)
		}
	}
	return cmp.Or(strings.Join(versions, ", "), version)
}

// plan is planEcoAddFrom for the targets that remain, with those left out
// among the refused.
func (a *addRequest) plan(ctx context.Context, version string, sharers []*ecoProject) (ecoChangePlan, error) {
	plan, err := planEcoAddFrom(ctx, a.targets, a.kinds, a.name, version, a.source, a.raised, sharers)
	refused := plan.refusals
	plan.refused, plan.refusal, plan.refusals = 0, "", nil
	for _, r := range slices.Concat(a.left, refused) {
		said := ecoProjectName(r.project)
		plan.refuse(r.project, r.err, said+": "+strings.TrimPrefix(r.err.Error(), said+" "))
	}
	return plan, err
}

// planEcoAddFrom plans declaring name at version in each target, in
// kinds[i] for targets[i], taking the package from source, a name
// AddSources lists; the empty source is the default. A target in raised gets
// its version there. A target the adapter
// refuses is counted, not fatal; the caller decides.
func planEcoAddFrom(ctx context.Context, targets []*ecoProject, kinds []string, name, version, source string, raised map[*ecoProject]string, sharers []*ecoProject) (ecoChangePlan, error) {
	plan := ecoChangePlan{sharers: sharers, raised: raised}
	for i, p := range targets {
		version := cmp.Or(raised[p], version)
		pm, err := packageManagerOf(p.adapter)
		if err != nil {
			return plan, err
		}
		err = plan.addTo(p, func(pending []edit.Change) ([]edit.Change, error) {
			if warns, ok := pm.(ecosystem.WarningManager); ok && source == "" {
				return plan.warned(warns.AddWarned(ctx, pending, p.project, name, version, kinds[i]))
			}
			if source == "" {
				return pm.AddDependency(ctx, pending, p.project, name, version, kinds[i])
			}
			if chooser, ok := p.adapter.(ecosystem.SourceChooser); ok {
				return chooser.AddDependencySource(ctx, pending, p.project, name, version, kinds[i], source)
			}
			return nil, errSourceFromConfiguration(p)
		}, addOperation, name, version)
		if err != nil {
			plan.refuse(p, err, ecoProjectName(p)+": "+err.Error())
		}
	}
	return plan, plan.writeLocks(ctx, name, version)
}

// planEcoRemove plans deleting each declaration in refs. A declaration the
// adapter refuses (inherited, vendored) is counted, not fatal. One that the
// same removal takes care of is left out (removedWith), and a workspace's
// entry goes after the declarations that inherit it (inheritedLast).
func planEcoRemove(ctx context.Context, refs []ecoRef, sharers []*ecoProject) (ecoChangePlan, error) {
	plan := ecoChangePlan{sharers: sharers}
	refs = inheritedLast(refs)
	for i, ref := range refs {
		if removedWith(refs, i) {
			continue
		}
		pm, err := packageManagerOf(ref.project.adapter)
		if err != nil {
			return plan, err
		}
		dep := ref.project.project.Dependencies[ref.index]
		err = plan.addTo(ref.project, func(pending []edit.Change) ([]edit.Change, error) {
			if warns, ok := pm.(ecosystem.WarningManager); ok {
				return plan.warned(warns.RemoveWarned(ctx, pending, ref.project.project, ref.index))
			}
			return pm.RemoveDependency(ctx, pending, ref.project.project, ref.index)
		}, removeOperation, dep.Name, "")
		if err != nil {
			plan.refuse(ref.project, err, err.Error())
		}
	}
	if len(refs) > 0 {
		return plan, plan.writeLocks(ctx, refs[0].project.project.Dependencies[refs[0].index].Name, "")
	}
	return plan, nil
}

// inheritedLast is refs with the entries that others of refs inherit their
// version from (ecosystem.ViaWorkspace: Cargo's [workspace.dependencies])
// after all the rest: the adapter removes such an entry only once no member
// inherits it.
func inheritedLast(refs []ecoRef) []ecoRef {
	var first, last []ecoRef
	for _, ref := range refs {
		manifest, dep := ref.project.project.Manifest, ref.project.project.Dependencies[ref.index]
		if dep.Role == ecosystem.RoleManaged && slices.ContainsFunc(refs, func(other ecoRef) bool {
			user := other.project.project.Dependencies[other.index]
			return user.Via == ecosystem.ViaWorkspace && samePath(user.VersionOwner, manifest)
		}) {
			last = append(last, ref)
			continue
		}
		first = append(first, ref)
	}
	return append(first, last...)
}

// removedWith reports whether removing the other declarations in refs takes
// care of refs[i], so it is not removed (or refused) on its own. Removing a
// package from every project (All Projects) lists both a shared file's
// declaration and the projects that use it:
//   - a project's reference that comes from a shared file
//     (Directory.Build.props) whose own declaration is in refs: removing
//     that one removes the reference for every project that imports it,
//     and the project's inherited reference cannot be removed by itself;
//   - a shared file that only sets the package's version
//     (Directory.Packages.props) for projects whose references are in refs:
//     removing the references is the removal, and the version stays, as
//     dotnet remove package leaves it.
func removedWith(refs []ecoRef, i int) bool {
	ref := refs[i]
	dep := ref.project.project.Dependencies[ref.index]
	shared := func(j int) (ecoRef, ecosystem.Dependency, bool) {
		other := refs[j]
		otherDep := other.project.project.Dependencies[other.index]
		return other, otherDep, j != i && other.project.adapter == ref.project.adapter && otherDep.Name == dep.Name
	}
	if !ref.project.project.Imported {
		if dep.ReferenceOwner == "" || samePath(dep.ReferenceOwner, ref.project.project.Manifest) {
			return false
		}
		for j := range refs {
			if other, _, same := shared(j); same && other.project.project.Imported && samePath(other.project.project.Manifest, dep.ReferenceOwner) {
				return true
			}
		}
		return false
	}
	manifest := ref.project.project.Manifest
	consumers := false
	for j := range refs {
		other, otherDep, same := shared(j)
		if !same || other.project.project.Imported {
			continue
		}
		if otherDep.ReferenceOwner != "" && samePath(otherDep.ReferenceOwner, manifest) {
			return false // the file declares the reference: remove it there
		}
		if otherDep.VersionOwner != "" && samePath(otherDep.VersionOwner, manifest) {
			consumers = true
		}
	}
	return consumers
}

// addKind is the section an add writes to: the requested one when the
// project offers it or the add creates it (created), or the project's
// default. It fails naming the choices. A project that offers none keeps
// requested, and its AddDependency says why it takes no package.
func addKind(pm ecosystem.PackageManager, p *ecoProject, requested string) (kind string, created bool, err error) {
	kinds := ecosystem.PlaceKinds(pm.AddPlaces(p.project))
	if len(kinds) == 0 {
		return requested, false, nil
	}
	if requested == "" {
		return kinds[0], false, nil
	}
	for _, kind := range kinds {
		if strings.EqualFold(kind, requested) {
			return kind, false, nil
		}
	}
	why := ""
	if creator, ok := pm.(ecosystem.SectionCreator); ok {
		kind, err := creator.NewSection(p.project, requested)
		if err == nil {
			return kind, true, nil
		}
		why = " (" + err.Error() + ")"
	}
	return "", false, fmt.Errorf("%s has no %q section; choose %s%s", ecoProjectName(p), requested, strings.Join(kinds, ", "), why)
}

// addSources are the sources a new dependency of p can come from, the
// default first, or nil when its ecosystem takes the source from its
// configuration (not a SourceChooser).
func addSources(p *ecoProject) []string {
	if chooser, ok := p.adapter.(ecosystem.SourceChooser); ok {
		return chooser.AddSources(p.project)
	}
	return nil
}

// errSourceFromConfiguration refuses a chosen source for an ecosystem
// that picks it from configuration.
func errSourceFromConfiguration(p *ecoProject) error {
	name := p.adapter.Info().DisplayName
	if name == "" {
		name = string(p.project.Ecosystem)
	}
	return fmt.Errorf("%s picks the source of a package from its configuration, not from --source; see guget sources", name)
}

// chooseSource is the source a name means for p, as AddSources spells it,
// or an error listing the names p offers. The empty name is the default.
func chooseSource(p *ecoProject, name string) (string, error) {
	if name == "" {
		return "", nil
	}
	if _, ok := p.adapter.(ecosystem.SourceChooser); !ok {
		return "", errSourceFromConfiguration(p)
	}
	sources := addSources(p)
	for _, source := range sources {
		if strings.EqualFold(source, name) {
			return source, nil
		}
	}
	return "", fmt.Errorf("%s has no source %q; choose %s", ecoProjectName(p), name, strings.Join(sources, ", "))
}

// packageFrom is what source says about name for p: PackageSource for a
// chosen source, or Package for the default.
func packageFrom(ctx context.Context, p *ecoProject, source, name string) (ecosystem.PackageInfo, error) {
	if chooser, ok := p.adapter.(ecosystem.SourceChooser); ok && source != "" {
		return chooser.PackageSource(ctx, p.project, source, name)
	}
	pm, err := packageManagerOf(p.adapter)
	if err != nil {
		return ecosystem.PackageInfo{}, err
	}
	return pm.Package(ctx, p.project, name)
}

// newAddRequest is an add of name to targets, each in its default place.
func newAddRequest(name, source string, targets []*ecoProject) addRequest {
	return addRequest{name: name, source: source, targets: targets, kinds: make([]string, len(targets))}
}

// packageForAdd is what the registries of req's targets have, as one package
// (everyTarget), with the version add writes when none is named and what keeps
// a newer one out (addRequest.choose). asked is req with what each target's
// registries answered. projects are the workspace's.
func packageForAdd(ctx context.Context, req addRequest, projects []*ecoProject) (info ecosystem.PackageInfo, asked addRequest, err error) {
	policy := req.targets[0].updateTarget
	req.place()
	if len(req.targets) == 0 {
		return info, req, req.left[0].err
	}
	if _, err := req.read(ctx, ""); err != nil {
		return info, req, err
	}
	asked = req
	info = asked.everyTarget()
	limits := addLimits{ctx: ctx, name: req.name, targets: req.targets, kinds: req.kinds, projects: projects, prereleases: policy.AlwaysPrerelease()}
	offer, passed, reason := req.choose(&limits, policy)
	if info.AddVersion = offer.Update; reason != "" {
		info.AddLimit = passed + ": " + reason
	}
	for _, left := range req.left {
		info.AddLeft = append(info.AddLeft, ecoProjectName(left.project)+": "+strings.TrimPrefix(left.err.Error(), ecoProjectName(left.project)+" "))
	}
	return info, asked, nil
}

// everyTarget is a.infos as one package: every version one of them has, marked
// with what any target has against it.
func (a *addRequest) everyTarget() ecosystem.PackageInfo {
	info := a.infos[0]
	if len(a.infos) == 1 {
		return info
	}
	lists := make([][]ecosystem.PublishedVersion, len(a.infos))
	info.Unanswered, info.AdvisoryErr = nil, ""
	for i, of := range a.infos {
		lists[i] = of.Versions
		info.AdvisoryErr = cmp.Or(info.AdvisoryErr, of.AdvisoryErr)
		for _, u := range of.Unanswered {
			if !slices.ContainsFunc(info.Unanswered, func(known ecosystem.SourceProblem) bool { return known.Source == u.Source }) {
				info.Unanswered = append(info.Unanswered, u)
			}
		}
	}
	info.Versions = model.EveryVersion(a.targets[0].adapter.Versioning(), lists, func(i int, pv *ecosystem.PublishedVersion) string {
		name := ecoProjectName(a.targets[i])
		if pv == nil {
			return name + ": not published"
		}
		return strings.TrimSuffix(name+": "+unusableWords(*pv), ": ")
	})
	info.Unserved = slices.DeleteFunc(slices.Clone(info.Unserved), func(u ecosystem.UnservedVersion) bool {
		return versionPublished(info, a.targets[0], u.Version)
	})
	return info
}

// marked is everyTarget with what marker finds against the versions
// (ecosystem.VersionMarker), asked once for the targets that share registries
// and platforms.
func (a addRequest) marked(ctx context.Context, marker ecosystem.VersionMarker, dep ecosystem.Dependency) ecosystem.PackageInfo {
	var first []int // of each group
	group := make([]int, len(a.targets))
	groups := map[string]int{}
	for i, p := range a.targets {
		key := registriesKey(p.project.Ecosystem, marker.Registries(p.project)) + "\x00" + strings.Join(p.project.Platforms, ",")
		at, ok := groups[key]
		if !ok {
			at = len(first)
			groups[key], first = at, append(first, i)
		}
		group[i] = at
	}
	answers := make([]ecosystem.PackageInfo, len(first))
	parallel.For(len(first), func(k int) {
		own, info := dep, a.infos[first[k]]
		own.Source = cmp.Or(own.Source, info.Source)
		answers[k] = marker.MarkVersions(ctx, a.targets[first[k]].project, own, info)
	})
	a.infos = slices.Clone(a.infos)
	for i := range a.infos {
		a.infos[i] = answers[group[i]]
	}
	return a.everyTarget()
}

// packageJudged is packageFrom for a new declaration of name in kind in p,
// with every version judged for p as u judges an update
// (ecosystem.AddAssessor).
func packageJudged(ctx context.Context, p *ecoProject, source, name, kind string) (ecosystem.PackageInfo, error) {
	info, err := packageFrom(ctx, p, source, name)
	if err != nil {
		return info, err
	}
	if assessor, ok := p.adapter.(ecosystem.AddAssessor); ok {
		info.Versions = assessor.AssessAdd(ctx, p.project, name, kind, info)
	}
	return info, nil
}

// validAddVersion reports whether add and update --version can give p version,
// or a range where its ecosystem takes one (ecosystem.AddChecker).
func validAddVersion(p *ecoProject, version string) bool {
	if adder, ok := p.adapter.(ecosystem.AddChecker); ok {
		return adder.ValidSpec(version)
	}
	_, ok := p.adapter.Versioning().Compare(version, version)
	return ok
}

// versionPublished reports whether info lists version for p, compared by the
// ecosystem's rules, or one a range allows.
func versionPublished(info ecosystem.PackageInfo, p *ecoProject, version string) bool {
	if adder, ok := p.adapter.(ecosystem.AddChecker); ok {
		return adder.SpecListed(info.Versions, version)
	}
	v := p.adapter.Versioning()
	for _, published := range info.Versions {
		if c, ok := v.Compare(published.Version, version); ok && c == 0 || published.Version == version {
			return true
		}
	}
	return false
}

// listedVersions are info's versions that are not Unlisted.
func listedVersions(info ecosystem.PackageInfo) []ecosystem.PublishedVersion {
	return slices.DeleteFunc(slices.Clone(info.Versions), func(v ecosystem.PublishedVersion) bool { return v.Unlisted })
}

// declares reports whether p already declares name.
func declares(p *ecoProject, name string) bool {
	for _, dep := range p.project.Dependencies {
		if samePackage(p.project.Ecosystem, dep.Name, name) {
			return true
		}
	}
	return false
}

// declaresIn reports whether p declares name in the section kind.
func declaresIn(p *ecoProject, name, kind string) bool {
	return slices.ContainsFunc(p.project.Dependencies, func(dep ecosystem.Dependency) bool {
		return strings.EqualFold(dep.Kind, kind) && samePackage(p.project.Ecosystem, dep.Name, name)
	})
}

// ecoSearchResult is one package a search found, with the project whose
// registries found it.
type ecoSearchResult struct {
	ecosystem.SearchResult
	project *ecoProject
}

// ecoSearchFrom searches the registries projects use for query: once for
// each distinct set of registries, all at once, or only source, one of a
// SourceChooser ecosystem's sources, when it is set. Results are merged in
// each search's order, exact name matches first, each package once per
// source. failures are the searches that failed, by project, so a caller
// can tell a partial result from a failed one; searched is how many ran.
func ecoSearchFrom(ctx context.Context, projects []*ecoProject, source, query string, limit int) (results []ecoSearchResult, failures []error, searched int) {
	return ecoSearchWith(ctx, projects, source, query, limit, false)
}

// ecoSearchWith is ecoSearchFrom including prereleases, when prerelease is
// set, from registries that leave them out unless asked
// (ecosystem.PrereleaseSearcher).
func ecoSearchWith(ctx context.Context, projects []*ecoProject, source, query string, limit int, prerelease bool) (results []ecoSearchResult, failures []error, searched int) {
	groups := ecoSearchGroups(projects)
	var wg sync.WaitGroup
	for _, g := range groups {
		if g.err != nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			g.results, g.err = g.search(ctx, source, query, limit, prerelease)
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, g := range groups {
		searched++
		if g.err != nil {
			failures = append(failures, g.err) // it names the registry's host; the project adds nothing
			continue
		}
		results = g.merge(results, g.results, seen)
	}
	sortExactFirst(results, query)
	return results, failures, searched
}

// ecoSearchGroup is one search of ecoSearchWith: a project, for every
// project that uses the same registries.
type ecoSearchGroup struct {
	project *ecoProject
	results []ecosystem.SearchResult
	err     error
}

// ecoSearchGroups are the searches of projects: one for each distinct set
// of registries, and a failed one for each project that cannot search.
func ecoSearchGroups(projects []*ecoProject) []*ecoSearchGroup {
	var groups []*ecoSearchGroup
	seenKey := map[string]bool{}
	for _, p := range projects {
		pm, err := packageManagerOf(p.adapter)
		if err != nil {
			groups = append(groups, &ecoSearchGroup{project: p, err: err})
			continue
		}
		key := registriesKey(p.project.Ecosystem, pm.Registries(p.project))
		if seenKey[key] {
			continue
		}
		seenKey[key] = true
		groups = append(groups, &ecoSearchGroup{project: p})
	}
	return groups
}

// search runs the group's search: in source alone when it is set and the
// ecosystem lets a manifest name one, with prereleases when asked and the
// registry leaves them out unless asked.
func (g *ecoSearchGroup) search(ctx context.Context, source, query string, limit int, prerelease bool) ([]ecosystem.SearchResult, error) {
	if chooser, ok := g.project.adapter.(ecosystem.SourceChooser); ok && source != "" {
		return chooser.SearchSource(ctx, g.project.project, source, query, limit)
	}
	if searcher, ok := g.project.adapter.(ecosystem.PrereleaseSearcher); ok && prerelease {
		return searcher.SearchPrerelease(ctx, g.project.project, query, limit, true)
	}
	pm, _ := packageManagerOf(g.project.adapter)
	return pm.Search(ctx, g.project.project, query, limit)
}

// streams reports whether the group's search can report each source as it
// answers (ecosystem.StreamingSearcher).
func (g *ecoSearchGroup) streams(source string) (ecosystem.StreamingSearcher, bool) {
	if _, ok := g.project.adapter.(ecosystem.SourceChooser); ok && source != "" {
		return nil, false
	}
	searcher, ok := g.project.adapter.(ecosystem.StreamingSearcher)
	return searcher, ok
}

// resultKey identifies a package on one source of the project's ecosystem.
func (p *ecoProject) resultKey(r ecosystem.SearchResult) string {
	return string(p.project.Ecosystem) + "\x00" + strings.ToLower(r.Name) + "\x00" + r.Source
}

// merge appends found to results, each package once per source of the
// ecosystem; seen holds the ones results has.
func (g *ecoSearchGroup) merge(results []ecoSearchResult, found []ecosystem.SearchResult, seen map[string]bool) []ecoSearchResult {
	for _, r := range found {
		key := g.project.resultKey(r)
		if seen[key] {
			continue
		}
		seen[key] = true
		results = append(results, ecoSearchResult{SearchResult: r, project: g.project})
	}
	return results
}

// sortExactFirst puts the results named query first, keeping the order of
// the rest.
func sortExactFirst(results []ecoSearchResult, query string) {
	sort.SliceStable(results, func(i, j int) bool {
		a := samePackage(results[i].project.project.Ecosystem, results[i].Name, query)
		b := samePackage(results[j].project.project.Ecosystem, results[j].Name, query)
		return a && !b
	})
}

// ecoSearchProgress is what a streamed search found so far.
type ecoSearchProgress struct {
	// results are every result so far, exact name matches first, the rest
	// in the order they were found.
	results []ecoSearchResult
	// failures are the searches and sources that failed so far.
	failures []error
	// pending names the sources still searching, as the results name
	// sources; done is set in the last report, once every search ended.
	pending []string
	done    bool
	// notes are searchNotes, which the TUI adds.
	notes []string
}

// ecoSearchStream is ecoSearchWith reporting as results arrive: a search
// whose adapter reports each source as it answers
// (ecosystem.StreamingSearcher) reports each, others report once they
// end. report is called one call at a time; its last call is done. A
// report keeps the order of the ones before it, followed by what arrived,
// except that an exact name match moves first; a result is gone when its
// source turned out not to have the package.
func ecoSearchStream(ctx context.Context, projects []*ecoProject, source, query string, limit int, prerelease bool, report func(ecoSearchProgress)) {
	groups := ecoSearchGroups(projects)
	var mu sync.Mutex
	var failures []error
	// answers are what each source of each group found so far, in the
	// order they first answered; order is when a result was first found.
	type answer struct {
		group  *ecoSearchGroup
		source string
		found  []ecosystem.SearchResult
	}
	var answers []*answer
	order := map[string]int{}
	results := func() []ecoSearchResult {
		var out []ecoSearchResult
		seen := map[string]bool{}
		for _, a := range answers {
			out = a.group.merge(out, a.found, seen)
		}
		key := func(r ecoSearchResult) string { return r.project.resultKey(r.SearchResult) }
		for _, r := range out {
			if _, ok := order[key(r)]; !ok {
				order[key(r)] = len(order)
			}
		}
		slices.SortStableFunc(out, func(a, b ecoSearchResult) int { return cmp.Compare(order[key(a)], order[key(b)]) })
		sortExactFirst(out, query)
		return out
	}
	pending := map[*ecoSearchGroup][]ecosystem.Registry{}
	publish := func(done bool) {
		var names []string
		for _, g := range groups {
			for _, r := range pending[g] {
				name := model.SourceLabel(g.project.adapter, ecosystem.Dependency{Source: r.URL, SourceName: r.Name})
				if !slices.Contains(names, name) {
					names = append(names, name)
				}
			}
		}
		report(ecoSearchProgress{results: results(), failures: slices.Clone(failures), pending: names, done: done})
	}
	add := func(g *ecoSearchGroup, source string, found []ecosystem.SearchResult, err error) {
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", ecoProjectName(g.project), err))
		}
		i := slices.IndexFunc(answers, func(a *answer) bool { return a.group == g && a.source == source })
		if i < 0 {
			i = len(answers)
			answers = append(answers, &answer{group: g, source: source})
		}
		answers[i].found = found
	}
	var wg sync.WaitGroup
	for _, g := range groups {
		if g.err != nil {
			add(g, "", nil, g.err)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if searcher, ok := g.streams(source); ok {
				searcher.SearchStream(ctx, g.project.project, query, limit, prerelease, func(p ecosystem.SearchProgress) {
					mu.Lock()
					defer mu.Unlock()
					pending[g] = p.Pending
					if p.Source.URL != "" || p.Err != nil {
						add(g, p.Source.Name+"\x00"+p.Source.URL, p.Results, p.Err)
					}
					publish(false)
				})
				mu.Lock()
				delete(pending, g)
				mu.Unlock()
				return
			}
			found, err := g.search(ctx, source, query, limit, prerelease)
			mu.Lock()
			defer mu.Unlock()
			add(g, "", found, err)
		}()
	}
	wg.Wait()
	publish(true)
}

// registriesKey identifies a set of registries, so projects that use the
// same ones are searched once.
func registriesKey(id ecosystem.ID, registries []ecosystem.Registry) string {
	parts := []string{string(id)}
	for _, r := range registries {
		parts = append(parts, r.Name+"\x01"+r.URL+"\x01"+r.Scope)
	}
	return strings.Join(parts, "\x00")
}

// ecoRegistryRows are the registries projects use, once each, public first
// as the adapters list them.
func ecoRegistries(projects []*ecoProject) []ecoRegistry {
	var out []ecoRegistry
	seen := map[string]bool{}
	for _, p := range projects {
		pm, err := packageManagerOf(p.adapter)
		if err != nil {
			continue
		}
		for _, r := range pm.Registries(p.project) {
			key := string(p.project.Ecosystem) + "\x00" + r.Name + "\x00" + r.URL + "\x00" + r.Scope
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, ecoRegistry{Registry: r, ecosystem: p.project.Ecosystem})
		}
	}
	return out
}

// ecoRegistry is one registry some project of an ecosystem uses.
type ecoRegistry struct {
	ecosystem.Registry
	ecosystem ecosystem.ID
}

// registryURL is a registry's URL safe to show: without any user
// information, which for registries is often a token, and with credentials
// in the rest redacted.
func registryURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.User != nil {
		u.User = nil
		raw = u.String()
	}
	return logging.RedactURL(raw)
}

// registryName is how a registry is named in a list: its configured name, or
// its host.
func registryName(r ecosystem.Registry) string {
	if r.Name != "" {
		return r.Name
	}
	return shortURLHost(registryURL(r.URL))
}
