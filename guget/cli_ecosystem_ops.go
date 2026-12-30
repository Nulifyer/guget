package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/parallel"
	"github.com/nulifyer/guget/internal/updates"
)

// The CLI's list, show, update, and restore cover every ecosystem the
// ecosystems setting turns on, as the TUI does, from the adapters and through
// the same rows and planners as the TUI. list and show print a .NET package
// once for each target framework (packageRows), with the assessment of the
// shared rows (cli_list_nuget.go).

// cliEcosystemScope is the --ecosystem selection of one invocation.
type cliEcosystemScope struct {
	selected map[ecosystem.ID]bool // empty: every ecosystem turned on
}

func newCLIEcosystemScope(args cliArgs) cliEcosystemScope {
	scope := cliEcosystemScope{selected: map[ecosystem.ID]bool{}}
	for _, id := range args.values["ecosystem"] {
		scope.selected[ecosystem.ID(strings.ToLower(id))] = true
	}
	return scope
}

// wants reports whether the invocation covers id: turned on, and selected
// when --ecosystem was given.
func (s cliEcosystemScope) wants(id ecosystem.ID) bool {
	return ecosystemEnabled(id) && (len(s.selected) == 0 || s.selected[id])
}

// named reports whether --ecosystem named id.
func (s cliEcosystemScope) named(id ecosystem.ID) bool { return s.selected[id] }

// turnedOff are the requested ecosystems the ecosystems setting turns off,
// as warnings.
func (s cliEcosystemScope) turnedOff() []string {
	var out []string
	for _, id := range ecosystemChoices {
		if s.selected[ecosystem.ID(id)] && !ecosystemEnabled(ecosystem.ID(id)) {
			out = append(out, fmt.Sprintf("--ecosystem %s: %s is turned off by the ecosystems setting", id, id))
		}
	}
	return out
}

// refuseWhenScopeOff refuses a command whose --ecosystem names only
// ecosystems the ecosystems setting turns off.
func (inv *cliInvocation) refuseWhenScopeOff(scope cliEcosystemScope) ExitCode {
	if len(scope.selected) == 0 {
		return ExitSuccess
	}
	var off []string
	for _, id := range ecosystemChoices {
		if scope.selected[ecosystem.ID(id)] {
			if ecosystemEnabled(ecosystem.ID(id)) {
				return ExitSuccess
			}
			off = append(off, id)
		}
	}
	if len(off) == 1 && off[0] == string(ecosystem.NuGet) {
		return inv.fail(ExitRefused, "%s", nugetDisabledMessage())
	}
	return inv.fail(ExitRefused, "the ecosystems setting turns off every ecosystem --ecosystem names (%s); see guget config get ecosystems", strings.Join(off, ", "))
}

// missingEcosystemWarnings say which ecosystems --ecosystem names that the
// workspace has no projects of.
func missingEcosystemWarnings(scope cliEcosystemScope, snapshot *workspaceSnapshot, projects []*ecoProject) []string {
	var out []string
	for _, id := range ecosystemChoices {
		eco := ecosystem.ID(id)
		if !scope.named(eco) || !ecosystemEnabled(eco) {
			continue
		}
		found := false
		if eco == ecosystem.NuGet {
			found = len(snapshot.ParsedProjects) > 0
		}
		for _, p := range projects {
			found = found || p.project.Ecosystem == eco
		}
		if !found {
			out = append(out, fmt.Sprintf("no %s projects found in this workspace", id))
		}
	}
	return out
}

// wantsOthers reports whether the invocation covers any ecosystem besides
// NuGet.
func (s cliEcosystemScope) wantsOthers() bool {
	for _, id := range ecosystemChoices {
		if id != string(ecosystem.NuGet) && s.wants(ecosystem.ID(id)) {
			return true
		}
	}
	return false
}

// cliEcosystemAdapters builds the adapters the commands and the TUI load
// projects with; tests replace it to answer for the registries.
var cliEcosystemAdapters = newEcosystemAdapters

