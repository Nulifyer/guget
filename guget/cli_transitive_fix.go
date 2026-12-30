package main

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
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

// planTransitiveFixCommand plans update PACKAGE for a package the
// projects in route.transitive do not declare but resolve (transitiveFix),
// as u in T does. The fixes it does not apply are listed in the document's
// fixes too, and a dry run lists them all.
func (r *cliRuntime) planTransitiveFixCommand(ctx context.Context, inv *cliInvocation, doc *planDocument, route mutationRoute) (mutationPlan, ExitCode) {
	args := inv.args
	packageID := args.positionals[0]
	version := args.value("version", "")
	f := readTransitiveFix(ctx, route.transitive, packageID, doc.Workspace)
	if ctx.Err() != nil {
		return mutationPlan{}, ExitInterrupted
	}
	f.warnings = append(slices.Clone(route.warnings), f.warnings...)
	if len(f.found) == 0 {
		if len(route.mayHave) > 0 {
			return mutationPlan{}, r.failUnread(inv, &doc.Warnings, f.warnings, route.mayHave[0].warning)
		}
		r.emitWarnings(f.warnings)
		doc.Warnings = append(doc.Warnings, redactAll(f.warnings)...)
		return mutationPlan{}, inv.fail(ExitRefused, "%s", f.notFound())
	}
	if version != "" {
		adapter := f.found[0].owner.adapter
		if _, ok := adapter.Versioning().Compare(version, version); !ok {
			return mutationPlan{}, inv.fail(ExitUsage, "invalid --version %q: not a %s version", version, adapter.Info().DisplayName)
		}
	}
	metaCtx, cancel := metadataContext(ctx, inv)
	defer cancel()
	f.plan(metaCtx, version)
	doc.Fixes = f.fixes
	doc.Changes = append(doc.Changes, f.rows(args.bools["restore"])...)
	if metadataTimedOut(ctx, metaCtx) {
		return mutationPlan{}, metadataTimeout(inv, metaCtx)
	}
	if ctx.Err() != nil {
		return mutationPlan{}, ExitInterrupted
	}
	warnings := f.warnings
	if len(f.unwritten) > 0 {
		r.emitWarnings(warnings)
		doc.Warnings = append(doc.Warnings, redactAll(warnings)...)
		return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s", strings.Join(f.unwritten, "; "))
	}
	var refusals []string
	for _, refused := range f.refused {
		refusals = append(refusals, refused.String())
	}
	if version != "" && f.applied == 0 && len(refusals) > 0 {
		r.emitWarnings(warnings)
		doc.Warnings = append(doc.Warnings, redactAll(warnings)...)
		return mutationPlan{}, inv.fail(ExitRefused, "edit refused: no fix gives %s %s: %s", packageID, version, logging.RedactCredentials(strings.Join(refusals, "; ")))
	}
	warnings = append(warnings, refusals...)
	if f.applied == 0 {
		doc.Warnings = append(doc.Warnings, redactAll(warnings)...)
		r.emitWarnings(warnings)
		if len(f.refused) == 0 {
			// Nothing vulnerable: there is nothing to do, which is not an error.
			plan := mutationPlan{partial: f.partial, items: doc.Fixes, columns: fixColumns}
			return plan, ExitSuccess
		}
		return mutationPlan{}, inv.fail(ExitRefused, "no fix for %s can be made here; the fixes field lists each way and why it is refused", packageID)
	}
	// --restore restores the projects whose files a fix wrote, and with
	// them every project that reads a written file: a central version
	// pinned for every project using Directory.Packages.props.
	plan, notes := r.ecoMutationPlan(doc, args, f.writes(), f.moves, f.touched, route.projects, f.locked, nil, f.partial)
	plan.items, plan.columns = doc.Fixes, fixColumns
	r.emitRebuilt(doc, f.rebuilt)
	warnings = append(warnings, notes...)
	doc.Warnings = append(doc.Warnings, redactAll(warnings)...)
	r.emitWarnings(warnings)
	return plan, ExitSuccess
}

// rows are the plan rows of what the fix changes, with the moves that wait
// for a restore when one follows.
func (f *transitiveFix) rows(restore bool) []nuget.PlanRow {
	var rows []nuget.PlanRow
	for _, change := range f.changes {
		if f.makes(change) && (restore || !change.waits) {
			rows = append(rows, change.PlanRow)
		}
	}
	return rows
}

// makes reports whether the fix makes change: false for a move in a lockfile
// guget reads as holding it already.
func (f *transitiveFix) makes(change transitiveChange) bool {
	return !slices.Contains(f.locked, change.Path) || slices.ContainsFunc(f.locks, func(c edit.Change) bool { return c.Path == change.Path })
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

// notRestoredHint ends warning with the command that restores p
// when err says its project is not restored.
func notRestoredHint(warning string, err error, p *ecoProject) string {
	var notRestored *nuget.NotRestoredError
	if !errors.As(err, &notRestored) {
		return warning
	}
	return restoreHint(warning, filepath.Dir(p.project.Manifest), p)
}
