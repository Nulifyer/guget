package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/updates"
)

// add and remove for ecosystems other than NuGet: the adapter plans the
// manifest edits (ecosystem.PackageManager), and applyEcoChanges writes them
// with the same dry run, rollback, and --restore as update.

// routeAdd sends add to the ecosystem of its --file targets: NuGet's
// pipeline for .NET projects, or an adapter for other manifests. One add
// writes to one ecosystem.
func (r *cliRuntime) routeAdd(ctx context.Context, inv *cliInvocation, doc *planDocument, projects []*ecoProject, matched map[string][]*ecoProject, rest []string, warnings []string) (*[]string, ExitCode) {
	args := inv.args
	if len(matched) == 0 {
		if !ecosystemEnabled(ecosystem.NuGet) {
			return nil, inv.fail(ExitRefused, "%s", nugetDisabledMessage())
		}
		if args.value("kind", "") != "" {
			return nil, inv.fail(ExitUsage, "--kind applies to other ecosystems' manifests; a .NET project takes a PackageReference")
		}
		if args.value("source", "") != "" {
			return nil, inv.fail(ExitUsage, "--source for add chooses where another ecosystem's manifest takes a package from; a .NET project takes its packages from its NuGet sources and package source mapping")
		}
		return &rest, ExitSuccess
	}
	var targets []*ecoProject
	for _, raw := range args.values["file"] {
		if ps := matched[raw]; len(ps) > 0 && !slices.Contains(targets, ps[0]) {
			targets = append(targets, ps[0])
		}
	}
	ids := []string{}
	if len(rest) > 0 {
		ids = append(ids, string(ecosystem.NuGet))
	}
	for _, p := range targets {
		if id := string(p.project.Ecosystem); !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) > 1 {
		return nil, inv.fail(ExitUsage, "--file targets are in more than one ecosystem (%s); add to one ecosystem at a time", strings.Join(ids, ", "))
	}
	return nil, r.runEcoAdd(ctx, inv, doc, targets, projects, warnings)
}

// runEcoAdd declares PACKAGE at --version in each target, in --kind or the
// project's default section. The version must be valid for the ecosystem
// and published in the registries the target uses.
func (r *cliRuntime) runEcoAdd(ctx context.Context, inv *cliInvocation, doc *planDocument, targets []*ecoProject, projects []*ecoProject, warnings []string) ExitCode {
	args := inv.args
	name, version := args.positionals[0], args.value("version", "")
	first := targets[0]
	displayName := first.adapter.Info().DisplayName
	if _, ok := first.adapter.Versioning().Compare(version, version); version != "" && !ok {
		return inv.fail(ExitUsage, "invalid --version %q: not a %s version", version, displayName)
	}
	kinds := make([]string, len(targets))
	managers := make([]ecosystem.PackageManager, len(targets))
	source := ""
	for i, p := range targets {
		chosen, err := chooseSource(p, args.value("source", ""))
		if err != nil {
			return inv.fail(ExitUsage, "invalid --source: %v", err)
		}
		source = chosen
		pm, err := packageManagerOf(p.adapter)
		if err != nil {
			return inv.fail(ExitRefused, "edit refused: %v", err)
		}
		managers[i] = pm
		kind, err := addKind(pm, p, args.value("kind", ""))
		if err != nil {
			return inv.fail(ExitUsage, "invalid --kind: %v", err)
		}
		kinds[i] = kind
	}

	// The version must exist where each target installs from: once per
	// distinct set of registries, in the chosen source.
	metaCtx, cancel := metadataContext(ctx, inv)
	checked := map[string]bool{}
	for i, p := range targets {
		key := registriesKey(p.project.Ecosystem, managers[i].Registries(p.project)) + "\x00" + source
		if checked[key] {
			continue
		}
		checked[key] = true
		info, err := packageFrom(metaCtx, p, source, name)
		if err != nil {
			timedOut := metadataTimedOut(ctx, metaCtx)
			cancel()
			switch {
			case ctx.Err() != nil:
				return ExitInterrupted
			case timedOut:
				return inv.fail(ExitTimeout, "timed out after %s fetching package metadata; pass --timeout to allow longer", defaultMetadataTimeout)
			}
			return inv.fail(ExitSource, "no registry supplied metadata for %s: %s", name, logging.RedactCredentials(err.Error()))
		}
		if version == "" {
			// Without --version: the update target of a new reference in
			// the first target's registries; the others must publish it.
			policy := cliUpdateTarget(args)
			doc.UpdateTarget = stringPtr(string(policy))
			offer := updates.Choose(updates.Input{V: p.adapter.Versioning(), Versions: info.Versions, PastSpec: p.adapter.Info().UpdatePastSpec}, policy)
			if version = offer.Update; version == "" {
				cancel()
				return inv.fail(ExitRefused, "edit refused: no version of %s qualifies under the %s update target in the registries %s uses; pass --version", name, policy, ecoProjectName(p))
			}
		}
		if !versionPublished(info, p.adapter.Versioning(), version) {
			cancel()
			newest := ""
			if len(info.Versions) > 0 {
				newest = "; the newest is " + info.Versions[0].Version
			}
			where := "the registries " + ecoProjectName(p) + " uses"
			if source != "" {
				where = source
			}
			return inv.fail(ExitRefused, "edit refused: %s %s is not published in %s%s", name, version, where, newest)
		}
		for _, published := range info.Versions {
			if c, ok := p.adapter.Versioning().Compare(published.Version, version); (ok && c == 0 || published.Version == version) && published.Deprecated != "" {
				warnings = append(warnings, fmt.Sprintf("%s %s is deprecated: %s", name, version, published.Deprecated))
				break
			}
		}
	}
	cancel()

	plan, err := planEcoAddFrom(ctx, targets, kinds, name, version, source)
	if err != nil {
		return inv.fail(ExitRefused, "edit refused: %v", err)
	}
	if plan.refused > 0 {
		return inv.fail(ExitRefused, "edit refused: %s", strings.TrimSuffix(plan.refusal, "."))
	}
	if plan.again > 0 {
		warnings = append(warnings, fmt.Sprintf("%d more target(s) share a file this add writes; run the command again to add %s to them", plan.again, name))
	}
	doc.Changes = append(doc.Changes, plan.rows...)
	return r.finishEcoEdit(ctx, inv, doc, "add", plan, projects, warnings, false)
}