// loadCLIEcoProjects loads the projects of every ecosystem in scope other
// than NuGet from the files the scan found, in the TUI's order. Vendored
// client libraries alone show only with --ecosystem libman, as in the TUI.
// No NuGet project is among them: newEcosystemAdapters has no NuGet
// adapter, and the loaders below load NuGet's.
func loadCLIEcoProjects(snapshot *workspaceSnapshot, scope cliEcosystemScope, policy UpdateTarget) ([]*ecoProject, []string) {
	if !scope.wantsOthers() {
		return nil, nil
	}
	var adapters []ecosystem.Adapter
	for _, adapter := range cliEcosystemAdapters() {
		if scope.wants(adapter.ID()) {
			adapters = append(adapters, adapter)
		}
	}
	var projectFiles []string
	for _, project := range snapshot.ParsedProjects {
		projectFiles = append(projectFiles, project.FilePath)
	}
	projectFiles = append(projectFiles, snapshot.UnreadProjectFiles...)
	loaded := loadEcosystemProjects(snapshot.ProjectDir, adapters, snapshot.EcosystemFiles, projectFiles, scope.named(ecosystem.LibMan))
	var projects []*ecoProject
	for i, adapter := range loaded.adapters {
		for _, project := range loaded.projects[i] {
			project.Prereleases = policy.AlwaysPrerelease()
			projects = append(projects, &ecoProject{adapter: adapter, project: project, updateTarget: policy})
		}
	}
	return projects, loaded.warnings
}

// loadCLINuGetProjects loads the workspace's NuGet projects through the
// NuGet adapter, as the scan read them, for the commands that read their
// restored graphs (why, and update of a package they get transitively).
// Files that projects import are left out: they have no graph of their
// own. The adapter runs nothing: it reads each project's
// project.assets.json.
func (r *cliRuntime) loadCLINuGetProjects(snapshot *workspaceSnapshot, policy UpdateTarget) []*ecoProject {
	return slices.DeleteFunc(r.loadCLINuGetFiles(snapshot, policy), func(p *ecoProject) bool { return p.project.Imported })
}

// loadCLINuGetFiles is loadCLINuGetProjects with the files that projects
// import, such as Directory.Packages.props.
func (r *cliRuntime) loadCLINuGetFiles(snapshot *workspaceSnapshot, policy UpdateTarget) []*ecoProject {
	if len(snapshot.ParsedProjects) == 0 || !ecosystemEnabled(ecosystem.NuGet) {
		return nil
	}
	adapter := nuget.New(nuget.Options{})
	adapter.UseParsed(snapshot.nugetSources(), snapshot.ParsedProjects...)
	files := make([]string, len(snapshot.ParsedProjects))
	for i, project := range snapshot.ParsedProjects {
		files[i] = project.FilePath
	}
	loaded, _ := loadAdapter(adapter, snapshot.ProjectDir, files)
	var projects []*ecoProject
	for _, project := range loaded {
		projects = append(projects, &ecoProject{adapter: adapter, project: project, updateTarget: policy})
	}
	return projects
}

// nugetTargets are the .NET projects of the --file values files, or every one
// with all, and with them all that loadCLINuGetFiles loads. A file they
// import is no target: it is edited for every project that reads it. Only
// remove --all asks for that (referenceFiles).
func (r *cliRuntime) nugetTargets(snapshot *workspaceSnapshot, root string, files []string, all bool, policy UpdateTarget) (targets, loaded []*ecoProject, err error) {
	wanted, err := mutationTargets(snapshot, root, files, all, "")
	if err != nil {
		return nil, nil, err
	}
	loaded = r.loadCLINuGetFiles(snapshot, policy)
	for _, want := range wanted {
		if at := slices.IndexFunc(loaded, func(p *ecoProject) bool { return !p.project.Imported && samePath(p.project.Manifest, want.FilePath) }); at >= 0 {
			targets = append(targets, loaded[at])
		}
	}
	return targets, loaded, nil
}

// centralVersionKind is the Kind of an entry of a central package file.
const centralVersionKind = "PackageVersion"

