package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/updates"
)

// add and remove for ecosystems other than NuGet: the adapter plans the
// manifest edits (ecosystem.PackageManager), and applyMutation writes them
// with the same dry run, rollback, and --restore as update.

// routeAdd sends add to the ecosystem of its --file targets: NuGet's
// pipeline for .NET projects, or an adapter for other manifests. One add
// writes to one ecosystem.
func routeAdd(inv *cliInvocation, projects []*ecoProject, matched map[string][]*ecoProject, rest []string, warnings []string) (mutationRoute, ExitCode) {
	args := inv.args
	if len(matched) == 0 {
		if !ecosystemEnabled(ecosystem.NuGet) {
			return mutationRoute{}, inv.fail(ExitRefused, "%s", nugetDisabledMessage())
		}
		if args.value("kind", "") != "" {
			return mutationRoute{}, inv.fail(ExitUsage, "--kind applies to other ecosystems' manifests; a .NET project takes a PackageReference")
		}
		if args.value("source", "") != "" {
			return mutationRoute{}, inv.fail(ExitUsage, "--source for add chooses where another ecosystem's manifest takes a package from; a .NET project takes its packages from its NuGet sources and package source mapping")
		}
		return mutationRoute{nugetFiles: &rest}, ExitSuccess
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
		return mutationRoute{}, inv.fail(ExitUsage, "--file targets are in more than one ecosystem (%s); add to one ecosystem at a time", strings.Join(ids, ", "))
	}
	return mutationRoute{targets: targets, projects: projects, explicitFiles: true, warnings: warnings}, ExitSuccess
}

// planEcoAddCommand plans declaring PACKAGE at --version in each target,
// in --kind or the first of the project's AddPlaces. The version must be
// valid for the ecosystem and published in the registries the target
// uses.
func (r *cliRuntime) planEcoAddCommand(ctx context.Context, inv *cliInvocation, doc *planDocument, route mutationRoute) (mutationPlan, ExitCode) {
	args := inv.args
	targets, projects, warnings := route.targets, route.projects, route.warnings
	name, version := args.positionals[0], args.value("version", "")
	first := targets[0]
	if index, ok := adoptable(first, name); ok {
		if len(targets) > 1 {
			return mutationPlan{}, inv.fail(ExitUsage, "%s in %s is a copy guget adds to its manifest as it is; add it to one --file at a time", name, ecoProjectName(first))
		}
		return r.planEcoAdoptCommand(ctx, inv, doc, route, index)
	}
	displayName := first.adapter.Info().DisplayName
	if _, ok := first.adapter.Versioning().Compare(version, version); version != "" && !ok {
		return mutationPlan{}, inv.fail(ExitUsage, "invalid --version %q: not a %s version", version, displayName)
	}
	kinds := make([]string, len(targets))
	managers := make([]ecosystem.PackageManager, len(targets))
	source := ""
	var newSections []string
	for i, p := range targets {
		chosen, err := chooseSource(p, args.value("source", ""))
		if err != nil {
			return mutationPlan{}, inv.fail(ExitUsage, "invalid --source: %v", err)
		}
		source = chosen
		pm, err := packageManagerOf(p.adapter)
		if err != nil {
			return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %v", err)
		}
		managers[i] = pm
		kind, created, err := addKind(pm, p, args.value("kind", ""))
		if err != nil {
			return mutationPlan{}, inv.fail(ExitUsage, "invalid --kind: %v", err)
		}
		kinds[i] = kind
		if created {
			newSections = append(newSections, fmt.Sprintf("%s: new section %s", ecoProjectName(p), kind))
		}
	}

	metaCtx, cancel := metadataContext(ctx, inv)
	defer cancel()
	infos := make([]ecosystem.PackageInfo, len(targets))
	fetched := map[string]int{}
	var unanswered []string
	for i, p := range targets {
		key := registriesKey(p.project.Ecosystem, managers[i].Registries(p.project)) + "\x00" + source
		if at, ok := fetched[key]; ok && version != "" {
			infos[i] = infos[at]
			continue
		}
		fetched[key] = i
		var err error
		if version == "" {
			infos[i], err = packageForAdd(metaCtx, p, source, name, kinds[i])
		} else {
			infos[i], err = packageFrom(metaCtx, p, source, name)
		}
		switch {
		case ctx.Err() != nil:
			return mutationPlan{}, ExitInterrupted
		case metadataTimedOut(ctx, metaCtx):
			return mutationPlan{}, metadataTimeout(inv, metaCtx, registryHosts(managers[i].Registries(p.project))...)
		case err != nil:
			return mutationPlan{}, inv.fail(ExitSource, "no registry supplied metadata for %s: %s", name, logging.RedactCredentials(err.Error()))
		}
		// A source failed while another answered: the version is chosen
		// from what answered, and the result is partial.
		if warning := unansweredWarning(name, infos[i].Unanswered); warning != "" && !slices.Contains(unanswered, warning) {
			unanswered = append(unanswered, warning)
		}
	}
	warnings = append(warnings, unanswered...)
	if version == "" {
		// Without --version: what update would move a declaration to in
		// every target.
		policy := cliUpdateTarget(args)
		doc.UpdateTarget = stringPtr(string(policy))
		assessments := make([]*ecosystem.Assessment, len(infos))
		for i, info := range infos {
			assessments[i] = &ecosystem.Assessment{Versions: info.Versions, Recommended: info.Recommended}
		}
		offer := model.ChooseAdd(first.adapter, assessments, policy)
		if version = offer.Update; version == "" {
			return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s", noAddVersion(name, policy, targets, infos, offer))
		}
		if !policy.ChecksCompatibility() {
			var notes projectNotes
			for i, p := range targets {
				notes.addUnusable(p.adapter, p.project, name, version, infos[i].Versions)
			}
			warnings = append(warnings, notes.lines(ecoManifests(projects))...)
		}
	}
	// The version must exist where each target installs from.
	deprecated := false
	for i, p := range targets {
		info := infos[i]
		if !versionPublished(info, p.adapter.Versioning(), version) {
			newest := ""
			if len(info.Versions) > 0 {
				newest = "; the newest is " + info.Versions[0].Version
			}
			where := "the registries " + ecoProjectName(p) + " uses"
			if source != "" {
				where = source
			}
			return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s %s is not published in %s%s", name, version, where, newest)
		}
		for _, published := range info.Versions {
			if c, ok := p.adapter.Versioning().Compare(published.Version, version); !deprecated && (ok && c == 0 || published.Version == version) && published.Deprecated != "" {
				warnings = append(warnings, fmt.Sprintf("%s %s is deprecated: %s", name, version, published.Deprecated))
				deprecated = true
				break
			}
		}
	}

	plan, err := planEcoAddFrom(ctx, targets, kinds, name, version, source, projects)
	if err != nil {
		return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %v", err)
	}
	left, code := refusedTargets(inv, doc, plan, name+" not added to")
	if code != ExitSuccess {
		return mutationPlan{}, code
	}
	warnings = append(warnings, left...)
	doc.Changes = append(doc.Changes, plan.rows...)
	for _, note := range newSections {
		doc.Notes = append(doc.Notes, note)
		fmt.Fprintln(r.stderr, "guget: "+note)
	}
	pending := pendingChanges{}
	for i, p := range targets {
		pending.addName(p.project.Manifest, name, kinds[i])
	}
	done := r.finishEcoEdit(inv, doc, plan, projects, warnings, pending)
	done.partial = len(unanswered)+len(left) > 0
	return done, ExitSuccess
}