// runEcoRemove deletes each declaration of PACKAGE in refs. As NuGet's
// remove does, it is refused when any of them cannot be removed by editing
// the project's own files.
func (r *cliRuntime) runEcoRemove(ctx context.Context, inv *cliInvocation, doc *planDocument, refs []ecoRef, projects []*ecoProject, warnings []string) ExitCode {
	packageID := inv.args.positionals[0]
	if len(refs) == 0 {
		return inv.fail(ExitRefused, "%s is not declared by any project in the selected scope", packageID)
	}
	plan, err := planEcoRemove(ctx, refs)
	if err != nil {
		return inv.fail(ExitRefused, "edit refused: %v", err)
	}
	if plan.refused > 0 {
		return inv.fail(ExitRefused, "edit refused: %s", strings.TrimSuffix(plan.refusal, "."))
	}
	if plan.again > 0 {
		warnings = append(warnings, fmt.Sprintf("%d more declaration(s) of %s share a file this removal writes; run the command again to remove them", plan.again, packageID))
	}
	doc.Changes = append(doc.Changes, plan.rows...)
	return r.finishEcoEdit(ctx, inv, doc, "remove", plan, projects, warnings, false)
}

// finishEcoEdit adds the lockfile hint to an add or remove plan and applies
// it.
func (r *cliRuntime) finishEcoEdit(ctx context.Context, inv *cliInvocation, doc *planDocument, verb string, plan ecoChangePlan, projects []*ecoProject, warnings []string, partial bool) ExitCode {
	steps := lockfileRefreshes(plan.touched, nil)
	if len(steps) > 0 && !inv.args.bools["restore"] && len(plan.changes) > 0 {
		warnings = append(warnings, lockfileHint(doc.Workspace, steps, plan.touched[0].project.Ecosystem))
	}
	doc.Warnings = append(doc.Warnings, redactAll(warnings)...)
	r.emitWarnings(warnings)
	return r.applyEcoChanges(ctx, inv, doc, verb, plan.changes, nil, steps, projects, partial)
}