// assessCLIEcoProjects asks the registries about the dependencies keep
// selects (nil: all of them), each adapter at the same time, and stores the
// answers on the projects. Dependencies left out get an empty assessment.
func assessCLIEcoProjects(ctx context.Context, projects []*ecoProject, keep func(ecosystem.ID, ecosystem.Dependency) bool) {
	type batch struct {
		adapter  ecosystem.Adapter
		projects []*ecoProject
		trimmed  []ecosystem.Project
		indexes  [][]int // trimmed[i].Dependencies[k] is projects[i].Dependencies[indexes[i][k]]
	}
	var batches []*batch
	byAdapter := map[ecosystem.Adapter]*batch{}
	for _, p := range projects {
		var indexes []int
		trimmed := p.project
		trimmed.Dependencies = nil
		for i, dep := range p.project.Dependencies {
			if keep == nil || keep(p.project.Ecosystem, dep) {
				indexes = append(indexes, i)
				trimmed.Dependencies = append(trimmed.Dependencies, dep)
			}
		}
		p.assessments = make([]ecosystem.Assessment, len(p.project.Dependencies))
		if len(indexes) == 0 {
			continue
		}
		b := byAdapter[p.adapter]
		if b == nil {
			b = &batch{adapter: p.adapter}
			byAdapter[p.adapter] = b
			batches = append(batches, b)
		}
		b.projects = append(b.projects, p)
		b.trimmed = append(b.trimmed, trimmed)
		b.indexes = append(b.indexes, indexes)
	}
	var wg sync.WaitGroup
	for _, b := range batches {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// As the TUI does: a dependency whose lockfile is behind is
			// assessed at the version its manifest asks for.
			results, _ := assessRequested(ctx, b.adapter, b.trimmed)
			for i, p := range b.projects {
				for k, index := range b.indexes[i] {
					if i < len(results) && k < len(results[i]) {
						p.assessments[index] = results[i][k]
					}
				}
			}
		}()
	}
	wg.Wait()
}

// samePackage reports whether a dependency is the package the command
// names. Names compare without case; Python also treats -, _, and . alike.
func samePackage(id ecosystem.ID, name, want string) bool {
	if strings.EqualFold(name, want) {
		return true
	}
	if id == ecosystem.PyPI {
		normalize := strings.NewReplacer("_", "-", ".", "-")
		return strings.EqualFold(normalize.Replace(name), normalize.Replace(want))
	}
	return false
}

// ecoListed is one list row and the model row it maps.
type ecoListed struct {
	row cliPackageRow
	// model is the row the assessment fields come from; nil when the row
	// carries none: not assessed, no registry to ask, or no answer.
	model *model.Row
	// ref is the declaration the row lists, and declared the same one as the
	// loaded projects have it (ecoListRows).
	ref      model.Ref
	declared ecoRef
}

// matches reports whether filter keeps the row. A row with no assessment
// fields matches no --outdated, --vulnerable or --deprecated selection.
func (l ecoListed) matches(filter model.Filter) bool {
	return !filter.Active() || l.model != nil && filter.Match(*l.model)
}

// ecoListRows are the list rows of every declared dependency of projects,
// or only of onlyPackage, built from the row model: one model row per
// dependency, and one list row for each of its references (one per
// Condition). assessed fills the assessment fields from the projects'
// assessments.
func ecoListRows(projects []*ecoProject, onlyPackage string, assessed bool) []ecoListed {
	listed := []ecoListed{}
	for _, p := range projects {
		mp := p.modelProject()
		name := ecoProjectName(p)
		for _, r := range model.Build(&model.Workspace{Projects: []*model.Project{mp}}, model.View{Project: mp}, "") {
			if onlyPackage != "" && !samePackage(r.Ecosystem, r.Name, onlyPackage) {
				continue
			}
			for _, ref := range r.Refs {
				l := ecoListRowOf(&r, ref, name, assessed)
				l.declared = ecoRef{p, ref.Dep}
				listed = append(listed, l)
			}
		}
	}
	return listed
}

// ownsRow reports whether list has a row for ref: an imported file's
// declarations are its projects' rows, but for its pins.
func ownsRow(ref ecoRef) bool {
	return !ref.project.project.Imported || len(ref.project.project.Dependencies[ref.index].PinsFor) > 0
}