// noAddVersion says why policy picked no version of name to add to targets,
// with the limit that stops it and what gets past it. infos is what each
// target's registries list, judged for it.
func noAddVersion(name string, policy updates.Policy, targets []*ecoProject, infos []ecosystem.PackageInfo, offer updates.Offer) string {
	if offer.NoCommonVersion && len(targets) > 1 {
		return fmt.Sprintf("the targets' registries share no version of %s; add it to one --file at a time", name)
	}
	if offer.Latest == "" || !offer.LatestCompat.Disqualifies() {
		return fmt.Sprintf("no version of %s qualifies under the %s update target in the registries %s uses; pass --version", name, policy, ecoProjectName(targets[0]))
	}
	var limits []string
	for i, p := range targets {
		limit := model.PlatformLabel(p.project)
		if limit == "" {
			// The limit comes from elsewhere, such as a parent POM or
			// another member of the workspace.
			for _, pv := range infos[i].Versions {
				if pv.Compat == ecosystem.Incompatible && pv.Reason != "" {
					limit = strings.TrimSuffix(pv.Reason, ".")
					break
				}
			}
		}
		if limit != "" {
			if len(targets) > 1 {
				limit = ecoProjectName(p) + ": " + limit
			}
			limits = append(limits, limit)
		}
	}
	what := ecoProjectName(targets[0])
	if len(targets) > 1 {
		what = "every target"
	}
	if len(limits) > 0 {
		what += " (" + strings.Join(limits, "; ") + ")"
	}
	return fmt.Sprintf("found no version of %s that %s can use; --version %s adds it anyway", name, what, offer.Latest)
}

// adoptable is the dependency of p named name that its adapter can adopt
// (ecosystem.Adopter): a LibMan library copied into wwwroot/lib, or a
// libman.json entry with no version.
func adoptable(p *ecoProject, name string) (int, bool) {
	adopter, ok := p.adapter.(ecosystem.Adopter)
	if !ok {
		return 0, false
	}
	for i, dep := range p.project.Dependencies {
		if samePackage(p.project.Ecosystem, dep.Name, name) {
			if _, ok := adopter.AdoptOffer(p.project, i); ok {
				return i, true
			}
		}
	}
	return 0, false
}

