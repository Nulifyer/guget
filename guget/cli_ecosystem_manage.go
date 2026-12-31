package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/module"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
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
	named := version != ""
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
	req := addRequest{name: name, targets: targets, kinds: slices.Repeat([]string{args.value("kind", "")}, len(targets))}
	for _, p := range targets {
		chosen, err := chooseSource(p, args.value("source", ""))
		if err != nil {
			return mutationPlan{}, inv.fail(ExitUsage, "invalid --source: %v", err)
		}
		req.source = chosen
		if _, err := packageManagerOf(p.adapter); err != nil {
			return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %v", err)
		}
	}
	if err := addRefusal(first); err != nil && !slices.ContainsFunc(targets, func(p *ecoProject) bool { return addRefusal(p) == nil }) {
		return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %v", err)
	}
	newSections := req.place()
	if targets = req.targets; len(targets) == 0 {
		return mutationPlan{}, inv.fail(ExitUsage, "invalid --kind: %v", req.left[0].err)
	}

	metaCtx, cancel := metadataContext(ctx, inv)
	defer cancel()
	// A source failed while another answered: the version is chosen from what
	// answered, and the result is partial.
	unanswered, err := req.read(metaCtx, version)
	switch {
	case ctx.Err() != nil:
		return mutationPlan{}, ExitInterrupted
	case metadataTimedOut(ctx, metaCtx):
		var hosts []string
		for _, p := range targets {
			if pm, err := packageManagerOf(p.adapter); err == nil {
				hosts = append(hosts, registryHosts(pm.Registries(p.project))...)
			}
		}
		slices.Sort(hosts)
		return mutationPlan{}, metadataTimeout(inv, metaCtx, slices.Compact(hosts)...)
	case err != nil:
		return mutationPlan{}, inv.fail(ExitSource, "%v", err)
	}
	warnings = append(warnings, unanswered...)
	targets, infos := req.targets, req.infos
	if version == "" {
		// Without --version: what update would move a declaration to in
		// every target.
		policy := cliUpdateTarget(args)
		doc.UpdateTarget = stringPtr(string(policy))
		limits := addLimits{ctx: metaCtx, name: name, targets: targets, kinds: req.kinds, prereleases: policy.AlwaysPrerelease()}
		if policy.ChecksCompatibility() {
			limits.read(projects)
		}
		offer, passed, reason := req.choose(&limits, policy)
		targets, infos = req.targets, req.infos
		version = offer.Update
		switch {
		case ctx.Err() != nil:
			return mutationPlan{}, ExitInterrupted
		case metadataTimedOut(ctx, metaCtx):
			return mutationPlan{}, metadataTimeout(inv, metaCtx)
		case version == "" && reason != "":
			return mutationPlan{}, inv.fail(ExitRefused, "edit refused: no version of %s fits; %s: %s%s", name, passed, reason, addsAnyway(passed, req.kinds))
		case version == "":
			return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %s", noAddVersion(name, policy, targets, req.kinds, infos, offer))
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
	unasked, err := req.check(metaCtx, version)
	if err != nil {
		return mutationPlan{}, inv.fail(ExitSource, "%v", err)
	}
	warnings = append(warnings, unasked...)
	targets = req.targets
	if named {
		needsCtx, cancel := metadataContext(ctx, inv)
		if _, reads := first.adapter.(ecosystem.AddChecker); !reads {
			(&addLimits{ctx: needsCtx, targets: targets}).read(projects)
		}
		warnings = append(warnings, req.raise(needsCtx, version, projects)...)
		targets = req.targets
		warnings = append(warnings, req.unmet(needsCtx, version, projects)...)
		cancel()
		if ctx.Err() != nil {
			return mutationPlan{}, ExitInterrupted
		}
	}
	var marked versionMarks
	for i, p := range targets {
		marked.add(req.infos[i], p, name, req.versionIn(p, version))
	}
	warnings = append(warnings, marked...)

	plan, err := req.plan(ctx, version, projects)
	if err != nil {
		return mutationPlan{}, inv.fail(ExitRefused, "edit refused: %v", err)
	}
	left, code := refusedTargets(inv, doc, plan, name+" not added to")
	if code != ExitSuccess {
		return mutationPlan{}, code
	}
	warnings = append(warnings, left...)
	doc.Changes = append(doc.Changes, plan.rows...)
	pending := pendingChanges{}
	for i, p := range targets {
		if slices.ContainsFunc(plan.refusals, func(r ecoRefusal) bool { return r.project == p }) {
			continue
		}
		pending.addName(p.project.Manifest, name, req.kinds[i])
		if note := newSections[p]; note != "" {
			doc.Notes = append(doc.Notes, note)
			fmt.Fprintln(r.stderr, "guget: "+note)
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

// pickedVersion is what the registries of the projects in scope say of the
// version update --version names.
type pickedVersion struct {
	// unpublished are the reasons not to write it, one for each project whose
	// registries all answered and do not have it.
	unpublished []string
	warnings    []string
	// partial is set when a registry that may have it did not answer.
	partial bool
}

// checkPicked asks the registries of refs' projects about version of their
// package, each set of registries once. A version is there when they list it,
// marked or not, or have it and leave it out for a new install, such as a
// yanked crate. ok is false when ctx ended.
func checkPicked(ctx context.Context, inv *cliInvocation, refs []ecoRef, version string) (picked pickedVersion, ok bool) {
	metaCtx, cancel := metadataContext(ctx, inv)
	defer cancel()
	return readPicked(metaCtx, refs, version), ctx.Err() == nil
}

// readPicked is checkPicked for declarations and for packages the projects
// only resolve.
func readPicked(ctx context.Context, refs []ecoRef, version string) (picked pickedVersion) {
	type answer struct {
		info ecosystem.PackageInfo
		err  error
	}
	answers := map[string]answer{}
	var marks versionMarks
	warn := func(warning string) {
		if !slices.Contains(picked.warnings, warning) {
			picked.warnings = append(picked.warnings, warning)
		}
	}
	// The projects that use a shared file stand for it.
	inProject := slices.ContainsFunc(refs, func(ref ecoRef) bool { return !ref.project.project.Imported })
	for _, ref := range refs {
		p, dep := ref.project, ref.project.project.Dependencies[ref.index]
		pm, err := packageManagerOf(p.adapter)
		if err != nil || !model.FromRegistry(dep) {
			continue
		}
		key := registriesKey(p.project.Ecosystem, pm.Registries(p.project)) + "\x00" + dep.Source
		got, asked := answers[key]
		if !asked {
			got.info, got.err = pm.Package(ctx, p.project, dep.Name)
			answers[key] = got
		}
		if got.err == nil {
			marks.add(got.info, p, dep.Name, version)
		}
		// A Go proxy lists no pseudo-version. Planning the edit reads its
		// go.mod, which says whether there is one.
		pseudo := p.project.Ecosystem == ecosystem.Go && module.IsPseudoVersion(version)
		if !dep.Edit.Supported && dep.Role != ecosystem.RoleTransitive || pseudo || p.project.Imported && inProject || versionPublished(ecosystem.PackageInfo{Versions: got.info.LeftOut}, p, version) {
			continue
		}
		var unread []string
		if checker, ok := p.adapter.(ecosystem.AddChecker); ok {
			unread = checker.UnreadSources(p.project, dep.Name)
		}
		var found foundVersion
		missing := errors.Is(got.err, ecosystem.ErrPackageNotFound) || fetch.IsNotFound(got.err) || errors.Is(got.err, ecosystem.ErrNoSource) && len(unread) > 0
		if got.err != nil && !missing {
			found.unanswered = uncheckedVersion(dep.Name, version, got.err.Error())
		} else {
			found = findVersion(p, got.info, unread, "", dep.Name, version)
		}
		switch {
		case found.unpublished != nil:
			if reason := found.unpublished.Error(); !slices.Contains(picked.unpublished, reason) {
				picked.unpublished = append(picked.unpublished, reason)
			}
		case found.unanswered != nil:
			warn(found.unanswered.Error())
			if got.err == nil {
				picked.partial = true
			} else if _, skipped := deliberateSkip(got.err.Error()); !skipped {
				picked.partial = true
			}
		case found.unread != "":
			warn(found.unread)
		}
	}
	picked.warnings = append(picked.warnings, marks...)
	return picked
}

// addLimits is what keeps the targets from taking a new package at a version
// (ecosystem.AddLimiter), asked once per version.
type addLimits struct {
	ctx         context.Context
	name        string
	targets     []*ecoProject
	kinds       []string      // where each target gets it, as addRequest has them
	projects    []*ecoProject // the workspace's, to name one of them, once read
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
	l.projects = projects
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
// is what each target's registries list, judged for it. passed is the newer
// version the limits keep out, and reason why, both empty when they keep out
// none.
func (l *addLimits) choose(infos []ecosystem.PackageInfo, policy updates.Policy) (offer updates.Offer, passed, reason string) {
	adapter := l.targets[0].adapter
	offer = chooseAdd(adapter, infos, policy, func(version string) bool { return l.reason(version) != "" })
	if l.limited {
		passed = chooseAdd(adapter, infos, policy, nil).Update
		reason = l.reason(passed)
	}
	return offer, passed, reason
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
	for i, p := range l.targets {
		limiter, ok := p.adapter.(ecosystem.AddLimiter)
		if !ok {
			continue
		}
		blockers, failures := limiter.AddLimits(l.ctx, p.project, l.name, version, l.kinds[i], l.prereleases)
		for _, failure := range failures {
			if warning := unreadNeedWarning(p.project.Ecosystem, failure.Name, failure.Err); !slices.Contains(l.unread, warning) {
				l.unread = append(l.unread, warning)
			}
		}
		if len(blockers) > 0 {
			why = addConflict(l.projects, p, blockers[0])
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

// addConflict is conflictIn for a new package in p. Where an update would have b's
// package move first, add writes the new package alone, so it says what the
// project declares: "it needs B >=2.0.0, declared as ~1.0.0 (package.json)".
func addConflict(projects []*ecoProject, p *ecoProject, blocker ecosystem.Blocker) string {
	b := model.Blocker{Name: blocker.Name, Project: blocker.Project, Requested: blocker.Requested, Minimum: blocker.Minimum, Limit: blocker.Limit, Ceiling: blocker.Ceiling, Lack: blocker.Lack}
	if blocker.Dep >= 0 {
		b.Name, b.Project = p.project.Dependencies[blocker.Dep].Name, p.project.Manifest
	}
	if blocker.Sets == "" && (b.Minimum == "" || b.Ceiling != "" || b.Lack != "") {
		return conflictIn(projects, b)
	}
	file := filepath.Base(b.Project)
	where := " (" + file + ")"
	if in := projectAmong(projects, b.Project); in != file {
		where = " in " + in
	}
	if blocker.Sets != "" {
		return strings.TrimSpace(b.Name+" "+b.Requested) + " sets " + blocker.Sets + where
	}
	return fmt.Sprintf("it needs %s %s, declared as %s%s", b.Name, b.Minimum, b.Requested, where)
}

// addsAnyway says that add --version writes a version guget does not choose,
// which it does not in a packages.config.
func addsAnyway(version string, kinds []string) string {
	if slices.Contains(kinds, nuget.PackagesConfigKind) {
		return ""
	}
	return "; --version " + version + " adds it anyway"
}

// noAddVersion says why policy picked no version of name to add to targets,
// with the limit that stops it and what gets past it. infos is what each
// target's registries list, judged for it.
func noAddVersion(name string, policy updates.Policy, targets []*ecoProject, kinds []string, infos []ecosystem.PackageInfo, offer updates.Offer) string {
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
	return fmt.Sprintf("found no version of %s that %s can use%s", name, what, addsAnyway(offer.Latest, kinds))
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
	r.emitNotes(doc, change.stayNotes())
	r.emitRebuilt(doc, change.rebuilt)
	warnings = append(warnings, change.warnings...)
	warnings = append(warnings, lockNotesAt(doc.Workspace, change.lockLeft, change.lockLeftFiles)...)
	plan, notes := r.ecoMutationPlan(doc, inv.args, change.changes(), nil, change.touched, projects, change.locked, pending, false)
	warnings = append(warnings, notes...)
	doc.Warnings = append(doc.Warnings, redactAll(warnings)...)
	r.emitWarnings(warnings)
	return plan
}