// outdatedOf are the packages of listed, rows of projects, with an update to
// settle, by key, and for each package its rows and its declarations.
func outdatedOf(projects []*ecoProject, listed []ecoListed) (outdated []string, rowsOf map[string][]int, refsOf map[string][]ecoRef) {
	rowsOf, refsOf = map[string][]int{}, map[string][]ecoRef{}
	key := func(ref ecoRef) string {
		return model.PackageKey(ref.project.project.Ecosystem, ref.project.project.Dependencies[ref.index].Name)
	}
	for i, l := range listed {
		if l.model == nil {
			continue
		}
		k := key(l.declared)
		rowsOf[k] = append(rowsOf[k], i)
		if l.model.Update != "" && !slices.Contains(outdated, k) {
			outdated = append(outdated, k)
		}
	}
	for _, p := range projects {
		for i := range p.project.Dependencies {
			if ref := (ecoRef{p, i}); ownsRow(ref) {
				refsOf[key(ref)] = append(refsOf[key(ref)], ref)
			}
		}
	}
	return outdated, rowsOf, refsOf
}

// readListNeeds reads what the updates of listed need through packages
// nothing declares, as update PACKAGE does for one (readNeeded), so that
// settleListed counts it. It returns the packages no source supplied.
func readListNeeds(ctx context.Context, projects []*ecoProject, listed []ecoListed, policy UpdateTarget) []ecosystem.ReadFailure {
	outdated, _, refsOf := outdatedOf(projects, listed)
	outdated = slices.DeleteFunc(outdated, func(k string) bool {
		_, reads := refsOf[k][0].project.adapter.(ecosystem.UpdateReader)
		return !reads
	})
	if len(outdated) == 0 {
		return nil
	}
	settled := func(k string) ecoUpdate {
		_, up := settleKeyed(projects, refsOf[k], keyRequest(true, false), false)
		return up.toRead()[0]
	}
	var unread []ecosystem.ReadFailure
	for _, failure := range slices.Concat(readNeedsOf(ctx, policy.AlwaysPrerelease(), len(outdated), parallel.For, func(n int) ecoUpdate { return settled(outdated[n]) })...) {
		if !slices.ContainsFunc(unread, func(f ecosystem.ReadFailure) bool { return f.Name == failure.Name }) {
			unread = append(unread, failure)
		}
	}
	return unread
}

// readNeedsOf reads what n updates need through packages nothing declares:
// for the rows of list, and in the background for those of the TUI. settled(i)
// is what the i-th moves as now known, before what it needs lowers it, and
// each runs a function for every i. It returns the packages no source supplied
// for each of them, then those for all together. One that failed is asked for
// once.
func readNeedsOf(ctx context.Context, prereleases bool, n int, each func(int, func(int)), settled func(int) ecoUpdate) [][]ecosystem.ReadFailure {
	if ecosystem.FailedReadsOf(ctx) == nil {
		ctx = ecosystem.WithFailedReads(ctx, &ecosystem.FailedReads{})
	}
	// Together first, which asks for a dependency of several once. Each then
	// reads what it needs without the others' updates.
	failures := make([][]ecosystem.ReadFailure, n+1)
	failures[n] = readNeeded(ctx, prereleases, func() ecoUpdate {
		ups := make([]ecoUpdate, n)
		each(n, func(i int) { ups[i] = settled(i) })
		var all ecoUpdate
		for _, up := range ups {
			all.edited, all.versions = append(all.edited, up.edited...), append(all.versions, up.versions...)
		}
		return all
	})
	each(n, func(i int) {
		if ctx.Err() == nil {
			failures[i] = readNeeded(ctx, prereleases, func() ecoUpdate { return settled(i) })
		}
	})
	return failures
}

// unreadNeedWarning says that what the versions about to be written need of
// name, in id, was not checked.
func unreadNeedWarning(id ecosystem.ID, name string, err error) string {
	fails := "restore may fail"
	if id == ecosystem.NuGet {
		fails += " (NU1605)"
	}
	return fmt.Sprintf("could not read %s to check what the versions to write need: %v; %s", name, err, fails)
}

// settleListed gives the assessed rows of listed, the declarations of
// projects, the version update PACKAGE writes for them in all projects, as u
// does from All Projects (settleRow).
func settleListed(projects []*ecoProject, listed []ecoListed) {
	outdated, rowsOf, refsOf := outdatedOf(projects, listed)
	// Each package settles from what is known alone, so they go side by side.
	parallel.For(len(outdated), func(n int) {
		k := outdated[n]
		settled, ok := settleRow(projects, refsOf[k], keyRequest(true, false), false)
		for _, i := range rowsOf[k] {
			listed[i].settle(settled, slices.Index(refsOf[k], listed[i].declared), ok)
		}
	})
}

