package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/remediation"
)

// fixRow is one way update can move a transitive package, in the plan
// document's fixes: every way the ecosystem offers, best first, with the
// one update applies marked chosen and the ones the package manager
// refuses saying why.
type fixRow struct {
	Ecosystem   string `json:"ecosystem"`
	Project     string `json:"project"`
	ProjectPath string `json:"projectPath"`
	// Package is the transitive package and Version the version installed.
	Package string `json:"package"`
	Version string `json:"version"`
	// Kind is lock-move, bump-parent, or override; Moves is the package
	// the fix changes (the parent, for bump-parent), From and To its
	// versions.
	Kind  string `json:"kind"`
	Moves string `json:"moves"`
	From  string `json:"from"`
	To    string `json:"to"`
	// Major marks a parent bump past its declared spec or across a major
	// version, or an override across one.
	Major       bool   `json:"major"`
	Description string `json:"description"`
	Chosen      bool   `json:"chosen"`
	// Refused says why the project's package manager cannot make the fix,
	// or is null.
	Refused *string `json:"refused"`
	Note    *string `json:"note"`
}

var fixColumns = []cliColumn{{"PROJECT", "project"}, {"PACKAGE", "package"}, {"VERSION", "version"}, {"FIX", "description"}, {"CHOSEN", "chosen"}, {"REFUSED", "refused"}}

// fix operations, as the plan's change rows name them.
const (
	lockMoveOperation    = "fix: move in lockfile"
	bumpParentOperation  = "fix: update parent"
	overrideOperation    = "fix: override"
	transitiveNoteFormat = "%s %s in %s: %s"
)