// planEcoAdoptCommand plans add for a package the target has as a copy, or
// declares with no version: the adapter adds it to the manifest as the
// files on disk are (ecosystem.Adopter), at --version or the version the
// files show, and refuses when they are not the registry's. It asks the
// registries about the name, which the user named on the command line.
func (r *cliRuntime) planEcoAdoptCommand(ctx context.Context, inv *cliInvocation, doc *planDocument, route mutationRoute, index int) (mutationPlan, ExitCode) {
	args := inv.args
	p := route.targets[0]
	if args.value("source", "") != "" {
		return mutationPlan{}, inv.fail(ExitUsage, "--source does not apply to %s: guget takes it from the provider whose files match the copy", args.positionals[0])
	}
	adopter := p.adapter.(ecosystem.Adopter)
	if offer, _ := adopter.AdoptOffer(p.project, index); offer.Version == "" && args.value("version", "") == "" {
		return mutationPlan{}, inv.fail(ExitUsage, "no file of %s shows its version; pass --version", args.positionals[0])
	}
	adoption, err := adopter.Adopt(ctx, p.project, index, args.value("version", ""))
	if err != nil {
		if ctx.Err() != nil {
			return mutationPlan{}, ExitInterrupted
		}
		return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s", logging.RedactCredentials(err.Error()))
	}
	var plan ecoChangePlan
	adopt := func([]edit.Change) ([]edit.Change, error) { return adoption.Changes, nil }
	if err := plan.addTo(p, adopt, addOperation, adoption.Name, adoption.Version); err != nil {
		return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %v", err)
	}
	doc.Changes = append(doc.Changes, plan.rows...)
	pending := pendingChanges{}
	pending.addName(p.project.Manifest, adoption.Name, p.project.Dependencies[index].Kind)
	warnings := append(route.warnings, adoption.Notes...)
	return r.finishEcoEdit(inv, doc, plan, route.projects, warnings, pending), ExitSuccess
}

// planEcoRemoveCommand plans deleting each declaration of PACKAGE in
// route.refs. One that editing the project's own files cannot remove is left
// and named (refusedTargets).
func (r *cliRuntime) planEcoRemoveCommand(ctx context.Context, inv *cliInvocation, doc *planDocument, route mutationRoute) (mutationPlan, ExitCode) {
	packageID := inv.args.positionals[0]
	refs, warnings := route.refs, route.warnings
	if len(refs) == 0 {
		return mutationPlan{}, inv.fail(ExitRefused, "%s is not declared by any project in the selected scope", packageID)
	}
	plan, err := planEcoRemove(ctx, refs, route.projects)
	if err != nil {
		return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %v", err)
	}
	left, code := refusedTargets(inv, doc, plan, packageID+" not removed from")
	if code != ExitSuccess {
		return mutationPlan{}, code
	}
	doc.Changes = append(doc.Changes, plan.rows...)
	done := r.finishEcoEdit(inv, doc, plan, route.projects, append(warnings, left...), nil)
	done.partial = len(left) > 0
	return done, ExitSuccess
}

// refusedTargets fails an add or remove whose targets are all refused. With
// some left to write it returns a warning for each refused one, said as "left
// App/App.csproj: why", as the TUI writes the rest and says what it left.
func refusedTargets(inv *cliInvocation, doc *planDocument, plan ecoChangePlan, left string) ([]string, ExitCode) {
	var reasons, warnings []string
	add := func(list *[]string, text string) {
		if !slices.Contains(*list, text) {
			*list = append(*list, text)
		}
	}
	for _, refusal := range plan.refusals {
		reason := logging.RedactCredentials(strings.TrimSuffix(refusal.err.Error(), "."))
		add(&reasons, reason)
		add(&warnings, fmt.Sprintf("%s %s: %s", left, relOrAbs(doc.Workspace, refusal.project.project.Manifest), reason))
	}
	if len(reasons) > 0 && len(plan.changes()) == 0 {
		return nil, inv.fail(ExitRefused, "edit refused: %s", strings.Join(reasons, "; "))
	}
	return warnings, ExitSuccess
}

// finishEcoEdit makes an add or remove plan a mutationPlan whose
// --restore brings the lockfiles of the projects it edits along, and adds
// what it leaves behind without it (ecoMutationPlan). pending names the
// dependencies the edits change.
func (r *cliRuntime) finishEcoEdit(inv *cliInvocation, doc *planDocument, change ecoChangePlan, projects []*ecoProject, warnings []string, pending pendingChanges) mutationPlan {
	warnings = append(warnings, lockNotesAt(doc.Workspace, change.lockLeft, change.lockLeftFiles)...)
	plan, notes := r.ecoMutationPlan(doc, inv.args, change.changes(), nil, change.touched, projects, change.locked, pending, false)
	warnings = append(warnings, notes...)
	doc.Warnings = append(doc.Warnings, redactAll(warnings)...)
	r.emitWarnings(warnings)
	return plan
}