// settle shows in the row what settled, of its package, writes into its
// declaration, the at-th; ok is false when an answer is missing. What keeps
// the update below the row's own target is its limit then.
func (l *ecoListed) settle(settled settledRow, at int, ok bool) {
	own, to := l.model.Update, settled.to[at]
	if to == own || settled.why[at] == model.WhyReadOnly {
		// A row Guget cannot edit keeps its own target, as in the TUI:
		// editReason says why update leaves it.
		return
	}
	row := *l.model
	row.Update, row.UpdateCompat = to, settled.compat[at]
	l.model = &row
	l.row.UpdateTarget, l.row.UpdateTargetCompatibility = stringPtr(to), nil
	if to != "" {
		l.row.UpdateTargetCompatibility = ecoCompatibilityLabel(row.UpdateCompat)
	}
	switch why := settled.why[at]; {
	case own == "" || to != "" && ecosystem.Newer(row.Versioning(), to, own):
	case !ok || settled.unanswered != "" || why == model.WhyUnanswered:
		l.row.UpdateTargetLimit = stringPtr(string(updates.LimitUnchecked))
	default:
		// Another package, another project's declaration on the same entry,
		// or a linked project.
		l.row.UpdateTargetLimit = stringPtr(string(updates.LimitDependency))
	}
}

// listedRows are the list rows of listed.
func listedRows(listed []ecoListed) []cliPackageRow {
	rows := make([]cliPackageRow, len(listed))
	for i, l := range listed {
		rows[i] = l.row
	}
	return rows
}

// ecoListRowOf is one reference of a model row as a list row: the TUI's
// project name, the declaration as written, and, once assessed, the
// version u writes, the latest stable one, and the row's advisories and deprecation.
func ecoListRowOf(r *model.Row, ref model.Ref, project string, assessed bool) ecoListed {
	dep := ref.Dependency()
	row := cliPackageRow{
		Ecosystem: string(r.Ecosystem), Project: project, ProjectPath: ref.Project.Manifest,
		Package: dep.Name, RequestedExpression: stringPtr(dep.Spec), ResolvedVersion: stringPtr(dep.Resolved),
		TargetFrameworks: []string{}, Platform: stringPtr(model.PlatformLabel(ref.Project.Project)), Direct: dep.Role != ecosystem.RoleIndirect,
		EditSupported: dep.Edit.Supported, EditReason: stringPtr(dep.Edit.Reason), Locked: dep.Pinned, Held: dep.Held,
		Kind: stringPtr(dep.Kind), Role: stringPtr(string(dep.Role)), Via: stringPtr(string(dep.Via)),
		VersionRef: stringPtr(dep.VersionRef), Source: stringPtr(dep.Source),
		Advisories: []cliAdvisory{}, DeprecationReasons: []string{},
	}
	row.setOwners(ref.Project.Manifest, dep.VersionOwner)
	_, row.LockfileBehind = model.LockBehind(dep, r.Versioning())
	a := ref.Assessment()
	switch {
	case !assessed || a == nil:
		return ecoListed{row: row}
	case !model.FromRegistry(dep):
		// Built in this workspace or replaced locally: there is no
		// registry to ask.
		return ecoListed{row: row}
	case a.Err != "":
		// A vendored folder's name is only a guess at the package; not
		// finding it is not an error in the workspace (the model leaves
		// Problem empty).
		row.MetadataError = stringPtr(logging.RedactCredentials(r.Problem))
		return ecoListed{row: row}
	}
	if a.Source != "" {
		row.Source = stringPtr(a.Source)
	}
	row.UpdateTarget = stringPtr(r.Update)
	if r.Update != "" {
		row.UpdateTargetCompatibility = ecoCompatibilityLabel(r.UpdateCompat)
	}
	row.UpdateTargetLimit = stringPtr(string(r.Offer.Limit))
	row.LatestStable, row.LatestVersion = stringPtr(r.Offer.Latest), stringPtr(r.Offer.Latest)
	deprecated := r.Deprecated != ""
	row.Deprecated = &deprecated
	if deprecated {
		row.DeprecationReasons = []string{r.Deprecated}
	}
	row.AdvisoryVersion = a.AdvisoryVersion
	row.MetadataError = stringPtr(unansweredReasons(a.Unanswered))
	row.metadataPartial = row.MetadataError != nil
	row.setAdvisories(r, a.AdvisoryErr)
	return ecoListed{row: row, model: r, ref: ref}
}

