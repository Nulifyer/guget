package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/updates"
)

// add and remove: the adapter plans the manifest edits
// (ecosystem.PackageManager), and applyMutation writes them with the same dry
// run, rollback, and --restore as update.

// routeAdd sends add to the ecosystem of its --file targets. One add writes to
// one ecosystem. rest are the --file values that name .NET projects.
func (r *cliRuntime) routeAdd(inv *cliInvocation, snapshot *workspaceSnapshot, workspace string, projects []*ecoProject, matched map[string][]*ecoProject, rest []string, warnings []string) (mutationRoute, ExitCode) {
	args := inv.args
	if len(matched) == 0 {
		if !ecosystemEnabled(ecosystem.NuGet) {
			return mutationRoute{}, inv.fail(ExitRefused, "%s", nugetDisabledMessage())
		}
		targets, loaded, err := r.nugetTargets(snapshot, workspace, rest, false, cliUpdateTarget(args))
		if err != nil {
			return mutationRoute{}, inv.fail(ExitUsage, "%v", err)
		}
		return mutationRoute{targets: targets, projects: append(slices.Clip(projects), loaded...), explicitFiles: true, warnings: warnings}, ExitSuccess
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
	if version != "" && !validAddVersion(first, version) {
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
	missing := make([]error, len(targets))   // the package is in none of the target's registries
	unread := make([][]string, len(targets)) // sources that may have it and cannot be asked
	fetched := map[string]int{}
	var unanswered []string
	for i, p := range targets {
		key := registriesKey(p.project.Ecosystem, managers[i].Registries(p.project)) + "\x00" + source
		if checker, ok := p.adapter.(ecosystem.AddChecker); ok && version != "" {
			unread[i] = checker.UnreadSources(p.project, name)
		}
		if at, ok := fetched[key]; ok && version != "" {
			infos[i], missing[i] = infos[at], missing[at]
			continue
		}
		fetched[key] = i
		var err error
		if version == "" {
			infos[i], err = packageJudged(metaCtx, p, source, name, kinds[i])
		} else {
			infos[i], err = packageFrom(metaCtx, p, source, name)
		}
		switch {
		case ctx.Err() != nil:
			return mutationPlan{}, ExitInterrupted
		case metadataTimedOut(ctx, metaCtx):
			return mutationPlan{}, metadataTimeout(inv, metaCtx, registryHosts(managers[i].Registries(p.project))...)
		case errors.Is(err, ecosystem.ErrPackageNotFound) && len(targets) > 1,
			len(unread[i]) > 0 && (errors.Is(err, ecosystem.ErrPackageNotFound) || errors.Is(err, ecosystem.ErrNoSource)):
			missing[i] = err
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
	for i := range missing {
		if len(unread[i]) > 0 {
			missing[i] = nil // the version check says what was not asked
		}
	}
	if i := slices.IndexFunc(missing, func(err error) bool { return err != nil }); i >= 0 {
		if !slices.Contains(missing, nil) {
			return mutationPlan{}, inv.fail(ExitSource, "no registry supplied metadata for %s: %s", name, logging.RedactCredentials(missing[i].Error()))
		}
		return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s is not published in the registries %s uses", strings.TrimSpace(name+" "+version), ecoProjectName(targets[i]))
	}
	if version == "" {
		// Without --version: what update would move a declaration to in
		// every target.
		policy := cliUpdateTarget(args)
		doc.UpdateTarget = stringPtr(string(policy))
		limits := addLimits{ctx: metaCtx, name: name, targets: targets, prereleases: policy.AlwaysPrerelease()}
		if policy.ChecksCompatibility() {
			limits.read(projects)
		}
		offer := limits.choose(infos, policy)
		passed, reason := "", ""
		if version = offer.Update; limits.limited {
			// What the limit keeps add from writing, and why.
			passed = chooseAdd(first.adapter, infos, policy, nil).Update
			reason = limits.reason(passed)
		}
		switch {
		case ctx.Err() != nil:
			return mutationPlan{}, ExitInterrupted
		case metadataTimedOut(ctx, metaCtx):
			return mutationPlan{}, metadataTimeout(inv, metaCtx)
		case version == "" && reason != "":
			return mutationPlan{}, inv.fail(ExitRefused, "edit refused: no version of %s is allowed by the packages installed with it: %s; --version %s adds it anyway", name, reason, passed)
		case version == "":
			return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s", noAddVersion(name, policy, targets, infos, offer))
		case reason != "":
			warnings = append(warnings, fmt.Sprintf("%s stops at %s, not %s: %s", name, version, passed, reason))
		}
		unanswered = append(unanswered, limits.unread...)
		warnings = append(warnings, limits.unread...)
		if !policy.ChecksCompatibility() {
			var notes projectNotes
			for i, p := range targets {
				notes.addUnusable(p.adapter, p.project, name, version, infos[i].Versions)
				notes.addDropped(p.adapter, p.project, name, version, infos[i].Versions)
			}
			warnings = append(warnings, notes.lines(ecoManifests(projects))...)
		}
	}
	// The version must exist where each target installs from.
	var marked versionMarks
	for i, p := range targets {
		info := infos[i]
		if !versionPublished(info, p, version) {
			if len(info.Unanswered) > 0 {
				return mutationPlan{}, inv.fail(ExitSource, "cannot check that %s %s is published: %s", name, version, unansweredWarning(name, info.Unanswered))
			}
			if len(unread[i]) > 0 {
				warning := fmt.Sprintf("%s %s was not found, and guget cannot look in %s; restore may fail", name, version, strings.Join(unread[i], ", "))
				if !slices.Contains(warnings, warning) {
					warnings = append(warnings, warning)
				}
				continue
			}
			newest := ""
			if listed := listedVersions(info); len(listed) > 0 {
				newest = "; the newest is " + listed[0].Version
			}
			where := "the registries " + ecoProjectName(p) + " uses"
			if source != "" {
				where = source
			}
			return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s %s is not published in %s%s", name, version, where, newest)
		}
		marked.add(info, p, name, version)
	}
	warnings = append(warnings, marked...)

	for i, p := range targets {
		if checker, ok := p.adapter.(ecosystem.AddChecker); ok {
			if problem := checker.AddProblem(metaCtx, p.project, name, version, kinds[i]); problem != "" {
				return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s", logging.RedactCredentials(problem))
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
		if !slices.ContainsFunc(plan.refusals, func(r ecoRefusal) bool { return r.project == p }) {
			pending.addName(p.project.Manifest, name, kinds[i])
		}
	}
	done := r.finishEcoEdit(inv, doc, plan, projects, warnings, pending)
	done.partial = len(unanswered)+len(left) > 0
	return done, ExitSuccess
}

// versionMarks are the warnings of a version the user named that its registry
// marks: unlisted, or deprecated. It is written all the same.
type versionMarks []string

// add notes the marks info gives version, each once.
func (marks *versionMarks) add(info ecosystem.PackageInfo, p *ecoProject, name, version string) {
	mark := func(as, why string) {
		text := name + " " + version + " is " + as
		if !slices.ContainsFunc(*marks, func(seen string) bool { return strings.HasPrefix(seen, text) }) {
			*marks = append(*marks, text+why)
		}
	}
	listed := info
	if listed.Versions = listedVersions(info); versionPublished(info, p, version) && !versionPublished(listed, p, version) {
		mark("unlisted", "")
	}
	for _, published := range info.Versions {
		if c, ok := p.adapter.Versioning().Compare(published.Version, version); (ok && c == 0 || published.Version == version) && published.Deprecated != "" {
			mark("deprecated", ": "+published.Deprecated)
			break
		}
	}
}

// markedVersion asks the registries of refs' projects how they mark version of
// their package, which update --version writes whatever they say. One that
// does not answer marks nothing. ok is false when ctx ended.
func markedVersion(ctx context.Context, inv *cliInvocation, refs []ecoRef, version string) (marks versionMarks, ok bool) {
	metaCtx, cancel := metadataContext(ctx, inv)
	defer cancel()
	var asked []string
	for _, ref := range refs {
		p, dep := ref.project, ref.project.project.Dependencies[ref.index]
		pm, err := packageManagerOf(p.adapter)
		if err != nil || !model.FromRegistry(dep) {
			continue
		}
		key := registriesKey(p.project.Ecosystem, pm.Registries(p.project))
		if slices.Contains(asked, key) {
			continue
		}
		asked = append(asked, key)
		if info, err := pm.Package(metaCtx, p.project, dep.Name); err == nil {
			marks.add(info, p, dep.Name, version)
		}
	}
	return marks, ctx.Err() == nil
}

// addLimits is what the packages the targets have already allow of a new one
// (ecosystem.AddLimiter), asked once per version.
type addLimits struct {
	ctx         context.Context
	name        string
	targets     []*ecoProject
	prereleases bool
	// reasons are the answers by version, and limited is set once one of
	// them limits it.
	reasons map[string]string
	limited bool
	// unread are warnings of what could not be read to answer.
	unread []string
}

// read asks the registries about the packages of every project whose restore
// the new one reaches, as the TUI has when its search opens. One that fails
// limits nothing.
func (l *addLimits) read(projects []*ecoProject) {
	linked := func(p, other *ecoProject) bool {
		return p.adapter == other.adapter && slices.ContainsFunc(p.project.References, func(path string) bool { return samePath(path, other.project.Manifest) })
	}
	var reached []*ecoProject
	reach := func(p *ecoProject) {
		for _, other := range projects {
			if (other == p || linked(p, other)) && !slices.Contains(reached, other) {
				reached = append(reached, other)
			}
		}
	}
	for _, target := range l.targets {
		if _, ok := target.adapter.(ecosystem.AddLimiter); !ok {
			continue
		}
		reach(target)
		for _, p := range projects {
			if linked(p, target) {
				reach(p)
			}
		}
	}
	assessCLIEcoProjects(l.ctx, reached, func(_ ecosystem.ID, dep ecosystem.Dependency) bool { return model.FromRegistry(dep) })
}

// choose is the version a new declaration gets in every target under policy,
// for add without --version and the start of the TUI's version picker. infos
// is what each target's registries list, judged for it.
func (l *addLimits) choose(infos []ecosystem.PackageInfo, policy updates.Policy) updates.Offer {
	return chooseAdd(l.targets[0].adapter, infos, policy, func(version string) bool { return l.reason(version) != "" })
}

func chooseAdd(adapter ecosystem.Adapter, infos []ecosystem.PackageInfo, policy updates.Policy, limited func(string) bool) updates.Offer {
	assessments := make([]*ecosystem.Assessment, len(infos))
	for i, info := range infos {
		assessments[i] = &ecosystem.Assessment{Versions: info.Versions, Recommended: info.Recommended}
	}
	return model.ChooseAdd(adapter, assessments, policy, limited)
}

// reason is why the package stays below version, or "".
func (l *addLimits) reason(version string) string {
	if known, ok := l.reasons[version]; ok {
		return known
	}
	why := ""
	for _, p := range l.targets {
		limiter, ok := p.adapter.(ecosystem.AddLimiter)
		if !ok {
			continue
		}
		blockers, failures := limiter.AddLimits(l.ctx, p.project, l.name, version, l.prereleases)
		for _, failure := range failures {
			if warning := unreadNeedWarning(failure.Name, failure.Err); !slices.Contains(l.unread, warning) {
				l.unread = append(l.unread, warning)
			}
		}
		if len(blockers) > 0 {
			b := blockers[0]
			if b.Dep >= 0 {
				b.Name, b.Project = p.project.Dependencies[b.Dep].Name, p.project.Manifest
			}
			why = blockerConflict(model.Blocker{Name: b.Name, Project: b.Project, Requested: b.Requested, Minimum: b.Minimum, Limit: b.Limit, Ceiling: b.Ceiling})
			break
		}
	}
	if l.reasons == nil {
		l.reasons = map[string]string{}
	}
	l.reasons[version] = why
	l.limited = l.limited || why != ""
	return why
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