// planTransitiveFixCommand plans update PACKAGE for a package the
// projects in route.transitive do not declare but resolve: the fix plan
// for each installed version (remediation.FixPlan), past its known
// vulnerabilities, or to --version. The first fix the package manager can
// make is applied; the others are listed in the document's fixes, and a
// dry run lists them all.
func (r *cliRuntime) planTransitiveFixCommand(ctx context.Context, inv *cliInvocation, doc *planDocument, route mutationRoute) (mutationPlan, ExitCode) {
	args := inv.args
	packageID := args.positionals[0]
	version := args.value("version", "")
	warnings := route.warnings
	sets, errs := readTransitiveSets(ctx, route.transitive, func(id ecosystem.ID, name string) bool { return samePackage(id, name, packageID) })
	if ctx.Err() != nil {
		return mutationPlan{}, ExitInterrupted
	}
	var found []*transitiveSet
	for i, set := range sets {
		switch {
		case errs[i] != nil:
			warnings = append(warnings, notRestoredHint(fmt.Sprintf("%s: resolved packages unavailable: %v", ecoProjectName(route.transitive[i]), errs[i]), errs[i], route.transitive[i].project.Manifest))
		case set != nil && len(set.project.project.Dependencies) > 0:
			found = append(found, set)
		}
	}
	if len(found) == 0 {
		r.emitWarnings(warnings)
		doc.Warnings = append(doc.Warnings, redactAll(warnings)...)
		return mutationPlan{}, inv.fail(ExitRefused, "%s is not declared by any project in the selected scope, nor in their resolved graphs", packageID)
	}
	if version != "" {
		v := found[0].owner.adapter.Versioning()
		if _, ok := v.Compare(version, version); !ok {
			return mutationPlan{}, inv.fail(ExitUsage, "invalid --version %q: not a %s version", version, found[0].owner.adapter.Info().DisplayName)
		}
	}
	doc.Fixes = []fixRow{}
	metaCtx, cancel := metadataContext(ctx, inv)
	defer cancel()
	// Each project is evaluated once for all of its fix plans.
	metaCtx = ecosystem.WithPlanCache(metaCtx)
	if version == "" {
		var projects []*ecoProject
		for _, set := range found {
			projects = append(projects, set.project)
		}
		assessCLIEcoProjects(metaCtx, projects, nil)
	}
	var changes []edit.Change
	var moves []lockfileRefresh
	var touched []*ecoProject
	written := map[string]bool{}
	moved := map[string]bool{}
	partial, applied := false, 0
	var refusals []string
	for _, set := range found {
		for dep, d := range set.project.project.Dependencies {
			name := ecoProjectName(set.owner)
			if version == "" {
				a := set.project.assessments[dep]
				if len(set.vulnerabilities(dep)) == 0 {
					switch {
					case a.Err != "":
						partial = true
						warnings = append(warnings, fmt.Sprintf(transitiveNoteFormat, d.Name, d.Resolved, name, "no registry answered: "+a.Err))
					case a.AdvisoryErr != "":
						partial = partial || !ecosystem.Deliberate(a.AdvisoryErr)
						warnings = append(warnings, fmt.Sprintf(transitiveNoteFormat, d.Name, d.Resolved, name, "vulnerabilities not checked: "+a.AdvisoryErr))
					default:
						warnings = append(warnings, fmt.Sprintf(transitiveNoteFormat, d.Name, d.Resolved, name, "no known vulnerability; pass --version to move it anyway"))
					}
					continue
				}
			}
			steps, notes := set.fixPlan(metaCtx, dep, version)
			for _, note := range notes {
				warnings = append(warnings, fmt.Sprintf(transitiveNoteFormat, d.Name, d.Resolved, name, note))
			}
			chosen := remediation.Usable(steps)
			for i := range steps {
				s := &steps[i]
				row := fixRow{
					Ecosystem: string(set.owner.project.Ecosystem), Project: name, ProjectPath: set.owner.project.Manifest,
					Package: d.Name, Version: d.Resolved, Kind: string(s.Kind), Moves: s.Package, From: s.From, To: s.To,
					Major: s.Major, Description: remediation.Describe(s.Fix), Chosen: s == chosen,
					Refused: stringPtr(logging.RedactCredentials(s.Refused)), Note: stringPtr(s.Note),
				}
				doc.Fixes = append(doc.Fixes, row)
			}
			if chosen == nil {
				reason := "no fix can be made"
				if len(steps) == 0 && len(notes) > 0 {
					reason = notes[0]
				} else if len(steps) > 0 {
					reason = steps[0].Refused
				}
				refusals = append(refusals, fmt.Sprintf(transitiveNoteFormat, d.Name, d.Resolved, name, reason))
				continue
			}
			clash := false
			for _, c := range chosen.Changes {
				clash = clash || written[c.Path]
			}
			if clash {
				warnings = append(warnings, fmt.Sprintf(transitiveNoteFormat, d.Name, d.Resolved, name, "its fix writes a file another fix here writes; run the command again"))
				continue
			}
			applied++
			for _, c := range chosen.Changes {
				written[c.Path] = true
				changes = append(changes, c)
				if !c.ReadOnly {
					doc.Changes = append(doc.Changes, nuget.PlanRow{Operation: fixOperation(chosen.Fix), Package: chosen.Package, Version: chosen.To, Path: c.Path})
				}
			}
			if len(chosen.Changes) > 0 && !slices.Contains(touched, set.owner) {
				touched = append(touched, set.owner)
			}
			if len(chosen.Commands) > 0 {
				key := ecosystem.CommandsKey(chosen.Commands)
				if !moved[key] {
					moved[key] = true
					moves = append(moves, lockfileStep(set.owner, chosen.Commands))
					doc.Changes = append(doc.Changes, nuget.PlanRow{Operation: fixOperation(chosen.Fix), Package: chosen.Package, Version: chosen.To, Path: set.owner.project.Lockfile})
				}
			}
		}
	}
	if metadataTimedOut(ctx, metaCtx) {
		return mutationPlan{}, inv.fail(ExitTimeout, "timed out after %s fetching package metadata; pass --timeout to allow longer", defaultMetadataTimeout)
	}
	if ctx.Err() != nil {
		return mutationPlan{}, ExitInterrupted
	}
	if applied == 0 {
		warnings = append(warnings, refusals...)
		doc.Warnings = append(doc.Warnings, redactAll(warnings)...)
		r.emitWarnings(warnings)
		if len(refusals) == 0 {
			// Nothing vulnerable: there is nothing to do, which is not an error.
			plan := mutationPlan{partial: partial, items: doc.Fixes, columns: fixColumns}
			return plan, ExitSuccess
		}
		return mutationPlan{}, inv.fail(ExitRefused, "no fix for %s can be made here; the fixes field lists each way and why it is refused", packageID)
	}
	warnings = append(warnings, refusals...)
	// The projects whose files a fix wrote restore, and with them every
	// project that reads a written file: a central version pinned for
	// every project using Directory.Packages.props.
	var changed []string
	for _, c := range changes {
		if !c.ReadOnly {
			changed = append(changed, c.Path)
		}
	}
	steps := planEcoRestore(route.projects, touched, changed)
	plan := r.ecoMutationPlan(changes, moves, steps, touched, route.projects, partial)
	plan.items, plan.columns = doc.Fixes, fixColumns
	// A parent update or an override edits a manifest, whose lockfile
	// follows as after any edit.
	refreshes := plan.bringLockfilesAlong(doc, args, touched, nil, packageID, "")
	if len(steps) > 0 && !args.bools["restore"] && len(changes) > 0 {
		warnings = append(warnings, lockfileHint(doc.Workspace, refreshesOf(steps), refreshes, touched[0].project.Ecosystem))
	}
	doc.Warnings = append(doc.Warnings, redactAll(warnings)...)
	r.emitWarnings(warnings)
	return plan, ExitSuccess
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

// transitiveCandidates are the projects update looks for an undeclared
// package in: every project in scope with --all, or the --file targets.
func transitiveCandidates(projects []*ecoProject, matched map[string][]*ecoProject, files []string, all bool) []*ecoProject {
	if all {
		return projects
	}
	var out []*ecoProject
	for _, raw := range files {
		for _, p := range matched[raw] {
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	return out
}

// nugetTransitiveCandidates are the NuGet projects update looks for an
// undeclared package in: every one with --all, or those --file named.
func nugetTransitiveCandidates(projects []*ecoProject, files []*msbuild.ParsedProject, all bool) []*ecoProject {
	if all {
		return projects
	}
	var out []*ecoProject
	for _, p := range projects {
		for _, file := range files {
			if projectedit.InputKey(file.FilePath) == projectedit.InputKey(p.project.Manifest) && !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	return out
}

// notRestoredHint ends warning with the command that restores manifest
// when err says its project is not restored.
func notRestoredHint(warning string, err error, manifest string) string {
	var notRestored *nuget.NotRestoredError
	if !errors.As(err, &notRestored) {
		return warning
	}
	return strings.TrimSuffix(warning, ".") + ". Restore it with: " + restoreCommand(filepath.Dir(manifest), manifest)
}