// setAdvisories lists r's advisories in the row; failed says why they could
// not all be checked, or is empty.
func (row *cliPackageRow) setAdvisories(r *model.Row, failed string) {
	for _, advisory := range r.Advisories {
		aliases := advisory.Aliases
		if aliases == nil {
			aliases = []string{}
		}
		row.Advisories = append(row.Advisories, cliAdvisory{ID: stringPtr(advisory.ID), Aliases: aliases, Title: stringPtr(advisory.Title),
			Severity: advisory.Severity, URL: advisory.URL, Range: stringPtr(advisory.Range), Fixed: stringPtr(advisory.Fixed),
			Informational: stringPtr(advisory.Informational)})
	}
	if failed != "" && len(r.Advisories) == 0 {
		row.AdvisoryError = stringPtr(logging.RedactCredentials(failed))
		return
	}
	// An informational advisory, such as an unmaintained crate, is
	// listed but does not make the row vulnerable.
	vulnerable := r.Vulnerable()
	row.Vulnerable = &vulnerable
}

// ecoCompatibilityLabel is the updateTargetCompatibility of another
// ecosystem's target: compatible, fallback, or incompatible (only under
// stable), as for NuGet; null when the adapter knows nothing either way.
func ecoCompatibilityLabel(c ecosystem.Compatibility) *string {
	switch c {
	case ecosystem.Compatible, ecosystem.Fallback, ecosystem.Incompatible, ecosystem.Dropped:
		return stringPtr(c.String())
	}
	return nil
}

// ecoAssessmentProblems summarizes what the registries could not answer for
// rows: one warning per distinct failure, so a partial result always says
// why. A source that failed while another answered (Assessment.Unanswered)
// is one too: the versions may lack its own. partial is false when the only
// gaps are deliberate, such as a private package kept from a public
// advisory service.
func ecoAssessmentProblems(projects []*ecoProject, rows []cliPackageRow) (warnings []string, partial bool) {
	type problem struct {
		ecosystem, reason string
		packages          []string
	}
	var problems []*problem
	find := func(eco, reason string) *problem {
		for _, p := range problems {
			if p.ecosystem == eco && p.reason == reason {
				return p
			}
		}
		p := &problem{ecosystem: eco, reason: reason}
		problems = append(problems, p)
		return p
	}
	unanswered := unansweredByDeclaration(projects)
	unchecked := 0
	for _, row := range rows {
		for _, u := range unanswered[declarationKey(row.ProjectPath, row.Package)] {
			p := find(row.Ecosystem, "metadata may be incomplete: "+logging.RedactCredentials(u.Err))
			if !slices.Contains(p.packages, row.Package) {
				p.packages = append(p.packages, row.Package)
			}
			partial = true
		}
		switch {
		case row.MetadataError != nil && !row.metadataPartial && !ecosystem.Deliberate(*row.MetadataError):
			reason := strings.TrimPrefix(*row.MetadataError, row.Package+": ")
			p := find(row.Ecosystem, "metadata unavailable: "+reason)
			if !slices.Contains(p.packages, row.Package) {
				p.packages = append(p.packages, row.Package)
			}
			partial = true
		case row.AdvisoryError != nil && !ecosystem.Deliberate(*row.AdvisoryError):
			reason := strings.TrimPrefix(*row.AdvisoryError, row.Package+": ")
			p := find(row.Ecosystem, "vulnerabilities not checked: "+reason)
			if !slices.Contains(p.packages, row.Package) {
				p.packages = append(p.packages, row.Package)
			}
			partial = true
		}
	}
	for _, p := range projects {
		for i, dep := range p.project.Dependencies {
			if dep.Role == ecosystem.RoleVendored && dep.Source != "" && i < len(p.assessments) && p.assessments[i].Err != "" {
				unchecked++
			}
		}
	}
	const shown = 6
	for i, p := range problems {
		if i == shown {
			warnings = append(warnings, fmt.Sprintf("%d more registry problems; the JSON rows' metadataError and advisoryError fields have them all", len(problems)-shown))
			break
		}
		names := p.packages
		more := ""
		if len(names) > 3 {
			more = fmt.Sprintf(" and %d more", len(names)-3)
			names = names[:3]
		}
		warnings = append(warnings, fmt.Sprintf("%s: %s (%s%s)", p.ecosystem, p.reason, strings.Join(names, ", "), more))
	}
	if unchecked > 0 {
		warnings = append(warnings, fmt.Sprintf("libman: %d vendored client librar%s not checked: no npm package has the folder's name", unchecked, map[bool]string{true: "y", false: "ies"}[unchecked == 1]))
	}
	return warnings, partial
}

// declarationKey names one declaration of a package in a project's
// manifest, as list rows carry them.
func declarationKey(manifest, name string) string {
	return manifest + "\x00" + strings.ToLower(name)
}

// unansweredByDeclaration are the sources that failed for each declaration
// of projects while another source answered, by declarationKey.
func unansweredByDeclaration(projects []*ecoProject) map[string][]ecosystem.SourceProblem {
	out := map[string][]ecosystem.SourceProblem{}
	for _, p := range projects {
		for i, dep := range p.project.Dependencies {
			if i >= len(p.assessments) {
				break
			}
			key := declarationKey(p.project.Manifest, dep.Name)
			for _, u := range p.assessments[i].Unanswered {
				if !slices.ContainsFunc(out[key], func(o ecosystem.SourceProblem) bool { return o.Source == u.Source }) {
					out[key] = append(out[key], u)
				}
			}
		}
	}
	return out
}

// unansweredWarning is the warning for a package whose versions came from
// one source while others failed (PackageInfo.Unanswered), worded as NuGet
// words it: "metadata for NAME may be incomplete: host: reason". Empty when
// no source failed. A command that prints it exits 7.
func unansweredWarning(name string, sources []ecosystem.SourceProblem) string {
	if len(sources) == 0 {
		return ""
	}
	return fmt.Sprintf("metadata for %s may be incomplete: %s", name, unansweredReasons(sources))
}

// unansweredReasons is why each of sources failed, without credentials.
func unansweredReasons(sources []ecosystem.SourceProblem) string {
	reasons := make([]string, len(sources))
	for i, u := range sources {
		reasons[i] = logging.RedactCredentials(u.Err)
	}
	return strings.Join(reasons, "; ")
}

// vulnerabilitiesNotChecked is the warning list --vulnerable adds for the
// rows, of every ecosystem, whose vulnerabilities were not checked, for any
// reason: a deliberate skip (a private package) as well as a
// failure. A listing that leaves them out is not a clean one, so it says
// how many there are; each row's advisoryError or metadataError says why.
// Empty when every package was checked. It does not change the exit code:
// failures already make the result partial.
func vulnerabilitiesNotChecked(rows []cliPackageRow) string {
	var names []string
	seen := map[string]bool{}
	for _, row := range rows {
		if row.Vulnerable != nil || row.MetadataError == nil && row.AdvisoryError == nil {
			continue
		}
		key := row.Ecosystem + "\x00" + strings.ToLower(row.Package)
		if !seen[key] {
			seen[key] = true
			names = append(names, row.Package)
		}
	}
	if len(names) == 0 {
		return ""
	}
	n := len(names)
	more := ""
	if n > 3 {
		more = fmt.Sprintf(" and %d more", n-3)
		names = names[:3]
	}
	return fmt.Sprintf("vulnerabilities not checked: %d package%s (%s%s)", n, map[bool]string{true: "", false: "s"}[n == 1], strings.Join(names, ", "), more)
}

// sortListRows orders rows by package, then ecosystem, then project, and
// for NuGet then by framework, as list always has.
func sortListRows(rows []cliPackageRow) {
	sortPackageRows(rows)
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if !strings.EqualFold(a.Package, b.Package) {
			return strings.ToLower(a.Package) < strings.ToLower(b.Package)
		}
		if a.Ecosystem != b.Ecosystem {
			return ecosystemRank(a.Ecosystem) < ecosystemRank(b.Ecosystem)
		}
		return false
	})
}

func ecosystemRank(id string) int {
	if i := slices.Index(ecosystemChoices, id); i >= 0 {
		return i
	}
	return len(ecosystemChoices)
}

// withEcosystemColumn adds an ECOSYSTEM column first when rows come from an
// ecosystem other than NuGet, so NuGet-only output is unchanged.
func withEcosystemColumn(columns []cliColumn, rows []cliPackageRow) []cliColumn {
	for _, row := range rows {
		if row.Ecosystem != string(ecosystem.NuGet) {
			return append([]cliColumn{{"ECOSYSTEM", "ecosystem"}}, columns...)
		}
	}
	return columns
}

// ecoFileTargets resolves --file values naming other ecosystems' manifests
// to their projects. rest are the values that name none, for NuGet.
func ecoFileTargets(projects []*ecoProject, root string, files []string) (matched map[string][]*ecoProject, rest []string) {
	matched = map[string][]*ecoProject{}
	for _, raw := range files {
		path := raw
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			rest = append(rest, raw)
			continue
		}
		abs = filepath.Clean(abs)
		found := false
		for _, p := range projects {
			// A .NET project file is NuGet's, though LibMan reads the
			// client libraries beside it.
			if isProjectFile(filepath.Base(p.project.Manifest)) {
				// A project with only copies in wwwroot/lib has no
				// libman.json yet; add names the one it creates.
				if p.project.Ecosystem == ecosystem.LibMan && filepath.Join(filepath.Dir(filepath.Clean(p.project.Manifest)), "libman.json") == abs {
					matched[raw] = append(matched[raw], p)
					found = true
				}
				continue
			}
			if filepath.Clean(p.project.Manifest) == abs {
				matched[raw] = append(matched[raw], p)
				found = true
			}
		}
		if !found {
			rest = append(rest, raw)
		}
	}
	return matched, rest
}

// readsFile is the project, outside NuGet, that reads raw, a --file value
// that names no project, as part of itself: a requirements file another
// one includes with -r or -c. Nil when there is none.
func readsFile(projects []*ecoProject, root, raw string) *ecoProject {
	path := raw
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	for _, p := range projects {
		if p.project.Ecosystem != ecosystem.NuGet && !isProjectFile(filepath.Base(p.project.Manifest)) &&
			slices.ContainsFunc(p.project.Inputs, func(input string) bool { return samePath(input, path) }) {
			return p
		}
	}
	return nil
}

// ecoDeclarations are the declarations of packageID in projects.
func ecoDeclarations(projects []*ecoProject, packageID string) []ecoRef {
	var refs []ecoRef
	for _, p := range projects {
		for i, dep := range p.project.Dependencies {
			if samePackage(p.project.Ecosystem, dep.Name, packageID) {
				refs = append(refs, ecoRef{p, i})
			}
		}
	}
	return refs
}

// inSections are the refs in one of the sections kinds, or all without kinds.
func inSections(refs []ecoRef, kinds []string) []ecoRef {
	if len(kinds) == 0 {
		return refs
	}
	return slices.DeleteFunc(slices.Clone(refs), func(ref ecoRef) bool {
		own := ref.project.project.Dependencies[ref.index].Kind
		return !slices.ContainsFunc(kinds, func(kind string) bool { return strings.EqualFold(kind, own) })
	})
}

// sectionsOf are the sections refs are in, once each.
func sectionsOf(refs []ecoRef) []string {
	var out []string
	for _, ref := range refs {
		if kind := ref.project.project.Dependencies[ref.index].Kind; !slices.Contains(out, kind) {
			out = append(out, kind)
		}
	}
	return out
}

// ecosystemsOf lists the ecosystems of refs in section order.
func ecosystemsOf(refs []ecoRef) []string {
	var ids []string
	for _, ref := range refs {
		id := string(ref.project.project.Ecosystem)
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ecosystemRank(ids[i]) < ecosystemRank(ids[j]) })
	return ids
}

// ecoProjectsIn are the projects that refs belong to, once each.
func ecoProjectsIn(refs []ecoRef) []*ecoProject {
	var out []*ecoProject
	for _, ref := range refs {
		if !slices.Contains(out, ref.project) {
			out = append(out, ref.project)
		}
	}
	return out
}
